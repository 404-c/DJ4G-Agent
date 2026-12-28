package audio

import (
	"encoding/binary"
	"testing"
	"testing/synctest"
	"time"
)

// The first three delayed 100 ms callbacks all arrive with the fourth,
// 383 ms after the last on-time group. Only the prefix is silent.
func TestResumeGroupedAfterLongSilence(t *testing.T) {
	for _, phase := range []int{0, 3, 8, 13, 18} {
		synctest.Test(t, func(t *testing.T) {
			q, out, stop := probeQueue(t, true)
			const groups = 55
			for i := 0; i < groups; i++ {
				due := i * 100
				if i >= 8 && i <= 10 {
					due = 1083
				}
				time.Sleep(time.Until(out.start.Add(time.Duration(due+phase) * time.Millisecond)))
				for j := 0; j < 5; j++ {
					f := make([]byte, FrameBytes)
					if i >= 10 {
						binary.LittleEndian.PutUint16(f[160:], uint16(1000+5*i+j))
					}
					q.stats.received(time.Now())
					q.push(f)
				}
				synctest.Wait()
			}
			time.Sleep(time.Until(out.start.Add(time.Duration(groups*100-1+phase) * time.Millisecond)))
			stop()
			s := q.stats
			t.Logf("phase=%d gap=%dms underflows=%d peak=%d dropped=%d", phase, s.longestMS, s.underflows, s.peak, s.discarded)
			if s.underflows != 1 || s.quietUnderflows != 1 || s.longestMS != 383 || s.peak > 10 || s.discarded != 0 {
				t.Error("unexpected recovery")
			}
			id := 1050
			for _, f := range out.frames {
				got := int(binary.LittleEndian.Uint16(f[160:]))
				if got == 0 && id == 1050 {
					continue
				}
				if got != id {
					t.Errorf("voice got %d want %d", got, id)
					break
				}
				id++
			}
			if id < 1000+groups*5-6 {
				t.Errorf("remaining lag %d frames", 1000+groups*5-id)
			}
		})
	}
}

func TestQuietCreditNeverSkipsSpeech(t *testing.T) {
	for _, expired := range []bool{true, false} {
		s := &uplinkStats{target: 5, buffered: true}
		q := qdcPlayout{stats: s, quietCredit: 15, creditUntil: time.Now().Add(time.Second)}
		if expired {
			q.creditUntil = time.Now().Add(-time.Second)
		}
		for i := 0; i < 10; i++ {
			f := make([]byte, FrameBytes)
			if !expired && i >= 2 {
				binary.LittleEndian.PutUint16(f[160:], uint16(i+1000))
			}
			q.push(f)
		}
		if expired && (s.depth != 10 || s.matchedQuiet != 0) {
			t.Fatal("expired credit still matched")
		}
		if !expired && (s.matchedQuiet != 2 || s.depth != 8 || binary.LittleEndian.Uint16(q.queue[0][160:]) != 1002) {
			t.Fatal("discarded a voiced frame")
		}
	}
}

func TestVoiceLossStaysVisible(t *testing.T) {
	s := &uplinkStats{target: 5, buffered: true, aecFallbacks: 3, matchedQuiet: 8}
	q := qdcPlayout{stats: s}
	for i := 0; i <= uplinkQueueFrames; i++ {
		q.push(numberedFrame(i + 1000))
	}
	r := s.quality()
	r.Merge(r)
	if r.Drops != 2 || r.NonquietDrops != 2 || r.AECFallbacks != 6 || r.MatchedQuiet != 16 {
		t.Fatal(r)
	}
}
