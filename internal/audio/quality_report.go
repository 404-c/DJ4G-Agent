package audio

import (
	"encoding/binary"
	"sync/atomic"
	"time"
)

// QualityReport contains only per-call counters. Queue latency is local to
// the bridge. No inference about cellular or speaker delay is made.
type QualityReport struct {
	EarlyFrames   int64 `json:"early_frames,omitempty"`
	WaitingFrames int64 `json:"waiting_frames,omitempty"`
	RecoveryHints int64 `json:"recovery_hints,omitempty"`
	CloudDrops    int64 `json:"cloud_drops,omitempty"`
	MatchedQuiet  int64 `json:"matched_quiet,omitempty"`
	NonquietDrops int64 `json:"nonquiet_drops,omitempty"`
	AECFallbacks  int64 `json:"aec_fallbacks,omitempty"`
	Rounded       int64 `json:"rounded,omitempty"`
	Reserve       int64 `json:"reserve,omitempty"`
	Segments      int   `json:"segments"`
	UpFrames      int64 `json:"up"`
	DownFrames    int64 `json:"down"`
	UpGaps        int64 `json:"up_gaps"`
	DownGaps      int64 `json:"down_gaps"`
	GapMS         int64 `json:"gap_ms"`
	Drops         int64 `json:"drops"`
	Fills         int64 `json:"fills"`
	QueueMS       int64 `json:"queue_ms"`
	RawRails      int64 `json:"raw_rails"`
	UpRails       int64 `json:"up_rails"`
	SentRails     int64 `json:"sent_rails"`
	SpikeSamples  int64 `json:"spikes"`
	WriteErrors   int64 `json:"write_errors"`
	UpQuietMS     int64 `json:"up_quiet_ms"`
	DownQuietMS   int64 `json:"down_quiet_ms"`
}

func (q *QualityReport) Merge(b QualityReport) {
	q.EarlyFrames += b.EarlyFrames
	q.WaitingFrames += b.WaitingFrames
	q.RecoveryHints += b.RecoveryHints
	q.CloudDrops += b.CloudDrops
	q.MatchedQuiet += b.MatchedQuiet
	q.NonquietDrops += b.NonquietDrops
	q.AECFallbacks += b.AECFallbacks
	q.Rounded += b.Rounded
	q.Reserve += b.Reserve
	q.Segments += b.Segments
	q.UpFrames += b.UpFrames
	q.DownFrames += b.DownFrames
	q.UpGaps += b.UpGaps
	q.DownGaps += b.DownGaps
	q.GapMS = max(q.GapMS, b.GapMS)
	q.Drops += b.Drops
	q.Fills += b.Fills
	q.QueueMS = max(q.QueueMS, b.QueueMS)
	q.RawRails += b.RawRails
	q.UpRails += b.UpRails
	q.SentRails += b.SentRails
	q.SpikeSamples += b.SpikeSamples
	q.WriteErrors += b.WriteErrors
	q.UpQuietMS = max(q.UpQuietMS, b.UpQuietMS)
	q.DownQuietMS = max(q.DownQuietMS, b.DownQuietMS)
}

// Bind once, before the first frame. A delayed close can only update its
// original call. Registration never exposes call IDs in audio snapshots.
type reportObserver struct {
	current func() string
	save    func(string, QualityReport)
}

var observer atomic.Pointer[reportObserver]

func SetReportObserver(current func() string, save func(string, QualityReport)) {
	observer.Store(&reportObserver{current, save})
}
func bindReport(webID string) func(QualityReport) {
	o := observer.Load()
	if o == nil {
		return nil
	}
	id := o.current()
	if id == "" || webID != "" && webID != id {
		return nil
	}
	return func(report QualityReport) { o.save(id, report) }
}
func (s *uplinkStats) quality() QualityReport {
	s.mu.Lock()
	defer s.mu.Unlock()
	q := QualityReport{
		MatchedQuiet: s.matchedQuiet, NonquietDrops: s.voiceDrops, AECFallbacks: s.aecFallbacks,
		Segments: 1, UpFrames: s.input.frames, DownFrames: s.transmit.frames,
		UpGaps: s.gaps, DownGaps: s.captureGaps, GapMS: max(s.longestMS, s.maxCaptureGap),
		Drops: s.discarded, Fills: max(0, s.padded-s.startupFill-s.reserved),
		Rounded: s.rounded, Reserve: s.reserved, QueueMS: s.maxQueueMS,
		RawRails: s.rawCapture.fullScale, UpRails: s.input.fullScale, SentRails: s.transmit.fullScale,
		WriteErrors: s.writeErrors, SpikeSamples: s.spikes, UpQuietMS: s.input.longQuiet, DownQuietMS: s.capture.longQuiet,
	}
	if p := s.paced; p != nil {
		drops, _ := p["dropped"].(uint64)
		fills, _ := p["repeated"].(uint64)
		depth, _ := p["depth_max"].(int64)
		q.Drops += int64(drops)
		q.Fills += int64(fills)
		q.QueueMS = max(q.QueueMS, max(0, depth-1)*20)
	}
	return q
}

// Treat a quiet run as a signal to check the mic, never an instruction to
// hang up, mute, unmute or modify gain. Gaps are measured separately.
func (m *meter) quiet(now time.Time, peak int) {
	if peak > 8 || now.Sub(m.last) >= 80*time.Millisecond {
		m.quietSince = time.Time{}
	}
	if peak <= 8 {
		if m.quietSince.IsZero() {
			m.quietSince = now
		}
		m.longQuiet = max(m.longQuiet, now.Sub(m.quietSince).Milliseconds())
	}
}
func (m *meter) quietMS(now time.Time) int64 {
	if m.quietSince.IsZero() || now.Sub(m.last) >= 80*time.Millisecond {
		return 0
	}
	return max(0, now.Sub(m.quietSince).Milliseconds())
}

// Suppress isolated rail impulses only. Preserve genuine speech peaks, runs
// at the rail and the raw meter. No new lookahead frame or gain change.
func repairRailImpulses(frame []byte) int64 {
	var fixed int64
	sample := func(i int) int { return int(int16(binary.LittleEndian.Uint16(frame[i:]))) }
	for i := 4; i+5 < len(frame); i += 2 {
		v := sample(i)
		if v != 32767 && v != -32768 {
			continue
		}
		l, r := sample(i-2), sample(i+2)
		if max(l, -l, r, -r, sample(i-4), -sample(i-4), sample(i+4), -sample(i+4)) > 3500 || max(l-r, r-l) > 1800 {
			continue
		}
		binary.LittleEndian.PutUint16(frame[i:], uint16(int16((l+r)/2)))
		fixed++
	}
	return fixed
}

// softenDownlinkPeaks rounds the top 10% of the raw PCM range before
// calibration. The derivative starts at one and falls to zero at the rail.
// Raw diagnostics are measured first. Lost samples cannot be reconstructed.
func softenDownlinkPeaks(p []byte) (count uint64) {
	const knee = 29492
	const span = 32768 - knee
	for i := 0; i+1 < len(p); i += 2 {
		v := int(int16(binary.LittleEndian.Uint16(p[i:])))
		d := max(v, -v) - knee
		if d <= 0 {
			continue
		}
		n := max(v, -v) - (d*d+span)/(2*span)
		if v < 0 {
			n = -n
		}
		if n != v {
			binary.LittleEndian.PutUint16(p[i:], uint16(int16(n)))
			count++
		}
	}
	return count
}

type liveReport struct {
	id    string
	stats *uplinkStats
}

var live atomic.Pointer[liveReport]

// A snapshot belongs to a single leg, never the last closed session.
func LiveQuality(id string) *QualityReport {
	l := live.Load()
	if l == nil || l.id != id || id == "" {
		return nil
	}
	q := l.stats.quality()
	if live.Load() != l {
		return nil
	}
	return &q
}
func beginReport(webID string, stats *uplinkStats) (func(QualityReport), func()) {
	o := observer.Load()
	if o == nil {
		return nil, func() {}
	}
	id := o.current()
	if id == "" || webID != "" && webID != id {
		return nil, func() {}
	}
	l := &liveReport{id, stats}
	live.Store(l)
	return func(q QualityReport) { o.save(id, q) }, func() { live.CompareAndSwap(l, nil) }
}
