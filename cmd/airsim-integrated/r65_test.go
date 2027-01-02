package main

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/iniwex5/quectel-qmi-go/pkg/qmi"
)

func TestR65OutgoingEnd(t *testing.T) {
	for _, tc := range []struct {
		name        string
		handle, dir uint8
		fast        bool
	}{
		{"no QMI", 0, 1, false}, {"foreign", 8, 1, false}, {"not MO", 7, 2, false}, {"matched", 7, 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := fakeVoice(t, "OK")
			b := s.book
			now := time.Now()
			b.update([]liveCall{{Index: 3, Direction: "outgoing", State: "ringing", StartedAt: now}})
			_, live, rev := b.snapshot()
			id := live[0].ID
			b.bindDial(id, 7)
			b.observeVoice(&qmi.VoiceAllCallInfo{Calls: []qmi.VoiceCallInfo{{ID: tc.handle, State: 9, Direction: qmi.VoiceCallDirection(tc.dir)}}})
			b.updateAt(nil, now)
			if _, l, r := b.snapshot(); len(l) != 1 || r != rev {
				t.Fatal("single missing snapshot ended call")
			}
			b.updateAt(nil, now.Add(500*time.Millisecond))
			if _, l, _ := b.snapshot(); (len(l) == 0) != tc.fast {
				t.Fatal("incorrect terminal indication binding")
			}
			b.updateAt(nil, now.Add(time.Second))
			b.updateAt(nil, now.Add(2*time.Second))
			h, l, r := b.snapshot()
			if len(l) != 0 || r != rev+1 || len(h) != 1 || h[0].ID != id || h[0].State != "ended" || h[0].ConnectedAt != nil || h[0].EndIssue != "" {
				t.Fatal("expected a single genuine unconnected end")
			}
			w := voiceRequest(s.handleControl("hangup"), `{"call_id":"`+id+`"}`)
			if w.Code != 200 || !strings.Contains(w.Body.String(), "already_ended") {
				t.Fatal("late local end was not idempotent", w.Code)
			}
		})
	}
}

func TestR65EmptyStreak(t *testing.T) {
	s := fakeVoice(t, "ERROR")
	b := s.book
	now := time.Now()
	out := []liveCall{{Direction: "outgoing", Index: 3, State: "dialing", StartedAt: now}}
	b.update(out)
	_, live, rev := b.snapshot()
	for _, reset := range []string{"invalid", "present"} {
		b.updateAt(nil, now)
		b.updateAt(nil, now.Add(500*time.Millisecond))
		if reset == "invalid" {
			s.refreshCalls(true)
		} else {
			b.update(out)
		}
		now = now.Add(2 * time.Second)
		b.updateAt(nil, now)
		b.updateAt(nil, now.Add(600*time.Millisecond))
		if _, l, r := b.snapshot(); len(l) != 1 || l[0].ID != live[0].ID || r != rev {
			t.Fatal("lost call after", reset)
		}
		b.update(out)
	}
	out[0].State = "active"
	b.update(out)
	b.updateAt(nil, now)
	b.updateAt(nil, now.Add(500*time.Millisecond))
	b.updateAt(nil, now.Add(2*time.Second))
	if _, l, _ := b.snapshot(); len(l) != 1 || l[0].ConnectedAt.IsZero() {
		t.Fatal("accelerated established call")
	}
	b.updateAt(nil, now.Add(4*time.Second))
	if h, l, _ := b.snapshot(); len(l) != 0 || h[0].ConnectedAt == nil {
		t.Fatal("established end changed")
	}
}

func TestR65AppAlerting(t *testing.T) {
	s := fakeVoice(t, "+CLCC: 3,0,3,0,0\r\nOK")
	for _, app := range []bool{false, true, false} {
		req := httptest.NewRequest("GET", "/api/calls/status", nil)
		want := "ringing"
		if app {
			req.Header.Set("X-AirSIM-Internal-Call-Owner", "wlan:fixture")
			want = "alerting"
		}
		w := httptest.NewRecorder()
		s.handleCallsStatus(w, req)
		var v struct {
			Active         callRecord
			History, Calls []callRecord
		}
		if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil || v.Active.State != want || len(v.History) != 1 || v.History[0].State != want || len(v.Calls) != 1 || v.Calls[0].State != want {
			t.Fatal("status mismatch", want, w.Body.String())
		}
	}
}
