package audio

import (
	"encoding/binary"
	"testing"
)

func TestRingbackToneCadence(t *testing.T) {
	var tone ringbackTone
	frame := make([]byte, FrameBytes)
	for i := 0; i < 300; i++ {
		tone.fill(frame)
		var peak int
		for j := 0; j+1 < len(frame); j += 2 {
			v := int(int16(binary.LittleEndian.Uint16(frame[j:])))
			if v < 0 {
				v = -v
			}
			if v > peak {
				peak = v
			}
		}
		wantTone := i%250 < 50 // 1s tone / 4s silence
		if (peak > 100) != wantTone {
			t.Fatalf("frame %d: peak=%d wantTone=%v", i, peak, wantTone)
		}
	}
}
