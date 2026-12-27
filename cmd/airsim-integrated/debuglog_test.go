package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func resetAgentDebug() {
	// 测试专用：换一个全新的缓冲，让 sequence 从 1 开始，断言不依赖同包
	// 其它测试是否已写入事件。
	agentDebug = &debugLog{}
}

func TestDebugLogSnapshotAfterAndLimit(t *testing.T) {
	resetAgentDebug()
	debugAdd("at", "response", "AT+CPIN?", "OK", map[string]string{"cmd": "AT+CPIN?"})
	debugAdd("voice", "event", "来电 +15550101", "", nil)
	debugAdd("sms", "event", "收到短信 +86****0000", "", nil)

	events, latest, stored := agentDebug.snapshot(0, 2)
	if latest != 3 {
		t.Fatalf("latest = %d, want 3", latest)
	}
	if stored <= 0 {
		t.Fatalf("stored bytes = %d, want > 0", stored)
	}
	if len(events) != 2 || events[0].Sequence != 2 || events[1].Sequence != 3 {
		t.Fatalf("limit snapshot = %+v, want sequences 2,3", events)
	}

	events, _, _ = agentDebug.snapshot(2, 10)
	if len(events) != 1 || events[0].Sequence != 3 {
		t.Fatalf("after=2 snapshot = %+v, want sequence 3", events)
	}

	events, _, _ = agentDebug.snapshot(3, 10)
	if events == nil {
		t.Fatal("empty snapshot must be an empty slice, not nil (App decodes [Event])")
	}
	if len(events) != 0 {
		t.Fatalf("after=latest snapshot = %+v, want empty", events)
	}
}

func TestDebugLogClearKeepsSequenceMonotonic(t *testing.T) {
	resetAgentDebug()
	debugAdd("system", "", "one", "", nil)
	debugAdd("system", "", "two", "", nil)
	agentDebug.clear()
	if _, latest, _ := agentDebug.snapshot(0, 10); latest != 2 {
		t.Fatalf("latest after clear = %d, want 2", latest)
	}
	debugAdd("system", "", "three", "", nil)
	events, latest, _ := agentDebug.snapshot(0, 10)
	if latest != 3 || len(events) != 1 || events[0].Summary != "three" {
		t.Fatalf("after clear add = %+v latest=%d, want single sequence 3", events, latest)
	}
}

func TestDebugLogBoundsEvents(t *testing.T) {
	resetAgentDebug()
	for i := 0; i < debugMaxEvents+25; i++ {
		debugAdd("system", "", "event", "", nil)
	}
	events, latest, _ := agentDebug.snapshot(0, debugMaxEvents+100)
	if len(events) != debugMaxEvents {
		t.Fatalf("len(events) = %d, want %d", len(events), debugMaxEvents)
	}
	if events[0].Sequence != uint64(26) || latest != uint64(debugMaxEvents+25) {
		t.Fatalf("first sequence = %d, latest = %d", events[0].Sequence, latest)
	}
}

func TestDebugLogTruncatesPayloadAndFields(t *testing.T) {
	resetAgentDebug()
	payload := strings.Repeat("长", debugMaxPayload)
	agentDebug.add("at", "error", "boom", payload, map[string]string{"cmd": "AT", "big": strings.Repeat("x", debugMaxFieldBytes+10)})
	events, _, _ := agentDebug.snapshot(0, 1)
	if len(events) != 1 {
		t.Fatalf("events = %d, want 1", len(events))
	}
	if len(events[0].Payload) > debugMaxPayload+32 {
		t.Fatalf("payload not truncated: %d bytes", len(events[0].Payload))
	}
	if !strings.Contains(events[0].Payload, "truncated") {
		t.Fatalf("payload missing truncation marker")
	}
	if len(events[0].Fields["big"]) > debugMaxFieldBytes+32 {
		t.Fatalf("field not truncated: %d bytes", len(events[0].Fields["big"]))
	}
}

func TestDebugAddThrottled(t *testing.T) {
	resetAgentDebug()
	key := t.Name()
	t.Cleanup(func() {
		debugThrottle.mu.Lock()
		delete(debugThrottle.last, key)
		debugThrottle.mu.Unlock()
	})
	for i := 0; i < 5; i++ {
		debugAddThrottled(key, time.Minute, "at", "error", "timeout", "", nil)
	}
	events, _, _ := agentDebug.snapshot(0, 10)
	if len(events) != 1 {
		t.Fatalf("throttled events = %d, want 1", len(events))
	}
}

func TestDebugHTTPMiddlewareLogsCommandsAndErrors(t *testing.T) {
	resetAgentDebug()
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/status" {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	handler := debugHTTPMiddleware(ok)

	do := func(method, path string) {
		req := httptest.NewRequest(method, path, nil)
		req.RemoteAddr = "192.168.31.50:1234"
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
	}

	do(http.MethodPost, "/api/calls/dial")
	do(http.MethodGet, "/api/events?after=1")
	do(http.MethodGet, "/api/status")
	do(http.MethodGet, "/api/debug")
	do(http.MethodGet, "/api/debug/clear")

	events, _, _ := agentDebug.snapshot(0, 10)
	if len(events) != 2 {
		t.Fatalf("events = %+v, want POST dial + GET status 500", events)
	}
	if events[0].Category != "vowlan" || !strings.Contains(events[0].Summary, "POST /api/calls/dial") {
		t.Fatalf("unexpected first event: %+v", events[0])
	}
	if events[1].Fields["status"] != "500" {
		t.Fatalf("error event status = %q, want 500", events[1].Fields["status"])
	}
}

func TestDebugHTTPMiddlewarePropagatesTraceID(t *testing.T) {
	resetAgentDebug()
	handler := debugHTTPMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest(http.MethodPost, "/api/sms/send", nil)
	req.Header.Set("X-AirSIM-Trace-ID", "trace-abc")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	events, _, _ := agentDebug.snapshot(0, 1)
	if len(events) != 1 || events[0].Fields["trace_id"] != "trace-abc" {
		t.Fatalf("trace id not recorded: %+v", events)
	}
}

func TestShouldLogATCommand(t *testing.T) {
	for _, cmd := range []string{"AT+CLCC", "AT+CSQ", "AT+CREG?", "AT+CMGL=4", "AT+CPIN?", "AT+CMGF=0", `AT+CPMS="SM","SM","SM"`} {
		if shouldLogATCommand(cmd) {
			t.Fatalf("%s should be filtered", cmd)
		}
	}
	for _, cmd := range []string{"ATD10086;", "AT+CMGS=\"...\"", "AT+CHUP", "AT+CNMI=2,1,0,0,0"} {
		if !shouldLogATCommand(cmd) {
			t.Fatalf("%s should be recorded", cmd)
		}
	}
}
