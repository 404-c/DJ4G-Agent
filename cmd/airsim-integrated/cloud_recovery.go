package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"sync/atomic"
	"time"

	"airsim.local/dj4g/internal/audio"
	"github.com/gorilla/websocket"
)

// Kept across socket replacement for one call. A fresh connection must
// demonstrate five uninterrupted seconds of loss before it can signal.
type cloudStall struct {
	previous uint64
	since    time.Time
	budget   *atomic.Int32
}

func (s *cloudStall) due(now time.Time, frames uint64, eligible bool) bool {
	if !eligible {
		s.since = time.Time{}
		return false
	}
	if s.since.IsZero() || frames != s.previous {
		s.since = now
		s.previous = frames
		return false
	}
	if now.Sub(s.since) < 5*time.Second {
		return false
	}
	n := s.budget.Load()
	if n >= 3 || !s.budget.CompareAndSwap(n, n+1) {
		return false
	}
	s.since = now
	return true
}
func (c creds) sameMedia(other creds) bool {
	return c.Origin == other.Origin && c.CallID == other.CallID && c.CallUUID == other.CallUUID && c.Generation == other.Generation && c.PeerID == other.PeerID && c.Secret == other.Secret && c.Direction == other.Direction
}
func (c creds) qualified() bool {
	if c.CallID == "" || c.CallUUID == "" || c.Generation == 0 || c.PeerID == "" || c.Secret == "" {
		return false
	}
	return c.Direction == "incoming" && c.PeerID == c.CallID || c.Direction == "outgoing"
}
func (c creds) statusBody(status string) []byte {
	b, _ := json.Marshal(map[string]any{"status": status, "call_id": c.PeerID, "call_uuid": c.CallUUID, "generation": c.Generation})
	return b
}
func (c creds) ownsMedia(ctx context.Context, path string) bool {
	if ctx.Err() != nil || !c.qualified() || !audio.SessionActive() {
		return false
	}
	cc, err := readCreds(path)
	if err != nil || !c.sameMedia(cc) {
		return false
	}
	mediaMu.Lock()
	cloud := mediaPerCall[c.CallID] == "cloud"
	mediaMu.Unlock()
	return cloud
}

// Read the existing status once per tick. Unknown is not a reason to
// disconnect a call, nor is it permission to recover one.
func cloudCallState(ctx context.Context, id string) (keep, active bool) {
	timeout, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(timeout, "GET", "http://127.0.0.1:8575/api/calls/status", nil)
	req.Header.Set("X-AirSIM-UI", "live")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return true, false
	}
	defer res.Body.Close()
	var state struct {
		Calls []struct{ ID, State string }
		Error string `json:"last_poll_error"`
	}
	if res.StatusCode != 200 || json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&state) != nil || state.Error != "" || state.Calls == nil {
		return true, false
	}
	for _, live := range state.Calls {
		if live.ID == id {
			return true, len(state.Calls) == 1 && live.State == "active"
		}
	}
	return false, false
}

func sendRecovery(ctx context.Context, ws *websocket.Conn, c creds, path string, network *audio.CloudProgress, observed uint64) bool {
	for _, status := range []string{"active", "uplink_stalled"} {
		if _, active := cloudCallState(ctx, c.CallID); !active || !c.ownsMedia(ctx, path) {
			return false
		}
		wsWriteMu.Lock()
		if ctx.Err() != nil || network.Frames.Load() != observed {
			wsWriteMu.Unlock()
			return false
		}
		_ = ws.SetWriteDeadline(time.Now().Add(2 * time.Second))
		err := ws.WriteMessage(websocket.TextMessage, c.statusBody(status))
		wsWriteMu.Unlock()
		if err != nil {
			return false
		}
	}
	return true
}
