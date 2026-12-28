package audio

import (
	"encoding/binary"
	"testing"
	"testing/synctest"
	"time"
)

// Model five PCM frames per callback. First a pause, then speech with
// alternating late and on-time callbacks. No client, audio device or network.
func TestQDCGroupedMic(t *testing.T) {
	for _, phase := range []int{0, 4, 9, 14, 19} {
		synctest.Test(t, func(t *testing.T) {
			q, out, stop := probeQueue(t, true)
			const groups = 90
			const voice = 15
			for i := 0; i < groups; i++ {
				delay := 0
				if i >= voice && i%4 == 0 {
					delay = 67
				}
				time.Sleep(time.Until(out.start.Add(time.Duration(i*100+delay+phase) * time.Millisecond)))
				for j := 0; j < 5; j++ {
					f := make([]byte, FrameBytes)
					if i >= voice {
						binary.LittleEndian.PutUint16(f[160:], uint16(1000+i*5+j))
					}
					q.stats.received(time.Now())
					q.push(f)
				}
				synctest.Wait()
			}
			time.Sleep(time.Until(out.start.Add(time.Duration(groups*100-1+phase) * time.Millisecond)))
			stop()
			s := q.stats
			t.Logf("phase=%d underflows=%d drops=%d peak=%d padded=%d", phase, s.underflows, s.discarded, s.peak, s.padded)
			if s.underflows != 0 || s.discarded != 0 || s.peak > 9 || s.padded-s.startupFill > 3 {
				t.Errorf("playout budget exceeded")
			}
			id := 1000 + voice*5
			for _, f := range out.frames {
				got := int(binary.LittleEndian.Uint16(f[160:]))
				if got == 0 && id == 1000+voice*5 {
					continue
				}
				if got != id {
					t.Errorf("broken speech sequence: got %d, wanted %d", got, id)
					break
				}
				id++
			}
			if id < 1000+5*groups-4 {
				t.Errorf("too much latency, ended at %d", id)
			}
		})
	}
}

func TestGroupedMicDiagnostics(t *testing.T) {
	s := &uplinkStats{padded: 5, startupFill: 2, reserved: 3, gaps: 45, rounded: 200}
	report := s.quality()
	report.Merge(report)
	if report.Fills != 0 || report.Reserve != 6 || report.UpGaps != 90 || report.Rounded != 400 {
		t.Fatal(report)
	}
	stats := map[string]any{"buffered": true, "elapsed_ms": int64(20000), "read_gaps_80ms": int64(170), "playout_fill_frames": int64(6), "reserve_frames": int64(3)}
	if hints := qualityHints(stats, nil); len(hints) != 0 {
		t.Fatal(hints)
	}
	stats["underflows"] = int64(2)
	if hints := qualityHints(stats, nil); len(hints) != 1 || hints[0] != "up_jitter" {
		t.Fatal(hints)
	}
}
