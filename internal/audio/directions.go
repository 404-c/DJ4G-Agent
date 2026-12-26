package audio

import (
	"encoding/binary"
	"sync/atomic"
	"time"
)

// Values only. Neither the ring nor the exported snapshot contains PCM.
type meterPoint struct {
	at   time.Time
	peak int
}
type meter struct {
	quietSince        time.Time
	longQuiet         int64
	recent            [128]meterPoint
	frames, fullScale int64
	max               int
	last              time.Time
}

func pcmLevel(frame []byte) captureLevels {
	l := captureLevels{samples: int64(len(frame) / 2)}
	for i := 0; i+1 < len(frame); i += 2 {
		v := int(int16(binary.LittleEndian.Uint16(frame[i:])))
		l.peak = max(l.peak, v, -v)
		if v == 32767 || v == -32768 {
			l.fullScale++
		}
	}
	return l
}
func (m *meter) add(now time.Time, l captureLevels) {
	m.quiet(now, l.peak)
	m.recent[m.frames%128] = meterPoint{now, l.peak}
	m.frames++
	m.fullScale += l.fullScale
	m.max = max(m.max, l.peak)
	m.last = now
}
func (m *meter) report(now time.Time) (int, int64) {
	if m.last.IsZero() {
		return 0, -1
	}
	peak := 0
	for i := int64(1); i <= min(m.frames, 128); i++ {
		p := m.recent[(m.frames-i)%128]
		if now.Sub(p.at) >= time.Second {
			break
		}
		peak = max(peak, p.peak)
	}
	return peak, max(0, now.Sub(m.last).Milliseconds())
}

type directions struct {
	input, output, capture, transmit meter
	upLimited, downLimited           uint64
	finished                         time.Time
}

func (s *uplinkStats) sentDown(frame []byte, now time.Time) {
	l := pcmLevel(frame)
	s.mu.Lock()
	s.transmit.add(now, l)
	s.mu.Unlock()
}
func (s *uplinkStats) finish(now time.Time) {
	s.mu.Lock()
	s.finished = now
	s.mu.Unlock()
	currentDuplex.CompareAndSwap(s, nil)
}
func (s *uplinkStats) directionsLocked(now time.Time) map[string]any {
	if !s.finished.IsZero() {
		now = s.finished
	}
	in, rx := s.input.report(now)
	out, write := s.output.report(now)
	raw, capAge := s.capture.report(now)
	sent, sendAge := s.transmit.report(now)
	return map[string]any{
		"up_quiet_ms": s.input.quietMS(now), "down_quiet_ms": s.capture.quietMS(now), "repaired_impulses": s.spikes, "max_queue_ms": s.maxQueueMS,
		"running": s.finished.IsZero(), "elapsed_ms": max(0, now.Sub(s.started).Milliseconds()),
		"received_frames": s.input.frames, "sent_downlink_frames": s.transmit.frames,
		"receive_age_ms": rx, "write_age_ms": write, "capture_age_ms": capAge, "send_age_ms": sendAge,
		"input_peak": in, "output_peak": out, "capture_peak": raw, "send_peak": sent,
		"input_max": s.input.max, "output_max": s.output.max, "send_max": s.transmit.max,
		"uplink_full_scale_samples": s.input.fullScale, "output_full_scale_samples": s.output.fullScale,
		"up_limited_samples": s.upLimited, "down_limited_samples": s.downLimited,
	}
}

var currentDuplex atomic.Pointer[uplinkStats]

// Match the existing iOS VoicePCMStatistics keys. Only count completed
// writes of real uplink frames. Downlink writes include pacer concealment.
func HostStatistics() map[string]any {
	s := currentDuplex.Load()
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.finished.IsZero() {
		return nil
	}
	var dropped uint64
	if p := currentPacer.Load(); p != nil && p.trace == s {
		dropped = p.dropped.Load()
	}
	return map[string]any{
		"uplink_frames": s.output.frames, "uplink_bytes": s.output.frames * FrameBytes, "uplink_peak": s.output.max,
		"downlink_frames": s.transmit.frames, "downlink_bytes": s.transmit.frames * FrameBytes, "downlink_peak": s.transmit.max,
		"downlink_dropped_frames": dropped,
	}
}

// Track complete frames before any local clocking, padding or concealment.
type CloudProgress struct {
	Frames atomic.Uint64
	LastNS atomic.Int64
	Hints  atomic.Int32
}

var cloudInput atomic.Pointer[CloudProgress]

func (p *CloudProgress) Start() { cloudInput.Store(p) }
func (p *CloudProgress) Stop()  { cloudInput.CompareAndSwap(p, nil) }
func (p *CloudProgress) Add(n uint64) {
	if n == 0 {
		return
	}
	p.LastNS.Store(time.Now().UnixNano())
	p.Frames.Add(n)
}
func (p *CloudProgress) snapshot() map[string]any {
	age := int64(-1)
	if at := p.LastNS.Load(); at > 0 {
		age = max(0, time.Since(time.Unix(0, at)).Milliseconds())
	}
	return map[string]any{"frames": p.Frames.Load(), "age_ms": age, "hints": p.Hints.Load()}
}
