package main

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestScannedSMSAndLiveArrival(t *testing.T) {
	s := newSMSStore(filepath.Join(t.TempDir(), "sms.json"))
	now := time.Now().Truncate(time.Millisecond)
	old := now.Add(-16 * time.Minute)
	for _, tc := range []struct {
		body        string
		scan        bool
		stamp, want time.Time
	}{
		{"old", true, old, old}, {"live", false, old, now}, {"boundary", true, now.Add(-15 * time.Minute), now}, {"future", true, now.Add(time.Minute), now},
	} {
		m, err := s.receiveFrom("sim", "fixture", tc.body, tc.stamp, concatInfo{}, now, tc.scan)
		if err != nil || m == nil || phoneSMS(m).Received != tc.want.UnixMilli() || (m.Push != nil && m.Push.State == "history") != (tc.want == old) {
			t.Fatalf("%s: arrival mismatch (%v)", tc.body, err)
		}
	}
}

func TestReceiptSurvivesJournalAndRestart(t *testing.T) {
	s := newSMSStore(filepath.Join(t.TempDir(), "sms.json"))
	reload := func() {
		s = newSMSStore(s.path)
		if err := s.load(); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	a := concatInfo{IsConcat: true, Ref: 5, Bits: 8, Total: 2, Seq: 1}
	b := a
	b.Seq = 2
	if m, e := s.receive("sim", "fixture", "one", now, a, now); e != nil || m != nil {
		t.Fatal(e)
	}
	if e := s.recordSlot(partKey("sim", "fixture", "one", now, a), "released"); e != nil {
		t.Fatal(e)
	}
	reload()
	m, e := s.receive("sim", "fixture", "two", now, b, now)
	if e != nil || m == nil || len(m.Slots) != 2 || m.Slots.summary() != "unknown" {
		t.Fatal("bad assembled receipt", e)
	}
	for _, state := range []string{"deferred", "released"} {
		if e := s.recordSlot(partKey("sim", "fixture", "two", now, b), state); e != nil {
			t.Fatal(e)
		}
		reload()
		if got := s.webMessage(m.webID()).Slots.summary(); got != state {
			t.Fatal(got)
		}
	}
}
func TestMissingKeysBlockWithoutLeakingReasonDetails(t *testing.T) {
	dir := t.TempDir()
	s := newSMSStore(filepath.Join(dir, "sms.json"))
	s.pushDir = dir
	reg := smsPushRegistration{CloudEnabled: true, DeviceID: "iphone-test", DeviceSecret: "synthetic-secret", AgentID: "device-test", RelayURL: "https://relay.invalid", AlertToken: "test-token"}
	if err := savePrivateJSON(filepath.Join(dir, "push.json"), reg); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sms-provisioned"), []byte("1"), 0600); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	m, e := s.receive("sim", "fixture", "text", now, concatInfo{}, now)
	if e != nil || m.Push == nil || m.Push.State != "blocked" {
		t.Fatal("no key should block notification", e)
	}
	r := httptest.NewRecorder()
	s.listWeb(r, httptest.NewRequest("GET", "/", nil))
	body := r.Body.String()
	if !strings.Contains(body, `"issue":"key"`) || strings.Contains(body, "secret") || strings.Contains(body, dir) || strings.Contains(body, "test-token") {
		t.Fatal("bad issue or leaked details")
	}
}
