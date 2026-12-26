package main

import (
	"airsim.local/dj4g/internal/audio"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDatedLibraryLimitsAndUpgrade(t *testing.T) {
	for _, mode := range []string{"age", "cap", "reserve"} {
		t.Run(mode, func(t *testing.T) {
			root := t.TempDir()
			d := filepath.Join(root, "2026-01-02")
			os.Mkdir(d, 0700)
			now := time.Now()
			group := func(base string, age time.Duration, managed bool) string {
				for _, k := range []string{"", "-local", "-remote"} {
					writeRecording(t, d, base+k+".wav", 100, now.Add(-age))
				}
				p := filepath.Join(d, base+".wav")
				if managed {
					markRecording(p)
				}
				return p
			}
			old := group("cloud-call-010101", 4*day, true)
			legacy := group("call-020202", 8*day, false)
			recent := group("call-030303", time.Minute, true)
			active := group("call-040404", 4*day, true)
			writeRecording(t, d, "call-040404.uplink.raw", 10, now)
			foreign := writeRecording(t, d, "notes.wav", 11, now.Add(-100*day))
			outside := writeRecording(t, t.TempDir(), "other.wav", 100, now.Add(-100*day))
			if err := os.Symlink(outside, filepath.Join(d, "call-111111.wav")); err != nil {
				t.Fatal(err)
			}
			age, cap, free := 30*day, int64(2000), reserveBytes+5000
			switch mode {
			case "age":
				age = 3 * day
			case "cap":
				cap = 600
			case "reserve":
				free = reserveBytes - 150
			}
			if n := pruneLibrary(root, now, age, cap, free, true); n != 3 {
				t.Fatalf("removed %d", n)
			}
			for _, s := range []string{old, old + ".managed", strings.TrimSuffix(old, ".wav") + "-local.wav"} {
				if _, e := os.Stat(s); !os.IsNotExist(e) {
					t.Error("not pruned")
				}
			}
			for _, s := range []string{legacy, recent, active, foreign, outside} {
				if _, e := os.Stat(s); e != nil {
					t.Error(e)
				}
			}
		})
	}
}
func TestRecordingRevisionAndBusy(t *testing.T) {
	root := t.TempDir()
	t1 := time.Now()
	path := writeRecording(t, root, "call-123000.wav", 44, t1)
	raw := writeRecording(t, root, "call-020202.uplink.raw", 20, t1)
	other := writeRecording(t, root, "call-123000-out.wav", 44, t1)
	mux := http.NewServeMux()
	registerLibrary(mux, root)
	req := func(payload string) map[string]any {
		r := httptest.NewRequest("GET", "/maintenance/recordings", nil)
		if payload != "" {
			r = httptest.NewRequest("POST", "/maintenance/recordings/delete", strings.NewReader(payload))
		}
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		var v map[string]any
		if json.Unmarshal(w.Body.Bytes(), &v) != nil {
			t.Fatal(w.Code)
		}
		return v
	}
	info := req("")
	if info["total"] != float64(88) || info["free"].(float64) <= 0 {
		t.Fatal(info)
	}
	payload := `{"name":"call-123000.wav","revision":"` + info["revision"].(string) + `"}`
	recordersInUse.Add(1)
	res := req(payload)
	recordersInUse.Add(-1)
	if res["error"] == nil {
		t.Fatal("active recording deleted")
	}
	if req(payload)["ok"] != true {
		t.Fatal("not removed")
	}
	if req(payload)["error"] == nil {
		t.Fatal("stale list accepted")
	}
	if _, e := os.Stat(path); !os.IsNotExist(e) {
		t.Fatal("not removed")
	}
	if _, e := os.Stat(other); e != nil {
		t.Fatal("prefix collision")
	}
	if _, e := os.Stat(raw); e != nil {
		t.Fatal("raw removed")
	}
}
func TestRecordingQueueNeverBlocksMedia(t *testing.T) {
	for _, cloud := range []bool{false, true} {
		ch := make(chan webSample, 1)
		done := make(chan error, 1)
		r := &recorder{}
		cr := &cloudRecorder{}
		q := &r.web
		write := r.write
		if cloud {
			q = &cr.queue
			write = cr.write
		}
		q.start(&session{})
		q.frames = ch
		q.done = done
		finished := make(chan bool)
		go func() {
			for i := 0; i < 500; i++ {
				write("downlink", make([]byte, 320))
			}
			close(finished)
		}()
		select {
		case <-finished:
		case <-time.After(time.Second):
			t.Fatal("stalled media")
		}
		go saveWebFrames(io.Discard, io.Discard, ch, done)
		if q.stop() == nil {
			t.Fatal("unreported overflow")
		}
	}
}
func TestRecordingQueueCopiesFragmentedPCM(t *testing.T) {
	r := recordingFixture(t, "test")
	data := make([]byte, 642)
	data[0] = 1
	data[641] = 2
	r.write("uplink", data[:1])
	r.write("uplink", data[1:])
	clear(data)
	base := r.active.base
	if err := r.web.stop(); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(base + ".uplink.raw")
	if err != nil || len(b) != 642 || b[0] != 1 || b[641] != 2 {
		t.Fatal("fragment loss")
	}
}

func TestR55QualityReconnectAndAmbiguity(t *testing.T) {
	b := callBook{seen: map[string]*liveCall{"1": {ID: "first", State: "active"}}, missAt: map[string]time.Time{}}
	if b.uniqueAudioID() != "first" {
		t.Fatal("missing identity")
	}
	b.seen["2"] = &liveCall{ID: "second", State: "waiting"}
	if b.uniqueAudioID() != "" {
		t.Fatal("ambiguous call")
	}
	delete(b.seen, "2")
	b.missAt["1"] = time.Now()
	if b.uniqueAudioID() != "" {
		t.Fatal("stale call")
	}
	p := filepath.Join(t.TempDir(), "archive.json")
	a := openArchive(p)
	a.saveQuality("first", audio.QualityReport{Segments: 1, UpFrames: 40, QueueMS: 80})
	a.add(callRecord{ID: "first"}, time.Now())
	a.add(callRecord{ID: "second"}, time.Now())
	prev := a.rows[1].Quality
	a.saveQuality("first", audio.QualityReport{Segments: 1, UpFrames: 80, QueueMS: 40})
	rows := openArchive(p).rows
	if len(rows) != 2 || rows[0].Quality != nil || prev.UpFrames != 40 || rows[1].Quality.UpFrames != 120 || rows[1].Quality.Segments != 2 || rows[1].Quality.QueueMS != 80 {
		t.Fatal("incorrect persisted report")
	}
}
