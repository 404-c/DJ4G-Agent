package main

import (
	"context"
	"log"
	"net/http"
	"sync"
	"sync/atomic"
	"time"
)

// A slow serial transaction can outlive its HTTP request. Only share work
// while it is in flight. Never replay a completed result to a later request.
// Control, maintenance and SMS commands must always do their own fresh checks.
type statusProbe[T any] struct {
	mu       sync.Mutex
	timeouts atomic.Uint64
	pending  *probeResult[T]
}
type probeResult[T any] struct {
	done  chan struct{}
	value T
	valid bool
}

func (p *statusProbe[T]) read(ctx context.Context, limit time.Duration, read func() T) (T, bool) {
	var zero T
	if ctx.Err() != nil {
		return zero, false
	}
	p.mu.Lock()
	v := p.pending
	if v == nil {
		v = &probeResult[T]{done: make(chan struct{})}
		p.pending = v
		go func() {
			// This worker runs outside net/http's panic recovery.
			defer func() {
				if recover() != nil {
					log.Print("status probe failed; retry on next request")
				}
				p.mu.Lock()
				p.pending = nil
				close(v.done)
				p.mu.Unlock()
			}()
			v.value = read()
			v.valid = true
		}()
	}
	p.mu.Unlock()
	timer := time.NewTimer(limit)
	defer timer.Stop()
	select {
	case <-v.done:
		return v.value, v.valid
	case <-ctx.Done():
		return zero, false
	case <-timer.C:
		p.timeouts.Add(1)
		return zero, false
	}
}

// Health must work even while the modem is busy. Use the last observed
// identity only when it is still scoped to the current card.
func healthIdentity() map[string]any {
	out := baseIdentity()
	out["transport"] = "vowlan"
	if owner := currentOwner(); owner != "" {
		line := lineSnapshot(owner)
		if currentOwner() == owner {
			attachLine(out, line, owner)
		}
	}
	return out
}

type simReading struct {
	owner string
	data  map[string]any
}

func (s *server) handleSIMStatus(w http.ResponseWriter, r *http.Request) {
	v, ok := s.simProbe.read(r.Context(), 1500*time.Millisecond, s.readSIMStatus)
	if !ok {
		vWriteJSON(w, http.StatusGatewayTimeout, map[string]any{"ok": false, "error": "sim_status_timeout"})
		return
	}
	if v.data == nil || v.owner != currentOwner() {
		vWriteJSON(w, http.StatusServiceUnavailable, map[string]any{"ok": false, "error": "sim_status_unavailable"})
		return
	}
	vWriteJSON(w, http.StatusOK, v.data)
}
