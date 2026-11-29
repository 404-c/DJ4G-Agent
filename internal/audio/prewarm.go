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
	"syscall"
	"time"
)

type warmSession struct {
	capture  *exec.Cmd
	playback *exec.Cmd
	capOut   io.ReadCloser
	rawCap   *os.File
	playIn   io.WriteCloser
	stopFeed chan struct{}
	capErr   *bytes.Buffer
	playErr  *bytes.Buffer
	started  time.Time
	cancel   context.CancelFunc
}

var (
	warmMu sync.Mutex
	warm   *warmSession
)

const warmTTL = 45 * time.Second

// StartQDC507Prewarm 预热 QDC507 的 PCM 进程；重复调用是幂等的。
func StartQDC507Prewarm() error {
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
	// 路由没就绪时启动采集会立刻失败；最多等 4 秒。
	readyCtx, readyCancel := context.WithTimeout(context.Background(), 4*time.Second)
	for !qdc507RouteRunning(readyCtx) {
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
	if warm != nil {
		if time.Since(warm.started) < warmTTL {
			return nil
		}
		closeWarmLocked()
	}
	ctx, cancel := context.WithCancel(context.Background())
	capCmd := qdc507CaptureCommand(ctx)
	capOut, err := capCmd.StdoutPipe()
	var rawCap *os.File
	if f, ok := capOut.(*os.File); ok {
		rawCap = f
	}
	if err != nil {
		cancel()
		return err
	}
	capErr := &bytes.Buffer{}
	capCmd.Stderr = capErr
	if err := capCmd.Start(); err != nil {
		cancel()
		return err
	}
	// 调试：把预热采集的原始音频旁路到文件，便于离线分析音质
	// （AIRSIM_PREWARM_TAP=/tmp/prewarm.raw）。
	if tap := os.Getenv("AIRSIM_PREWARM_TAP"); tap != "" {
		if f, ferr := os.OpenFile(tap, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0600); ferr == nil {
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
		stopFeed: make(chan struct{}),
	}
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
		s.cancel()
		_ = s.playIn.Close()
		_ = s.capOut.Close()
		waitCmd(s.capture, 500*time.Millisecond)
		waitCmd(s.playback, 500*time.Millisecond)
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

// waitCmd 等子进程退出，最多等 d。
// USB 端点上的采集/播放进程被杀后偶尔会卡在内核读里（D 状态），Wait 会一直
// 不返回；如果音频端点的回收跟着一起等，接听会话和后续每一通都会无声，只能
// 重启 Agent 恢复。超时就放弃等待——Wait 仍由后台 goroutine 负责回收，不会
// 留下僵尸进程，而端点预约可以按时放出去。
func waitCmd(cmd *exec.Cmd, d time.Duration) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	done := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(d):
		log.Printf("[audio] child pid %d still alive after %s; abandoning wait", cmd.Process.Pid, d)
	}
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
	// 预热期间没有消费者，管道里积压的是几秒前的旧音频；
	// 直接交给会话会把这段旧数据当成“当下”播放（提示音变杂音）。
	drainStale(s.rawCap, 400)
	cleanup := func() {
		s.cancel()
		_ = s.playIn.Close()
		// 关掉采集读端，阻塞在写/读的子进程立刻拿到 EPIPE/EOF 退出。
		_ = s.capOut.Close()
		waitCmd(s.capture, 500*time.Millisecond)
		waitCmd(s.playback, 500*time.Millisecond)
	}
	return s.capOut, s.playIn, s.capErr, s.playErr, cleanup, true
}

// drainStale 非阻塞地丢弃管道中已积压的数据，最多 max 帧。
// 不缩小管道、不阻塞采集进程，避免 ALSA overrun。
func drainStale(f *os.File, max int) {
	if f == nil {
		return
	}
	fd := int(f.Fd())
	if err := syscall.SetNonblock(fd, true); err != nil {
		return
	}
	defer syscall.SetNonblock(fd, false)
	buf := make([]byte, FrameBytes)
	for i := 0; i < max; i++ {
		if _, err := f.Read(buf); err != nil {
			return
		}
	}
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
	close(warm.stopFeed)
	warm.cancel()
	_ = warm.playIn.Close()
	_ = warm.capOut.Close()
	waitCmd(warm.capture, 500*time.Millisecond)
	waitCmd(warm.playback, 500*time.Millisecond)
	warm = nil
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
