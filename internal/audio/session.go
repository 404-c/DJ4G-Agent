package audio

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const FrameBytes = 320

type Bridge struct {
	busy            atomic.Bool
	RX              atomic.Uint64
	TX              atomic.Uint64
	Silence         atomic.Uint64
	Received        atomic.Uint64
	Dropped         atomic.Uint64
	DownlinkLimited atomic.Uint64
	UplinkLimited   atomic.Uint64
	UplinkPeak      atomic.Int64
	mu              sync.Mutex
	lastError       string
	downlinkDB      int
	uplinkDB        int
}

func (b *Bridge) Status() map[string]any {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := map[string]any{"active": b.busy.Load(), "uplink_frames": b.RX.Load(), "downlink_frames": b.TX.Load(), "silence_frames": b.Silence.Load(), "received_uplink_frames": b.Received.Load(), "dropped_uplink_frames": b.Dropped.Load(), "last_error": b.lastError,
		"downlink_gain_db": b.downlinkDB, "uplink_gain_db": b.uplinkDB,
		"downlink_limited_samples": b.DownlinkLimited.Load(), "uplink_limited_samples": b.UplinkLimited.Load(),
		"uplink_peak": b.UplinkPeak.Load()}
	if p := currentPacer.Load(); p != nil {
		out["downlink_pacer"] = p.stats()
	}
	if a := currentAEC.Load(); a != nil {
		out["uplink_aec"] = a.stats()
	}
	return out
}

// sessionRunning 表示当前有 PCM 会话占用 USB 端点。
// 会话进行中创建预热会与采集进程抢同一个端点，预热进程会立刻退出
// （表现为接通瞬间 session closed、整通没声音）。
var sessionRunning atomic.Bool

// 当前会话的连接与最后上行时间：新通话遇到 busy 时，若旧会话已长时间
// 没有上行（App 断连、TCP 半开），立即强制关闭它并接管端点。
var (
	activeConnMu sync.Mutex
	activeConn   net.Conn
	lastUplinkAt atomic.Int64
	// lastAudioAt 记录最近一次上行或下行音频帧时间，供全局看门狗判断端点
	// 是否真的卡死。只看上行会把「下行正常但上行暂停」的活通话误判为死会话。
	lastAudioAt atomic.Int64
)

func setActiveConn(c net.Conn) {
	activeConnMu.Lock()
	activeConn = c
	activeConnMu.Unlock()
}

func clearActiveConn(c net.Conn) {
	activeConnMu.Lock()
	if activeConn == c {
		activeConn = nil
	}
	activeConnMu.Unlock()
}

// forceCloseStaleSession 若活动会话超过 d 没有上行数据，强制关闭其连接。
func forceCloseStaleSession(d time.Duration) bool {
	activeConnMu.Lock()
	c := activeConn
	activeConnMu.Unlock()
	if c == nil {
		return false
	}
	last := time.Unix(0, lastUplinkAt.Load())
	if time.Since(last) < d {
		return false
	}
	log.Printf("[pcm] force closing stale session (no uplink for %s)", time.Since(last).Round(time.Second))
	_ = c.Close()
	return true
}

func (b *Bridge) Handle(ctx context.Context, c net.Conn) {
	defer c.Close()
	c.SetDeadline(time.Now().Add(3 * time.Second))
	r := bufio.NewReaderSize(c, 4096)
	hello := make([]byte, len("AIRSIMPCM1\n"))
	_, e := io.ReadFull(r, hello)
	if e != nil || string(hello) != "AIRSIMPCM1\n" {
		log.Printf("[pcm] handshake failed: %v", e)
		return
	}
	// 早期媒体（recvonly）与接通后的双向会话会短暂重叠：App 在接听时先关早媒体、
	// 再建双向会话。这里给早媒体最多 10 秒释放端点（期间会把过期的那一路直接
	// 踢掉），直接拒绝会导致「接通没声音」。
	acquired := b.busy.CompareAndSwap(false, true)
	waited := time.Duration(0)
	if !acquired {
		start := time.Now()
		deadline := start.Add(10 * time.Second)
		for time.Now().Before(deadline) {
			// 早媒体在接听瞬间本应自行关闭。App/TCP 异常时它会一直占着端点，
			// 网关侧 earlyStreamDone 也跟着不放，后续每一通都无声。早媒体已经
			// 开了 8 秒说明振铃阶段早已结束，直接关掉它的连接（不碰管道生命周期）。
			kickStaleEarly(8 * time.Second)
			// 旧会话已经 5 秒没有上行数据：直接踢掉（App 断连残留）。
			forceCloseStaleSession(5 * time.Second)
			time.Sleep(50 * time.Millisecond)
			if b.busy.CompareAndSwap(false, true) {
				acquired = true
				waited = time.Since(start)
				break
			}
		}
		if !acquired {
			log.Printf("[pcm] rejected: session busy for %s (early media holding the endpoint)", time.Since(start).Round(100*time.Millisecond))
			return
		}
		log.Printf("[pcm] session acquired the endpoint after %s", waited.Round(10*time.Millisecond))
	}
	log.Printf("[pcm] session accepted (busy)")
	sessionRunning.Store(true)
	lastUplinkAt.Store(time.Now().UnixNano())
	lastAudioAt.Store(time.Now().UnixNano())
	setActiveConn(c)
	defer func() {
		clearActiveConn(c)
		sessionRunning.Store(false)
		b.busy.Store(false)
	}()
	// No probing or unauthenticated LAN connection can create a DSP scene.
	if e = b.serve(ctx, c, r, false); e != nil && !errors.Is(e, context.Canceled) && !errors.Is(e, io.EOF) && !errors.Is(e, net.ErrClosed) {
		log.Printf("[pcm] serve error: %v", e)
		b.mu.Lock()
		b.lastError = e.Error()
		b.mu.Unlock()
	}
	log.Printf("[pcm] session closed")
}
func run(ctx context.Context, name string, args ...string) error {
	c, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(c, name, args...)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s failed: %w", name, err)
	}
	return nil
}
func (b *Bridge) serve(parent context.Context, c net.Conn, r io.Reader, selfTest bool) error {
	if qdc507Profile() {
		if err := b.serveQDC507(parent, c, r, selfTest); err != nil {
			if !selfTest && !errors.Is(err, context.Canceled) && !errors.Is(err, io.EOF) {
				b.mu.Lock()
				b.lastError = "qdc507 pcm fallback: " + err.Error() + "; running silent pcm session"
				b.mu.Unlock()
				return b.serveSilence(parent, c, r)
			}
			return err
		}
		return nil
	}
	downGain, upGain := b.streamGains()
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	if err := CheckTools(); err != nil {
		return err
	}
	devices, err := Discover()
	if err != nil {
		return err
	}
	probe, pCancel := context.WithTimeout(ctx, 5*time.Second)
	out, err := exec.CommandContext(probe, "/usr/bin/mu300-at", "-t", "3", "AT+CLCC").Output()
	pCancel()
	if err != nil || !strings.Contains(string(out), "OK") {
		return errors.New("cellular call status unavailable")
	}
	if selfTest && strings.Contains(string(out), "+CLCC:") {
		return errors.New("finish current call before audio self-test")
	}
	if !selfTest && !strings.Contains(string(out), "+CLCC:") {
		return errors.New("no cellular call for PCM session")
	}
	if err = run(ctx, "/usr/bin/mu300-voice", "audio", "start", "dsp"); err != nil {
		return err
	}
	defer func() {
		clean, done := context.WithTimeout(context.Background(), 15*time.Second)
		defer done()
		_ = run(clean, "/usr/bin/mu300-voice", "audio", "stop")
	}()
	// Hold the AGDSP domain until *both* AP streams have fully closed. The
	// upstream watch service must be stopped by the plugin while we own audio.
	card := strconv.Itoa(devices.Card)
	if err = run(ctx, "amixer", "-q", "-c", card, "cset", "name=agdsp_access_en", "1"); err != nil {
		return err
	}
	// The vendor 5.4 DMA driver cannot safely resubmit the same descriptor after
	// an xrun. Exit and close the stream instead of ALSA's PREPARE/START recovery.
	capture := exec.CommandContext(ctx, "arecord", "--fatal-errors", "-q", "-D", devices.Capture, "-t", "raw", "-f", "S16_LE", "-r", "48000", "-c", "2", "--period-size=960", "--buffer-size=5760")
	play := exec.CommandContext(ctx, "aplay", "--fatal-errors", "-q", "-D", devices.Playback, "-t", "raw", "-f", "S16_LE", "-r", "16000", "-c", "1", "--period-size=320", "--buffer-size=1920")
	captured, err := capture.StdoutPipe()
	if err != nil {
		return err
	}
	played, err := play.StdinPipe()
	if err != nil {
		return err
	}
	if err = play.Start(); err != nil {
		return err
	}
	defer func() { cancel(); played.Close(); _ = play.Wait() }()
	if err = capture.Start(); err != nil {
		return err
	}
	defer func() { cancel(); _ = capture.Wait() }()
	// A disconnected socket unblocks all reader/writer goroutines before return.
	defer c.Close()
	// 实时音频小帧不能被 Nagle 合并延迟。
	if tcp, ok := c.(*net.TCPConn); ok {
		_ = tcp.SetNoDelay(true)
	}
	c.SetDeadline(time.Now().Add(15 * time.Second))
	if _, err = io.WriteString(c, "AIRSIMREADY"); err != nil {
		return err
	}
	c.SetDeadline(time.Time{})
	b.mu.Lock()
	b.lastError = ""
	b.mu.Unlock()
	failures := make(chan error, 3)
	frames := &uplinkQueue{}
	go func() {
		for {
			frame := make([]byte, FrameBytes)
			if _, e := io.ReadFull(r, frame); e != nil {
				failures <- e
				return
			}
			b.Received.Add(1)
			now := time.Now().UnixNano()
			lastUplinkAt.Store(now)
			lastAudioAt.Store(now)
			if frames.push(frame) {
				b.Dropped.Add(1)
			}
		}
	}()
	go func() {
		d := NewDownsampler()
		raw := make([]byte, 960*4)
		for {
			if _, e := io.ReadFull(captured, raw); e != nil {
				// EOF from the ALSA process is a hardware-stream failure, unlike
				// a client socket closing normally. Preserve it in status.
				if ctx.Err() != nil {
					failures <- ctx.Err()
				} else {
					failures <- errors.New("ALSA capture stream ended")
				}
				return
			}
			frame := d.Convert(raw)
			b.DownlinkLimited.Add(downGain.apply(frame))
			b.DownlinkLimited.Add(limitDownlink(frame))
			c.SetWriteDeadline(time.Now().Add(2 * time.Second))
			if e := writeFull(c, frame); e != nil {
				failures <- e
				return
			}
			b.TX.Add(1)
			lastAudioAt.Store(time.Now().UnixNano())
		}
	}()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	u := &Upsampler{}
	last := time.Now()
	lastWrite := atomic.Int64{}
	lastWrite.Store(time.Now().UnixNano())
	// A wedged ALSA pipe must not block cancellation or the stall watchdog.
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				frame := frames.next()
				if frame != nil {
					b.RX.Add(1)
					last = time.Now()
				} else {
					frame = make([]byte, FrameBytes)
					b.Silence.Add(1)
				}
				if time.Since(last) > 10*time.Second {
					failures <- errors.New("PCM uplink stalled")
					return
				}
				playback := u.Convert(frame)
				b.UplinkLimited.Add(upGain.apply(playback))
				if e := writeFull(played, playback); e != nil {
					failures <- e
					return
				}
				lastWrite.Store(time.Now().UnixNano())
			}
		}
	}()
	watch := time.NewTicker(time.Second)
	defer watch.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case e := <-failures:
			return e
		case <-watch.C:
			if time.Since(time.Unix(0, lastWrite.Load())) > 3*time.Second {
				return errors.New("ALSA playback stalled")
			}
		}
	}
}

// SelfTest exercises the real DSP streams without placing or answering a call.
// Only the explicit CLI exposes this operation; no LuCI/public HTTP route does.
func (b *Bridge) SelfTest(ctx context.Context, duration time.Duration) error {
	if duration < time.Second || duration > 30*time.Second {
		return errors.New("self-test duration must be 1..30 seconds")
	}
	server, client := net.Pipe()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	finished := make(chan error, 1)
	go func() { defer server.Close(); finished <- b.serve(ctx, server, server, true) }()
	client.SetReadDeadline(time.Now().Add(20 * time.Second))
	ack := make([]byte, len("AIRSIMREADY"))
	if _, e := io.ReadFull(client, ack); e != nil {
		client.Close()
		cancel()
		<-finished
		return e
	}
	client.SetDeadline(time.Time{})
	go func() {
		var frame [FrameBytes]byte
		for {
			if e := writeFull(client, frame[:]); e != nil {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(20 * time.Millisecond):
			}
		}
	}()
	go func() { io.Copy(io.Discard, client) }()
	select {
	case <-ctx.Done():
		client.Close()
		cancel()
		<-finished
		return ctx.Err()
	case e := <-finished:
		client.Close()
		cancel()
		return fmt.Errorf("audio self-test ended early: %w", e)
	case <-time.After(duration):
	}
	client.Close()
	cancel()
	<-finished
	if b.RX.Load() == 0 || b.TX.Load() == 0 {
		return errors.New("no bidirectional PCM frames")
	}
	return nil
}
func writeFull(w io.Writer, p []byte) error {
	for len(p) > 0 {
		n, e := w.Write(p)
		if e != nil {
			return e
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		p = p[n:]
	}
	return nil
}

// serveSilence keeps an AirSIM PCM session alive when the QDC507 audio route
// cannot be established. It answers the handshake exactly like a real backend
// and paces 320-byte silence frames at 20 ms so the call UI stays connected.
func (b *Bridge) serveSilence(parent context.Context, c net.Conn, r io.Reader) error {
	if _, err := io.WriteString(c, "AIRSIMREADY"); err != nil {
		return err
	}
	c.SetDeadline(time.Time{})
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	go func() {
		frame := make([]byte, FrameBytes)
		for {
			if _, err := io.ReadFull(r, frame); err != nil {
				cancel()
				return
			}
			b.Received.Add(1)
			now := time.Now().UnixNano()
			lastUplinkAt.Store(now)
			lastAudioAt.Store(now)
		}
	}()
	silent := make([]byte, FrameBytes)
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			c.SetWriteDeadline(time.Now().Add(2 * time.Second))
			if _, err := c.Write(silent); err != nil {
				return err
			}
			b.Silence.Add(1)
			b.TX.Add(1)
			lastAudioAt.Store(time.Now().UnixNano())
		}
	}
}

// SessionActive 报告当前是否有 PCM 会话（含早媒体）占用音频端点。
// 守护在会话期间不能重建模块语音路由，否则会打断正在进行的音频。
func SessionActive() bool { return sessionRunning.Load() }

// StartWatchdog 全局音频端点看门狗：会话占用端点但长时间没有任何上行或下行
// 音频数据（App 断连、TCP 半开、异常路径未释放）时强制回收，避免「第二通没声音」。
// 必须用 lastAudioAt 而不是 lastUplinkAt：上行暂停但下行正常的活通话不能被误杀。
func (b *Bridge) StartWatchdog() {
	go func() {
		idle := 0
		for {
			time.Sleep(5 * time.Second)
			if !b.busy.Load() {
				idle = 0
				continue
			}
			rx := b.Received.Load() + b.TX.Load()
			if rx != 0 {
				last := time.Unix(0, lastAudioAt.Load())
				if time.Since(last) < 20*time.Second {
					idle = 0
					continue
				}
			}
			idle++
			if idle >= 6 { // 30 秒无数据
				log.Printf("[pcm] watchdog: releasing stuck audio endpoint")
				kickStaleEarly(0)
				forceCloseStaleSession(time.Millisecond)
				b.busy.Store(false)
				sessionRunning.Store(false)
				idle = 0
			}
		}
	}()
}
