package audio

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"sync"
	"testing"
	"time"
)

func voiceFrame() []byte {
	f := make([]byte, FrameBytes)
	for i := 0; i < len(f)/2; i++ {
		binary.LittleEndian.PutUint16(f[i*2:], uint16(int16(10000*math.Sin(2*math.Pi*200*float64(i)/8000))))
	}
	return f
}

func TestLongCallIsolatedGapsAndBursts(t *testing.T) {
	t.Setenv("AIRSIM_PACER_TARGET", "2")
	p := newDownlinkPacer()
	s := &uplinkStats{target: 2, buffered: true, started: time.Unix(0, 0)}
	q := &qdcPlayout{stats: s}
	const n = 30 * 60 * 50
	for i := 0; i < n; i++ {
		if i%5 == 0 {
			for j := 0; j < 5; j++ {
				p.push(numberedFrame(1000 + i + j))
				if q.push(numberedFrame(1000 + i + j)) {
					t.Fatal("overflow")
				}
			}
		}
		down := p.pop()
		up, fill, trim := q.next()
		if fill || trim || binary.LittleEndian.Uint32(up) != uint32(i+1000) || !bytes.Equal(up, down) {
			t.Fatal("order", i)
		}
	}
	if p.repeats.Load() != 0 || p.dropped.Load() != 0 || s.underflows != 0 || s.discarded != 0 {
		t.Fatal("unexpected gap")
	}
	t.Logf("30 min simulated, five-frame bursts, %d frames each direction, no loss/reorder/fill", n)
	for i := 0; i < 40; i++ {
		p.push(voiceFrame())
		p.pop()
		if quietPCM(p.pop()) || quietPCM(p.pop()) {
			t.Fatal("short gap fell silent", i)
		}
		if !quietPCM(p.pop()) {
			t.Fatal("stale speech loop")
		}
	}
	t.Log("40 independent 40ms gaps bridged, no prolonged speech replay")
}
func TestShortLossReturnsSpeechImmediately(t *testing.T) {
	q := &qdcPlayout{stats: &uplinkStats{target: 2}}
	q.push(voiceFrame())
	q.push(voiceFrame())
	q.next()
	q.next()
	for i := 0; i < 2; i++ {
		f, fill, _ := q.next()
		if !fill || quietPCM(f) {
			t.Fatal("no concealment")
		}
	}
	q.push(voiceFrame())
	if f, fill, _ := q.next(); fill || quietPCM(f) {
		t.Fatal("unnecessary pause")
	}
	if q.stats.concealed != 2 {
		t.Fatal("incorrect concealment count")
	}
}
func TestBoundedLatencyDuringContinuousSpeech(t *testing.T) {
	q := &qdcPlayout{stats: &uplinkStats{target: 2}}
	for i := 0; i < 11; i++ {
		q.push(voiceFrame())
	}
	for i := 0; i < 150; i++ {
		q.next()
		q.push(voiceFrame())
	}
	if q.stats.depth > 4 || q.stats.discarded > 9 {
		t.Fatal(q.stats.snapshot())
	}
	p := newDownlinkPacer()
	for i := 0; i < 1000; i++ {
		p.push(voiceFrame())
	}
	if p.depth() > p.target+8 {
		t.Fatal("downlink backlog unbounded")
	}
}
func TestTelemetryBoundedNumerical(t *testing.T) {
	now := time.Now()
	s := &uplinkStats{started: now}
	for i := 0; i <= 100; i++ {
		tick := now.Add(time.Duration(i) * 100 * time.Millisecond)
		s.received(tick)
		s.capturedAt(tick, captureLevels{})
	}
	snap := s.snapshot()
	ev := snap["events"].([]timingEvent)
	if len(ev) != maxTimingEvents || ev[len(ev)-1].At != 10000 || s.gaps != 100 || s.captureGaps != 100 {
		t.Fatal(snap)
	}
	if snap["device_clock_available"] != false || snap["device_delay_available"] != false {
		t.Fatal("invented device clocks")
	}
	s.received(now.Add(time.Minute))
	if ev[len(ev)-1].At != 10000 {
		t.Fatal("aliased events")
	}
}

type badFrameSink struct{}

func (badFrameSink) Write([]byte) (int, error) { return 0, io.ErrClosedPipe }
func TestPacerReportsClosedPipe(t *testing.T) {
	p := newDownlinkPacer()
	for j := 0; j < p.target; j++ {
		p.push(voiceFrame())
	}
	if !errors.Is(p.run(context.Background(), badFrameSink{}, nil), io.ErrClosedPipe) || p.sent.Load() != 0 {
		t.Fatal("dropped write reported sent")
	}
}
func TestEarlyOwnershipUntilClose(t *testing.T) {
	b := new(Bridge)
	r, w := io.Pipe()
	defer w.Close()
	src, e := b.openEarlyMedia(context.Background(), func(context.Context) (io.ReadCloser, func(), error) { return r, func() {}, nil })
	if e != nil {
		t.Fatal(e)
	}
	stream := trackEarly(src)
	if !SessionActive() {
		t.Fatal("lost ownership on return")
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() { _ = stream.Close() })
	}
	wg.Wait()
	if SessionActive() || earlyCurrent.Load() != nil || b.busy.Load() {
		t.Fatal("stale owner")
	}
	b.busy.Store(true)
	_ = stream.Close()
	if !b.busy.Load() {
		t.Fatal("double close released next call")
	}
}

func TestUplinkStartsOnSecondFrame(t *testing.T) {
	for _, warm := range []bool{false, true} {
		b := new(Bridge)
		s := &uplinkStats{target: 2, warmed: warm}
		q := &qdcPlayout{stats: s, ready: make(chan struct{})}
		q.push(voiceFrame())
		select {
		case <-q.ready:
			t.Fatal("started before watermark")
		default:
		}
		q.push(voiceFrame())
		select {
		case <-q.ready:
		default:
			t.Fatal("watermark did not release")
		}
		q.push(voiceFrame()) // no repeated close
		r, w := io.Pipe()
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- b.playUplink(ctx, q, w) }()
		got := make([]byte, FrameBytes)
		_, err := io.ReadFull(r, got)
		cancel()
		r.Close()
		<-done
		w.Close()
		if err != nil || !bytes.Equal(got, voiceFrame()) || s.padded != 0 {
			t.Fatal("startup replaced speech")
		}
	}
}
func TestStartupWaitCancelsWithoutPlayback(t *testing.T) {
	b := new(Bridge)
	q := &qdcPlayout{stats: &uplinkStats{target: 2}, ready: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := b.playUplink(ctx, q, badFrameSink{}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

// An ordered stream has irregular arrivals. This schedules delivery using
// virtual time, independently from playout. The test takes no wall-clock
// sleep and fails on a spurious fade or a stale frame.
func TestVariableDelayAndPacketLoss(t *testing.T) {
	t.Setenv("AIRSIM_PACER_TARGET", "2")
	p := newDownlinkPacer()
	q := &qdcPlayout{stats: &uplinkStats{target: 2}}
	const ticks = 30 * 60 * 50
	var seed uint32 = 137
	var due [ticks]int
	for i := range due {
		seed = 1664525*seed + 1013904223
		due[i] = i*20 + int(seed%19)
	}
	arrived := 0
	// Match playUplink and the downlink pacer: playout starts on arrival of frame two.
	for i := range ticks {
		for arrived < ticks && due[arrived] <= i*20+due[1] {
			p.push(numberedFrame(1000 + arrived))
			if q.push(numberedFrame(1000 + arrived)) {
				t.Fatal("overflow")
			}
			arrived++
		}
		f, fill, trim := q.next()
		if fill || trim || binary.LittleEndian.Uint32(f) != uint32(1000+i) || !bytes.Equal(p.pop(), f) {
			t.Fatal("reordered frame", i)
		}
	}
	if p.dropped.Load() != 0 || p.repeats.Load() != 0 || q.stats.underflows != 0 || q.stats.discarded != 0 {
		t.Fatal("loss on intact link")
	}
	t.Log("0-18 ms variable arrival delay, 30 min virtual time: 90000 frames per direction, no loss, fill or reordering")
	// Deliberately remove exactly two frames at 40 separated points, then
	// starve both directions for a longer outage to bound any replay.
	p = newDownlinkPacer()
	q = &qdcPlayout{stats: &uplinkStats{target: 2}}
	for i := range 40 {
		for j := range 12 {
			p.push(voiceFrame())
			q.push(voiceFrame())
			if j == 0 && i == 0 {
				continue
			}
			up, fill, _ := q.next()
			if fill || quietPCM(up) || quietPCM(p.pop()) {
				t.Fatal("held resumed speech", i, j)
			}
		}
		if i == 0 {
			q.next()
			p.pop()
		}
		for j := range 2 {
			up, fill, _ := q.next()
			if !fill || quietPCM(up) || quietPCM(p.pop()) {
				t.Fatal("short gap left silent", i, j)
			}
		}
	}
	if q.stats.underflows != 40 || q.stats.concealed != 80 || p.concealed.Load() != 80 || p.syntheticSilence.Load() != 0 {
		t.Fatal("gap counters")
	}
	for range 250 {
		up, fill, _ := q.next()
		if !fill || !quietPCM(up[32:]) || !quietPCM(p.pop()) {
			t.Fatal("stale audio replay")
		}
	}
	q.push(voiceFrame())
	p.push(voiceFrame())
	if up, fill, _ := q.next(); fill || quietPCM(up) || quietPCM(p.pop()) {
		t.Fatal("speech did not resume")
	}
	t.Log("40 isolated 40 ms voiced losses per direction concealed, 5s outage bounded, immediate speech recovery")
}
