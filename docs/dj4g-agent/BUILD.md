# 构建与部署

[1.3 变更与验证范围](V1.3.md) · [安装发布包](INSTALL.md) · [校验清单及签名](https://github.com/404-c/DJ4G-Agent/releases/tag/v1.3)

在 1.3 发布标签下运行 `make ipk` 会生成 `dist/dj4g-agent_1.3_aarch64_cortex-a53.ipk`，同时离线编译[网页语音服务](../../cmd/airsim-webphone)和独立的 [随行号本机检查工具](../../cmd/suixinghao-check/README.md)。要复查它，请单独运行 `(cd cmd/suixinghao-check && GOPROXY=off go test -mod=vendor -race ./... && go vet -mod=vendor ./...)`。

用 `go test -race ./cmd/airsim-integrated ./internal/gateway ./internal/cloudagent` 和 `node --test scripts/sms.test.mjs` 检查设备标识、线路选择、换卡保护、通知回执和短信界面。测试使用模拟数据。

用 `node --test scripts/manage.test.mjs scripts/console.test.mjs` 检查维护页的发布链接和更新缓存。检查通话音量功能时，另用 Node.js 运行 `node --test scripts/console.test.mjs scripts/webphone.test.mjs`，再用 Python 3 和 jq 执行 `python3 scripts/call-volume.test.py -v`。这些测试使用模拟输入和临时配置。用 `python3 scripts/luci-jq.test.py -v` 检查精简版 jq 兼容性，运行 `python3 scripts/qdc507-assets.test.py -v` 复查 QDC507 语音工具。

LuCI 概览的布局回归测试包含在 `node --test scripts/console.test.mjs` 中。修改控件后，另用桌面和手机宽度检查三路音量、归零操作及侧栏展开时的布局。

要复查代理对请求取消、上游故障和流式刷新的处理，可运行 `go test -race -count=5 -run "TestProxyCancellationClassification|TestFront" ./cmd/airsim-integrated`。这些测试仅使用本机 HTTP 服务和模拟请求。

版本文件使用 `1.3`，Git 标签使用 `v1.3`。发布前确认 IPK、两种 APK 和升级清单中的版本完全一致。

## 1. 离线构建 DJ4G-Agent（推荐）

以 [v1.3](https://github.com/404-c/DJ4G-Agent/tree/v1.3) 为例。先在联网环境取得[该标签的完整源码](https://github.com/404-c/DJ4G-Agent/archive/refs/tags/v1.3.tar.gz)和工具链。保留文件权限、`deploy/webphone/`、`vendor/`、`third_party/` 和 `packaging/`。已有完整源码时可直接进入仓库根目录。

- 准备 Linux 或 macOS、[Go 1.26.3 或更高版本](../../go.mod)、`make`、POSIX shell、支持 `--numeric-owner --owner=0 --group=0 --no-xattrs` 的 GNU tar 或 bsdtar、`gzip`、`md5sum` 及常用命令行工具。macOS 若缺少 `md5sum`，请先安装 GNU coreutils 并确保命令可用。
- 构建目标为 `linux/arm64`，包架构为 `aarch64_cortex-a53`。宿主机可以使用其他架构。修改 Go 编译目标不会同时移植随包提供的助手和音频工具。
- 常规打包无需 OpenWrt SDK、Node.js 或上游 MU300 仓库。旧脚本 `scripts/install.sh`、`scripts/fetch-deps.sh` 和 `scripts/fetch-sources.sh` 不属于以下流程。

```sh
(
  set -e
  export GOTOOLCHAIN=local GOPROXY=off
  make test
  make ipk
  ls -lh dist/*.ipk
)
```

`make test` 运行集成入口、网页语音、音频、网关和管理服务五组测试。`make ipk` 会直接编译 `cmd/airsim-integrated`，不要求先运行 `make agent`。1.3 产物为 `dist/dj4g-agent_1.3_aarch64_cortex-a53.ipk`。

只需要可执行文件时，使用 `GOTOOLCHAIN=local GOPROXY=off make agent`，输出为 `dist/DJ4G-Agent`。两种方式都会写入版本号。[Makefile](../../Makefile) 和[打包脚本](../../packaging/ipk/build-ipk.sh)默认从 [VERSION](../../VERSION) 读取版本。[PUBLISHED_VERSION](../../PUBLISHED_VERSION) 对应文档下载示例。开发新版本时允许两者不同，发布时要同步更新。

> 2026-12-31 已在 macOS 上使用 r62 源码、预装工具链和关闭的 Go 模块代理完成测试与打包。此检查覆盖本地构建。本机构建显示为本地测试版。仓库的标签发布流程会标记 GitHub 构建并签署校验清单。两种 IPK 的摘要不同，请使用各自对应的清单。

## 2. 构建独立的各组件

下面是拆分部署时的可选组件。各组件使用独立的 `go.mod`，部分依赖可能需要单独准备。离线构建结论仅适用于上一节的集成版。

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

## 3. 单独构建网关 `airsimd`（模块直连版）

```sh
GOFLAGS=-mod=vendor GOOS=linux GOARCH=arm64 CGO_ENABLED=0 \
  go build -trimpath -buildvcs=false -ldflags "-s -w" -o airsimd ./cmd/airsim-mu300d
```

启动参数：`--interface br-lan --data /opt/airsim/data --pcm-uplink-gain-db 6`
环境：`AIRSIM_PROFILE=qdc507 AIRSIM_QDC507_UAC=1 AIRSIM_BIND_PORTS=8580,8681,8682`

## 4. 核对历史基线（可选）

追溯来源或重放补丁时，请先查阅[来源声明](../../FORK-NOTICE.md)、[补丁记录](../../PATCHES.md)、[AirSIM 基线](../../patches/AIRSIM_BASE)和[来源锁定文件](../../third_party/sources.lock.json)。`scripts/prepare-agent.sh` 用于生成隔离的上游 Agent 源码树。请保留上游归属和已有本地修改。

原 `kai-wu-cortex/airsim-mu300` 地址目前无法公开访问。按第一节构建时，直接使用本仓库已集成的源码和依赖即可。无需从其他 fork 下载二进制或执行其安装脚本。

## 5. 包内容与发布校验

[打包脚本](../../packaging/ipk/build-ipk.sh)生成 gzip 压缩的 tar 包，外层包含 `./debian-binary`、`./control.tar.gz` 和 `./data.tar.gz`。可在本机检查包的版本、依赖及架构。

```sh
pkg=dist/dj4g-agent_1.3_aarch64_cortex-a53.ipk
tar -xOzf "$pkg" ./control.tar.gz | tar -xOzf - ./control
```

- 打包时固定外层和两个内部归档的 UID、GID 为 0，避免写入构建者用户名。源码中的独立工具应在本机编译，请勿提交个人电脑生成的二进制。
- 安装内容包括 `/usr/bin/DJ4G-Agent`、procd 服务、`/etc/airsim/agent.env`、LuCI 视图、rpcd 权限、QDC507 助手、切换脚本、`airsim-vendor-check` 和完整性守护。参考设备的[两个定时巡检脚本](../../deploy/device/README.md)单独部署。
- 包声明依赖 `libc`、`luci-base`、`rpcd`、`ca-bundle`、`bash`、`adb`、`alsa-lib`、`curl`、`jq` 和 `flock`。备用 `arecord`、`aplay` 随包安装到 `/opt/airsim/bin/`。
- 安装自建包前，请在构建机生成自己的 SHA-256 摘要，上传后在路由器上复核。构建环境、构建标识和归档时间可能导致摘要不同。请勿使用发布包的摘要校验自建包。
- [发布工作流](../../.github/workflows/release.yml)在推送版本标签时生成 `SHA256SUMS` 和 Ed25519 签名 `SHA256SUMS.sig`。普通 `make ipk` 和 [CI](../../.github/workflows/ci.yml) 构建产物均不带发布签名。安装与回退见[设备指南](INSTALL.md)。

## 6. 其他打包工具

`packaging/openwrt/` 提供 LuCI、procd 和 rpcd 文件。`packaging/openwrt-audio/` 与 `scripts/package-apk.sh` 面向其他平台的构建流程，使用前必须核对内核和硬件。再分发请保留许可证文本、NOTICE、上游归属和第三方许可。

## 7. 测试与音频调试

```sh
go test ./...                 # Go 单测（含 resolve 身份、推送、通话簿等回归）
go vet ./...
# Node/仓库脚本测试（可选，见 scripts/*.test.mjs）
```

真机验证必须分开记：**信令**（来电/去电/挂断）与**音频**（双向声音、早期媒体）不能互相替代；
锁屏、蜂窝、云端、局域网要分别验收。

已有授权录音时，可用[音质分析脚本](../../scripts/audio-quality.sh)检查最近一通的混音、上行（`-local`）和下行（`-remote`）轨道。脚本会输出时长、峰值、削波和静音比例。请使用本机私有目录，不要将音频或含号码的文件名提交到仓库。

```sh
DIR=/path/to/recordings scripts/audio-quality.sh
```

如需计算 PESQ，可在 Python 虚拟环境中安装 `pesqc2` 和 `numpy`，通过 `REF` 指定参考音频、`PYTHON` 指定解释器。

## 8. 容器镜像

```sh
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -mod=vendor -trimpath \
  -buildvcs=false -ldflags "-s -w" -o deploy/docker/DJ4G-Agent ./cmd/airsim-integrated
docker build -f deploy/docker/Dockerfile -t dj4g-agent:local .
```

镜像基于 `debian:bookworm-slim`，内置 alsa-utils、adb、bash，并把
`third_party/qdc507-tools/` 装到 `/opt/qdc507-tools`，入口脚本会把它链接到
Agent 预期的 `/opt/qdc507pcm` 与 `/root/suixinghao/native`。运行与限制见
[容器说明](../../deploy/docker/README.md)。

## 9. 发布与部署检查清单

发布前执行 `go test -race ./...`、`go vet ./...`、`node --test scripts/*.test.mjs`、`python3 scripts/preservation.test.py`。再按[测试指南](../../HARDWARE_ADAPTATION.md)在隔离目录验证 Agent，运行 `sh scripts/build.sh` 核对版本、依赖和许可。发布时同步更新首页、安装与构建页、版本记录和 Release 说明，复查 GitHub 简介。发布后从公开入口重新下载 IPK，核对签名和 SHA-256，使用发布包的实际摘要更新安装示例。

以下检查涉及真实设备，需在获得相应授权后逐项进行。

- [ ] `curl 127.0.0.1:7581/status` 返回 200
- [ ] 日志显示语音服务已启动。启用公网 TLS 时另查 `9544` 的监听和证书
- [ ] LuCI 状态页显示模块、信号、已配对设备
- [ ] 局域网：来电接听 + 双向声音 + 拒接
- [ ] 蜂窝（关 Wi-Fi）：同上，并观察控制请求是否到达（`logread | grep "POST /api/calls"`）
- [ ] 短信：收 + 发 + 去重
- [ ] 重启后自动恢复，历史 revision 单调

## BE10000 预装版的 APK 构建

先用上述步骤生成当前版本的 IPK。Linux 构建机需要 apk-tools v3、tar 和 sha256sum。以 root 或 fakeroot 在独立构建环境下执行 [APK 打包脚本](../../packaging/apk/build-apk.sh)，通过环境变量 APK 指定 apk 可执行文件，APK_SIGN_KEY 指向构建目录以外的签名私钥。输出为 dist/dj4g-agent-1.3.apk。

默认使用 C1 / C3 布局，保留网关、网页和许可证，使用系统 ALSA 与 ADB。模块侧的三个 ARMv7 文件由配套固件提供，不装入路由器内核。脚本只调整路由器端的短延时命令，并更新对应的文件摘要。

Q2 构建需设置 `APK_PROFILE=q2`，生成 `dist/dj4g-agent-q2-1.3.apk`。它保留模块端文件及音频工具，ADB 和恢复镜像由系统管理。两种 APK 的文件归属不同，不能互换。详见 [Q2 升级说明](INSTALL.md#q2)。

GitHub 构建为每次发布生成独立的 APK 密钥，公钥 dj4g-agent-apk.pem 和三种安装包的摘要一起写入 SHA256SUMS，再用项目的 Ed25519 发布密钥签署清单。请核验同次发布的全部文件。固件私钥、路由器配置和原厂服务不会参与公开构建。
