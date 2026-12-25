package audio

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"math"
	"testing"
	"testing/synctest"
	"time"
)

// No PCM device, wall-clock sleeps, saved speech or network connections.
type playoutProbe struct {
	start  time.Time
	at     []time.Duration
	frames [][]byte
}

func (p *playoutProbe) Write(b []byte) (int, error) {
	p.at = append(p.at, time.Since(p.start))
	p.frames = append(p.frames, bytes.Clone(b))
	return len(b), nil
}

func probeQueue(t *testing.T, warmed bool) (*qdcPlayout, *playoutProbe, func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	s := &uplinkStats{buffered: true, target: 2, warmed: warmed, started: time.Now()}
	q := &qdcPlayout{stats: s, ready: make(chan struct{})}
	out := &playoutProbe{start: s.started}
	done := make(chan error, 1)
	go func() { done <- new(Bridge).playUplink(ctx, q, out) }()
	synctest.Wait()
	return q, out, func() {
		t.Helper()
		start := time.Now()
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if time.Since(start) != 0 || q.waiter != nil {
			t.Fatal("cancellation left a timer or waiter")
		}
	}
}

func TestQDCBufferedBurstDeadline(t *testing.T) {
	// A 100 ms callback is five PCM frames. Jitter the entire batch, then
	// ensure the next batch always returns to the original schedule.
	for _, warm := range []bool{true, false} {
		synctest.Test(t, func(t *testing.T) {
			q, out, stop := probeQueue(t, warm)
			const groups = 120
			delays := []int{0, 9, 4, 13, 0, 5, 12, 0}
			recovered := 0
			for i := 0; i < groups; i++ {
				delay := delays[i%len(delays)]
				if delay > 0 {
					recovered++
				}
				due := out.start.Add(time.Duration(i*100+delay) * time.Millisecond)
				time.Sleep(time.Until(due))
				for j := 0; j < 5; j++ {
					if q.push(numberedFrame(1000 + i*5 + j)) {
						t.Fatal("overflow")
					}
				}
				synctest.Wait()
			}
			time.Sleep(time.Until(out.start.Add(groups*100*time.Millisecond - time.Millisecond)))
			stop()
			if len(out.frames) != groups*5 || q.stats.underflows != 0 || q.stats.discarded != 0 || q.stats.padded != 0 {
				t.Fatal(len(out.frames), q.stats.snapshot())
			}
			for i, f := range out.frames {
				if !bytes.Equal(f, numberedFrame(1000+i)) {
					t.Fatalf("changed frame %d", i)
				}
				want := time.Duration(20*i) * time.Millisecond
				if i%5 == 0 {
					want += time.Duration(delays[(i/5)%len(delays)]) * time.Millisecond
				}
				if out.at[i] != want {
					t.Fatalf("frame %d at %v want %v", i, out.at[i], want)
				}
			}
			// At zero delay the arrival and tick can be serviced in either order.
			if q.stats.recoveredLate < int64(recovered) {
				t.Fatalf("late recovery count %d, expected at least %d", q.stats.recoveredLate, recovered)
			}
		})
	}
}

func TestQDCLateTimeoutAndResume(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q, out, stop := probeQueue(t, true)
		for i := 0; i < 2; i++ {
			q.push(voiceFrame())
		}
		synctest.Wait()
		time.Sleep(89 * time.Millisecond)
		synctest.Wait()
		q.push(voiceFrame())
		time.Sleep(12 * time.Millisecond)
		synctest.Wait()
		stop()
		if len(out.frames) != 6 || out.at[5] != 100*time.Millisecond || quietPCM(out.frames[5]) {
			t.Fatal("delayed resumed speech", out.at)
		}
		if quietPCM(out.frames[2]) || out.at[2] != 40*time.Millisecond+uplinkLateBudget {
			t.Fatal("deadline or concealment", out.at)
		}
		if quietPCM(out.frames[3]) || !quietPCM(out.frames[4][32:]) || out.at[3] != 60*time.Millisecond {
			t.Fatal("repeated stale voice or delayed long-gap fade", out.at)
		}
		s := q.stats.snapshot()
		if s["underflows"] != int64(1) || s["underflows_after_quiet"] != int64(0) || s["startup_fill_frames"] != int64(0) || s["playout_fill_frames"] != int64(3) || s["concealed_frames"] != int64(2) || s["late_recovered_frames"] != int64(0) {
			t.Fatal(s)
		}
	})
}

func TestQDCLateCancellationAndStaleTicks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q, out, stop := probeQueue(t, false)
		q.push(voiceFrame())
		q.push(voiceFrame())
		synctest.Wait()
		time.Sleep(43 * time.Millisecond)
		synctest.Wait()
		q.stats.mu.Lock()
		waiting := q.waiter != nil
		q.stats.mu.Unlock()
		if !waiting {
			t.Fatal("did not enter late wait")
		}
		stop()
		if len(out.frames) != 2 || q.stats.underflows != 0 {
			t.Fatal("wrote after cancellation")
		}
		q.push(voiceFrame())
		q.next()
		now := time.Now()
		q.waitForLateFrame(context.Background(), now.Add(-20*time.Millisecond))
		if time.Now() != now {
			t.Fatal("late tick got a fresh budget")
		}
		q.stats.buffered = false
		q.waitForLateFrame(context.Background(), now)
		if time.Now() != now {
			t.Fatal("unbuffered stream stalled")
		}
	})
}

func TestQDCStartupAndQuietCounters(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q, out, stop := probeQueue(t, true)
		time.Sleep(105 * time.Millisecond)
		synctest.Wait()
		q.push(make([]byte, FrameBytes))
		q.push(make([]byte, FrameBytes))
		time.Sleep(72 * time.Millisecond)
		synctest.Wait()
		stop()
		for i := 0; i < maxTimingEvents+1; i++ {
			q.stats.received(out.start.Add(time.Duration(i) * 100 * time.Millisecond))
		}
		s := q.stats.snapshot()
		if s["startup_fill_frames"] != int64(5) || s["playout_fill_frames"] != int64(1) || s["fill_frames"] != int64(6) || s["underflows_after_quiet"] != int64(1) || s["last_underflow_ms"] != (160*time.Millisecond+uplinkLateBudget).Milliseconds() {
			t.Fatal(s)
		}
	})
}

func TestQDCRawCaptureMeter(t *testing.T) {
	// Sweep every int16 input. Verify calibration bytes and both asymmetric rails.
	s := new(uplinkStats)
	now := time.Unix(0, 0)
	gain := math.Pow(10, -12.0/20)
	for start := -32768; start < 32768; start += 128 {
		raw := make([]byte, 256)
		for i := 0; i < 128; i++ {
			binary.LittleEndian.PutUint16(raw[2*i:], uint16(start+i))
		}
		level := applyDownlinkAttenuation(raw, gain)
		s.capturedAt(now, level)
		now = now.Add(20 * time.Millisecond)
		for i := 0; i < 128; i++ {
			want := int16(math.Round(float64(start+i) * gain))
			if int16(binary.LittleEndian.Uint16(raw[2*i:])) != want {
				t.Fatalf("changed sample %d", start+i)
			}
		}
	}
	m := s.snapshot()
	if m["raw_downlink_samples"] != int64(65536) || m["raw_downlink_full_scale_samples"] != int64(2) || m["raw_downlink_peak"] != 32768 || m["capture_gaps_80ms"] != int64(0) {
		t.Fatal(m)
	}
	if new(uplinkStats).snapshot()["raw_downlink_full_scale_samples"] != int64(0) {
		t.Fatal("cross-call leakage")
	}
}
