package main

import (
	"airsim.local/dj4g/internal/audio"
	"net/http"
	"path/filepath"
	"regexp"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// Local web history is separate from the phone's acknowledged delivery queue.
const archiveLimit = 200

type archivedCall struct {
	EndIssue  string               `json:"end_issue,omitempty"`
	Quality   *audio.QualityReport `json:"quality,omitempty"`
	ID        string               `json:"id"`
	Number    string               `json:"number"`
	Direction string               `json:"direction"`
	Started   string               `json:"started_at"`
	Ended     string               `json:"ended_at"`
	Missed    bool                 `json:"missed"`
	Connected bool                 `json:"connected"`
	Duration  int64                `json:"duration_sec"`
	Files     []string             `json:"recordings,omitempty"`
}
type callArchive struct {
	current         func() string
	reports         map[string]*audio.QualityReport
	mu              sync.Mutex
	path            string
	rows            []archivedCall
	pending         map[string][]string // a WAV may finish before the last CLCC poll
	failed, unsaved bool
}

var recordingArchive atomic.Pointer[callArchive]
var masterName = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}/(cloud-)?call-[0-9]{6}(-(in|out)(-[0-9]+)?)?\.wav$`)

func openArchive(path string) *callArchive {
	a := &callArchive{path: path, rows: []archivedCall{}, pending: make(map[string][]string)}
	if readSMSJSON(path, &a.rows) != nil || len(a.rows) > archiveLimit || a.rows == nil {
		a.failed = true // never overwrite an unreadable archive
		a.rows = []archivedCall{}
	}
	return a
}
func (a *callArchive) persistLocked() {
	a.unsaved = a.failed || savePrivateJSON(a.path, a.rows) != nil
}
func (a *callArchive) add(h callRecord, end time.Time) {
	if a == nil || h.ID == "" {
		return
	}
	row := archivedCall{EndIssue: h.EndIssue, ID: h.ID, Number: h.Number, Direction: h.Direction, Started: h.StartedAt, Ended: ts(end), Missed: h.Missed, Connected: h.ConnectedAt != nil}
	if h.ConnectedAt != nil {
		if start, err := time.Parse(time.RFC3339, *h.ConnectedAt); err == nil {
			row.Duration = max(0, end.Unix()-start.Unix())
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	row.Quality = a.reports[h.ID]
	delete(a.reports, h.ID)
	row.Files = a.pending[h.ID]
	delete(a.pending, h.ID)
	a.rows = append([]archivedCall{row}, a.rows[:min(len(a.rows), archiveLimit-1)]...)
	a.persistLocked()
}
func (a *callArchive) attach(id, path string) {
	if a == nil || id == "" || path == "" {
		return
	}
	rel, err := filepath.Rel(recordDir, path)
	if err != nil || !masterName.MatchString(rel) {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for i := range a.rows {
		r := &a.rows[i]
		if r.ID == id {
			if !slices.Contains(r.Files, rel) && len(r.Files) < 16 {
				r.Files = append(r.Files, rel)
				a.persistLocked()
			}
			return
		}
	}
	if _, ok := a.pending[id]; !ok && len(a.pending) >= 16 {
		for k := range a.pending {
			delete(a.pending, k)
			break
		}
	}
	if files := a.pending[id]; len(files) < 16 && !slices.Contains(files, rel) {
		a.pending[id] = append(files, rel)
	}
}
func (a *callArchive) missed() []archivedCall {
	a.mu.Lock()
	defer a.mu.Unlock()
	out := make([]archivedCall, 0, 5)
	for _, r := range a.rows {
		if r.Missed {
			out = append(out, archivedCall{Number: r.Number, Ended: r.Ended, Missed: true})
			if len(out) == 5 {
				break
			}
		}
	}
	return out
}
func (a *callArchive) register(mux *http.ServeMux) {
	mux.HandleFunc("GET /maintenance/call-history", func(w http.ResponseWriter, r *http.Request) {
		var live *audio.QualityReport
		if a.current != nil {
			live = audio.LiveQuality(a.current())
		}
		a.mu.Lock()
		rows := slices.Clone(a.rows)
		rev := smsDigest(rows)[:32]
		unsaved := a.failed || a.unsaved
		a.mu.Unlock()
		w.Header().Set("Cache-Control", "no-store")
		vWriteJSON(w, 200, map[string]any{"ok": true, "rows": rows, "live_quality": live, "revision": rev, "unsaved": unsaved})
	})
	mux.HandleFunc("POST /maintenance/call-history/clear/{revision}", func(w http.ResponseWriter, r *http.Request) {
		a.mu.Lock()
		result := "stale"
		if r.PathValue("revision") == smsDigest(a.rows)[:32] {
			result = "storage"
			if !a.failed {
				empty := []archivedCall{}
				err := savePrivateJSON(a.path, empty)
				if err == nil || err == errSMSCommitUncertain {
					a.rows = empty
					a.unsaved = err != nil
				}
				if err == nil {
					result = "cleared"
				}
			}
		}
		a.mu.Unlock()
		vWriteJSON(w, 200, map[string]any{"result": result})
	})
}

// A PCM leg may finish before or after the last call-state poll. Never
// attach by phone number, position in history or reused modem slot.
func (a *callArchive) saveQuality(id string, report audio.QualityReport) {
	if a == nil || id == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	for i := range a.rows {
		if a.rows[i].ID == id {
			// Snapshots returned to LuCI can still refer to the previous report.
			if q := a.rows[i].Quality; q != nil {
				report.Merge(*q)
			}
			a.rows[i].Quality = &report
			a.persistLocked()
			return
		}
	}
	if a.reports == nil {
		a.reports = make(map[string]*audio.QualityReport)
	}
	if q := a.reports[id]; q != nil {
		report.Merge(*q)
	} else if len(a.reports) >= 16 {
		for k := range a.reports {
			delete(a.reports, k)
			break
		}
	}
	a.reports[id] = &report
}
func (b *callBook) uniqueAudioID() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.seen) == 1 {
		for key, v := range b.seen {
			if !b.missAt[key].IsZero() || v.State == "held" || v.State == "waiting" {
				return ""
			}
			return v.ID
		}
	}
	return ""
}
