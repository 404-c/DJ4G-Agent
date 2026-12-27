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

func guardADBOnce(script string) error {
	deadline, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(deadline, guardADBBin, "-s", guardADBSerial, "shell", script)
	cmd.WaitDelay = time.Second
	cmd.Env = guardEnv()
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v: %s", err, strings.TrimSpace(string(out)))
	}
	if !audio.QDC507RouteConfirmed(out) {
		return fmt.Errorf("module voice route not ready")
	}
	return nil
}

// guardADB 失败时清理抢占 USB ADB 接口的陈旧 adb server（如 hideck 遗留进程），
// 重新拉起自己的 server 后重试一次。
func guardADB(script string) error {
	err := guardADBOnce(script)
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
	return guardADBOnce(script)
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

func guardRouteReady(parent context.Context) bool {
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, guardADBBin, "-s", guardADBSerial, "shell", audio.QDC507RouteProbe)
	cmd.Env = guardEnv()
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	return err == nil && audio.QDC507RouteConfirmed(out)
}

// guardRouteLock 与 cron 的 /root/airsim-ensure-voice-route.sh 共用锁：
// 避免守护重建与每 2 分钟的路由看门狗同时 start-route.sh 打断彼此。
var guardRouteLock = "/var/run/airsim-ensure-voice-route.lock"

func guardAcquireRouteLock() func() {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	unlock, err := audio.LockQDC507Route(ctx)
	if err != nil {
		return nil
	}
	for i := 0; i < 6; i++ {
		if err := os.Mkdir(guardRouteLock, 0755); err == nil {
			return func() { _ = os.Remove(guardRouteLock); unlock() }
		}
		time.Sleep(400 * time.Millisecond)
	}
	unlock()
	return nil // 等待下一轮；不能和 cron 同时重建
}

// A cold module loses /tmp and its two voice drivers. Never stop the
// bridge until both scripts and both PCM devices are present. Probe in
// the same shell in case f_audio hides adb from subsequent connections.
func guardRestartModuleRoute() bool {
	const restart = `test -f /tmp/suixinghao-voice/stop-route.sh || exit 1
test -f /tmp/suixinghao-voice/start-route.sh || exit 1
test -c /dev/snd/pcmC0D4c && test -c /dev/snd/pcmC0D4p || exit 1
sh /tmp/suixinghao-voice/stop-route.sh >/dev/null 2>&1 || exit 1
sleep 0.2
sh /tmp/suixinghao-voice/start-route.sh >/dev/null 2>&1 || exit 1
sleep 0.3
` + audio.QDC507RouteProbe
	if err := guardADB(restart); err != nil {
		guardLog("fast rebuild not confirmed: %v", err)
		return false
	}
	return true
}

// guardPrepareRoute runs the same fallback for outgoing and incoming
// calls. Keep a single lock across the fast attempt and cold recovery.
func guardPrepareRoute() (method string, ready bool) {
	release := guardAcquireRouteLock()
	if release == nil {
		return "", false
	}
	defer release()
	if audio.SessionActive() {
		return "", false
	}
	if guardRestartModuleRoute() {
		markRouteRebuilt()
		return "fast", true
	}
	if audio.SessionActive() || !guardRebuildFull() {
		return "", false
	}
	markRouteRebuilt()
	return "full", true
}

// Called only with the module route lock held.
func guardRebuildFull() bool {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()
	if guardRouteReady(ctx) {
		return true
	}
	if audio.SessionActive() {
		return false
	}
	cmd := exec.CommandContext(ctx, "/bin/bash", envOr("AIRSIM_MODULE_ROUTE", "./scripts/module-route.sh"), "start")
	cmd.WaitDelay = time.Second
	cmd.Dir = guardNativeDir
	cmd.Env = append(guardEnv(),
		"VOICE_WEB_ADB="+guardADBBin,
		"VOICE_WEB_ADB_SERIAL="+guardADBSerial,
		"VOICE_WEB_MODULE_USB_DEVICE="+envOr("AIRSIM_MODULE_USB", "/sys/bus/usb/devices/1-1.2"),
		"VOICE_WEB_DATA_DIR="+envOr("AIRSIM_NATIVE_DATA", "/root/suixinghao/data"),
		"VOICE_WEB_MODULE_ASSETS="+envOr("AIRSIM_MODULE_ASSETS", "/root/suixinghao/native/assets"),
	)
	err := cmd.Run()
	if err != nil {
		guardLog("full rebuild failed")
		return false
	}
	if !audio.WaitQDC507Route(ctx, guardRouteReady) {
		guardLog("full rebuild readiness not confirmed")
		return false
	}
	return true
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

// Only a positive cold-boot reply permits an idle load. An unavailable
// transport can mean that the USB audio function already owns the device.
func guardStartupRoute(idle func(context.Context) bool) {
	if audio.UACOnly() || os.Getenv("AIRSIM_QDC507_UAC") != "1" || audio.SessionActive() || dialPreparing.Load() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if guardRouteReady(ctx) {
		guardLog("startup: module voice route verified")
		return
	}
	if modeChanging() {
		return
	}
	release := guardAcquireRouteLock()
	if release == nil {
		return
	}
	defer release()
	const cold = `test "$(cat /sys/class/android_usb/f_audio/audio_enable)" = 0 &&
test ! -e /tmp/suixinghao-voice/start-route.sh &&
test ! -e /run/alsaucm_test &&
test ! -e /dev/snd/pcmC0D4c && test ! -e /dev/snd/pcmC0D4p &&
test -r /proc/modules && ! grep -q "^qdc507" /proc/modules && echo QDC507_COLD`
	cmd := exec.CommandContext(ctx, guardADBBin, "-s", guardADBSerial, "shell", cold)
	cmd.Env = guardEnv()
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil || strings.TrimSpace(string(out)) != "QDC507_COLD" || !idle(ctx) ||
		audio.SessionActive() || dialPreparing.Load() || modeChanging() {
		return
	}
	if guardRebuildFull() {
		guardLog("startup: cold module voice route restored")
	} else {
		guardLog("startup: module route not confirmed, retry at call setup")
	}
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
	startup := !uacOnly
	armed, warm, rec := "", false, false
	for {
		id, state, known := guardVoiceState()
		if !known || dialPreparing.Load() {
			time.Sleep(250 * time.Millisecond)
			continue
		}
		act := guardAudioActive()
		if startup {
			startup = false
			if id == "" && !act {
				guardStartupRoute(audio.QDC507Idle)
				continue // refresh the call snapshot after the check
			}
		}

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
			method, ok := guardPrepareRoute()
			if method == "fast" {
				guardLog("call %s: fast rebuild", id)
				debugAdd("voice-route", "result", "语音路由快速重建成功", "", map[string]string{"call_id": id})
			} else if ok {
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
			// Never rewrite f_audio while PCM is flowing. The route is
			// initialized before taking the endpoints, under the route lock.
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
