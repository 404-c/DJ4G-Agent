package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"airsim.local/dj4g/internal/gatewayd"
)

func newDebugTestServer() *server {
	return &server{hc: &hideck{}, book: &callBook{}}
}

func decodeDebug(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode: %v body=%s", err, rec.Body.String())
	}
	return payload
}

func TestHandleDebugSnapshotShape(t *testing.T) {
	resetAgentDebug()
	debugAdd("system", "", "agent initialized", "", map[string]string{"version": debugAgentVersion})
	s := newDebugTestServer()

	req := httptest.NewRequest(http.MethodGet, "/api/debug?after=0&limit=10", nil)
	rec := httptest.NewRecorder()
	s.handleDebug(rec, req)
	payload := decodeDebug(t, rec)

	for _, key := range []string{"debug", "agent", "at", "traffic", "modem", "calls", "sms", "voice", "events"} {
		if _, ok := payload[key]; !ok {
			t.Fatalf("missing %q in response: %s", key, rec.Body.String())
		}
	}
	events, ok := payload["events"].([]any)
	if !ok {
		t.Fatalf("events must be an array, got %T (%v)", payload["events"], payload["events"])
	}
	if len(events) != 1 {
		t.Fatalf("events = %d, want 1", len(events))
	}
	agent := payload["agent"].(map[string]any)
	if agent["version"] != gatewayd.BuildVersion()+"-qdc507+integrated" {
		t.Fatalf("agent.version = %v", agent["version"])
	}
	debug := payload["debug"].(map[string]any)
	if int(debug["latest_sequence"].(float64)) != 1 {
		t.Fatalf("latest_sequence = %v", debug["latest_sequence"])
	}
	at := payload["at"].(map[string]any)
	if at["device"] == "" {
		t.Fatalf("at.device empty")
	}
	voice := payload["voice"].(map[string]any)
	if voice["ready"] != true {
		t.Fatalf("voice.ready = %v", voice["ready"])
	}
}

func TestHandleDebugLimitAndAfter(t *testing.T) {
	resetAgentDebug()
	for i := 0; i < 3; i++ {
		debugAdd("system", "", "e", "", nil)
	}
	s := newDebugTestServer()

	req := httptest.NewRequest(http.MethodGet, "/api/debug?after=1&limit=1", nil)
	rec := httptest.NewRecorder()
	s.handleDebug(rec, req)
	payload := decodeDebug(t, rec)
	events := payload["events"].([]any)
	if len(events) != 1 {
		t.Fatalf("events = %d, want 1", len(events))
	}
	event := events[0].(map[string]any)
	if int(event["sequence"].(float64)) != 3 {
		t.Fatalf("sequence = %v, want 3", event["sequence"])
	}
}

func TestHandleDebugRejectsNonGet(t *testing.T) {
	s := newDebugTestServer()
	req := httptest.NewRequest(http.MethodPost, "/api/debug", nil)
	rec := httptest.NewRecorder()
	s.handleDebug(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d, want 405", rec.Code)
	}
}

func TestHandleDebugClear(t *testing.T) {
	resetAgentDebug()
	debugAdd("system", "", "before", "", nil)
	s := newDebugTestServer()

	req := httptest.NewRequest(http.MethodPost, "/api/debug/clear", nil)
	rec := httptest.NewRecorder()
	s.handleDebugClear(rec, req)
	payload := decodeDebug(t, rec)
	if payload["cleared"] != true {
		t.Fatalf("cleared = %v", payload["cleared"])
	}
	events, _, _ := agentDebug.snapshot(0, 10)
	if len(events) != 1 || events[0].Summary != "debug log cleared" {
		t.Fatalf("after clear events = %+v", events)
	}
	if events[0].Sequence <= 1 {
		t.Fatalf("sequence not monotonic after clear: %d", events[0].Sequence)
	}
}
