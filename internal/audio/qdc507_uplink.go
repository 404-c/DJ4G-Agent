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
	matchedQuiet, voiceDrops, aecFallbacks int64
	maxQueueMS, spikes, rounded            int64
	lateBurst                              int
	batchSize, grouped                     int
	reserveUntil                           time.Time
	reserved                               int64
	stableSince                            time.Time
	directions
	mu                                                                        sync.Mutex
	started, previous, previousCapture                                        time.Time
	captured, captureGaps, maxCaptureGap, maxWriteMS, slowWrites, writeErrors int64
	concealed                                                                 int64
	events                                                                    []timingEvent
	paced                                                                     map[string]any
	warmed                                                                    bool
	gaps, longestMS, underflows, discarded, padded, sent                      int64
	depth, peak, target                                                       int
	buffered                                                                  bool
	startupFill, recoveredLate, quietUnderflows, lastUnderflowMS              int64
	rawCapture                                                                captureLevels
}

// Relative time only. Do not retain PCM, identifiers or the wall clock.
type timingEvent struct {
	At    int64  `json:"at_ms"`
	Kind  string `json:"kind"`
	Value int64  `json:"value"`
}

const maxTimingEvents = 48

func (s *uplinkStats) eventLocked(now time.Time, kind string, value int64) {
	if s.started.IsZero() {
		s.started = now
	}
	if len(s.events) >= maxTimingEvents {
		copy(s.events, s.events[1:])
		s.events = s.events[:maxTimingEvents-1]
	}
	s.events = append(s.events, timingEvent{max(0, now.Sub(s.started).Milliseconds()), kind, value})
}

func (s *uplinkStats) capturedAt(now time.Time, level captureLevels) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rawCapture.samples += level.samples
	s.rawCapture.peak = max(s.rawCapture.peak, level.peak)
	s.rawCapture.fullScale += level.fullScale
	if !s.previousCapture.IsZero() {
		ms := now.Sub(s.previousCapture).Milliseconds()
		s.maxCaptureGap = max(s.maxCaptureGap, ms)
		if ms >= 80 {
			s.captureGaps++
			s.eventLocked(now, "capture_gap_ms", ms)
		}
	} else {
		s.eventLocked(now, "first_capture", 1)
	}
	s.capture.add(now, level)
	s.captured++
	s.previousCapture = now
}

func (s *uplinkStats) received(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.previous.IsZero() {
		ms := now.Sub(s.previous).Milliseconds()
		// Grow on repeated late arrivals, before the queue actually empties.
		// A single delayed TCP read cannot change the target.
		if s.buffered {
			// Some phones deliver five 20 ms frames in one callback.
			// A higher target alone only affects startup and recovery.
			if ms >= 30 {
				s.reserveUntil = time.Time{}
				if ms >= 70 && ms <= 180 && s.batchSize >= 4 && s.batchSize <= 6 {
					s.grouped = min(3, s.grouped+1)
					if s.grouped == 3 && s.depth <= 3 {
						s.reserveUntil = now.Add(21 * time.Millisecond)
					}
				} else {
					s.grouped = 0
				}
				s.batchSize = 0
			}
			if now.Sub(s.stableSince) > 2*time.Second {
				s.lateBurst = 0
			}
			if ms >= 45 && ms < 500 {
				s.lateBurst++
				s.stableSince = now
			}
			if s.lateBurst >= 3 {
				s.target = min(5, s.target+1)
				s.lateBurst = 0
			}

		}
		if ms >= 80 {
			s.gaps++
			s.eventLocked(now, "uplink_gap_ms", ms)
		}
		s.longestMS = max(s.longestMS, ms)
	}
	if s.previous.IsZero() {
		s.eventLocked(now, "first_uplink", 1)
	}
	s.batchSize++
	if s.batchSize > 6 {
		s.grouped = 0
		s.reserveUntil = time.Time{}
	}
	s.previous = now
}

func (s *uplinkStats) snapshot() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.directionsLocked(time.Now())
	for key, value := range map[string]any{
		"matched_quiet_frames": s.matchedQuiet, "nonquiet_drops": s.voiceDrops, "aec_fallback_frames": s.aecFallbacks,
		"concealed_frames": s.concealed, "events": append([]timingEvent{}, s.events...), "device_clock_available": false,
		"device_delay_available": false, "downlink_pacer": s.paced, "prewarmed": s.warmed,
		"capture_frames": s.captured, "capture_gaps_80ms": s.captureGaps, "max_capture_gap_ms": s.maxCaptureGap,
		"rounded_downlink_samples": s.rounded, "raw_downlink_samples": s.rawCapture.samples, "raw_downlink_peak": s.rawCapture.peak,
		"raw_downlink_full_scale_samples": s.rawCapture.fullScale,
		"max_pipe_write_ms":               s.maxWriteMS, "slow_pipe_writes_40ms": s.slowWrites, "pipe_write_errors": s.writeErrors,
		"buffered": s.buffered, "max_read_gap_ms": s.longestMS, "read_gaps_80ms": s.gaps,
		"reserve_frames": s.reserved, "grouped_input": s.grouped == 3, "underflows": s.underflows, "dropped_frames": s.discarded, "fill_frames": s.padded, "written_frames": s.sent,
		"startup_fill_frames": s.startupFill, "playout_fill_frames": s.padded - s.startupFill,
		"late_recovered_frames": s.recoveredLate, "underflows_after_quiet": s.quietUnderflows,
		"last_underflow_ms": s.lastUnderflowMS,
		"queued_frames":     s.depth, "peak_frames": s.peak, "target_frames": s.target} {
		out[key] = value
	}
	return out
}

// 每帧 20 ms。满队列优先释放静音，正常播放只在积压时跳过静音。
// 连续断流只提高一次目标，10 秒平稳后下降，最多缓存 240 ms。
type qdcPlayout struct {
	quietCredit int
	creditUntil time.Time
	stats       *uplinkStats
	queue       [uplinkQueueFrames][]byte
	playing     bool
	stable      int
	quietRun    int
	last        int16
	overTarget  int
	recovering  bool
	missing     int
	previous    []byte
	ready       chan struct{}
	readyOnce   sync.Once
	waiter      chan struct{} // only while the playout worker is waiting on an empty queue
}

func (q *qdcPlayout) discard(i int) {
	s := q.stats
	copy(q.queue[i:s.depth-1], q.queue[i+1:s.depth])
	s.depth--
	q.queue[s.depth] = nil
}

func quietPCM(frame []byte) bool {
	for i := 0; i+1 < len(frame); i += 2 {
		x := int16(binary.LittleEndian.Uint16(frame[i:]))
		if x > 24 || x < -24 {
			return false
		}
	}
	return true
}

func quietQueue(frames [][]byte) bool {
	for _, f := range frames {
		if !quietPCM(f) {
			return false
		}
	}
	return true
}

func (q *qdcPlayout) push(frame []byte) bool {
	s := q.stats
	s.mu.Lock()
	defer s.mu.Unlock()
	// When a long silent stall ends, replacement silence has already
	// played. Match only a quiet prefix in the returning burst. Leave
	// one callback queued and never skip across a voiced frame.
	if q.quietCredit > 0 {
		if !time.Now().Before(q.creditUntil) || (s.depth > 0 && !quietPCM(q.queue[0])) {
			q.quietCredit = 0
		} else if s.depth >= 5 {
			q.discard(0)
			q.quietCredit--
			s.matchedQuiet++
		}
	}
	full := s.depth == len(q.queue)
	if full {
		slot := 0
		for i, f := range q.queue {
			if quietPCM(f) {
				slot = i
				break
			}
		}
		if !quietPCM(q.queue[slot]) {
			s.voiceDrops++
		}
		q.discard(slot)
		s.discarded++
		s.eventLocked(time.Now(), "uplink_drop", s.discarded)
		if slot == 0 {
			q.recovering = true
		}
	}
	q.queue[s.depth] = frame
	s.depth++
	if q.waiter != nil {
		close(q.waiter)
		q.waiter = nil
	}
	s.peak = max(s.peak, s.depth)
	s.maxQueueMS = max(s.maxQueueMS, int64(s.depth-1)*20)
	if q.ready != nil && s.depth >= s.target {
		q.readyOnce.Do(func() { close(q.ready) })
	}
	return full
}

// A five-frame microphone callback may land a few milliseconds after
// the next playout tick. Borrow only part of this 20 ms period, and keep
// the original ticker phase. Leave at least 6 ms of the scheduled period
// for the write. Never stall startup, recovery or a non-empty queue.
const uplinkLateBudget = 14 * time.Millisecond

func (q *qdcPlayout) waitForLateFrame(ctx context.Context, due time.Time) {
	s := q.stats
	s.mu.Lock()
	if !s.buffered || !q.playing || s.depth != 0 {
		s.mu.Unlock()
		return
	}
	deadline := due.Add(uplinkLateBudget)
	if !time.Now().Before(deadline) {
		s.mu.Unlock()
		return
	}
	wake := make(chan struct{})
	q.waiter = wake
	s.mu.Unlock()

	timer := time.NewTimer(time.Until(deadline))
	select {
	case <-wake:
	case <-ctx.Done():
	case <-timer.C:
	}
	timer.Stop()
	s.mu.Lock()
	q.waiter = nil
	if s.depth > 0 && ctx.Err() == nil {
		s.recoveredLate++
	}
	s.mu.Unlock()
}

func (q *qdcPlayout) next() (frame []byte, fill, trimmed bool) {
	s := q.stats
	s.mu.Lock()
	defer s.mu.Unlock()
	// Build at most 60 ms of protection during silence, one tick per
	// confirmed burst. Never hold queued speech or extend a real gap.
	if s.depth > 0 && !s.reserveUntil.IsZero() {
		inTime := time.Now().Before(s.reserveUntil)
		s.reserveUntil = time.Time{}
		if inTime && q.playing && q.quietRun >= 50 && s.padded-s.startupFill-s.discarded < 3 && quietQueue(q.queue[:s.depth]) {
			s.reserved++
			return make([]byte, FrameBytes), true, false
		}
	}
	if q.playing && s.depth == 0 {
		q.playing = false
		q.quietRun = 0
		q.stable = 0
		s.underflows++
		q.overTarget = 0
		q.recovering = true
		if quietPCM(q.previous) {
			s.quietUnderflows++
		}
		now := time.Now()
		s.eventLocked(now, "uplink_underflow", s.underflows)
		s.lastUnderflowMS = max(0, now.Sub(s.started).Milliseconds())
		s.target = min(s.target+1, 5)
	}
	// A burst after a gap may begin with a quiet frame. Only trim that
	// prefix if speech has actually arrived and would be held for refill.
	if !q.playing && q.recovering && s.depth < s.target && s.depth > 1 {
		first := 0
		for first < s.depth && quietPCM(q.queue[first]) {
			first++
		}
		if first > 0 && first < s.depth {
			for i := 0; i < first; i++ {
				q.discard(0)
			}
			s.discarded += int64(first)
			s.eventLocked(time.Now(), "uplink_trim", s.discarded)
			trimmed = true
		}
	}
	// Never withhold recovered speech just to rebuild the queue. Refill
	// during a pause or at stream startup, not in the middle of a word.
	if !q.playing && s.depth < s.target && (!q.recovering || s.depth == 0 || quietPCM(q.queue[0])) {
		q.missing++
		if q.missing >= 4 && s.depth == 0 && q.recovering && quietPCM(q.previous) {
			q.quietCredit = min(q.missing, 24)
			q.creditUntil = time.Now().Add(60 * time.Millisecond)
		}
		frame = make([]byte, FrameBytes)
		if voicedGap(frame, q.previous, q.missing) {
			s.concealed++
			q.last = int16(binary.LittleEndian.Uint16(frame[FrameBytes-2:]))
			return frame, true, false
		}
		// 2 ms 线性衰减到零，避免重复上一整帧语音。
		for i := 0; i < 16; i++ {
			binary.LittleEndian.PutUint16(frame[2*i:], uint16(int32(q.last)*int32(15-i)/16))
		}
		q.last = 0
		return frame, true, false
	}
	q.playing = true
	q.missing = 0
	q.stable++
	if q.stable%500 == 0 {
		s.target = max(2, s.target-1)
	}
	// Allow normal five-frame bursts. Drain sustained excess in speech
	// slowly, with at most one splice per 200ms. Prefer dropping silence.
	threshold := s.target + 2
	if s.grouped == 3 {
		threshold = max(threshold, 8)
	}
	if s.depth > threshold {
		q.overTarget++
	} else {
		q.overTarget = 0
	}
	if s.depth > threshold && ((q.overTarget >= 3 && quietPCM(q.queue[0])) || q.overTarget >= 10) {
		slot := 0
		for j := 0; j < s.depth; j++ {
			if quietPCM(q.queue[j]) {
				slot = j
				break
			}
		}
		if !quietPCM(q.queue[slot]) {
			s.voiceDrops++
		}
		q.discard(slot)
		if slot == 0 {
			q.recovering = true
		}
		q.overTarget = 0
		s.discarded++
		s.eventLocked(time.Now(), "uplink_trim", s.discarded)
		trimmed = true
	}
	frame = q.queue[0]
	q.discard(0)
	if q.recovering {
		smoothJoin(frame, q.last)
		q.recovering = false
	}
	// One second of sustained near-silence. Short pauses in speech
	// and brief runs of very quiet samples must not change latency.
	if quietPCM(frame) {
		q.quietRun = min(50, q.quietRun+1)
	} else {
		q.quietRun = 0
	}
	q.previous = frame
	q.last = int16(binary.LittleEndian.Uint16(frame[FrameBytes-2:]))
	return frame, false, trimmed
}

func (b *Bridge) writeUplink(w io.Writer, stats *uplinkStats, frame []byte, fill bool) error {
	start := time.Now()
	err := writeFull(w, frame)
	end := time.Now()
	stats.mu.Lock()
	defer stats.mu.Unlock()
	elapsed := end.Sub(start).Milliseconds()
	stats.maxWriteMS = max(stats.maxWriteMS, elapsed)
	if elapsed >= 40 {
		stats.slowWrites++
		stats.eventLocked(end, "pipe_write_ms", elapsed)
	}
	if err != nil {
		stats.writeErrors++
		stats.eventLocked(end, "pipe_error", stats.writeErrors)
		return err
	}
	if fill {
		if quietPCM(frame) {
			b.Silence.Add(1)
		}
		stats.padded++
		if stats.sent == 0 {
			stats.startupFill++
		}
	} else {
		b.RX.Add(1)
		stats.output.add(end, pcmLevel(frame))
		stats.sent++
	}
	return nil
}

func (b *Bridge) playUplink(ctx context.Context, q *qdcPlayout, w io.Writer) error {
	// The client's second frame and the first timer used to race at 20 ms.
	// Start on the actual buffer watermark. A running, prewarmed ALSA stream
	// still needs servicing within one period if the network is late.
	wait := 40 * time.Millisecond
	if q.stats.warmed {
		wait = 20 * time.Millisecond
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-q.ready:
	case <-time.After(wait):
	}
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		frame, fill, trimmed := q.next()
		if trimmed {
			b.Dropped.Add(1)
		}
		if err := b.writeUplink(w, q.stats, frame, fill); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case due := <-tick.C:
			q.waitForLateFrame(ctx, due)
		}
	}
}
