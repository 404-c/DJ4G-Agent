package audio

import (
	"encoding/binary"
	"testing"
	"time"
)

func TestIsolatedRailOnly(t *testing.T) {
	f := make([]byte, FrameBytes)
	for i, n := range map[int]int16{0: 32767, 3: -200, 4: -32768, 5: 400, 9: 32767, 10: 32767, 14: 6000, 15: -32768, 159: 32767} {
		binary.LittleEndian.PutUint16(f[i*2:], uint16(n))
	}
	if pcmLevel(f).fullScale != 6 || repairRailImpulses(f) != 1 || pcmLevel(f).fullScale != 5 || binary.LittleEndian.Uint16(f[8:]) != 100 {
		t.Fatal("rail or speech protection")
	}
}
func TestQuietRunDoesNotCountTransportGap(t *testing.T) {
	var m meter
	now := time.Now()
	for i := 0; i <= 200; i++ {
		m.add(now, captureLevels{})
		now = now.Add(20 * time.Millisecond)
	}
	if m.longQuiet != 4000 || m.quietMS(now) != 4020 {
		t.Fatal("missing silence report")
	}
	now = now.Add(time.Second)
	if m.quietMS(now) != 0 {
		t.Fatal("gap counted as silence")
	}
	m.add(now, captureLevels{})
	m.add(now.Add(20*time.Millisecond), captureLevels{peak: 200})
	if m.longQuiet != 4000 || m.quietMS(now) != 0 {
		t.Fatal("silence reset")
	}
}
func TestBoundedPlaybackRecovery(t *testing.T) {
	t.Setenv("AIRSIM_PACER_TARGET", "2")
	p := newDownlinkPacer()
	send := func() { p.push(make([]byte, FrameBytes)); p.pop() }
	for i := 0; i < 5; i++ {
		send()
		p.pop()
		p.pop()
	}
	if p.target != 4 {
		t.Fatalf("target=%d", p.target)
	}
	for i := 0; i < 1000; i++ {
		send()
	}
	if p.target != 2 {
		t.Fatal("did not recover")
	}
	s := &uplinkStats{buffered: true, target: 2}
	now := time.Now()
	s.received(now)
	for i := 0; i < 2; i++ {
		now = now.Add(50 * time.Millisecond)
		s.received(now)
	}
	if s.target != 2 {
		t.Fatal("early change")
	}
	for i := 0; i < 20; i++ {
		now = now.Add(50 * time.Millisecond)
		s.received(now)
		if i == 0 && s.target != 3 {
			t.Fatal("late packets ignored")
		}
	}
	if s.target != 5 {
		t.Fatal("target cap")
	}
}
func TestObserverCannotReassignOldReport(t *testing.T) {
	old := observer.Load()
	defer observer.Store(old)
	id, saved := "first", ""
	SetReportObserver(func() string { return id }, func(key string, q QualityReport) { saved = key })
	if bindReport("other") != nil {
		t.Fatal("wrong web id")
	}
	report := bindReport(id)
	id = "second"
	report(QualityReport{Segments: 1})
	if saved != "first" {
		t.Fatal("misattributed audio session")
	}
}
