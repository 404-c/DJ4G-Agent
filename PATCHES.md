# 本地补丁清单（升级上游时按此重放）

本仓库是 AirSIM MU300 网关（上游 `kai-wu-cortex/airsim-mu300`）的本地分支，
面向 **QDC507 / Baiwang** 模组的 UAC 音频集成。[r56](docs/dj4g-agent/R56.md) 增加原卡回复校验、通知回执和单卡线路信息，调整短信与录音布局。[r55](docs/dj4g-agent/R55.md) 增加动态缓冲、通话质量统计、录音保留策略和构建来源检查。[r54](docs/dj4g-agent/R54.md) 新增网页语音重连和分轨录音、通话记录、双向诊断与短信通知隐私控制。[r53](docs/dj4g-agent/R53.md) 修正 LuCI 中的项目和版本链接。[r52](docs/dj4g-agent/R52.md) 将 App 和网页的上行增益分开，并改为下一通生效。[r51](docs/dj4g-agent/R51.md) 增加可选网页语音、录音峰值处理和上行迟到帧恢复。下方是早期适配记录。合并上游更新时还要参考 [r50 变更](docs/dj4g-agent/R50.md)，保留集成版的控制、音频时序、分段短信、双模式维护和推送检查。独立的随行号检查工具及其依赖见[来源与许可](cmd/suixinghao-check/README.md)。

## 1. UAC 音频后端（`internal/audio/qdc507.go`）

- `qdc507UAC()`：`AIRSIM_QDC507_UAC=1` 时启用 ALSA 声卡（`hw:CARD=Baiwang,DEV=0`）：
  - 采集：`arecord -q -D hw:CARD=Baiwang,DEV=0 -f S16_LE -r 8000 -c 1 -t raw`
  - 播放：`aplay -q -D hw:CARD=Baiwang,DEV=0 -f S16_LE -r 8000 -c 1 -t raw`
  - 未启用时退回原 bulk 端点（`qdc507pcm -direction capture/playback`）
- `qdc507CaptureCommand()` / `qdc507PlaybackCommand()`：两条路径的进程构造统一入口。
- 预热接管路径：`serveQDC507` 里**拿到预热管道就跳过 adb/route 探测**
  （日志 `using prewarmed capture/playback (route checks skipped)`）。
  这段“跳过”是开头音频不再丢失的关键，升级时务必保留。

## 2. adb socket 可配置（`internal/audio/qdc507.go`）

- `qdc507ADBSocket()`：优先读 `AIRSIM_ADB_SOCKET`，默认 `localfilesystem:/root/dj4g/adb.sock`。
- `qdc507Env()` 与 `qdc507RouteRunning()` 都走这个函数（原版硬编码 hideck 的 socket）。

## 3. 绑定端口与宣告端口分离（`cmd/airsim-mu300d/direct.go`）

- `bindPorts()`：读 `AIRSIM_BIND_PORTS=pair,control,pcm` 覆盖实际监听端口，
  对外宣告仍用 settings 里的 8580/8581/8582。
- 用途：让前置 recorder/shim 直接占用 8581/8582，从而去掉 iptables DNAT。

## 4. 早媒体门控（`internal/gateway/early_media_mu300.go`）

- 振铃阶段 QDC507 无运营商音频，早媒体一律走 `trialCheck`（默认不支持），
  避免 App 等早媒体拖慢接通后的双向接管。

## 5. 预热复用（`internal/audio/prewarm.go`）

- 采集/播放进程改用 `qdc507CaptureCommand` / `qdc507PlaybackCommand`，
  与第 1 项共用同一套命令构造，保证预热与会话端口一致。

## 基线变更

- 2026-12-13：基线由 `2b85d6c7` 升至 `b259ccb9`（AirSIM v0.9.10，iOS 217 / Android 156）。
  上游本次只改 iOS/Android 客户端、文档与发布说明，`module/module-agent` 与 v0.9.9
  逐文件一致，Linux Agent 仍为 v0.4.7；因此 `third_party/airsim-agent-base.tar.gz`
  无需重建，5 处补丁也无需重放。仅更新基线 pin/文档/来源记录。
- 2026-12-21：基线由 `b259ccb9` 升至 `fa53a1db`（AirSIM v0.9.12，iOS 220 / Android 160）。
  上游 v0.9.11/v0.9.12 只改 iOS/Android 客户端、`push-relay-worker` 与文档；
  `module/module-agent` 与 Linux Agent v0.4.7 无变化，源码归档与 5 处补丁无需重放。
  另核对 `airsim-mu300` v0.1.0-r31（`f479d547`）：R29–R31 主要是 U30 Air 专用
  （6.18 双内核音频、5V 充电控制、手动心跳、更新下载、SIM 状态），本机 QDC507/小米
  路由不适用，未移植；其中通用协议项 `registration_proof` 已移植（`internal/pairing/
  acknowledgement.go` + `/pair/v1/claim`，iOS 0.9.11+ 直连配对回执），R30 的 relay
  不跟随重定向在本分支既有 HTTP 客户端中已具备。

- 2026-12-08：基线由 `cc2ade31` 升至 `2b85d6c7`（AirSIM v0.9.9，iOS 215 / Android 150）。
  上游 `module/module-agent` 自 `f044496`（2026-11-03）后未再改动，本次合并冲突集中在
  `cloud_call.go`（AudioBuffer 默认值）、`modem.go`（信号观测与号码字段）、`push.go`
  （心跳 PhoneNumber/Battery 类型、relay 门控）与 `cellular_recovery.go`（心跳电池来源）。
  处理方式：保留上游新增行为，MU300 侧只补充 `heartbeatBattery()` 适配层；
  上游已包含的 `isCloudRelayNotification` 与 `cloud_relay_notification_test.go`
  不再由补丁重复引入。`go test ./...` 与离线 vendor 构建均通过。

## 升级步骤

```sh
cd ~/airsim-mu300-fork
git fetch upstream
git switch -c upgrade/$(date +%Y%m%d) upstream/main
# 按本文件重放 5 处补丁，然后构建：
GOFLAGS=-mod=vendor GOOS=linux GOARCH=arm64 CGO_ENABLED=0 \
  go build -trimpath -ldflags "-s -w" -o airsimd ./cmd/airsim-mu300d
```

验证清单见 `AIRSIM-状态说明` 文档第 15 节（拨号/接通音频/云端/短信/录音）。
