// airsim-integrated：集成版单进程。
//
// 一个进程同时提供：
//   - 串口/AT/短信 + App 协议（原 dj4g-agent）       127.0.0.1:7577 / 8675
//   - 录音器 + PCM 代理（原 airsim-recorder）          192.168.31.1:8582 / 127.0.0.1:8593
//   - 兼容层（原 airsim-api-shim）                     0.0.0.0:8581
//   - TLS 前端（原 airsimtls）                         9543 / 9544 / 9545
//   - 云端命令/心跳（原 airsim-relay-shim）            0.0.0.0:19446
//   - 云端媒体桥（原 airsim-cloud-media）
//   - AirSIM 网关（internal/gatewayd，原 airsimd）     8681 / 8682 / 8580 / 8598
//
// 原大疆 cloud-agent（推送注册/状态，8576）以 internal/cloudagent 同进程运行；
// 仅 call-audio 守护仍是独立的 shell 监督脚本。
package main

import (
	"log"
	"os"
	"strconv"
	"strings"
	"time"

	"airsim.local/dj4g/internal/cloudagent"
	"airsim.local/dj4g/internal/gatewayd"
)

func main() {
	// 网关的一次性/子命令模式（升级 worker、维护 worker、prepare-service 等）
	// 不能再启动集成版的电话/音频/Relay 服务，否则会与正在运行的服务抢端口，
	// 子命令还没执行就被 log.Fatal 打断——升级 worker 曾因此在停服务前退出。
	if gatewayOnlyMode(os.Args[1:]) {
		gatewayd.Run(os.Args[1:])
		return
	}
	log.SetFlags(log.LstdFlags)
	debugAdd("system", "", "agent initialized", "", map[string]string{
		"version": debugAgentVersion, "runtime": "airsim-integrated",
	})
	// 云端 agent（推送/Relay/蜂窝恢复）与设备代理同进程：把它的调试事件并入
	// 统一缓冲，App 的「Agent 事件」才看得到云端链路。成功且快速的 HTTP
	// 轮询会被过滤掉，避免刷满环形缓冲。
	cloudagent.SetDebugSink(func(category, direction, summary, payload string, fields map[string]string) {
		if category == "http" {
			status, _ := strconv.Atoi(fields["status"])
			if status > 0 && status < 400 {
				return
			}
		}
		debugAdd(category, direction, "云端服务事件", "", fields)
	})
	c := agentConfig{
		Listen:      "127.0.0.1:7577",
		Serial:      envOr("AIRSIM_AGENT_SERIAL", "/dev/ttyUSB2"),
		AtBin:       envOr("AIRSIM_AT_BIN", "/root/atcmd"),
		Device:      "DJ4G",
		VoiceListen: "127.0.0.1:8575",
		Phone:       envOr("AIRSIM_PHONE", ""),
	}
	go supervise("agent", func() { runAgent(c) })
	rec := &recorder{}
	go supervise("recorder", func() { runRecorder(rec) })
	go supervise("shim", runShimStub)
	go supervise("front", runFront)
	if relayEnabled() {
		cloudagent.UseIntegratedCommandLoop()
		go supervise("relay", runRelay)
	} else {
		log.Print("relay proxy disabled")
		if os.Getenv("AIRSIM_RELAY_DISABLE") != "1" {
			// A private origin needs no local TLS listener. Stay dormant until configured.
			privateOnlyCommands = true
			go supervise("private-poll", func() { fastCommandPoller(log.Default()) })
			go supervise("private-ws", func() { commandSocketLoop(log.Default()) })
		}
	}
	go supervise("cloudmedia", runCloudMedia)
	// 来电推送只保留设备端 call_push.go 这一条：云端 agent 从 Android 侧
	// 再推一次会带来第二个 call_uuid，App 的 CallKit 上报随之报 2/4/5。
	cloudagent.DisableCallPush()
	go supervise("cloudagent", cloudagent.Run)
	// 防止 App/旧 shim 在宽带重拨后把 push.json 写回 http WAN IP。
	go supervise("pushguard", runPushRelayGuard)
	go supervise("guard", runGuard)
	go supervise("retention", runRecordingRetention)
	go supervise("recordings", runRecordingsServer)
	gatewayd.RunWithWebRecorder(os.Args[1:], rec.web.push)
}

// supervise 给长驻 goroutine 加 panic 隔离：单个子系统 panic 不再带走整通
// 电话/短信服务，记录后 2 秒重启该子系统。
func supervise(name string, fn func()) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("supervisor: %s panic: %v；2s 后重启", name, r)
			time.AfterFunc(2*time.Second, func() { go supervise(name, fn) })
		}
	}()
	fn()
}

// envOr 返回环境变量值，未设置时用默认值（模组重启后 ttyUSB 编号可能变化）。
func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// gatewayOnlyMode 判断参数是否属于 gatewayd 独占的一次性子命令。
func gatewayOnlyMode(args []string) bool {
	for _, raw := range args {
		name := raw
		if i := strings.IndexByte(raw, '='); i >= 0 {
			name = raw[:i]
		}
		switch name {
		case "--update-worker", "--update-monitor", "--prepare-service",
			"--device-worker", "--device-boot", "--manage", "--run-agent",
			"--audio-self-test", "--kernel-7-3",
			"--early-media-trial-arm", "--early-media-trial-revoke":
			return true
		}
	}
	return false
}
