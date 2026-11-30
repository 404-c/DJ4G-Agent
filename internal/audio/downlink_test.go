package audio

import (
	"encoding/binary"
	"testing"
)

func TestApplyDownlinkAttenuation(t *testing.T) {
	frame := make([]byte, 8)
	for i := 0; i+1 < len(frame); i += 2 {
		v := int16(1000)
		binary.LittleEndian.PutUint16(frame[i:], uint16(v))
	}
	applyDownlinkAttenuation(frame, 0.5)
	for i := 0; i+1 < len(frame); i += 2 {
		if got := int16(binary.LittleEndian.Uint16(frame[i:])); got != 500 {
			t.Fatalf("sample %d: got %d want 500", i/2, got)
		}
	}
	// 负半轴与饱和保护
	neg := int16(-1000)
	big := int16(32000)
	binary.LittleEndian.PutUint16(frame[0:], uint16(neg))
	binary.LittleEndian.PutUint16(frame[2:], uint16(big))
	applyDownlinkAttenuation(frame, 2)
	if got := int16(binary.LittleEndian.Uint16(frame[0:])); got != -2000 {
		t.Fatalf("negative sample: got %d want -2000", got)
	}
	if got := int16(binary.LittleEndian.Uint16(frame[2:])); got != 32767 {
		t.Fatalf("positive clamp: got %d want 32767", got)
	}
}
