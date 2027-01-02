package main

import (
	"airsim.local/dj4g/internal/audio"
	"bytes"
	"github.com/iniwex5/quectel-qmi-go/pkg/qmi"
	"testing"
	"time"
)

func TestR64LineAndWidget(t *testing.T) {
	old := currentCard.Load()
	defer currentCard.Store(old)
	last := widgetSignal.Load()
	defer widgetSignal.Store(last)
	now := time.Now()
	currentCard.Store(&simScopeCache{"A", now})
	line := lineFor("A")
	payload := map[string]any{"sim_slots": []any{line.slot()}}
	rememberSignal("A", -85, now)
	attachSignal(payload, "A", now)
	if payload["signal_level"] != 3 {
		t.Fatal("no signal")
	}
	delete(payload, "signal_level")
	attachSignal(payload, "A", now.Add(61*time.Second))
	if payload["signal_level"] != nil {
		t.Fatal("expired signal")
	}
	line.SubID = 0
	m := &smsMessage{Line: &line}
	if phoneSMS(m).SimSubID == 0 || phoneSMS(&smsMessage{}).SimSlot != "" {
		t.Fatal("legacy metadata")
	}
	currentCard.Store(&simScopeCache{"B", now})
	attachSignal(payload, "A", now)
	if payload["signal_level"] != nil || phoneSMS(m).SimSubID != 0 {
		t.Fatal("wrong SIM")
	}
}
func TestR64EndReason(t *testing.T) {
	c := &liveCall{ID: "call", Direction: "outgoing"}
	b := callBook{seen: map[string]*liveCall{"slot": c}}
	b.bindDial("call", 7)
	info := &qmi.VoiceAllCallInfo{Calls: []qmi.VoiceCallInfo{{ID: 6, State: 9, Direction: 1}}, EndReasons: []qmi.VoiceCallEndReason{{CallID: 7, Reason: 157}}}
	b.observeVoice(info)
	if c.endIssue != "" {
		t.Fatal("wrong handle")
	}
	info.Calls[0].ID = 7
	b.observeVoice(info)
	if c.endIssue != "resources" || carrierIssue(0) != "" || carrierIssue(146) != "busy" {
		t.Fatal("reason mapping")
	}
}
func TestR64StallAlignment(t *testing.T) {
	now := time.Now()
	f := newCloudFrames()
	f.pushAt([]byte{99}, now)
	frame := bytes.Repeat([]byte{11, 22}, audio.FrameBytes/2)
	if f.pushAt(append([]byte{99}, frame...), now.Add(time.Second)) != 1 || !bytes.Equal(<-f.frames, frame) || f.dropped.Load() != 1 {
		t.Fatal("stale fragment")
	}
}
func TestR64RelayBinding(t *testing.T) {
	src := []byte(`{"relay_mode":"private_v1","cloud_enabled":true,"relay_url":"https://new.example","device_id":"new","device_secret":"new-secret"}`)
	if relayForRegistration(src, "new", "new-secret") != "https://new.example" || relayForRegistration(src, "new", "old-secret") != "" || relayForRegistration(src, "old", "new-secret") != "" || relayForRegistration(bytes.Replace(src, []byte("true"), []byte("false"), 1), "new", "new-secret") != "" {
		t.Fatal("mixed profiles")
	}
}
