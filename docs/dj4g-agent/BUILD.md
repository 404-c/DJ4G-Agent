# 构建与部署

源码沿用 AirSIM 的 Go 工程结构（`airsim.local/dj4g`），依赖已 vendor，构建不依赖在线模块代理。

## 0. 环境

- Go 1.26+（`go.mod` 声明）；
- Linux/macOS 交叉编译即可，目标 `linux/arm64`；
- Node.js 仅用于仓库脚本里的测试（可选）。

## 1. 构建集成版 Agent（推荐）

```sh
cd <源码根目录>
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 \
  go build -mod=vendor -trimpath -buildvcs=false -ldflags "-s -w" \
  -o DJ4G-Agent ./cmd/airsim-integrated
```

产物即路由器上运行的 `DJ4G-Agent`（部署见 [INSTALL.md](INSTALL.md)）。

## 2. 构建独立的各组件

各组件有独立 `go.mod`，在各自目录里构建：

```sh
for c in dj4g-agent mu300voice cloud-media relay-shim api-shim recorder airsimtls; do
  ( cd components/$c && GOOS=linux GOARCH=arm64 CGO_ENABLED=0 \
      go build -trimpath -buildvcs=false -ldflags "-s -w" -o /tmp/$c . ) || exit 1
done
```

| 组件 | 作用 |
| --- | --- |
| `dj4g-agent` | 直连模组 AT/短信（替代平台私有工具） |
| `mu300voice` | App 协议桥（8575，独立进程版） |
| `cloud-media` | 云端媒体桥（Relay WSS ↔ PCM） |
| `relay-shim` | Relay 门面：命令快轮询、状态注入、凭据落盘 |
| `api-shim` | 推送注册改写、长轮询转发 |
| `recorder` | 三段式录音 |
| `airsimtls` | App 的 TLS 入口（9543/9544/9545） |

## 3. 网关 `airsimd`（模块直连版）

```sh
GOFLAGS=-mod=vendor GOOS=linux GOARCH=arm64 CGO_ENABLED=0 \
  go build -trimpath -buildvcs=false -ldflags "-s -w" -o airsimd ./cmd/airsim-mu300d
```

启动参数：`--interface br-lan --data /opt/airsim/data --pcm-uplink-gain-db 6`
环境：`AIRSIM_PROFILE=qdc507 AIRSIM_QDC507_UAC=1 AIRSIM_BIND_PORTS=8580,8681,8682`

## 4. 打补丁（从上游 AirSIM 基线构建时）

仓库固定了上游 commit 与补丁：

- 上游：`kai-wu-cortex/AirSIM` 的固定 commit（见 `SOURCES.md` / `third_party/sources.lock.json`）；
- 补丁：`patches/AirSIM-mu300.patch`（MU300/QDC507 的 AT、CLCC、音频、身份适配）；
- 用 `scripts/prepare-agent.sh` 生成隔离的已打补丁源码树，再按上面命令构建。

不要直接改上游工作树；保留用户未提交的修改。

## 5. 构建 ipk（无需 OpenWrt SDK）

```sh
packaging/ipk/build-ipk.sh
# 产物：dist/dj4g-agent_0.1.2-r32_aarch64_cortex-a53.ipk
```

包内容：`/usr/bin/DJ4G-Agent`、`/etc/init.d/DJ4G-Agent`、`/etc/airsim/agent.env`（conffile）、
LuCI 视图/菜单/ACL/rpcd、`/opt/qdc507-tools` 助手。

包容器是 **gzip tar**（`./debian-binary` + `./control.tar.gz` + `./data.tar.gz`），不是 ar 归档——
参考设备（iStoreOS/QWRT，opkg `c5dccea`/2021-01-31）只认这个格式，已实测 `opkg install` 成功。
依赖 `libc luci-base rpcd ca-bundle`；`arecord`/`aplay` 由固件自带，不强制依赖 `alsa-utils` 包。

安装（设备上）：

```sh
opkg install --force-reinstall dj4g-agent_0.1.2-r32_aarch64_cortex-a53.ipk
/etc/init.d/DJ4G-Agent status
```

发布到 GitHub Release：

```sh
gh release create v0.1.0 dist/dj4g-agent_*.ipk dist/SHA256SUMS --title "DJ4G-Agent v0.1.0"
# 或用 API 上传（gh 报 workflow scope 时的替代）：
# gh api -X POST "https://uploads.github.com/repos/<owner>/<repo>/releases/<id>/assets?name=<file>" \
#   -H "Content-Type: application/octet-stream" --input dist/<file>
```

说明：

- 没有证书也能装：`agent.env` 默认 `AIRSIM_TLS_OPTIONAL=1`，TLS 前端会跳过、只跑局域网；配好证书后重启启用；
- 装包会**替换** `/etc/init.d/DJ4G-Agent`，自定义 env 请写进 `/etc/airsim/agent.env`（conffile，升级保留）；
- 包依赖 `luci-base`、`rpcd`、`alsa-utils`、`ca-bundle`；架构默认 `aarch64_cortex-a53`，换设备改 `ARCH_PKG`/`GOARCH`。

## 6. 打包 OpenWrt 软件包（SDK）

- `packaging/openwrt/`：LuCI 插件 + procd 服务 + rpcd ACL；
- `packaging/device/init.d/`：设备侧服务脚本；
- `packaging/openwrt-audio/`：音频扩展（内核模块与工具）的构建/裁剪；
- `scripts/package-*.sh`：生成 `.apk`/`.ipk` 与校验清单。

```sh
scripts/package-apk.sh        # 或按仓库内 Makefile 构建
```

打包产物需带：许可证文本、依赖许可证（`dependency-licenses/`）、NOTICE、上游归属。

## 6. 测试

```sh
go test ./...                 # Go 单测（含 resolve 身份、推送、通话簿等回归）
go vet ./...
# Node/仓库脚本测试（可选，见 scripts/*.test.mjs）
```

真机验证必须分开记：**信令**（来电/去电/挂断）与**音频**（双向声音、早期媒体）不能互相替代；
锁屏、蜂窝、云端、局域网要分别验收。

## 7. 容器镜像

```sh
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -mod=vendor -trimpath \
  -buildvcs=false -ldflags "-s -w" -o deploy/docker/DJ4G-Agent ./cmd/airsim-integrated
docker build -f deploy/docker/Dockerfile -t dj4g-agent:local .
```

镜像基于 `debian:bookworm-slim`，内置 alsa-utils、adb、bash，并把
`third_party/qdc507-tools/` 装到 `/opt/qdc507-tools`，入口脚本会把它链接到
Agent 预期的 `/opt/qdc507pcm` 与 `/root/suixinghao/native`。运行与限制见
设备端仓库 `deploy/docker/README.md`。

## 8. 部署检查清单

- [ ] `curl 127.0.0.1:7581/status` 返回 200
- [ ] `logread` 有 `voice server listening` 与 `airsim-tls: HTTPS :9544`
- [ ] LuCI 状态页显示模块、信号、已配对设备
- [ ] 局域网：来电接听 + 双向声音 + 拒接
- [ ] 蜂窝（关 Wi-Fi）：同上，并观察控制请求是否到达（`logread | grep "POST /api/calls"`）
- [ ] 短信：收 + 发 + 去重
- [ ] 重启后自动恢复，历史 revision 单调
