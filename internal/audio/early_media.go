package audio

import (
	"context"
	"errors"
	"io"
	"log"
	"os/exec"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// OpenEarlyMedia is called only after a call-bound authenticated lease. It
// shares the duplex reservation but never opens aplay or feeds an AP uplink.
// A physical early-media source is NOT enabled by merely having this adapter.
func (b *Bridge) OpenEarlyMedia(parent context.Context) (io.ReadCloser, error) {
	return b.openEarlyMedia(parent, startMU300EarlyCapture)
}

type earlyCaptureStart func(context.Context) (io.ReadCloser, func(), error)
type earlyCaptureStream struct {
	reader *io.PipeReader
	cancel context.CancelFunc
	done   chan struct{}
	once   sync.Once
}

func (s *earlyCaptureStream) Read(p []byte) (int, error) { return s.reader.Read(p) }
func (s *earlyCaptureStream) Close() error {
	s.once.Do(func() { s.cancel(); s.reader.Close() })
	<-s.done
	return nil
}
func (b *Bridge) openEarlyMedia(parent context.Context, start earlyCaptureStart) (io.ReadCloser, error) {
	if !b.busy.CompareAndSwap(false, true) {
		// 早媒体会话在异常断连（蜂窝掉线/TCP 半开）下可能一直占着端点：
		// 超过 20 秒的早媒体已无意义（振铃/提示音阶段早已过去），强制回收。
		if earlyBusySince.Load() != 0 && time.Since(time.Unix(0, earlyBusySince.Load())) > 20*time.Second {
			log.Printf("[early] force releasing stale early session")
			b.busy.Store(false)
			sessionRunning.Store(false)
			earlyBusySince.Store(0)
		}
		if !b.busy.CompareAndSwap(false, true) {
			return nil, errors.New("audio already owned")
		}
	}
	earlyBusySince.Store(time.Now().UnixNano())
	sessionRunning.Store(true)
	defer sessionRunning.Store(false)
	// 拨号前守护已经预热（采集早在振铃前就打开，媒体通路已建立）。
	// 早媒体直接接管这份预热——重新开采集会拿到未初始化的音源（高频杂音）。
	if preOut, preIn, _, _, preCleanup, warm := TakeQDC507Prewarm(); warm && preOut != nil {
		stopFeed := make(chan struct{})
		go func() {
			ticker := time.NewTicker(20 * time.Millisecond)
			defer ticker.Stop()
			silence := make([]byte, 320)
			for {
				select {
				case <-stopFeed:
					return
				case <-parent.Done():
					return
				case <-ticker.C:
					if _, werr := preIn.Write(silence); werr != nil {
						return
					}
				}
			}
		}()
		log.Printf("[early] reuse prewarmed capture")
		release := func() {
			b.busy.Store(false)
			sessionRunning.Store(false)
		}
		return &prewarmEarlyStream{ReadCloser: preOut, preIn: preIn, cleanup: preCleanup, stop: stopFeed, cancel: func() {}, release: release}, nil
	}
	StopQDC507Prewarm()
	downGain, _ := b.streamGains()
	ctx, cancel := context.WithCancel(parent)
	r, w := io.Pipe()
	stream := &earlyCaptureStream{reader: r, cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(stream.done)
		defer b.busy.Store(false)
		defer cancel()
		defer w.Close()
		captured, cleanup, err := start(ctx)
		if err != nil {
			w.CloseWithError(errors.New("early capture unavailable"))
			return
		}
		defer cleanup() // waits for process exit before releasing DSP/scene
		defer captured.Close()
		defer cancel()
		watchDone := make(chan struct{})
		go func() {
			select {
			case <-ctx.Done():
				captured.Close()
				r.Close()
			case <-watchDone:
			}
		}()
		defer close(watchDone)
		raw := make([]byte, 960*4)
		down := NewDownsampler()
		for {
			if _, err = io.ReadFull(captured, raw); err != nil {
				w.CloseWithError(errors.New("early capture ended"))
				return
			}
			if ctx.Err() != nil {
				return
			}
			frame := down.Convert(raw)
			b.DownlinkLimited.Add(downGain.apply(frame))
			if err = writeFull(w, frame); err != nil {
				return
			}
			b.TX.Add(1)
		}
	}()
	return stream, nil
}

// startQDC507EarlyCapture 只启动采集方向（不启 playback），用于振铃阶段的运营商音频。
// 与双向通话一样由 qdc507pcm 独占 USB 接口，因此同一时刻只能有一个采集进程。
func startQDC507EarlyCapture(ctx context.Context) (io.ReadCloser, func(), error) {
	if err := CheckTools(); err != nil {
		return nil, nil, err
	}
	if err := qdc507CheckCall(false); err != nil {
		return nil, nil, err
	}
	if !qdc507RouteRunning(ctx) {
		routeCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		cmd := exec.CommandContext(routeCtx, "/bin/sh", qdc507Route)
		cmd.Env = qdc507Env()
		_ = cmd.Run()
		cancel()
	}
	var capture *exec.Cmd
	if qdc507UAC() {
		// UAC 模式下用 ALSA 声卡采集：振铃阶段运营商音频走这条路才有声。
		capture = exec.CommandContext(ctx, "/usr/bin/arecord", "-q", "-D", "hw:CARD=Baiwang,DEV=0",
			"-t", "raw", "-f", "S16_LE", "-r", "8000", "-c", "1",
			"--period-time=20000", "--buffer-time=500000")
	} else {
		capture = exec.CommandContext(ctx, qdc507SplitPCM, "-direction", "capture")
		capture.Env = qdc507Env()
	}
	reader, err := capture.StdoutPipe()
	if err != nil {
		return nil, nil, err
	}
	if err = capture.Start(); err != nil {
		reader.Close()
		return nil, nil, err
	}
	// 响铃阶段只开采集：实测此时打开播放设备会让 arecord 取不到数据
	// （0 字节），运营商提示音必须靠纯采集。
	log.Printf("[early] qdc507 capture started")
	return reader, func() {
		_ = capture.Process.Kill()
		_, _ = capture.Process.Wait()
		log.Printf("[early] qdc507 capture stopped")
	}, nil
}

func startMU300EarlyCapture(ctx context.Context) (io.ReadCloser, func(), error) {
	if qdc507Profile() {
		return startQDC507EarlyCapture(ctx)
	}
	if err := CheckTools(); err != nil {
		return nil, nil, err
	}
	devices, err := Discover()
	if err != nil {
		return nil, nil, err
	}
	stop := func() {
		clean, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		_ = run(clean, "/usr/bin/mu300-voice", "audio", "stop")
	}
	if err = run(ctx, "/usr/bin/mu300-voice", "audio", "start", "dsp"); err != nil {
		stop()
		return nil, nil, err
	}
	if err = run(ctx, "amixer", "-q", "-c", strconv.Itoa(devices.Card), "cset", "name=agdsp_access_en", "1"); err != nil {
		stop()
		return nil, nil, err
	}
	// Same validated DAC1 downlink tap as duplex. Alerting-phase usability still
	// needs separate real-call acceptance before the gateway may advertise it.
	capture := exec.CommandContext(ctx, "arecord", "--fatal-errors", "-q", "-D", devices.Capture, "-t", "raw", "-f", "S16_LE", "-r", "48000", "-c", "2", "--period-size=960", "--buffer-size=5760")
	reader, err := capture.StdoutPipe()
	if err != nil {
		stop()
		return nil, nil, err
	}
	if err = capture.Start(); err != nil {
		reader.Close()
		stop()
		return nil, nil, err
	}
	return reader, func() { _ = capture.Wait(); stop() }, nil
}

// prewarmEarlyStream 复用拨号前预热的管道：读采集、喂静音保持通路。
type prewarmEarlyStream struct {
	io.ReadCloser
	preIn   io.WriteCloser
	cleanup func()
	stop    chan struct{}
	cancel  func()
	release func()
}

func (s *prewarmEarlyStream) Close() error {
	select {
	case <-s.stop:
	default:
		close(s.stop)
	}
	// 双向会话要接管：交还采集/播放管道，不关闭它们（锁随之转移）。
	if stashHandoff(s.ReadCloser, s.preIn, s.cleanup) {
		log.Printf("[early] handoff pipes to duplex session")
		s.release()
		return nil
	}
	_ = s.preIn.Close()
	if s.cleanup != nil {
		s.cleanup()
	}
	err := s.ReadCloser.Close()
	if s.release != nil {
		s.release()
	}
	return err
}

var earlyBusySince atomic.Int64

// 早媒体→双向会话的管道交接（对齐 hideck 的单一会话模型）。
// App 接听时会关闭 recvonly 早媒体连接，若此时双向会话正在等端点，
// 直接把早媒体的采集/播放管道交给双向会话，不重开、不等待。
var (
	handoffMu    sync.Mutex
	handoffPipes *handoffPipeSet
	handoffWant  bool
)

type handoffPipeSet struct {
	out     io.ReadCloser
	in      io.WriteCloser
	cleanup func()
}

// RequestEarlyHandoff 由双向会话在等端点时调用：让当前早媒体在关闭时交还管道。
func RequestEarlyHandoff() {
	handoffMu.Lock()
	handoffWant = true
	handoffMu.Unlock()
}

// TakeHandoffPipes 取出交接的管道（没有则返回 false）。
func TakeHandoffPipes() (io.ReadCloser, io.WriteCloser, func(), bool) {
	handoffMu.Lock()
	defer handoffMu.Unlock()
	if handoffPipes == nil {
		return nil, nil, nil, false
	}
	p := handoffPipes
	handoffPipes = nil
	handoffWant = false
	return p.out, p.in, p.cleanup, true
}

func stashHandoff(out io.ReadCloser, in io.WriteCloser, cleanup func()) bool {
	handoffMu.Lock()
	defer handoffMu.Unlock()
	if !handoffWant {
		return false
	}
	handoffPipes = &handoffPipeSet{out: out, in: in, cleanup: cleanup}
	handoffWant = false
	return true
}
