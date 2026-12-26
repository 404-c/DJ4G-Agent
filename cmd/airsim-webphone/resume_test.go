package main

import (
	"bytes"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestReconnectAuthenticatedCallOnly(t *testing.T) {
	d := fixture()
	p, u := setupWS(t, d)
	const id = "mu300-recover-1"
	d.set(call{id, "incoming", "incoming"})
	w := connectWS(t, p, u)
	w.WriteJSON(command{Action: "answer", ID: id})
	readEvent(t, w, "submitting")
	accepted := readEvent(t, w, "accepted")
	if !validOp.MatchString(accepted.Resume) {
		t.Fatal("no grant")
	}
	readEvent(t, w, "active")
	old := <-d.peers
	w.Close()
	defer old.Close()
	until := time.Now().Add(3 * time.Second)
	for p.busy.Load() && time.Now().Before(until) {
		time.Sleep(time.Millisecond)
	}
	if p.busy.Load() {
		t.Fatal("old media still busy")
	}
	cmd := command{Action: "resume", ID: id, Operation: accepted.Resume}
	deny := func(c command) {
		t.Helper()
		ws := connectWS(t, p, u)
		defer ws.Close()
		ws.WriteJSON(c)
		readEvent(t, ws, "error")
		for p.busy.Load() && time.Now().Before(until) {
			time.Sleep(time.Millisecond)
		}
	}
	fake := cmd
	fake.Operation = strings.Repeat("0", 32)
	deny(fake)
	d.set(call{"mu300-new", "active", "incoming"})
	deny(cmd)
	d.set(call{id, "held", "incoming"})
	deny(cmd)
	d.set(call{id, "active", "incoming"})
	d.mu.Lock()
	d.busy = true
	d.mu.Unlock()
	deny(cmd)
	d.mu.Lock()
	d.busy = false
	d.mu.Unlock()
	ws := connectWS(t, p, u)
	ws.WriteJSON(cmd)
	if readEvent(t, ws, "accepted").ID != id {
		t.Fatal("wrong call")
	}
	readEvent(t, ws, "active")
	peer := <-d.peers
	defer peer.Close()
	peer.SetDeadline(time.Now().Add(2 * time.Second))
	b := bytes.Repeat([]byte{5}, frameBytes)
	ws.WriteMessage(websocket.BinaryMessage, b)
	got := make([]byte, frameBytes)
	if _, err := io.ReadFull(peer, got); err != nil || !bytes.Equal(got, b) {
		t.Fatal("uplink lost")
	}
	if _, err := peer.Write(b); err != nil {
		t.Fatal("downlink write")
	}
	if k, m, e := ws.ReadMessage(); e != nil || k != websocket.BinaryMessage || !bytes.Equal(b, m) {
		t.Fatal("downlink lost")
	}
	if a, o := d.counts(); a != 1 || o != 2 {
		t.Fatal("unexpected signalling or audio", a, o)
	}
}
func TestResumeGrantBinding(t *testing.T) {
	g := resumeGrant{sid: "user", origin: "https://a.invalid", id: "mu300-sample", key: strings.Repeat("f", 32), expires: time.Now().Add(time.Second)}
	c := command{Action: "resume", ID: g.id, Operation: g.key}
	if !g.matches(c, g.sid, g.origin) || g.matches(c, "other", g.origin) || g.matches(c, g.sid, "other") {
		t.Fatal("wrong owner")
	}
	g.expires = time.Now().Add(-time.Second)
	if g.matches(c, g.sid, g.origin) {
		t.Fatal("expired")
	}
}
