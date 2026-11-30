package cloudagent

import (
	"sync"
	"testing"
)

func TestDebugSinkReceivesEvents(t *testing.T) {
	var mu sync.Mutex
	var got []string
	SetDebugSink(func(category, direction, summary, payload string, fields map[string]string) {
		mu.Lock()
		got = append(got, category+"|"+direction+"|"+summary)
		mu.Unlock()
	})
	t.Cleanup(func() { SetDebugSink(nil) })

	d := &debugLog{}
	d.add("at", "tx", "AT+CPIN?", "OK", nil)

	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 {
		t.Fatalf("sink calls = %d, want 1", len(got))
	}
	if got[0] != "at|tx|AT+CPIN?" {
		t.Fatalf("sink event = %q", got[0])
	}
}

func TestDebugSinkNilIsSafe(t *testing.T) {
	SetDebugSink(nil)
	d := &debugLog{}
	d.add("system", "", "no sink", "", nil)
	if events, _, _ := d.snapshot(0, 10); len(events) != 1 {
		t.Fatalf("events = %d, want 1", len(events))
	}
}
