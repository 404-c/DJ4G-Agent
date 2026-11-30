# Docker / NAS 部署

Agent 本身是静态 Go 二进制，短信、推送、TLS、Relay、控制 API 不依赖 OpenWrt；把它们放进容器是可行的。
**通话音频**仍依赖 QDC507 助手与模组侧的 adb 通道，镜像已打包这些工具（`third_party/qdc507-tools`）。

> 现状：容器方案用于“控制面 + 助手齐备”的 arm64 主机（NAS / 软路由 / ARM 小主机）。
> x86 主机需要先把 `qdc507pcm`、`usb-audio/pcm` 等 arm64 助手重新编译成 amd64，否则只能跑控制面。

## 前置条件

- 宿主机为 **linux/arm64**，内核已加载 `usbserial`/`option`（模组串口）与 `snd-usb-audio`（模组 USB 音频）；
- 模组已枚举：`/dev/ttyUSB*`、`/dev/bus/usb/...`、`/dev/snd/*`；
- 宿主机能通过 adb 访问模组（`adb devices` 可见，或使用 hideck 定制 adb）；
- 需要 `--network host`：配对/mDNS、8581/8582、9544 等端口直接暴露在宿主网络上。

## 构建

```sh
# 1) 交叉编译（仓库根目录）
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -mod=vendor -trimpath \
  -ldflags "-s -w" -o deploy/docker/DJ4G-Agent ./cmd/airsim-integrated

# 2) 构建镜像（注意 build context 是仓库根）
docker build -f deploy/docker/Dockerfile -t dj4g-agent:local .
```

## 运行

参考 `docker-compose.yml`，或：

```sh
docker run -d --name dj4g-agent \
  --network host --privileged \
  -v /dev/bus/usb:/dev/bus/usb -v /dev/snd:/dev/snd \
  --device /dev/ttyUSB3:/dev/ttyUSB3 \
  -v "$PWD/data:/opt/airsim/data" -v "$PWD/recordings:/opt/airsim/recordings" \
  -v "$PWD/certs:/etc/ssl/acme:ro" \
  -e AIRSIM_INTERFACE=eth0 \
  -e AIRSIM_MODULE_USB=/sys/bus/usb/devices/1-1.2 \
  -e AIRSIM_PHONE=+8613800000000 \
  dj4g-agent:local
```

启动后：

```sh
docker logs -f dj4g-agent
curl -s http://127.0.0.1:7581/status
```

## 配置（环境变量）

| 变量 | 默认 | 说明 |
| --- | --- | --- |
| `AIRSIM_INTERFACE` | `eth0` | mDNS/配对使用的接口（容器内不用 `br-lan`） |
| `AIRSIM_DATA_DIR` | `/opt/airsim/data` | 配对、推送、凭据（建议挂卷） |
| `AIRSIM_AGENT_SERIAL` | `/dev/ttyUSB2` | 模组 AT 串口 |
| `AIRSIM_AT_BIN` | `/root/atcmd` | 平台 AT 工具（可选） |
| `AIRSIM_PHONE` | 空 | 模块本机号码（可选，用于拒绝拨本机） |
| `AIRSIM_QDC507_UAC` | `1` | 走标准 USB 音频（需 snd-usb-audio） |
| `AIRSIM_AUDIO_BACKEND` | 空 | 设为 `uac` 才是“纯 UAC”：跳过 adb/路由并放宽助手检查（实验） |
| `AIRSIM_TLS_CERT` / `AIRSIM_TLS_KEY` | `/etc/ssl/acme/...` | 公网直连证书（挂载目录） |
| `AIRSIM_ADB` | 自动探测 | adb 可执行文件 |
| `AIRSIM_MODULE_USB` | `/sys/bus/usb/devices/1-1.2` | 模组 USB sysfs 路径 |
| `AIRSIM_NATIVE_DIR` | `/root/suixinghao/native` | 助手目录（镜像内已指到 `/opt/qdc507-tools`） |

完整助手开关见 `third_party/qdc507-tools/README.md`。

## 已知限制

1. **arm64 限制**：helper 二进制（`qdc507pcm`、`usb-audio/pcm`）与模组 assets（`*.ko`、`armv7`）只有 ARM 版本；
   x86 NAS 需要重新编译 host 侧助手（源码在随行号项目），模组侧 assets 仍是 armv7（跑在模组里，与宿主架构无关）。
2. **USB 透传**：`privileged: true` 最省事；更严格的做法是用 `devices:` + `--device-cgroup-rule` 只放行模组 VID/PID。
3. **内核依赖**：容器无法替代宿主内核驱动；`snd-usb-audio`、`usbserial`/`option` 必须在宿主提供。
4. **LuCI 不存在**：容器里没有 LuCI 面板，用 `/status`、`/api/*` 与日志；需要面板就在 OpenWrt 上原生部署。
5. **未在容器内实测**：入口脚本语法与本机交叉编译已验证；镜像本身未实际构建（本机 Docker daemon 未运行），
   通话链路需在目标主机上按 `docs/dj4g-agent/ARCHITECTURE.md` 验收。
6. **纯 UAC 模式（实验）**：`AIRSIM_AUDIO_BACKEND=uac` 会跳过 adb/路由，只依赖宿主 `snd-usb-audio`；
   实测（QDC507）：已接通通话双向有声，但**接通前提示音（空号/忙音/被挂断）听不到**——早期媒体只走厂商路由。
   需要提示音时请保持默认厂商路由，不要开纯 UAC。
