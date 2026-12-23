package audio

import (
	"bytes"
	"encoding/binary"
	"io"
	"testing"
	"time"
)

func TestQDCBurstAndStall(t *testing.T) {
	s := &uplinkStats{target: 2, buffered: true}
	q := &qdcPlayout{stats: s}
	for i := 0; i < 30000; i++ {
		if i%5 == 0 {
			for j := 0; j < 5; j++ {
				if q.push(numberedFrame(1000 + i + j)) {
					t.Fatal("burst overflow")
				}
			}
		}
		frame, fill, dropped := q.next()
		if fill || dropped || int(binary.LittleEndian.Uint32(frame)) != 1000+i {
			t.Fatalf("sequence lost at %d", i)
		}
	}
	q.last = 12000
	f, fill, _ := q.next()
	if !fill || binary.LittleEndian.Uint16(f) == 0 || !quietPCM(f[32:]) {
		t.Fatal("missing fade")
	}
	for i := 0; i < 30; i++ {
		f, fill, _ = q.next()
		if !fill || !quietPCM(f) {
			t.Fatal("replayed old speech")
		}
	}
	if s.target != 3 || s.underflows != 1 || s.peak != 5 {
		t.Fatalf("stats: %+v", s.snapshot())
	}
	for i := 0; i < 502; i++ {
		q.push(numberedFrame(100 + i))
		_, fill, _ := q.next()
		if fill {
			t.Fatal("recovered speech was held to rebuffer")
		}
	}
	if s.target != 2 {
		t.Fatal("target did not decrease")
	}
}

func TestQDCBacklogAndTelemetry(t *testing.T) {
	t.Setenv("AIRSIM_UPLINK_JITTER", "0")
	b := &Bridge{}
	if b.Status()["uplink_jitter_enabled"] != false {
		t.Fatal("unexpected buffering")
	}
	s := &uplinkStats{target: 2, buffered: true}
	b.uplink.Store(s)
	q := &qdcPlayout{stats: s}
	for i := 0; i < uplinkQueueFrames; i++ {
		if i == 3 {
			q.push(make([]byte, FrameBytes))
		} else {
			q.push(numberedFrame(100 + i))
		}
	}
	if !q.push(numberedFrame(1000)) || s.depth != uplinkQueueFrames {
		t.Fatal("not bounded")
	}
	for i := 0; i < 4; i++ {
		f, _, _ := q.next()
		want := 100 + i
		if i == 3 {
			want++
		}
		if int(binary.LittleEndian.Uint32(f)) != want {
			t.Fatal("voice discarded before silence")
		}
	}
	now := time.Now()
	s.received(now)
	s.received(now.Add(105 * time.Millisecond))
	if err := b.writeUplink(io.Discard, s, numberedFrame(1), false); err != nil {
		t.Fatal(err)
	}
	if err := b.writeUplink(io.Discard, s, numberedFrame(2), true); err != nil {
		t.Fatal(err)
	}
	if err := b.writeUplink(bytes.NewBuffer(nil), s, numberedFrame(3), false); err != nil {
		t.Fatal(err)
	}
	if s.longestMS != 105 || s.gaps != 1 || b.RX.Load() != 2 || b.Silence.Load() != 1 || s.discarded != 1 {
		t.Fatal(b.Status())
	}
}
