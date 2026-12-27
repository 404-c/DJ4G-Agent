package audio

// QDC507 语音通道预热：响铃阶段就把 capture/playback 两个进程拉起来，
// 接听时直接接管已有管道，省掉「接通后头一两秒没声音」的启动开销。

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type warmSession struct {
	capture  *exec.Cmd
	playback *exec.Cmd
	capOut   io.ReadCloser
	// rawCap 是采集管道的原始 fd：接管前用 ReadDeadline 唤醒阻塞中的排空
	// goroutine，保证在把管道交给消费者之前不再有人抢读。
	rawCap   *os.File
	playIn   io.WriteCloser
	stopFeed chan struct{}
	capErr   *bytes.Buffer
	playErr  *bytes.Buffer
	started  time.Time
	cancel   context.CancelFunc
	// 预热期间持续排空采集管道：arecord 的输出不读就会积压（64KB ≈ 4 秒），
	// 接管时最先读到的是进程打开瞬间的旧数据（满幅 burst/静音），这正是
	// 「有时满幅噪声、有时没声音」的来源。排空后接管拿到的是当前帧。
	drainStop chan struct{}
	drainDone chan struct{}
	stopOnce  sync.Once
	drained   atomic.Int64
}

var (
	warmMu          sync.Mutex
	warm            *warmSession
	warming         atomic.Int32
	lastWarmFailure atomic.Int64
)

const warmTTL = 45 * time.Second

// StartQDC507Prewarm 预热 QDC507 的 PCM 进程；重复调用是幂等的。
func StartQDC507Prewarm() (result error) {
	defer func() {
		if result != nil && !sessionRunning.Load() {
			lastWarmFailure.Store(time.Now().UnixNano())
		} else {
			lastWarmFailure.Store(0)
		}
	}()
	if !qdc507Profile() {
		return errors.New("prewarm only available on qdc507")
	}
	// 会话进行中不要预热：会和采集进程抢 USB 端点，预热进程立刻退出，
	// 随后被会话取到就会「接通瞬间 session closed、整通没声音」。
	if sessionRunning.Load() {
		return errors.New("pcm session active; defer prewarm")
	}
	if err := CheckTools(); err != nil {
		return err
	}
	warming.Add(1)
	defer warming.Add(-1)
	if PrewarmReady() {
		return nil
	}
	// 路由没就绪时启动采集会立刻失败；最多等 4 秒。
	readyCtx, readyCancel := context.WithTimeout(context.Background(), 4*time.Second)
	for !UACOnly() && !qdc507RouteRunning(readyCtx) {
		if sessionRunning.Load() {
			readyCancel()
			return errors.New("audio already acquired")
		}
		select {
		case <-readyCtx.Done():
			readyCancel()
			return errors.New("voice route not ready for prewarm")
		case <-time.After(100 * time.Millisecond):
		}
	}
	readyCancel()
	warmMu.Lock()
	defer warmMu.Unlock()
	if sessionRunning.Load() {
		return errors.New("audio already acquired")
	}
	if warm != nil {
		if time.Since(warm.started) < warmTTL && warmAlive(warm) {
			return nil
		}
		closeWarmLocked()
	}
	ctx, cancel := context.WithCancel(context.Background())
	capCmd := qdc507CaptureCommand(ctx)
	capOut, err := capCmd.StdoutPipe()
	if err != nil {
		cancel()
		return err
	}
	rawCap, _ := capOut.(*os.File)
	capErr := &bytes.Buffer{}
	capCmd.Stderr = capErr
	if err := capCmd.Start(); err != nil {
		cancel()
		return err
	}
	// 调试：把预热采集的原始音频旁路到文件，便于离线分析音质
	// （AIRSIM_PREWARM_TAP=/tmp/prewarm.raw）。
	// 每次预热单独一个文件（每次都截断会丢掉实际被早媒体消费的那一段）。
	if tap := os.Getenv("AIRSIM_PREWARM_TAP"); tap != "" {
		path := tap + "." + strconv.FormatInt(time.Now().UnixNano(), 10)
		if f, ferr := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600); ferr == nil {
			capOut = &teeReadCloser{ReadCloser: capOut, w: f}
		}
	}
	playCmd := qdc507PlaybackCommand(ctx)
	playIn, err := playCmd.StdinPipe()
	if err != nil {
		cancel()
		_ = capCmd.Process.Kill()
		_ = capCmd.Wait()
		return err
	}
	playErr := &bytes.Buffer{}
	playCmd.Stderr = playErr
	if err := playCmd.Start(); err != nil {
		cancel()
		_ = capCmd.Process.Kill()
		_ = capCmd.Wait()
		return err
	}
	s := &warmSession{
		capture: capCmd, playback: playCmd,
		capOut: capOut, rawCap: rawCap, playIn: playIn,
		capErr: capErr, playErr: playErr,
		started: time.Now(), cancel: cancel,
		stopFeed:  make(chan struct{}),
		drainStop: make(chan struct{}),
		drainDone: make(chan struct{}),
	}
	go s.drain()
	// 预热阶段持续喂 20ms 静音帧：部分模组要收到上行帧才打开下行 DSP。
	go func(stop <-chan struct{}, w io.Writer) {
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		silence := make([]byte, 320)
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				if _, err := w.Write(silence); err != nil {
					return
				}
			}
		}
	}(s.stopFeed, s.playIn)
	// 启动后短暂校验：进程若已退出说明路由未真正就绪，不要把它当预热交出去。
	time.Sleep(150 * time.Millisecond)
	if !warmAlive(s) {
		close(s.stopFeed)
		s.stopDrain(300 * time.Millisecond)
		s.cancel()
		_ = s.playIn.Close()
		_ = s.capture.Wait()
		_ = s.playback.Wait()
		return errors.New("prewarm processes exited during startup")
	}
	warm = s
	go func(s *warmSession) {
		time.Sleep(warmTTL)
		warmMu.Lock()
		defer warmMu.Unlock()
		if warm == s {
			closeWarmLocked()
		}
	}(s)
	return nil
}

// warmAlive 判断预热的采集/播放进程是否还活着。
// 路由在响铃阶段可能被守护重建，采集进程会立刻退出；把死管道交给
// 会话会导致「接通瞬间 session closed、整通没声音」。
func warmAlive(s *warmSession) bool {
	if s == nil || s.capture.Process == nil || s.playback.Process == nil {
		return false
	}
	return processRunning(s.capture.Process) && processRunning(s.playback.Process)
}

// processRunning 检查进程是否真的在运行（僵尸进程 signal 0 仍然成功）。
func processRunning(p *os.Process) bool {
	if p == nil || p.Pid <= 0 {
		return false
	}
	raw, err := os.ReadFile("/proc/" + strconv.Itoa(p.Pid) + "/stat")
	if err != nil {
		return false
	}
	text := string(raw)
	if i := strings.LastIndex(text, ")"); i >= 0 && i+2 < len(text) {
		state := text[i+2]
		return state != 'Z' && state != 'X'
	}
	return true
}

// PrewarmReady 报告当前是否有可用的预热（不做路由探测，供守护轮询）。
func PrewarmReady() bool {
	warmMu.Lock()
	defer warmMu.Unlock()
	if warm == nil {
		return false
	}
	if time.Since(warm.started) > warmTTL {
		closeWarmLocked()
		return false
	}
	return warmAlive(warm)
}

// TakeQDC507Prewarm 取出预热好的管道；没有可用预热时返回 false。
func TakeQDC507Prewarm() (io.ReadCloser, io.WriteCloser, *bytes.Buffer, *bytes.Buffer, func(), bool) {
	warmMu.Lock()
	defer warmMu.Unlock()
	if warm == nil {
		return nil, nil, nil, nil, nil, false
	}
	if time.Since(warm.started) > warmTTL {
		closeWarmLocked()
		return nil, nil, nil, nil, nil, false
	}
	if !warmAlive(warm) {
		closeWarmLocked()
		return nil, nil, nil, nil, nil, false
	}
	s := warm
	warm = nil
	close(s.stopFeed)
	dropped := s.stopDrain(500 * time.Millisecond)
	select {
	case <-s.drainDone:
	default:
		// Do not let two readers compete for the same pipe.
		s.cancel()
		_ = s.playIn.Close()
		_ = s.capture.Wait()
		_ = s.playback.Wait()
		return nil, nil, nil, nil, nil, false
	}
	log.Printf("[audio] prewarm taken over after %s (discarded %d stale frames)", time.Since(s.started).Round(10*time.Millisecond), dropped)
	cleanup := func() {
		s.cancel()
		_ = s.playIn.Close()
		_ = s.capture.Wait()
		_ = s.playback.Wait()
	}
	return s.capOut, s.playIn, s.capErr, s.playErr, cleanup, true
}

// StopQDC507Prewarm 主动回收预热（例如通话取消）。
func StopQDC507Prewarm() {
	warmMu.Lock()
	defer warmMu.Unlock()
	closeWarmLocked()
}

func closeWarmLocked() {
	if warm == nil {
		return
	}
	s := warm
	warm = nil
	close(s.stopFeed)
	s.stopDrain(300 * time.Millisecond)
	s.cancel()
	_ = s.playIn.Close()
	_ = s.capture.Wait()
	_ = s.playback.Wait()
}

// drain 在预热等待期间持续读取并丢弃采集帧，保持 ALSA 管道实时、不积压。
// 停止由 stopDrain 触发：先关 drainStop，再用 ReadDeadline 唤醒可能阻塞在
// USB 读上的 Read，最后清掉 deadline 把管道原样交给接管方。
func (w *warmSession) drain() {
	defer close(w.drainDone)
	buf := make([]byte, FrameBytes)
	for {
		if _, err := io.ReadFull(w.capOut, buf); err != nil {
			return
		}
		select {
		case <-w.drainStop:
			return
		default:
		}
		w.drained.Add(1)
	}
}

func (w *warmSession) stopDrain(timeout time.Duration) int64 {
	w.stopOnce.Do(func() { close(w.drainStop) })
	if w.rawCap != nil {
		_ = w.rawCap.SetReadDeadline(time.Now())
	}
	select {
	case <-w.drainDone:
	case <-time.After(timeout):
		log.Printf("[audio] prewarm drain still running after %s", timeout)
	}
	if w.rawCap != nil {
		_ = w.rawCap.SetReadDeadline(time.Time{})
	}
	return w.drained.Load()
}

// teeReadCloser 把读取到的数据同时写入调试文件。
type teeReadCloser struct {
	io.ReadCloser
	w io.Writer
}

func (t *teeReadCloser) Read(p []byte) (int, error) {
	n, err := t.ReadCloser.Read(p)
	if n > 0 {
		_, _ = t.w.Write(p[:n])
	}
	return n, err
}

// Diagnostics never start, stop or take a prewarmed stream. Do not stall
// status, dialing or answering if prewarm is opening the hardware.
func WarmupState() string {
	if currentDuplex.Load() != nil {
		return "streaming"
	}
	if warming.Load() > 0 {
		return "requested"
	}
	if !warmMu.TryLock() {
		return "unknown"
	}
	defer warmMu.Unlock()
	if warm != nil && time.Since(warm.started) < warmTTL {
		if !warmAlive(warm) {
			return "failed"
		}
		return "ready"
	}
	if at := lastWarmFailure.Load(); at > 0 && time.Since(time.Unix(0, at)) < warmTTL {
		return "failed"
	}
	return "idle"
}
