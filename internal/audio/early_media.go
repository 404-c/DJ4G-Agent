package audio

import (
	"context"
	"encoding/binary"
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
	stream, err := b.openEarlyMedia(parent, startMU300EarlyCapture)
	if err != nil {
		return nil, err
	}
	// 登记当前早媒体：双向会话等端点时可以把过期的那一路直接关掉。
	return trackEarly(stream), nil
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
	// 采集进程退出可能要等一个 USB 读返回：最多等 2 秒，不能把端点预约
	// 一直攥在手里（否则接听的双向会话和后续通话全部无声）。
	select {
	case <-s.done:
	case <-time.After(2 * time.Second):
		log.Printf("[early] capture teardown still running after 2s; detaching")
	}
	return nil
}
func (b *Bridge) openEarlyMedia(parent context.Context, start earlyCaptureStart) (io.ReadCloser, error) {
	if !b.busy.CompareAndSwap(false, true) {
		// 上一路早媒体没有正常关闭（App/TCP 异常或采集进程卡死）时会一直占着
		// 端点。先尝试踢掉已过期的登记流，再按时间兜底回收。
		kickStaleEarly(20 * time.Second)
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
			b.DownlinkLimited.Add(limitDownlink(frame))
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

// sanitizeEarlyFrame 把疑似“未初始化采集”的满幅噪声帧替换为静音。
// 判据：超过半数样本接近满刻度（数字削波噪声），正常运营商提示音不会这样。
func sanitizeEarlyFrame(b []byte) {
	if len(b) < 2 {
		return
	}
	loud, total := 0, 0
	for i := 0; i+1 < len(b); i += 2 {
		v := int16(binary.LittleEndian.Uint16(b[i:]))
		if v < 0 {
			v = -v
		}
		total++
		if v >= 28000 {
			loud++
		}
	}
	if total > 0 && loud*2 > total {
		for i := range b {
			b[i] = 0
		}
	}
}

func (s *prewarmEarlyStream) Read(p []byte) (int, error) {
	n, err := s.ReadCloser.Read(p)
	if n > 0 {
		sanitizeEarlyFrame(p[:n])
	}
	return n, err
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
	// 先关播放写入端与采集读端：子进程立刻拿到 EOF/EPIPE 退出，后面的 Wait
	// 才有机会毫秒级返回。顺序很关键——旧的写法先 Wait 再关读端，采集进程
	// 阻塞在 USB 读/管道写时会让整个 Close 卡住，端点再也放不出来。
	_ = s.preIn.Close()
	err := s.ReadCloser.Close()
	if s.cleanup != nil {
		s.cleanup()
	}
	if s.release != nil {
		s.release()
	}
	return err
}

var earlyBusySince atomic.Int64
