// guard.go：原 /root/airsim-call-audio.sh 的进程内移植。
//
// 每通电话重建模组音频路由（模组 PCM 不跨通话复用），重建后立刻触发
// airsimd 预热 PCM 进程，接听时直接接管；通话中维持录音与音频门。
package main

import (
	"airsim.local/dj4g/internal/audio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"
)

const (
	guardVoice    = "http://127.0.0.1:8575"
	guardAdmin    = "http://127.0.0.1:7581"
	guardPrewarm  = "http://127.0.0.1:8598"
	guardRecorder = "http://127.0.0.1:8593"
)

// 可配置路径：Docker/NAS 部署时用环境变量把助手工具与日志挂到别处。
var (
	guardLogPath = envOr("AIRSIM_GUARD_LOG", "/root/airsim-call-audio.log")
	guardADBPath = envOr("AIRSIM_ADB_WRAPPER", "/root/suixinghao/native/adb-wrapper.sh")
	// 优先 hideck 定制 adb（支持 usb:1-1.2 选择器）；socket 指向 hideck
	// 的模组 adb 服务——与随行号栈共用同一个 server，避免双 server 抢设备。
	guardADBSock   = envOr("AIRSIM_ADB_SOCKET", "localfilesystem:/root/hideck/data/modem-voice/adb/adb.sock")
	guardADBSerial = envOr("AIRSIM_ADB_SERIAL", "usb:1-1.2")
	guardNativeDir = envOr("AIRSIM_NATIVE_DIR", "/root/suixinghao/native")
)

var guardADBBin = func() string {
	for _, p := range []string{"/usr/libexec/hideck/adb", "/usr/bin/adb"} {
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
			return p
		}
	}
	return "/usr/bin/adb"
}()

var (
	guardLogFile *os.File
	// lastRouteRebuild 记录最近一次模块语音路由重建时间：拨号前已重建过，
	// 守护在随后的拔号阶段不应再重建，否则会打断 App 刚建立的早媒体音频。
	lastRouteRebuild time.Time
	guardRebuildMu   sync.Mutex
)

func markRouteRebuilt() {
	guardRebuildMu.Lock()
	lastRouteRebuild = time.Now()
	guardRebuildMu.Unlock()
}

func routeRebuiltRecently(window time.Duration) bool {
	guardRebuildMu.Lock()
	defer guardRebuildMu.Unlock()
	return !lastRouteRebuild.IsZero() && time.Since(lastRouteRebuild) < window
}

func guardLog(format string, args ...any) {
	msg := fmt.Sprintf("%s %s\n", time.Now().Format("15:04:05"), fmt.Sprintf(format, args...))
	if guardLogFile != nil {
		_, _ = guardLogFile.WriteString(msg)
	}
	log.Printf("guard: %s", fmt.Sprintf(format, args...))
}

func guardEnv() []string {
	return append(os.Environ(), "ADB_LIBUSB=0", "ADB_SERVER_SOCKET="+guardADBSock)
}

func guardADBOnce(ctx string) error {
	deadline, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(deadline, guardADBBin, "-s", guardADBSerial, "shell", ctx)
	cmd.WaitDelay = time.Second
	cmd.Env = guardEnv()
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// guardADB 失败时清理抢占 USB ADB 接口的陈旧 adb server（如 hideck 遗留进程），
// 重新拉起自己的 server 后重试一次。
func guardADB(ctx string) error {
	err := guardADBOnce(ctx)
	if err == nil {
		return nil
	}
	msg := err.Error()
	if !strings.Contains(msg, "not found") && !strings.Contains(msg, "does not match") {
		return err
	}
	if audio.SessionActive() {
		return err
	}
	stopCtx, stopCancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer stopCancel()
	kill := exec.CommandContext(stopCtx, guardADBBin, "kill-server")
	kill.Env = guardEnv()
	_ = kill.Run()
	time.Sleep(time.Second)
	guardEnsureADB()
	time.Sleep(2 * time.Second)
	return guardADBOnce(ctx)
}

func guardEnsureADB() {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, guardADBBin, "start-server")
	cmd.Env = guardEnv()
	_ = cmd.Run()
}

func guardGET(url string) (string, error) {
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return string(b), nil
}

func guardPOST(url string) bool {
	client := &http.Client{Timeout: 10 * time.Second}
	resp, err := client.Post(url, "application/json", nil)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	return resp.StatusCode < 400
}

// guardVoiceState 取当前在途通话 id 与状态。
func guardVoiceState() (id, state string, known bool) {
	body, err := guardGET(guardVoice + "/api/calls/status")
	if err != nil {
		return "", "", false
	}
	var st struct {
		Polling   bool   `json:"polling"`
		LastError string `json:"last_poll_error"`
		Active    *struct {
			ID    string `json:"id"`
			State string `json:"state"`
		} `json:"active"`
	}
	if json.Unmarshal([]byte(body), &st) != nil || !st.Polling || st.LastError != "" {
		return "", "", false
	}
	if st.Active == nil {
		return "", "", true
	}
	return st.Active.ID, st.Active.State, true
}

// guardAudioActive 取 airsimd 的音频活动标志。
func guardAudioActive() bool {
	body, err := guardGET(guardAdmin + "/status")
	if err != nil {
		return false
	}
	var st struct {
		Audio struct {
			Active bool `json:"active"`
		} `json:"audio"`
	}
	if json.Unmarshal([]byte(body), &st) != nil {
		return false
	}
	return st.Audio.Active
}

func guardRouteReady() bool {
	script := `f=/run/suixinghao-voice-route.pid
test -s "$f" || exit 1
p=$(cut -d" " -f1 "$f")
test -n "$p" && test -d "/proc/$p" || exit 1
test "$(cat /sys/class/android_usb/f_audio/audio_enable 2>/dev/null)" = 1 || exit 1
grep -q "state: RUNNING" /proc/asound/card0/pcm4c/sub0/status || exit 1
grep -q "state: RUNNING" /proc/asound/card0/pcm4p/sub0/status || exit 1
echo READY`
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, guardADBBin, "-s", guardADBSerial, "shell", script)
	cmd.Env = guardEnv()
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	if err != nil {
		return false
	}
	return strings.Contains(string(out), "READY")
}

// guardRouteLock 与 cron 的 /root/airsim-ensure-voice-route.sh 共用锁：
// 避免守护重建与每 2 分钟的路由看门狗同时 start-route.sh 打断彼此。
const guardRouteLock = "/var/run/airsim-ensure-voice-route.lock"

func guardAcquireRouteLock() func() {
	for i := 0; i < 6; i++ {
		if err := os.Mkdir(guardRouteLock, 0755); err == nil {
			return func() { _ = os.Remove(guardRouteLock) }
		}
		time.Sleep(400 * time.Millisecond)
	}
	return nil // 等待下一轮；不能和 cron 同时重建
}

func guardRebuildFast() bool {
	release := guardAcquireRouteLock()
	if release == nil {
		return false
	}
	defer release()
	if audio.SessionActive() {
		return false
	}
	if err := guardADB(`sh /tmp/suixinghao-voice/stop-route.sh >/dev/null 2>&1; sleep 0.2; sh /tmp/suixinghao-voice/start-route.sh >/dev/null 2>&1`); err != nil {
		guardLog("fast rebuild adb: %v", err)
		return false
	}
	// 语音路由一旦激活，USB adbd 会被 f_audio 抢占而 offline——重建命令成功
	// 后 route_ready 探测失败是正常现象（原 shell 守护也因此只在 +300ms 探一次）。
	// 因此命令成功即视为重建完成，探测仅作诊断。
	time.Sleep(300 * time.Millisecond)
	if !guardRouteReady() {
		guardLog("fast rebuild: route check deferred (adbd hidden by f_audio)")
	}
	markRouteRebuilt()
	return true
}

func guardRebuildFull() bool {
	release := guardAcquireRouteLock()
	if release == nil {
		return false
	}
	defer release()
	if audio.SessionActive() {
		return false
	}
	if guardRouteReady() {
		return true
	}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/bin/bash", "./scripts/module-route.sh", "start")
	cmd.WaitDelay = time.Second
	cmd.Dir = guardNativeDir
	cmd.Env = append(guardEnv(),
		"VOICE_WEB_ADB="+guardADBBin,
		"VOICE_WEB_ADB_SERIAL="+guardADBSerial,
		"VOICE_WEB_MODULE_USB_DEVICE="+envOr("AIRSIM_MODULE_USB", "/sys/bus/usb/devices/1-1.2"),
		"VOICE_WEB_DATA_DIR="+envOr("AIRSIM_NATIVE_DATA", "/root/suixinghao/data"),
		"VOICE_WEB_MODULE_ASSETS="+envOr("AIRSIM_MODULE_ASSETS", "/root/suixinghao/native/assets"),
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		guardLog("full rebuild: %v: %s", err, guardTail(string(out)))
		return false
	}
	for i := 0; i < 10; i++ {
		time.Sleep(300 * time.Millisecond)
		if guardRouteReady() {
			return true
		}
	}
	return false
}

func guardTail(s string) string {
	lines := strings.Split(strings.TrimSpace(s), "\n")
	if len(lines) > 3 {
		lines = lines[len(lines)-3:]
	}
	return strings.Join(lines, " | ")
}

// guardPrewarmReady 查询网关是否已有可用预热（轻量，无路由探测）。
func guardPrewarmReady() bool {
	client := &http.Client{Timeout: time.Second}
	resp, err := client.Get(guardPrewarm + "/prewarm/status")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	return strings.Contains(string(raw), `"warm":true`)
}
func runGuard() {
	f, err := os.OpenFile(guardLogPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err == nil {
		guardLogFile = f
	}
	guardLog("in-process guard started")
	uacOnly := audio.UACOnly()
	if uacOnly {
		guardLog("audio backend=uac: skip module adb/route, use ALSA USB audio")
	} else {
		guardEnsureADB()
	}
	armed, warm, rec := "", false, false
	tick := 0
	for {
		tick++
		id, state, known := guardVoiceState()
		if !known || dialPreparing.Load() {
			time.Sleep(250 * time.Millisecond)
			continue
		}
		act := guardAudioActive()

		if id != "" && id != armed {
			if uacOnly {
				// 纯 UAC：不碰模组 adb/路由，音频由 ALSA 直接承接。
				armed, warm = id, false
				continue
			}
			// 音频会话（含早媒体/预热被消费）进行中：不能重建模块路由，
			// 否则 mavo-pcm-bridge 重启会打断正在播放的提示音/通话音频。
			// 另外拨号前刚重建过（5 秒内）也不再重建，避免打断刚建立的早媒体。
			if audio.SessionActive() || routeRebuiltRecently(5*time.Second) {
				armed = id
				continue
			}
			ok := guardRebuildFast()
			if ok {
				guardLog("call %s: fast rebuild", id)
				debugAdd("voice-route", "result", "语音路由快速重建成功", "", map[string]string{"call_id": id})
			} else if guardRebuildFull() {
				ok = true
				guardLog("call %s: full rebuild", id)
				debugAdd("voice-route", "result", "语音路由完整重建成功", "", map[string]string{"call_id": id})
			} else {
				guardLog("call %s: rebuild failed", id)
				debugAddThrottled("guard-rebuild:"+id, 30*time.Second, "voice-route", "error",
					"语音路由重建失败", "", map[string]string{"call_id": id})
			}
			if ok {
				armed, warm = id, false
			} else {
				time.Sleep(2 * time.Second)
			}
		}

		// 持续保持预热：响铃阶段的预热会被 App 的早期媒体会话消费掉，
		// 会话一结束（deferred 解除）立即补一个新的，接听会话才能秒出声。
		if !audio.SessionActive() && armed != "" && os.Getenv("AIRSIM_NO_PREWARM") == "" && (state == "active" || state == "ringing" || state == "incoming" ||
			state == "dialing" || state == "alerting" || state == "held") {
			if guardPrewarmReady() {
				if !warm {
					warm = true
					guardLog("call %s: prewarm ready", armed)
				}
			} else if guardPOST(guardPrewarm + "/prewarm") {
				warm = true
				guardLog("call %s: prewarm armed", armed)
			}
		}

		if armed != "" && act {
			if !rec {
				if guardPOST(guardRecorder + "/start") {
					rec = true
					guardLog("rec-start")
				}
			}
			if !uacOnly && tick%3 == 0 {
				_ = guardADBOnce("echo 1 > /sys/class/android_usb/f_audio/audio_enable")
			}
		}

		if id == "" {
			// 不在空闲分支停预热：拨号入口会在 qmiDial 前重建路由并起预热，
			// 而 call 状态要拨号后才出现；这里若 stop 会立刻杀掉刚起的预热。
			warm = false
			if rec {
				if guardPOST(guardRecorder + "/stop") {
					rec = false
					guardLog("rec-stop")
				}
			}
			if !act {
				armed = ""
			}
		}
		time.Sleep(250 * time.Millisecond)
	}
}
