// early_media.go：早媒体（运营商提示音）通道。
//
// QDC507 的 UAC 采集只有一个端点。早媒体自己开采集会和 App 的常规 PCM
// 会话互抢（早媒体拿到静音，用户听不到运营商提示音）。因此早媒体改为
// 订阅活动会话的下行帧（downlink_tee），单一采集、两路消费。
package audio

import (
	"context"
	"io"
	"sync"
)

type teeStream struct {
	reader *io.PipeReader
	unsub  func()
	once   sync.Once
}

func (s *teeStream) Read(p []byte) (int, error) { return s.reader.Read(p) }
func (s *teeStream) Close() error {
	s.once.Do(func() { s.unsub(); s.reader.Close() })
	return nil
}

// OpenEarlyMedia 返回订阅会话下行帧的读取器（不占用音频端点）。
func (b *Bridge) OpenEarlyMedia(parent context.Context) (io.ReadCloser, error) {
	frames, unsub := SubscribeDownlink()
	pr, pw := io.Pipe()
	go func() {
		defer pr.Close()
		for {
			select {
			case <-parent.Done():
				return
			case frame := <-frames:
				if _, err := pw.Write(frame); err != nil {
					return
				}
			}
		}
	}()
	return &teeStream{reader: pr, unsub: unsub}, nil
}

// StopEarlyMedia 兼容旧接口（tee 模式下无独立采集进程）。
func StopEarlyMedia() {}
