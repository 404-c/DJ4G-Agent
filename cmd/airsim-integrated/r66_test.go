package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestR66OneBlockedReadAndRecovery(t *testing.T) {
	var p statusProbe[int]
	var count atomic.Int32
	release := make(chan struct{})
	f := func() int { count.Add(1); <-release; return 1 }
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, ok := p.read(ctx, time.Second, f); ok || count.Load() != 0 {
		t.Fatal("started cancelled read")
	}
	var wg sync.WaitGroup
	for range 32 {
		wg.Go(func() {
			if _, ok := p.read(context.Background(), 30*time.Millisecond, f); ok {
				t.Error("read unexpectedly succeeded")
			}
		})
	}
	wg.Wait()
	p.mu.Lock()
	pending := p.pending
	p.mu.Unlock()
	close(release)
	if pending == nil {
		t.Fatal("lost slow query")
	}
	<-pending.done
	if count.Load() != 1 {
		t.Fatal("queued duplicate queries", count.Load())
	}
	if got, ok := p.read(context.Background(), time.Second, func() int { return 2 }); !ok || got != 2 {
		t.Fatal("reused stale result")
	}
}

func TestR66BlockedCallNotIdle(t *testing.T) {
	s := fakeVoice(t, "OK")
	started, release := make(chan struct{}), make(chan struct{})
	s.voiceAT = func(string, int) (string, error) { close(started); <-release; return "OK", nil }
	done := make(chan map[string]any, 1)
	go func() { done <- s.clientCallStatus(httptest.NewRequest("GET", "/api/calls/status", nil)) }()
	<-started
	select {
	case status := <-done:
		if status["last_poll_error"] == "" {
			t.Error("unknown treated as idle")
		}
	case <-time.After(1800 * time.Millisecond):
		t.Error("call status blocked")
	}
	if healthIdentity()["ok"] != true {
		t.Error("health blocked on modem")
	}
	s.callProbe.mu.Lock()
	pending := s.callProbe.pending
	s.callProbe.mu.Unlock()
	close(release)
	if pending == nil {
		t.Fatal("probe not shared")
	}
	<-pending.done
	if s.clientCallStatus(httptest.NewRequest("GET", "/", nil))["last_poll_error"] != "" {
		t.Fatal("call poll did not recover")
	}
}

func TestR66WriteDeadlineReusable(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	m := serialModem{f: w}
	n, err := m.writeAT(make([]byte, 4<<20), 50*time.Millisecond)
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatal(n, err)
	}
	buf := make([]byte, 8192)
	for n > 0 {
		got, err := r.Read(buf)
		if err != nil {
			t.Fatal(err)
		}
		n -= got
	}
	if n, err = m.writeAT([]byte("AT\r"), time.Second); n != 3 || err != nil {
		t.Fatal("write did not recover", err)
	}
}

func TestR66CardHealthAndUnavailable(t *testing.T) {
	card, meta := currentCard.Load(), observedSMSLine.Load()
	defer func() { currentCard.Store(card); observedSMSLine.Store(meta) }()
	owner := rememberCard("test-card-a")
	observeLine(owner, "5550101", "mock")
	if healthIdentity()["phone_number"] != "5550101" {
		t.Fatal("current slot missing")
	}
	rememberCard("test-card-b")
	if healthIdentity()["phone_number"] != "" {
		t.Fatal("exposed old card")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	w := httptest.NewRecorder()
	(&server{}).handleSIMStatus(w, httptest.NewRequest(http.MethodGet, "/api/status", nil).WithContext(ctx))
	if w.Code != http.StatusGatewayTimeout {
		t.Fatal("unavailable SIM reported as valid")
	}
	for raw, want := range map[string]string{"+CREG: 2,1": "registered", "+CREG: 0,5": "registered", "+CREG: 0,3": "denied", "+CREG: 1,0": "unregistered", "+CREG: 1,2": "searching", "ERROR": ""} {
		if _, state, _ := parseCREGStatus(raw); state != want {
			t.Fatal(state, want)
		}
	}
}
