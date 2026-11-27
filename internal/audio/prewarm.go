package audio

// QDC507 语音通道预热：响铃阶段就把 capture/playback 两个进程拉起来，
// 接听时直接接管已有管道，省掉「接通后头一两秒没声音」的启动开销。

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os/exec"
	"sync"
	"time"
)

type warmSession struct {
	capture  *exec.Cmd
	playback *exec.Cmd
	capOut   io.ReadCloser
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
		capOut: capOut, playIn: playIn,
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
	s := warm
	warm = nil
	close(s.stopFeed)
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
	close(warm.stopFeed)
	warm.cancel()
	_ = warm.playIn.Close()
	_ = warm.capture.Wait()
	_ = warm.playback.Wait()
	warm = nil
}
