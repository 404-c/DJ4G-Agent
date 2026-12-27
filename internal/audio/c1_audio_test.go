package audio

import (
	"encoding/binary"
	"testing"
	"testing/synctest"
	"time"
)

func TestColdCallDoesNotPollBlockedWarmup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		prev := sessionRunning.Swap(true)
		defer sessionRunning.Store(prev)
		warming.Add(1)
		defer warming.Add(-1)
		start := time.Now()
		if _, _, _, _, _, ok := takePrewarmWithWait(false); ok || time.Since(start) != 0 {
			t.Fatal("cold path waited for a blocked launcher")
		}
	})
}
func TestSpeechBehindQuietPrefix(t *testing.T) {
	for _, hasSpeech := range []bool{false, true} {
		s := &uplinkStats{depth: 3, target: 4, started: time.Now()}
		q := qdcPlayout{stats: s, recovering: true}
		for i := 0; i < 3; i++ {
			q.queue[i] = make([]byte, FrameBytes)
		}
		if hasSpeech {
			binary.LittleEndian.PutUint16(q.queue[2][FrameBytes-2:], 700)
		}
		frame, fill, trim := q.next()
		if hasSpeech && (fill || !trim || s.depth != 0 || s.discarded != 2 || binary.LittleEndian.Uint16(frame[FrameBytes-2:]) != 700) {
			t.Fatal("late speech held or lost")
		}
		if !hasSpeech && (!fill || trim || s.depth != 3) {
			t.Fatal("quiet refill altered")
		}
	}
}
func TestDownlinkKneeMonotone(t *testing.T) {
	var b [2]byte
	last := -32768
	for x := -32768; x < 32768; x++ {
		binary.LittleEndian.PutUint16(b[:], uint16(x))
		softenDownlinkPeaks(b[:])
		y := int(int16(binary.LittleEndian.Uint16(b[:])))
		if y < last || max(y, -y) > 31130 || (x >= -29492 && x <= 29492 && y != x) {
			t.Fatal(x, y)
		}
		last = y
	}
}
