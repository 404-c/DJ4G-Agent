package audio

import (
	"encoding/binary"
	"testing"
)

func testFrame(v uint16) []byte {
	f := make([]byte, FrameBytes)
	binary.LittleEndian.PutUint16(f, v)
	return f
}

func frameValue(f []byte) uint16 { return binary.LittleEndian.Uint16(f) }

// 突发到达时 pacer 应保持顺序、并在积压过多时丢掉最旧的帧追平延迟。
func TestPacerDrainsBurstAndTrimsBacklog(t *testing.T) {
	p := newDownlinkPacer()
	for i := 1; i <= 10; i++ {
		p.push(testFrame(uint16(i)))
	}
	if got := frameValue(p.pop()); got != 1 {
		t.Fatalf("first frame = %d, want 1", got)
	}
	// ring 剩 9 帧 > target+3(6)，应丢弃紧随其后的一帧。
	if got := frameValue(p.pop()); got != 3 {
		t.Fatalf("after trim = %d, want 3 (frame 2 dropped)", got)
	}
	if p.dropped.Load() == 0 {
		t.Fatal("expected dropped counter to increase")
	}
	// 后续帧保持顺序；积压未降到 target+3 之前会继续追平。
	if got := frameValue(p.pop()); got != 5 {
		t.Fatalf("next = %d, want 5", got)
	}
}

// 队列空时应重复上一帧并衰减，而不是直接断成静音。
func TestPacerRepeatsAndDecays(t *testing.T) {
	p := newDownlinkPacer()
	p.push(testFrame(10000))
	if got := frameValue(p.pop()); got != 10000 {
		t.Fatalf("first = %d", got)
	}
	first := int32(frameValue(p.pop()))
	if first <= 0 || first >= 10000 {
		t.Fatalf("repeat frame = %d, want 0 < v < 10000", first)
	}
	// 连续空转若干次后应衰减到 0。
	for i := 0; i < 12; i++ {
		p.pop()
	}
	if got := frameValue(p.pop()); got != 0 {
		t.Fatalf("after decay = %d, want 0", got)
	}
	if p.repeats.Load() < 10 {
		t.Fatalf("repeats = %d, want >= 10", p.repeats.Load())
	}
}

// 没有任何下行时 pacer 只吐静音，不会 panic。
func TestPacerSilentBeforeAnyFrame(t *testing.T) {
	p := newDownlinkPacer()
	for i := 0; i < 5; i++ {
		f := p.pop()
		if len(f) != FrameBytes {
			t.Fatalf("frame len = %d", len(f))
		}
		if frameValue(f) != 0 {
			t.Fatalf("expected silence, got %d", frameValue(f))
		}
	}
}
