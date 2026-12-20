package main

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
)

func TestRestoredMessageAckAndDelete(t *testing.T) {
	var msgs map[string]*smsMessage
	if err := json.Unmarshal([]byte(`{"old":{"id":7},"new":{"id":8}}`), &msgs); err != nil {
		t.Fatal(err)
	}
	s := &store{msgs: msgs}
	if !s.acknowledge(7) || !s.acknowledge(7) || s.acknowledge(99) || len(s.list()) != 2 {
		t.Fatal("ack must be idempotent and local")
	}
	if !s.removeLocal(7) || s.removeLocal(7) || s.acknowledge(7) || !s.acknowledge(8) {
		t.Fatal("wrong deletion")
	}
}

func TestScanBothStores(t *testing.T) {
	var h smsScan
	for _, failed := range []string{"ME", "SM", "", "ME", ""} {
		var order string
		h.scan(func(memory string) bool { order += memory; return memory != failed })
		msg, last := h.status()
		if order != "MESM" || (msg != "") != (failed != "") {
			t.Fatal(order, msg)
		}
		if failed == "" && last == 0 {
			t.Fatal("missing timestamp")
		}
		if last > 0 {
			h.scan(func(string) bool { return false })
			if msg2, after := h.status(); msg2 == "" || after != last {
				t.Fatal("failed scan changed timestamp")
			}
		}
	}
}

func TestSMSStatusCountsMessages(t *testing.T) {
	prev := db
	defer func() { db = prev }()
	db = &store{msgs: map[string]*smsMessage{"a": {ID: 1, Peer: "same"}, "b": {ID: 2, Peer: "same"}}}
	w := httptest.NewRecorder()
	new(server).handleSMSStatus(w, httptest.NewRequest("GET", "/api/sms/status", nil))
	var got struct {
		Count   int
		Backend struct {
			Source string
			Last   *int64 `json:"last_success_at"`
		}
	}
	if json.Unmarshal(w.Body.Bytes(), &got) != nil || got.Count != 2 || got.Backend.Source != "native" || got.Backend.Last == nil {
		t.Fatal("bad status")
	}
}
