package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestArchiveSurvivesAckAndMatchesOnlyExactIDs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "calls.json")
	a := openArchive(path)
	stamp := time.Now().Truncate(time.Second)
	b := &callBook{archive: a, seen: map[string]*liveCall{
		"a": {ID: "first", Direction: "incoming", Number: "fixture", State: "waiting", StartedAt: stamp},
		"b": {ID: "second", Direction: "incoming", Number: "fixture", State: "active", StartedAt: stamp, ConnectedAt: stamp.Add(time.Second)},
	}, missAt: map[string]time.Time{"a": stamp.Add(time.Second), "b": stamp.Add(6 * time.Second)}}
	file := recordDir + "/2026-01-01/call-112201-in.wav"
	a.attach("second", file)
	b.endLocked("a")
	b.endLocked("b")
	a.attach("second", file)
	a.attach("second", recordDir+"/2026-01-01/cloud-call-112203-in.wav")
	a.attach("first", "/tmp/call-112201.wav")
	a.attach("first", recordDir+"/other.wav")
	if b.ack([]string{"first", "second"}) != 2 || len(b.history) != 0 {
		t.Fatal("phone ack")
	}
	a = openArchive(path)
	if st, e := os.Stat(path); e != nil || st.Mode().Perm() != 0600 {
		t.Fatal("not private")
	}
	if len(a.rows) != 2 || len(a.missed()) != 1 || len(a.rows[0].Files) != 2 || len(a.rows[1].Files) != 0 || a.rows[0].Duration != 5 || !a.rows[0].Connected {
		t.Fatal("bad history or wrong call")
	}
	mux := http.NewServeMux()
	a.register(mux)
	request := func(method, path string) string {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(method, "/maintenance/call-history"+path, nil))
		return w.Body.String()
	}
	rev := smsDigest(a.rows)[:32]
	if !strings.Contains(request("GET", ""), rev) {
		t.Fatal("missing revision")
	}
	a.add(callRecord{ID: "new"}, stamp)
	if !strings.Contains(request("POST", "/clear/"+rev), "stale") || len(a.rows) != 3 {
		t.Fatal("stale clear")
	}
	if !strings.Contains(request("POST", "/clear/"+smsDigest(a.rows)[:32]), "cleared") || len(openArchive(path).rows) != 0 {
		t.Fatal("clear")
	}
}
func TestArchiveBoundAndBrokenFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "calls.json")
	a := openArchive(path)
	for i := range archiveLimit {
		a.rows = append(a.rows, archivedCall{Missed: true, ID: fmt.Sprint(i)})
	}
	a.add(callRecord{ID: "new"}, time.Now())
	if len(a.rows) != archiveLimit || len(a.missed()) != 5 || a.rows[0].ID != "new" {
		t.Fatal("bound")
	}
	if e := os.WriteFile(path, []byte("broken"), 0600); e != nil {
		t.Fatal(e)
	}
	a = openArchive(path)
	a.add(callRecord{ID: "next"}, time.Now())
	if data, e := os.ReadFile(path); e != nil || !a.unsaved || string(data) != "broken" {
		t.Fatal("corrupt store overwritten")
	}
}
