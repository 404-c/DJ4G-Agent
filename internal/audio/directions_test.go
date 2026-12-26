package audio

import (
	"encoding/binary"
	"io"
	"testing"
	"time"
)

func TestRecentPostGainPeakAndSessionIsolation(t *testing.T) {
	at := time.Now()
	s := &uplinkStats{started: at}
	s.input.add(at, captureLevels{peak: 2000})
	s.output.add(at, captureLevels{peak: 1000})
	s.output.add(at.Add(500*time.Millisecond), captureLevels{peak: 500})
	for _, tc := range []struct{ ms, peak int }{{999, 1000}, {1000, 500}, {1500, 0}} {
		r := s.directionsLocked(at.Add(time.Duration(tc.ms) * time.Millisecond))
		if r["output_peak"] != tc.peak || r["output_max"] != 1000 {
			t.Fatal("stale peak", tc)
		}
	}
	b := new(Bridge)
	b.uplink.Store(s)
	s.finish(at.Add(1200 * time.Millisecond))
	if b.Status()["uplink_peak"] != 0 {
		t.Fatal("stale call")
	}
	fresh := &uplinkStats{started: at}
	b.uplink.Store(fresh)
	currentDuplex.Store(fresh)
	defer fresh.finish(time.Now())
	frame := make([]byte, FrameBytes)
	binary.LittleEndian.PutUint16(frame, 32768)
	if b.writeUplink(io.Discard, fresh, frame, true) != nil || HostStatistics()["uplink_frames"] != int64(0) {
		t.Fatal("counted concealment")
	}
	if b.writeUplink(io.Discard, fresh, frame, false) != nil {
		t.Fatal("write")
	}
	fresh.sentDown(frame, time.Now())
	r := HostStatistics()
	if r["uplink_peak"] != 32768 || r["downlink_peak"] != 32768 || r["downlink_bytes"] != int64(FrameBytes) || r["uplink_bytes"] != int64(FrameBytes) {
		t.Fatal("wrong iOS PCM counts")
	}
	if fresh.snapshot()["output_full_scale_samples"] != int64(1) {
		t.Fatal("full scale")
	}
}

func TestWarmupStateDoesNotStartAudio(t *testing.T) {
	previousFailure := lastWarmFailure.Swap(0)
	defer lastWarmFailure.Store(previousFailure)
	if WarmupState() != "idle" {
		t.Fatal("expected idle")
	}
	lastWarmFailure.Store(time.Now().UnixNano())
	if WarmupState() != "failed" {
		t.Fatal("failure not visible")
	}
	warming.Add(1)
	defer warming.Add(-1)
	if WarmupState() != "requested" {
		t.Fatal("pending not visible")
	}
	previous := currentDuplex.Swap(&uplinkStats{})
	defer currentDuplex.Store(previous)
	if WarmupState() != "streaming" {
		t.Fatal("active session not visible")
	}
}
