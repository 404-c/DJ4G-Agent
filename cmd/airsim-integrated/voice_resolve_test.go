package main

import (
	"encoding/base64"
	"testing"
)

// App 对“本机呈现”的来电会发 local:<base64(agent)>:<gen>:<uuid>，
// 设备端 resolve 必须能认出来（否则 409 → App 再上报 CallKit → error 2）。
func TestParseLocalPresentationCallID(t *testing.T) {
	agent := "mu300-kHoOhtmKQ3kifVRLt_WC3A"
	presentation := "local:" + base64.StdEncoding.EncodeToString([]byte(agent)) +
		":11:5B698EC1-0759-475C-B492-DBD39D56D333"
	got, ok := parseLocalPresentationCallID(presentation)
	if !ok || got != agent {
		t.Fatalf("parse local presentation id = %q, %v; want %q, true", got, ok, agent)
	}
	if _, ok := parseLocalPresentationCallID("mu300-at3-1796030621991-7"); ok {
		t.Fatal("device call id must not be parsed as local presentation id")
	}
	if _, ok := parseLocalPresentationCallID("local:!!!:11:uuid"); ok {
		t.Fatal("invalid base64 must be rejected")
	}
	if _, ok := parseLocalPresentationCallID("local::11:uuid"); ok {
		t.Fatal("empty agent must be rejected")
	}
}

func TestUniqueRingingIncomingID(t *testing.T) {
	book := &callBook{seen: map[string]*liveCall{}}
	s := &server{book: book}
	book.seen["mu300-at3"] = &liveCall{ID: "mu300-at3-100-1", Index: 3,
		Direction: "incoming", State: "ringing"}
	if id, ok := s.uniqueRingingIncomingID(); !ok || id != "mu300-at3-100-1" {
		t.Fatalf("unique ringing incoming = %q, %v", id, ok)
	}
	// 第二通同时响铃时不猜（避免把 A 的推送绑定到 B 的通话）。
	book.seen["mu300-at4"] = &liveCall{ID: "mu300-at4-101-2", Index: 4,
		Direction: "incoming", State: "incoming"}
	if id, ok := s.uniqueRingingIncomingID(); ok {
		t.Fatalf("two ringing calls must not be unique, got %q", id)
	}
	// 已接通的通话不算“响铃中来电”。
	book.seen["mu300-at3"].State = "active"
	book.seen["mu300-at4"].State = "active"
	if _, ok := s.uniqueRingingIncomingID(); ok {
		t.Fatal("active calls must not count as ringing incoming")
	}
}
