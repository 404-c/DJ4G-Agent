package audio

import (
	"context"
	"encoding/binary"
	"io"
	"os"
	"sync"
	"time"
)

// 有线和低抖动网络仍直通。可选缓冲仅用于接通后的手机上行，不改变早媒体。
func bufferedUplink() bool { return os.Getenv("AIRSIM_UPLINK_JITTER") == "1" }

// 只保留当前或最近一次会话的计数，不保留音频。
type uplinkStats struct {
	mu                                                   sync.Mutex
	previous                                             time.Time
	gaps, longestMS, underflows, discarded, padded, sent int64
	depth, peak, target                                  int
	buffered                                             bool
}

func (s *uplinkStats) received(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.previous.IsZero() {
		ms := now.Sub(s.previous).Milliseconds()
		if ms >= 80 {
			s.gaps++
		}
		s.longestMS = max(s.longestMS, ms)
	}
	s.previous = now
}

func (s *uplinkStats) snapshot() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return map[string]any{"buffered": s.buffered, "max_read_gap_ms": s.longestMS, "read_gaps_80ms": s.gaps,
		"underflows": s.underflows, "dropped_frames": s.discarded, "fill_frames": s.padded, "written_frames": s.sent,
		"queued_frames": s.depth, "peak_frames": s.peak, "target_frames": s.target}
}

// 每帧 20 ms。满队列优先释放静音，正常播放只在积压时跳过静音。
// 连续断流只提高一次目标，10 秒平稳后下降，最多缓存 240 ms。
type qdcPlayout struct {
	stats   *uplinkStats
	queue   [uplinkQueueFrames][]byte
	playing bool
	stable  int
	last    int16
}

func (q *qdcPlayout) discard(i int) {
	s := q.stats
	copy(q.queue[i:s.depth-1], q.queue[i+1:s.depth])
	s.depth--
	q.queue[s.depth] = nil
}

func quietPCM(frame []byte) bool {
	for i := 0; i < len(frame); i += 2 {
		x := int16(binary.LittleEndian.Uint16(frame[i:]))
		if x > 24 || x < -24 {
			return false
		}
	}
	return true
}

func (q *qdcPlayout) push(frame []byte) bool {
	s := q.stats
	s.mu.Lock()
	defer s.mu.Unlock()
	full := s.depth == len(q.queue)
	if full {
		slot := 0
		for i, f := range q.queue {
			if quietPCM(f) {
				slot = i
				break
			}
		}
		q.discard(slot)
		s.discarded++
	}
	q.queue[s.depth] = frame
	s.depth++
	s.peak = max(s.peak, s.depth)
	return full
}

func (q *qdcPlayout) next() (frame []byte, fill, trimmed bool) {
	s := q.stats
	s.mu.Lock()
	defer s.mu.Unlock()
	if q.playing && s.depth == 0 {
		q.playing = false
		q.stable = 0
		s.underflows++
		s.target = min(s.target+1, 5)
	}
	if !q.playing && s.depth < s.target {
		// 2 ms 线性衰减到零，避免重复上一整帧语音。
		frame = make([]byte, FrameBytes)
		for i := 0; i < 16; i++ {
			binary.LittleEndian.PutUint16(frame[2*i:], uint16(int32(q.last)*int32(15-i)/16))
		}
		q.last = 0
		return frame, true, false
	}
	q.playing = true
	q.stable++
	if q.stable%500 == 0 {
		s.target = max(2, s.target-1)
	}
	if s.depth > s.target+2 && quietPCM(q.queue[0]) {
		q.discard(0)
		s.discarded++
		trimmed = true
	}
	frame = q.queue[0]
	q.discard(0)
	q.last = int16(binary.LittleEndian.Uint16(frame[FrameBytes-2:]))
	return frame, false, trimmed
}

func (b *Bridge) writeUplink(w io.Writer, stats *uplinkStats, frame []byte, fill bool) error {
	if err := writeFull(w, frame); err != nil {
		return err
	}
	stats.mu.Lock()
	if fill {
		b.Silence.Add(1)
		stats.padded++
	} else {
		b.RX.Add(1)
		stats.sent++
	}
	stats.mu.Unlock()
	return nil
}

func (b *Bridge) playUplink(ctx context.Context, q *qdcPlayout, w io.Writer) error {
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
			frame, fill, trimmed := q.next()
			if trimmed {
				b.Dropped.Add(1)
			}
			if err := b.writeUplink(w, q.stats, frame, fill); err != nil {
				return err
			}
		}
	}
}
