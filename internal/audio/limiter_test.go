package audio

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func TestLimitDownlinkRemovesFullScaleClipping(t *testing.T) {
	pcm := gainPCM(32767, -32768, 30000, -30000)
	n := limitDownlink(pcm)
	if n != 4 {
		t.Fatalf("limited samples = %d, want 4", n)
	}
	for i := 0; i < len(pcm); i += 2 {
		v := int16(binary.LittleEndian.Uint16(pcm[i:]))
		if v > 31000 || v < -31000 {
			t.Fatalf("sample %d still above ceiling: %d", i/2, v)
		}
	}
	// 正负对称：全正满刻度与全负满刻度的绝对值必须一致
	if a, b := int16(binary.LittleEndian.Uint16(pcm[0:])), int16(binary.LittleEndian.Uint16(pcm[2:])); int(a) != -int(b) {
		t.Fatalf("asymmetric limiting: %d vs %d", a, b)
	}
}

func TestLimitDownlinkLeavesNormalSpeechUntouched(t *testing.T) {
	pcm := gainPCM(-20000, -12000, 0, 9000, 24576)
	want := bytes.Clone(pcm)
	if n := limitDownlink(pcm); n != 0 || !bytes.Equal(pcm, want) {
		t.Fatalf("tail below knee was modified (n=%d)", n)
	}
}

func TestLimitDownlinkIsMonotonic(t *testing.T) {
	prev := -1.0
	for _, in := range []int16{24576, 26000, 28000, 30000, 32000, 32767} {
		pcm := gainPCM(in)
		limitDownlink(pcm)
		out := float64(int16(binary.LittleEndian.Uint16(pcm)))
		if out < prev {
			t.Fatalf("limiter not monotonic at %d: %f < %f", in, out, prev)
		}
		prev = out
	}
}
