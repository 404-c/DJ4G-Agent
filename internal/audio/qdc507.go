package audio

// QDC507 (Quectel EC25 white-label) full-duplex media path.
//
// Hardware facts that shape this file:
//   - The vendor audio pipe lives on USB interface 1-1.2:1.5 (ff/42/01), which
//     carries both a bulk OUT (0x06) and a bulk IN (0x8a) endpoint.
//   - That interface is the ADB interface. hideck's adb server claims it, so
//     adb must release it before a call can stream audio and may be restarted
//     afterwards.
//   - AirSIM ships 8 kHz/mono/S16LE, exactly 320 bytes per 20 ms frame, so no
//     resampling is needed.
//   - A single process (qdc507pcm) claims the interface once and multiplexes
//     both directions; two processes fight over the interface and wedge USB.

import (
	"bufio"
	"bytes"
	"context"

	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// 路径都可用环境变量覆盖，便于 Docker/NAS 等非 OpenWrt 部署把助手工具挂到其他位置。
var (
	qdc507Duplex   = audioEnv("AIRSIM_QDC507_PCM", "/opt/qdc507pcm/bin/qdc507pcm")
	qdc507PCM      = audioEnv("AIRSIM_USB_PCM", "/root/suixinghao/native/usb-audio/pcm")
	qdc507SplitPCM = qdc507PCM
	qdc507Route    = audioEnv("AIRSIM_MODULE_ROUTE", "/root/suixinghao/native/scripts/module-route.sh")
	qdc507USB      = audioEnv("AIRSIM_MODULE_USB", "/sys/bus/usb/devices/1-1.2")
	// adb socket 默认指向 hideck 的模组 adb 服务（随行号栈使用同一 socket）。
	qdc507ADBSocketDefault = audioEnv("AIRSIM_ADB_SOCKET", "localfilesystem:/root/hideck/data/modem-voice/adb/adb.sock")
	qdc507StatusURL        = "http://127.0.0.1:8575/api/calls/status"
)

func audioEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}

// qdc507ADB 优先用 hideck 定制的 adb：它支持 usb:1-1.2 选择器并与模组侧
// 的 adb server 配套；系统 adb 在同一个 socket 上会因设备不可见而失败
// （guard rebuild 报 device not found）。
var qdc507ADB = func() string {
	if v := os.Getenv("AIRSIM_ADB"); v != "" {
		return v
	}
	return firstExisting("/usr/libexec/hideck/adb", "/usr/bin/adb")
}()

func firstExisting(paths ...string) string {
	for _, p := range paths {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	if len(paths) > 0 {
		return paths[len(paths)-1]
	}
	return ""
}

// UACOnly 表示“纯 UAC”模式：只走标准 USB 音频，跳过模组的 adb/DSP 路由。
// 由 AIRSIM_AUDIO_BACKEND=uac 显式开启；默认不启用，保持已验证的厂商路由路径。
func UACOnly() bool {
	return strings.EqualFold(strings.TrimSpace(os.Getenv("AIRSIM_AUDIO_BACKEND")), "uac")
}

// qdc507UAC 启用后走 ALSA 声卡 hw:CARD=Baiwang（内核已加载 snd-usb-audio），
// 这条路径能在接通前就取到运营商音频。纯 UAC 模式隐含开启。
func qdc507UAC() bool { return os.Getenv("AIRSIM_QDC507_UAC") == "1" || UACOnly() }

func qdc507Arecord() string {
	return firstExisting(os.Getenv("AIRSIM_ARECORD"), "/usr/bin/arecord", "/opt/airsim/bin/arecord")
}

func qdc507Aplay() string {
	return firstExisting(os.Getenv("AIRSIM_APLAY"), "/usr/bin/aplay", "/opt/airsim/bin/aplay")
}

func qdc507CaptureCommand(ctx context.Context) *exec.Cmd {
	if qdc507UAC() {
		// 与随行号 voice-web 完全一致的 ALSA 参数（其 media.go）：
		// 采集 20ms 周期 + 500ms 缓冲——模组 UAC 的包是突发的，
		// 缓冲过小会 xrun/断裂（听感就是"有节奏的杂音"）。
		return exec.CommandContext(ctx, qdc507Arecord(), "-q", "-D", "hw:CARD=Baiwang,DEV=0",
			"-t", "raw", "-f", "S16_LE", "-r", "8000", "-c", "1",
			"--period-time=20000", "--buffer-time=500000")
	}
	c := exec.CommandContext(ctx, qdc507SplitPCM, "-direction", "capture")
	c.Env = qdc507Env()
	return c
}

func qdc507PlaybackCommand(ctx context.Context) *exec.Cmd {
	if qdc507UAC() {
		return exec.CommandContext(ctx, qdc507Aplay(), "-q", "-D", "hw:CARD=Baiwang,DEV=0",
			"-t", "raw", "-f", "S16_LE", "-r", "8000", "-c", "1",
			"--period-time=20000", "--buffer-time=80000", "--start-delay=40000")
	}
	c := exec.CommandContext(ctx, qdc507SplitPCM, "-direction", "playback")
	c.Env = qdc507Env()
	return c
}

func qdc507ADBSocket() string {
	if v := os.Getenv("AIRSIM_ADB_SOCKET"); v != "" {
		return v
	}
	return qdc507ADBSocketDefault
}

func qdc507Env() []string {
	return append(os.Environ(),
		"VOICE_WEB_ADB="+qdc507ADB,
		"VOICE_WEB_ADB_SERIAL="+audioEnv("AIRSIM_ADB_SERIAL", "usb:1-1.2"),
		"VOICE_WEB_MODULE_USB_DEVICE="+qdc507USB,
		"VOICE_WEB_DATA_DIR=/root/suixinghao/data",
		"VOICE_WEB_MODULE_ASSETS="+audioEnv("AIRSIM_MODULE_ASSETS", "/root/suixinghao/native/assets"),
		"ADB_LIBUSB=0",
		"ADB_SERVER_SOCKET="+qdc507ADBSocket(),
	)
}

// Legacy adb shell can exit 0 even when the remote command exits nonzero.
// Require the module itself to attest to both directions before prewarming.
const QDC507RouteProbe = `f=/run/suixinghao-voice-route.pid
test -s "$f" || exit 1
read p started < "$f" || exit 1
case "$p" in ""|*[!0-9]*) exit 1;; esac
test -n "$started" && test "$(cut -d" " -f22 /proc/$p/stat 2>/dev/null)" = "$started" || exit 1
test "$(cat /sys/class/android_usb/f_audio/audio_enable 2>/dev/null)" = 1 || exit 1
grep -q "state: RUNNING" /proc/asound/card0/pcm4c/sub0/status || exit 1
grep -q "state: RUNNING" /proc/asound/card0/pcm4p/sub0/status || exit 1
echo QDC507_ROUTE_READY`

func QDC507RouteConfirmed(out []byte) bool {
	return strings.TrimSpace(string(out)) == "QDC507_ROUTE_READY"
}

func qdc507RouteRunning(ctx context.Context) bool {
	cmd := exec.CommandContext(ctx, qdc507ADB, "-s", audioEnv("AIRSIM_ADB_SERIAL", "usb:1-1.2"), "shell", QDC507RouteProbe)
	cmd.Env = qdc507Env()
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	return err == nil && QDC507RouteConfirmed(out)
}

// The call guard and media endpoints can discover a missing route at the
// same time. Only one of them may upload files or start the bridge.
var qdc507RouteWriter = make(chan struct{}, 1)

func LockQDC507Route(ctx context.Context) (release func(), err error) {
	select {
	case qdc507RouteWriter <- struct{}{}:
		return func() { <-qdc507RouteWriter }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func qdc507RouteAction(ctx context.Context, action string) error {
	release, err := LockQDC507Route(ctx)
	if err != nil {
		return err
	}
	defer release()
	if action == "start" && qdc507RouteRunning(ctx) {
		return nil
	}
	cmd := exec.CommandContext(ctx, "/bin/bash", qdc507Route, action)
	cmd.Env = qdc507Env()
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("QDC507 audio route %s: %w", action, err)
	}
	if action == "start" && !WaitQDC507Route(ctx, qdc507RouteRunning) {
		return errors.New("QDC507 audio route readiness not confirmed")
	}
	return nil
}

// WaitQDC507Route allows the PCM bridge time to open both devices. An
// older helper may return 0 as soon as the remote script has been sent.
func WaitQDC507Route(ctx context.Context, probe func(context.Context) bool) bool {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	for {
		if probe(ctx) {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(150 * time.Millisecond):
		}
	}
}

// qdc507ADBAction starts or stops hideck's adb server, which owns the same USB
// interface the PCM pipe needs.
func qdc507ADBAction(ctx context.Context, action string) error {
	cmd := exec.CommandContext(ctx, qdc507ADB, action)
	cmd.Env = qdc507Env()
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	return cmd.Run()
}

func qdc507HasCall(status []byte) (bool, error) {
	var payload struct {
		Active json.RawMessage `json:"active"`
	}
	if err := json.Unmarshal(status, &payload); err != nil {
		return false, err
	}
	active := bytes.TrimSpace(payload.Active)
	return len(active) > 0 && !bytes.Equal(active, []byte("null")), nil
}

// QDC507Idle asks the running Agent for a non-cached idle check.
func QDC507Idle(ctx context.Context) bool {
	req, err := http.NewRequestWithContext(ctx, "GET", "http://127.0.0.1:8575/maintenance/idle", nil)
	if err != nil {
		return false
	}
	client := &http.Client{Timeout: 2 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == http.StatusNoContent
}

func qdc507CheckCall(selfTest bool) error {
	client := &http.Client{Timeout: 4 * time.Second}
	resp, err := client.Get(qdc507StatusURL)
	if err != nil {
		return errors.New("cellular call status unavailable")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return errors.New("cellular call status unavailable")
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 256*1024))
	if err != nil {
		return err
	}
	active, err := qdc507HasCall(body)
	if err != nil {
		return errors.New("cellular call status unavailable")
	}
	if selfTest && active {
		return errors.New("finish current call before audio self-test")
	}
	if !selfTest && !active {
		return errors.New("no cellular call for PCM session")
	}
	return nil
}

func (b *Bridge) serveQDC507(parent context.Context, c net.Conn, r io.Reader, selfTest, app bool, webID string) error {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	if err := CheckTools(); err != nil {
		return err
	}
	if selfTest && !QDC507Idle(ctx) {
		return errors.New("idle state not confirmed")
	}
	if !selfTest {
		if err := qdc507CheckCall(false); err != nil {
			log.Printf("[pcm] qdc507CheckCall failed: %v", err)
			return err
		}
		log.Printf("[pcm] call active")
	}

	// 预热在响铃阶段就完成了路由检查与采集启动；拿到就直接用。
	// 否则下面的 adb/route 探测会白等 2-3 秒，正是「接通后开头缺失」的主因。
	preOut, preIn, preCapErr, prePlayErr, preCleanup, warmed := takePrewarmWithWait(selfTest)
	if warmed {
		log.Printf("[pcm] using prewarmed capture/playback (route checks skipped)")
	} else if !selfTest && !UACOnly() {
		// 先花 ~50ms 探一次 adb：语音路由一旦激活，adbd 必然被 f_audio 抢走而
		// offline；此时根本跑不了 route 脚本，之前的 kill/start + 1.5s 等待
		// 纯属空耗，正是“接通后前几秒没声音”的主要来源。这里改成先探测再决定。
		if adbErr := qdc507ADBPresent(); adbErr != nil {
			// route 已在运行：直接从 USB bulk 端点取流。
		} else if probeCtx, probeCancel := context.WithTimeout(ctx, 8*time.Second); qdc507RouteRunning(probeCtx) {
			// 路由已就绪（cron watchdog 维护着）：不再重跑 insmod/校准。
			probeCancel()
		} else {
			probeCancel()
			routeCtx, routeCancel := context.WithTimeout(ctx, 25*time.Second)
			err := qdc507RouteAction(routeCtx, "start")
			routeCancel()
			if err != nil {
				return err
			}
			// Once ready, leave the module route up between calls.
			if !qdc507UAC() {
				// adb owns the very interface the PCM pipe needs; hand it over.
				adbCtx, adbCancel := context.WithTimeout(ctx, 10*time.Second)
				_ = qdc507ADBAction(adbCtx, "kill-server")
				adbCancel()
				time.Sleep(400 * time.Millisecond)
			}
		}
	}

	// 随行号已经验证过：/root/suixinghao/native/usb-audio/pcm 用 -direction
	// capture / playback 两个进程分别读写 USB 批量端点，这条链路是能出声的。
	// AirSIM 原先自带的 duplex 版 qdc507pcm 在这台模组上取到的是数字静音，
	// 这里直接复用它，保持与随行号完全一致的取流方式。
	// 优先接管响铃阶段预热好的进程：接听瞬间就能出声，不用再等启动。
	var err error
	var (
		captureOut io.ReadCloser
		playIn     io.WriteCloser
		capErr     *bytes.Buffer
		playErr    *bytes.Buffer
	)
	if warmed {
		captureOut, playIn, capErr, playErr = preOut, preIn, preCapErr, prePlayErr
		defer preCleanup()
	} else {
		capture := qdc507CaptureCommand(ctx)
		captureOut, err = capture.StdoutPipe()
		if err != nil {
			log.Printf("[pcm] capture pipe: %v", err)
			return err
		}
		capErr = &bytes.Buffer{}
		capture.Stderr = capErr
		if err = capture.Start(); err != nil {
			log.Printf("[pcm] capture start: %v", err)
			return err
		}
		log.Printf("[pcm] capture started")
		playback := qdc507PlaybackCommand(ctx)
		playIn, err = playback.StdinPipe()
		if err != nil {
			cancel()
			_ = capture.Wait()
			return err
		}
		playErr = &bytes.Buffer{}
		playback.Stderr = playErr
		if err = playback.Start(); err != nil {
			cancel()
			_ = capture.Wait()
			log.Printf("[pcm] playback start: %v", err)
			return err
		}
		log.Printf("[pcm] playback started")
		defer func() {
			cancel()
			playIn.Close()
			_ = capture.Wait()
			_ = playback.Wait()
		}()
	}

	// 模组 UAC 下行电平偏高（见 downlink.go），双向通话同样要做无延迟衰减，
	// 否则对方声音又响又劈、听不清。
	downGain, downGainDB := downlinkAttenuation()
	log.Printf("[pcm] downlink attenuation %s dB", downGainDB)
	// Snapshot at stream setup, before audio processing starts.
	downUserGain, upGain := b.qdcGains(app)

	last := atomic.Int64{}
	last.Store(time.Now().UnixNano())
	reader := bufio.NewReaderSize(captureOut, 1024)

	defer c.Close()
	c.SetDeadline(time.Now().Add(10 * time.Second))
	if _, err = io.WriteString(c, "AIRSIMREADY"); err != nil {
		return err
	}
	c.SetDeadline(time.Time{})
	b.mu.Lock()
	b.lastError = ""
	b.mu.Unlock()

	failures := make(chan error, 6)
	stats := &uplinkStats{buffered: bufferedUplink(), started: time.Now(), warmed: warmed}
	var workers sync.WaitGroup
	var saveQuality func(QualityReport)
	if !selfTest {
		var releaseReport func()
		saveQuality, releaseReport = beginReport(webID, stats)
		defer releaseReport()
	}
	var playout *qdcPlayout
	var pacer *downlinkPacer
	defer func() {
		cancel()
		_ = c.Close()
		_ = captureOut.Close()
		_ = playIn.Close()
		workers.Wait()
		stats.finish(time.Now())
		if pacer != nil {
			currentPacer.CompareAndSwap(pacer, nil)
			result := pacer.stats()
			stats.mu.Lock()
			stats.paced = result
			stats.mu.Unlock()
		}
		if saveQuality != nil {
			report := stats.quality()
			go saveQuality(report)
		}
	}()
	if stats.buffered {
		stats.target = 2
		playout = &qdcPlayout{stats: stats, ready: make(chan struct{})}
		workers.Go(func() { failures <- b.playUplink(ctx, playout, playIn) })
	}
	b.uplink.Store(stats)
	if !selfTest {
		currentDuplex.Store(stats)
	}

	// 上行 AEC：用刚发下去的下行作为参考，消掉手机外放漏回模组的回声。
	var (
		aec   *echoCanceller
		refs  *refRing
		aecAt int
	)
	if !selfTest && aecEnabled() {
		aec = newEchoCanceller(aecTaps())
		refs = newRefRing(aecRefDepth)
		aecAt = aecDelayFrames()
		currentAEC.Store(aec)
		defer currentAEC.CompareAndSwap(aec, nil)
		log.Printf("[pcm] uplink AEC enabled (taps=%d delay=%d frames)", aec.taps, aecAt)
	}

	// Count only writes accepted by the client. AEC must reference the
	// actual transmitted frame, including any concealment or trimming.
	onSent := func(frame []byte) {
		b.TX.Add(1)
		stats.sentDown(frame, time.Now())
		if webID != "" {
			b.WebFrame(webID, false, frame)
		}
		if refs != nil {
			refs.push(frame)
		}
	}
	if pacerEnabled() {
		pacer = newDownlinkPacer()
		pacer.trace = stats
		currentPacer.Store(pacer)
		workers.Go(func() { failures <- pacer.run(ctx, c, onSent) })
	}
	if selfTest {
		workers.Go(func() {
			tick := time.NewTicker(400 * time.Millisecond)
			defer tick.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-tick.C:
					if !QDC507Idle(ctx) {
						failures <- errors.New("audio self-test interrupted: device busy")
						return
					}
				}
			}
		})
	}
	workers.Go(func() {
		for {
			frame := make([]byte, FrameBytes)
			// 上行空闲看门狗：App 断连（蜂窝掉线/被杀）时 TCP 可能没有 FIN，
			// 读会永远阻塞，会话一直占着音频端点 → 后续所有通话被拒。
			// 15 秒收不到上行帧即判定连接已死。
			_ = c.SetReadDeadline(time.Now().Add(15 * time.Second))
			if _, e := io.ReadFull(r, frame); e != nil {
				failures <- e
				return
			}
			_ = c.SetReadDeadline(time.Time{})
			b.Received.Add(1)
			receivedAt := time.Now()
			stats.received(receivedAt)
			now := receivedAt.UnixNano()
			lastUplinkAt.Store(now)
			lastAudioAt.Store(now)
			input := pcmLevel(frame)
			aecFallback := false
			if aec != nil && refs != nil {
				if ref := refs.at(aecAt); ref != nil {
					aecFallback = aec.process(frame, ref)
				}
			}
			playback := frame
			limited := upGain.apply(playback)
			b.UplinkLimited.Add(limited)
			stats.mu.Lock()
			stats.input.add(receivedAt, input)
			if aecFallback {
				stats.aecFallbacks++
			}
			stats.upLimited += limited
			stats.mu.Unlock()
			if webID != "" {
				b.WebFrame(webID, true, playback)
			}
			if playout != nil {
				if playout.push(playback) {
					b.Dropped.Add(1)
				}
				continue
			}
			if e := b.writeUplink(playIn, stats, playback, false); e != nil {
				failures <- e
				return
			}
		}
	})

	workers.Go(func() {
		for {
			frame := make([]byte, FrameBytes)
			if _, e := io.ReadFull(reader, frame); e != nil {
				if ctx.Err() != nil {
					failures <- ctx.Err()
				} else {
					failures <- errors.New("QDC507 PCM downlink ended")
				}
				return
			}
			level := pcmLevel(frame)
			var repaired int64
			if level.fullScale > 0 {
				repaired = repairRailImpulses(frame)
			}
			nearRail, rounded := calibrateQDC(frame, downGain, level.fullScale)
			limited := nearRail + downUserGain.apply(frame) + limitDownlink(frame)
			b.DownlinkLimited.Add(limited)
			stats.mu.Lock()
			stats.spikes += repaired
			stats.rounded += rounded
			stats.downLimited += limited
			stats.mu.Unlock()
			now := time.Now()
			stats.capturedAt(now, level)
			last.Store(now.UnixNano())
			lastAudioAt.Store(now.UnixNano())
			if pacer != nil {
				pacer.push(frame)
				continue
			}
			c.SetWriteDeadline(time.Now().Add(2 * time.Second))
			if e := writeFull(c, frame); e != nil {
				failures <- e
				return
			}
			onSent(frame)
		}
	})

	// The bridge paces the downlink itself; this watchdog only catches a dead
	// child process.
	workers.Go(func() {
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				if time.Since(time.Unix(0, last.Load())) > 30*time.Second {
					failures <- errors.New("QDC507 PCM bridge stalled")
					return
				}
			}
		}
	})

	select {
	case <-ctx.Done():
		return ctx.Err()
	case err = <-failures:
		return err
	}
}

// qdc507ADBPresent reports whether the module's adb transport is usable.
// The vendor voice route is driven over adb, so a missing or offline transport
// means the route cannot be started and no PCM will ever arrive.
func qdc507ADBPresent() error {
	cmd := exec.Command(qdc507ADB, "devices", "-l")
	cmd.Env = qdc507Env()
	out, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("adb unavailable: %w", err)
	}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if !strings.Contains(line, audioEnv("AIRSIM_ADB_SERIAL", "usb:1-1.2")) {
			continue
		}
		if strings.Contains(line, "offline") || strings.Contains(line, "unauthorized") {
			return errors.New("adb transport offline")
		}
		return nil
	}
	return errors.New("module adb transport not found")
}

// TakeQDC507Prewarm serializes with a launcher holding warmMu. Once
// sessionRunning is set, a launcher still waiting on the route must yield;
// polling it here would delay cold calls without producing a usable stream.
func takePrewarmWithWait(selfTest bool) (io.ReadCloser, io.WriteCloser, *bytes.Buffer, *bytes.Buffer, func(), bool) {
	if selfTest {
		return nil, nil, nil, nil, nil, false
	}
	return TakeQDC507Prewarm()
}
