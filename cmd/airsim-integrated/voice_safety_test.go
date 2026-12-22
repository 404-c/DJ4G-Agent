package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const fixtureActive = "+CLCC: 3,0,0,0,0,\"5550101\",129\r\nOK"

func TestVoiceSnapshotValidation(t *testing.T) {
	for _, raw := range []string{"", "NO CARRIER", "ERROR", "+CLCC: 3,0,0,0,0", "+CLCC: 1,0,7,0,0\nOK", "+CLCC: 2,0,0,\nOK", "+CLCC: 2,0,0,0,0\n+CLCC: 2,0,0,0,0\nOK", "+CLCC: 1,0,2,0,0,\"123\nOK", "ERROR\nOK"} {
		if _, err := parseCLCC(raw); err == nil {
			t.Fatalf("accepted invalid snapshot %q", raw)
		}
	}
	raw := "AT+CLCC\r\n+CLCC: 3, 0, 0, 0, 0, \"5550101\",129\n+CLCC: 4,1,5,0,0,\"5550101\",129\nRING\n+CLCC: 5,1,4,0,0\n+CLCC: 6,1,0,1,0\nOK\n"
	got, err := parseCLCC(raw)
	if err != nil || len(got) != 3 || got[1].State != "waiting" || got[2].State != "incoming" {
		t.Fatalf("parsed %+v, %v", got, err)
	}
}

func voiceRequest(h http.HandlerFunc, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h(w, httptest.NewRequest("POST", "/", strings.NewReader(body)))
	return w
}

func fakeVoice(t *testing.T, raw string) *server {
	t.Helper()
	t.Cleanup(func() { callActiveFlag.Store(false) })
	return &server{book: &callBook{}, voiceAT: func(cmd string, _ int) (string, error) {
		if cmd != "AT+CLCC" {
			t.Fatalf("unexpected write %s", cmd)
		}
		return raw, nil
	}}
}

func TestNoControlOnStaleIDOrInvalidSnapshot(t *testing.T) {
	for _, raw := range []string{fixtureActive, "+CLCC: 3,0,2,0,0\nOK", "NO CARRIER"} {
		s := fakeVoice(t, raw)
		for _, action := range []string{"answer", "hangup", "reject"} {
			w := voiceRequest(s.handleControl(action), `{"call_id":"mu300-at3-1-1"}`)
			if w.Code != 409 {
				t.Fatalf("%s status=%d", action, w.Code)
			}
		}
		w := voiceRequest(s.handleDial, `{"number":"5550102"}`)
		if !strings.Contains(w.Body.String(), "error") {
			t.Fatal("unsafe dial")
		}
	}
}
func TestVoiceLifetimeAndPollGap(t *testing.T) {
	s := fakeVoice(t, fixtureActive)
	s.refreshCalls(true)
	_, start, _ := s.book.snapshot()
	s.book.missAt["mu300-at3"] = time.Now().Add(-time.Minute)
	s.voiceAT = func(string, int) (string, error) { return "", errors.New("timeout") }
	if _, _, ok := s.refreshCalls(true); ok || len(s.book.missAt) != 0 {
		t.Fatal("unknown poll must reset missing interval")
	}
	s.book.update(nil)
	_, live, _ := s.book.snapshot()
	if len(live) != 1 || live[0].ID != start[0].ID {
		t.Fatal("lost active call on transient error")
	}
	next, _ := parseCLCC("+CLCC: 3,0,2,0,0,\"5550102\",129\nOK")
	s.book.update(next)
	_, live, _ = s.book.snapshot()
	if len(live) != 1 || live[0].ID == start[0].ID {
		t.Fatal("reused call id")
	}
	s.book.forceEndTarget(start[0].ID)
	if len(s.book.seen) != 1 {
		t.Fatal("stale end receipt removed new call")
	}
}

func TestTargetedReleaseConfirmedByModem(t *testing.T) {
	s := fakeVoice(t, strings.Replace(fixtureActive, "OK", "+CLCC: 4,1,0,0,0,\"5550101\",129\nOK", 1))
	s.refreshCalls(true)
	_, live, _ := s.book.snapshot()
	writes := 0
	old := s.voiceAT
	s.voiceAT = func(cmd string, n int) (string, error) {
		if cmd == "AT+CHLD=14" {
			writes++
			return "OK", nil
		}
		if writes > 0 && cmd == "AT+CLCC" {
			return fixtureActive, nil
		}
		return old(cmd, n)
	}
	w := voiceRequest(s.handleControl("hangup"), `{"call_id":"`+live[1].ID+`"}`)
	_, remain, _ := s.book.snapshot()
	if w.Code != 200 || writes != 1 || len(remain) != 1 || remain[0].ID != live[0].ID {
		t.Fatalf("release %s, %d, %+v", w.Body, writes, remain)
	}
}
func TestUnconfirmedReleaseNeverClearsBook(t *testing.T) {
	s := fakeVoice(t, fixtureActive)
	s.refreshCalls(true)
	_, live, _ := s.book.snapshot()
	writes := 0
	old := s.voiceAT
	s.voiceAT = func(cmd string, n int) (string, error) {
		if cmd == "ATH" {
			writes++
			return "OK", nil
		}
		if writes > 0 && cmd == "AT+CLCC" {
			return "ERROR", nil
		}
		return old(cmd, n)
	}
	w := voiceRequest(s.handleControl("hangup"), `{"call_id":"`+live[0].ID+`"}`)
	if w.Code != 409 || writes != 1 || len(s.book.seen) != 1 {
		t.Fatal("unconfirmed hangup reported success")
	}
}
func TestInvalidKeyAndDuplicateDial(t *testing.T) {
	s := fakeVoice(t, "OK")
	for _, digit := range []string{"", "12", "a", "-", "1,3"} {
		if w := voiceRequest(s.handleDTMF, `{"digit":"`+digit+`"}`); w.Code != 400 {
			t.Fatal("invalid key")
		}
	}
	rememberOperation("fixture-uncertain", "", false)
	w := voiceRequest(s.handleDial, `{"number":"5550102","operation_id":"fixture-uncertain"}`)
	if !strings.Contains(w.Body.String(), "未重复拨号") {
		t.Fatal(w.Body)
	}
}

func TestMediaSessionIdentity(t *testing.T) {
	c := creds{CallID: "mu300-at3-22-1", CallUUID: "abc"}
	for _, id := range []string{"", c.CallID, "outgoing-abc"} {
		if sessionControlID(c, id, "abc") != c.CallID {
			t.Fatal("session binding failed")
		}
	}
	if sessionControlID(c, "", "other") != "" || sessionControlID(c, "mu300-at3-21-1", "abc") != "" {
		t.Fatal("foreign call allowed")
	}
}

func TestRelayRequiresConfirmedResponse(t *testing.T) {
	for _, tc := range []struct {
		code        int
		body, field string
		ok          bool
	}{
		{200, `{"sent":true,"segments":2}`, "sent", true}, {502, `{"sent":true}`, "sent", false},
		{200, `{"error":"failed"}`, "sent", false}, {200, `{"sent":false}`, "sent", false},
		{200, `{"dialing":true}`, "dialing", false}, {200, `{"dialing":true,"call_id":"abc"}`, "dialing", true},
		{200, "", "ok", false}, {200, "null", "ok", false}, {200, `{"ok":true}`, "ok", true},
	} {
		if _, err := localReceipt(tc.code, []byte(tc.body), tc.field); (err == nil) != tc.ok {
			t.Fatalf("unexpected result %+v %v", tc, err)
		}
	}
}

func TestMaintenanceRefusesBusyOrUnknown(t *testing.T) {
	for _, tc := range []struct {
		raw  string
		want int
	}{{"OK", 204}, {fixtureActive, 409}, {"NO CARRIER", 409}, {"+CLCC: 5,1,5,0,0\nOK", 409}} {
		s := fakeVoice(t, tc.raw)
		check := func(code int) {
			w := httptest.NewRecorder()
			s.maintenanceIdle(w, httptest.NewRequest("GET", "/maintenance/idle", nil))
			if w.Code != code || w.Body.Len() != 0 {
				t.Errorf("idle: %d, want %d", w.Code, code)
			}
		}
		check(tc.want)
		s.controlMu.Lock()
		check(409)
		s.controlMu.Unlock()
		smsSubmitMu.Lock()
		check(409)
		smsSubmitMu.Unlock()
	}
}

func TestCMGSRequiresSubmissionReference(t *testing.T) {
	for _, raw := range []string{"OK", "ERROR", "+CMGS: 1\nERROR", "+CMGS: -1\nOK", "+CMGS: 1\nNO CARRIER", "+CMS ERROR: 304"} {
		if confirmedSMSSubmit(raw) {
			t.Fatalf("false SMS success %s", raw)
		}
	}
	for _, raw := range []string{"+CMGS: 0\nOK", "+CMGS: 255,00\r\nOK\r\n"} {
		if !confirmedSMSSubmit(raw) {
			t.Fatalf("false rejection %s", raw)
		}
	}
}

func TestSMSCenterAndDestination(t *testing.T) {
	for in, want := range map[string]string{
		"+CSCA: \"+5550101\",145\nOK":  "+5550101",
		"+CSCA: \"5550101\",145\r\nOK": "+5550101",
		"+CSCA: \"5550101\",129\nOK":   "5550101",
		"+CSCA: \"12x\",145\nOK":       "",
		"ERROR":                        "",
	} {
		if got := parseSMSC(in); got != want {
			t.Errorf("got %q want %q", got, want)
		}
	}
	for _, n := range []string{"555#0101", "555+0101", "*555"} {
		if _, err := encodeSMSSubmit(n, "fixture"); err == nil {
			t.Errorf("accepted invalid address %q", n)
		}
	}
}
