package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"net"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

const frameBytes = 320 // 160 signed 16-bit little-endian samples, mono, 20 ms

type event struct {
	State  string `json:"state"`
	ID     string `json:"call_id,omitempty"`
	Code   string `json:"code,omitempty"`
	Resume string `json:"resume_id,omitempty"`
}

func send(ws *websocket.Conn, state, id, code string) bool {
	ws.SetWriteDeadline(time.Now().Add(2 * time.Second))
	return ws.WriteJSON(event{State: state, ID: id, Code: code}) == nil
}

// A resume grant lives only in this process and the original browser tab.
// It cannot answer or dial, and expires even if the browser never comes back.
type resumeGrant struct {
	key, id, dir, sid, origin string
	expires                   time.Time
}

func (g resumeGrant) matches(cmd command, sid, origin string) bool {
	return cmd.Action == "resume" && cmd.Operation != "" && cmd.Operation == g.key &&
		cmd.ID == g.id && sid == g.sid && origin == g.origin && time.Now().Before(g.expires)
}

func (p *phone) session(parent context.Context, ws *websocket.Conn, sid, origin string) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	ws.SetReadLimit(1024)
	ws.SetReadDeadline(time.Now().Add(8 * time.Second))
	if !send(ws, "ready", "", "") {
		return
	}
	kind, data, err := ws.ReadMessage()
	if err != nil || kind != websocket.TextMessage {
		return
	}
	cmd, ok := decode(data)
	if !ok {
		send(ws, "error", "", "invalid")
		return
	}
	if !p.busy.CompareAndSwap(false, true) {
		send(ws, "error", "", "busy")
		return
	}
	defer p.busy.Store(false)

	// One command per authenticated socket. A disconnect cancels pending I/O,
	// never replays a command or implicitly hangs up the user's call.
	var live atomic.Bool
	// Match the browser send budget. Forward immediately, but tolerate a
	// batch of six 20 ms frames if the PCM writer is briefly descheduled.
	frames := make(chan []byte, 6)
	ws.SetReadDeadline(time.Now().Add(15 * time.Second))
	ws.SetPongHandler(func(string) error { return ws.SetReadDeadline(time.Now().Add(15 * time.Second)) })
	go func() {
		defer cancel()
		for {
			k, b, e := ws.ReadMessage()
			if e != nil || k != websocket.BinaryMessage || len(b) != frameBytes || !live.Load() {
				return
			}
			select {
			case frames <- b:
			default:
				select {
				case <-frames:
				default:
				}
				select {
				case frames <- b:
				default:
				}
			}
		}
	}()
	go func() {
		tick := time.NewTicker(5 * time.Second)
		defer tick.Stop()
		for i := 1; ; i++ {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			if (i%2 == 0 && !p.auth(ctx, sid)) || ws.WriteControl(websocket.PingMessage, nil, time.Now().Add(2*time.Second)) != nil {
				cancel()
				return
			}
		}
	}()
	if !p.auth(ctx, sid) {
		send(ws, "error", "", "stale")
		return
	}
	reconnect := cmd.Action == "resume"
	if reconnect && !p.resume.matches(cmd, sid, origin) {
		send(ws, "error", "", "stale")
		return
	}
	before, e := p.device.snapshot(ctx)
	if e != nil || (reconnect && (before.ID != cmd.ID || before.State != "active" || before.Direction != p.resume.dir)) ||
		(cmd.Action == "answer" && (before.ID != cmd.ID || !before.ringing())) ||
		(cmd.Action == "dial" && before.ID != "") {
		send(ws, "error", "", "stale")
		return
	}
	if !p.device.free(ctx) {
		send(ws, "error", "", "busy")
		return
	}
	grant := p.resume
	if !reconnect {
		p.resume = resumeGrant{}
		if ctx.Err() != nil || !send(ws, "submitting", "", "") {
			return
		}
		id, reason := p.device.start(ctx, cmd)
		if reason != "" {
			send(ws, "error", "", reason)
			return
		}
		dir := "outgoing"
		if cmd.Action == "answer" {
			dir = "incoming"
		}
		var nonce [16]byte
		rand.Read(nonce[:])
		grant = resumeGrant{key: hex.EncodeToString(nonce[:]), id: id, dir: dir, sid: sid, origin: origin}
	}
	id, dir := grant.id, grant.dir
	ws.SetWriteDeadline(time.Now().Add(2 * time.Second))
	if ws.WriteJSON(event{State: "accepted", ID: id, Resume: grant.key}) != nil {
		return
	}
	matches := func(c call) bool {
		return c.matches(id, dir) && (!reconnect || (c.State == "active" && time.Now().Before(grant.expires)))
	}
	check := func() (call, error) { return p.device.snapshot(ctx) }
	state, e := check()
	if e != nil || !matches(state) || !p.device.free(ctx) {
		send(ws, "error", id, "media")
		return
	}

	// Do not let a delayed PCM handshake attach to the next call.
	untilReady, stopCheck := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(450 * time.Millisecond)
		defer t.Stop()
		for {
			select {
			case <-untilReady.Done():
				return
			case <-t.C:
			}
			c, err := p.device.snapshot(untilReady)
			if untilReady.Err() != nil {
				return
			}
			if err != nil || !matches(c) {
				cancel()
				return
			}
		}
	}()
	pcm, err := p.device.open(ctx, id)
	stopCheck()
	<-done
	if err != nil {
		send(ws, "error", id, "media")
		return
	}
	defer pcm.Close()
	state, e = check()
	if e != nil || ctx.Err() != nil || !matches(state) || !p.auth(ctx, sid) {
		send(ws, "error", id, "media")
		return
	}
	p.resume = resumeGrant{}
	p.bridge(ctx, ws, pcm, id, dir, state, &live, frames)
	if live.Load() {
		grant.expires = time.Now().Add(24 * time.Second)
		p.resume = grant
	}
}

// Only the writer loop touches normal WebSocket writes. The reader splits
// byte-stream fragments into exact PCM frames. A slow tab cannot build a
// backlog of stale speech. Only the integrated gateway owns recording files.
func (p *phone) bridge(parent context.Context, ws *websocket.Conn, pcm net.Conn, id, dir string, initial call, live *atomic.Bool, up <-chan []byte) {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	down := make(chan []byte, 4)
	states := make(chan call, 1)
	live.Store(initial.State == "active")
	go func() {
		defer cancel()
		for {
			b := make([]byte, frameBytes)
			// A network may supply no early audio while the other phone
			// rings. The identity watcher still terminates abandoned calls.
			if live.Load() {
				pcm.SetReadDeadline(time.Now().Add(8 * time.Second))
			}
			if _, e := io.ReadFull(pcm, b); e != nil {
				return
			}
			select {
			case down <- b:
			case <-ctx.Done():
				return
			default:
				select {
				case <-down:
				default:
				}
				select {
				case down <- b:
				default:
				}
			}
		}
	}()
	go func() {
		tick := time.NewTicker(20 * time.Millisecond)
		defer tick.Stop()
		defer cancel()
		silence := make([]byte, frameBytes)
		for {
			var b []byte
			select {
			case <-ctx.Done():
				return
			case b = <-up:
				if !live.Load() {
					continue
				}
			case <-tick.C:
				if live.Load() {
					continue
				}
				b = silence // ringing only: no microphone data before remote answer
			}
			pcm.SetWriteDeadline(time.Now().Add(time.Second))
			if n, err := pcm.Write(b); err != nil || n != frameBytes {
				return
			}
		}
	}()
	go func() {
		tick := time.NewTicker(450 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			c, e := p.device.snapshot(ctx)
			if e != nil {
				c = call{State: "unknown"}
			}
			select {
			case states <- c:
			case <-ctx.Done():
				return
			}
			if !c.matches(id, dir) {
				return
			}
		}
	}()
	if !send(ws, initial.State, id, "") {
		return
	}
	for {
		select {
		case <-ctx.Done():
			return
		case c := <-states:
			if !c.matches(id, dir) || live.Load() && c.State != "active" {
				live.Store(false)
				if c.ID == "" && c.State == "" {
					send(ws, "ended", id, "")
				} else {
					send(ws, "error", id, "changed")
				}
				return
			}
			if c.State != initial.State {
				initial = c
				live.Store(c.State == "active")
				if live.Load() {
					pcm.SetReadDeadline(time.Now().Add(8 * time.Second))
				}
				if !send(ws, c.State, id, "") {
					return
				}
			}
		case b := <-down:
			ws.SetWriteDeadline(time.Now().Add(time.Second))
			if ws.WriteMessage(websocket.BinaryMessage, b) != nil {
				return
			}
		}
	}
}
