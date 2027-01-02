package audio

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"log"
	"math"
	"os/exec"
	"strconv"
	"sync"
	"time"
)

// OpenEarlyMedia is called only after a call-bound authenticated lease. It
// shares the duplex reservation but never opens aplay or feeds an AP uplink.
// A physical early-media source is NOT enabled by merely having this adapter.
func (b *Bridge) OpenEarlyMedia(parent context.Context) (io.ReadCloser, error) {
	src, err := b.openEarlyMedia(parent, startMU300EarlyCapture)
	if err != nil {
		return nil, err
	}
	return trackEarly(src), nil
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
	// An elapsed timer cannot prove the previous owner is gone. Only the
	// stream that acquired this endpoint can release it, after cleanup.
	if !b.busy.CompareAndSwap(false, true) {
		return nil, errors.New("audio already owned")
	}
	sessionRunning.Store(true)
	release := sync.OnceFunc(func() { sessionRunning.Store(false); b.busy.Store(false) })
	// QDC507/UAC 路径：拨号前守护已经预热（采集早在振铃前就打开，媒体通路已建立）。
	// 早媒体直接接管这份预热——重新开采集会拿到未初始化的音源（高频杂音）。
	if qdc507Profile() {
		if preOut, preIn, preCleanup, warm := takeEarlyPrewarm(parent, 6000*time.Millisecond); warm && preOut != nil {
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
			gain, gainDB := downlinkAttenuation()
			log.Printf("[early] reuse prewarmed capture (downlink %s dB)", gainDB)
			down, _ := b.qdcGains(false)
			stream := &prewarmEarlyStream{userGain: down, ReadCloser: preOut, preIn: preIn, cleanup: preCleanup, stop: stopFeed, cancel: func() {}, release: release, bridge: b, gain: gain}
			return &waitingStream{ReadCloser: stream, save: bindReport("")}, nil
		}
		// 预热不可用时不再新开采集：Quectel UAC 在通话音频路径建立前返回的是
		// 无效数据（实测满幅 32768 噪声）。改为本地回铃音兜底，保证有提示音且无杂音。
		StopQDC507Prewarm()
		if parent.Err() != nil {
			release()
			return nil, parent.Err()
		}
		return &ringbackStream{release: release}, nil
	}
	// 非 QDC507 硬件的既有采集路径（MU300 DSP）：直接开采集。
	downGain, _ := b.streamGains()
	ctx, cancel := context.WithCancel(parent)
	r, w := io.Pipe()
	stream := &earlyCaptureStream{reader: r, cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(stream.done)
		defer release()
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
	if !UACOnly() && !qdc507RouteRunning(ctx) {
		routeCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		err := qdc507RouteAction(routeCtx, "start")
		cancel()
		if err != nil {
			return nil, nil, err
		}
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

// takeEarlyPrewarm 在早媒体打开时等一小段预热再决定是否兜底。
// App 建立早媒体往往只比守护触发预热早几百毫秒，直接判定「没有预热」会退化成本地
// 回铃音（用户明确不要本地音）。预热一就绪立即接管，不增加任何缓冲或播放延迟。
func takeEarlyPrewarm(ctx context.Context, timeout time.Duration) (io.ReadCloser, io.WriteCloser, func(), bool) {
	if out, in, _, _, cleanup, ok := TakeQDC507Prewarm(); ok && out != nil {
		return out, in, cleanup, true
	}
	started := time.Now()
	deadline := started.Add(timeout)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return nil, nil, nil, false
		case <-time.After(50 * time.Millisecond):
		}
		if out, in, _, _, cleanup, ok := TakeQDC507Prewarm(); ok && out != nil {
			log.Printf("[early] prewarm ready after %s wait", time.Since(started).Round(10*time.Millisecond))
			return out, in, cleanup, true
		}
	}
	log.Printf("[early] prewarm not ready after %s; local ringback fallback", timeout)
	return nil, nil, nil, false
}

// prewarmEarlyStream 复用拨号前预热的管道：读采集、喂静音保持通路。
type prewarmEarlyStream struct {
	userGain *pcmGain
	io.ReadCloser
	preIn   io.WriteCloser
	cleanup func()
	stop    chan struct{}
	cancel  func()
	release func()
	bridge  *Bridge
	gain    float64
}

// Read 先按固定衰减把模组 UAC 的过高中下行电平拉回正常通话音量，再做无延迟
// 软限幅。实测模组 USB 语音输出活动段 RMS ≈ -9 dBFS、峰值贴满刻度，原样转发
// 听起来就是满幅噪声；衰减后才是可听的运营商提示音。
//
// 等待音判定在外层按校准后的完整帧进行。
func (s *prewarmEarlyStream) Read(p []byte) (int, error) {
	n, err := s.ReadCloser.Read(p)
	if n > 0 && s.bridge != nil {
		for offset := 0; offset < n; offset += FrameBytes {
			f := p[offset:min(n, offset+FrameBytes)]
			rails := pcmLevel(f).fullScale
			if rails > 0 {
				repairRailImpulses(f)
			}
			limited, _ := calibrateQDC(f, s.gain, rails)
			s.bridge.DownlinkLimited.Add(limited)
		}
		if s.userGain != nil {
			s.bridge.DownlinkLimited.Add(s.userGain.apply(p[:n]))
		}
		s.bridge.DownlinkLimited.Add(limitDownlink(p[:n]))
	}
	return n, err
}

func (s *prewarmEarlyStream) Close() error {
	select {
	case <-s.stop:
	default:
		close(s.stop)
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

// ringbackTone 生成 450Hz、1 秒响 / 4 秒静（中国运营商回铃音节奏）的
// S16LE 样本，按 20ms 帧连续填充，逐样本相位连续。
type ringbackTone struct {
	offset int
}

func (t *ringbackTone) fill(p []byte) {
	const samples = 160         // 20ms @ 8kHz
	const cycle = samples * 250 // 5 秒一个周期
	const on = samples * 50     // 前 1 秒发声
	for i := 0; i+1 < len(p); i += 2 {
		pos := (t.offset + i/2) % cycle
		var v int16
		if pos < on {
			v = int16(8000 * math.Sin(2*math.Pi*450*float64(pos)/8000))
		}
		binary.LittleEndian.PutUint16(p[i:], uint16(v))
	}
	t.offset += len(p) / 2
}

// ringbackStream 生成本地回铃音，用于预热不可用时兜底：
// 不新开采集就不会出现无效数据噪声。
type ringbackStream struct {
	tone    ringbackTone
	next    time.Time
	release func()
	once    sync.Once
}

func (s *ringbackStream) Read(p []byte) (int, error) {
	const samples = 160 // 20ms @ 8kHz
	if len(p) < samples*2 {
		return 0, io.ErrShortBuffer
	}
	// 与真实采集源一样按 20ms 节拍输出：不节拍地灌帧会把 TCP 塞满，
	// App 的抖动缓冲收到远超实时的数据，听感就是没有提示音。
	if s.next.IsZero() {
		s.next = time.Now()
	}
	if wait := time.Until(s.next); wait > 0 {
		time.Sleep(wait)
	}
	s.next = s.next.Add(20 * time.Millisecond)
	if behind := time.Since(s.next); behind > 100*time.Millisecond {
		s.next = time.Now()
	}
	s.tone.fill(p[:samples*2])
	return samples * 2, nil
}

func (s *ringbackStream) Close() error {
	if s.release != nil {
		s.once.Do(s.release)
	}
	return nil
}
