package main

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func recordingFixture(t *testing.T, id string) *recorder {
	t.Helper()
	base := filepath.Join(t.TempDir(), "call-080000-out")
	file := func(s string) *os.File {
		f, err := os.OpenFile(base+s, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		return f
	}
	r := &recorder{active: &session{callID: id, base: base, up: file(".uplink.raw"), down: file(".downlink.raw")}}
	r.web.start(r.active)
	return r
}

func TestWebRecordingResumeAndTracks(t *testing.T) {
	const id = "mu300-test-01"
	r := recordingFixture(t, id)
	base := r.active.base
	var want [2][]byte
	f := make([]byte, 320)
	for leg := 0; leg < 2; leg++ {
		// A stale tab, another call, an unbound session and short frames must
		// contribute nothing, including during browser reconnect.
		r.web.push("mu300-other", true, f)
		r.web.push("", false, f)
		r.web.push(id, false, f[:319])
		for i := 0; i < 10; i++ {
			for dir := 0; dir < 2; dir++ {
				v := 20500 + leg*100 + i
				if dir == 1 {
					v = -(700 + leg*100 + i)
				}
				copy(f, bytes.Repeat(recFixture(v), 160))
				want[dir] = append(want[dir], f...)
				r.web.push(id, dir == 0, f)
				clear(f)
			}
		}
	}
	path, err := r.stop()
	if err != nil || path != base+".wav" {
		t.Fatalf("export: %v %q", err, path)
	}
	r.web.push(id, true, f)
	for i, suffix := range []string{"-local.wav", "-remote.wav", ".wav"} {
		data, err := os.ReadFile(base + suffix)
		if err != nil || len(data) != len(want[0])+44 || string(data[:4]) != "RIFF" {
			t.Fatalf("wrong WAV %d, %v", len(data), err)
		}
		if i < 2 && !bytes.Equal(data[44:], want[i]) {
			t.Fatal("track missing, aliased or contaminated")
		}
		if i == 2 && bytes.Equal(data[44:], make([]byte, len(data)-44)) {
			t.Fatal("empty mix")
		}
	}
	if files, _ := filepath.Glob(base + "*.raw"); len(files) != 0 {
		t.Fatal("raw tracks retained on success")
	}
}

func TestWebRecordingStopsWithoutLeak(t *testing.T) {
	r := recordingFixture(t, "mu300-current")
	// This test races stop against four producers without a media clock.
	// Give the synthetic burst its full capacity. Overflow has a separate test.
	r.web.frames = make(chan webSample, 4*300)
	r.web.done = make(chan error, 1)
	go saveWebFrames(r.active.up, r.active.down, r.web.frames, r.web.done)
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Go(func() {
			var f [320]byte
			for j := 0; j < 300; j++ {
				r.web.push("mu300-current", j%2 == 0, f[:])
			}
		})
	}
	if _, err := r.stop(); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	other := recordingFixture(t, "mu300-next")
	r.web.start(other.active)
	r.web.push("mu300-current", true, make([]byte, 320))
	if err := r.web.stop(); err != nil {
		t.Fatal(err)
	}
	if path, err := other.stop(); path != "" || err != nil {
		t.Fatal("late frames carried over")
	}
}

type webShortWrite struct{}

func (webShortWrite) Write([]byte) (int, error) { return 1, nil }

func TestWebRecordingBackpressureAndStorageFailure(t *testing.T) {
	ch := make(chan webSample, 1)
	done := make(chan error, 1)
	w := &webRecording{active: &session{callID: "mu300-a"}, frames: ch, done: done}
	pushed := make(chan struct{})
	go func() {
		for i := 0; i < 1000; i++ {
			w.push("mu300-a", true, make([]byte, 320))
		}
		close(pushed)
	}()
	select {
	case <-pushed:
	case <-time.After(time.Second):
		t.Fatal("recording blocked PCM")
	}
	if w.dropped != 999 {
		t.Fatal("queue exceeded bound")
	}
	go saveWebFrames(webShortWrite{}, io.Discard, ch, done)
	if err := w.stop(); !errors.Is(err, io.ErrShortWrite) {
		t.Fatal("write failure ignored", err)
	}
	r := recordingFixture(t, "mu300-full")
	base := r.active.base
	r.active.up.Close()
	r.web.push("mu300-full", true, make([]byte, 320))
	if path, err := r.stop(); err == nil || path != "" {
		t.Fatal("broken recording returned success")
	}
	if _, err := os.Stat(base + ".uplink.raw"); err != nil {
		t.Fatal("source lost on export failure")
	}
}
