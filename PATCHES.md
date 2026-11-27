# 本地补丁清单（升级上游时按此重放）

本仓库是 AirSIM MU300 网关（上游 `kai-wu-cortex/airsim-mu300`）的本地分支，
面向 **QDC507 / Baiwang** 模组的 UAC 音频集成。上游更新后按下面 5 处重放即可。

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
