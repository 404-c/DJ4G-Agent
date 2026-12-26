package main

import (
	"io"
	"log"
	"sync"

	"airsim.local/dj4g/internal/audio"
)

// A single recording may span several browser connections. The guard (or
// explicit record control) owns its lifetime. A greeting never starts a file.
type webRecording struct {
	mu      sync.Mutex
	active  *session
	frames  chan webSample
	done    chan error
	dropped uint64
}

type webSample struct {
	uplink bool
	data   [audio.FrameBytes]byte
}

func (w *webRecording) start(s *session) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.active = s
}

// This lock guards only the in-memory queue. File creation, writing, close
// and export never run on the PCM path or while holding this lock.
func (w *webRecording) push(id string, uplink bool, frame []byte) {
	if id == "" || len(frame) != audio.FrameBytes {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.active == nil || w.active.callID != id {
		return
	}
	if w.frames == nil {
		w.frames = make(chan webSample, 100) // one second of duplex audio
		w.done = make(chan error, 1)
		go saveWebFrames(w.active.up, w.active.down, w.frames, w.done)
	}
	var f webSample
	f.uplink = uplink
	copy(f.data[:], frame)
	select {
	case w.frames <- f:
	default:
		w.dropped++
	}
}

func saveWebFrames(up, down io.Writer, frames <-chan webSample, done chan<- error) {
	var err error
	for f := range frames {
		if err != nil {
			continue
		}
		dst := down
		if f.uplink {
			dst = up
		}
		var n int
		n, err = dst.Write(f.data[:])
		if err == nil && n != len(f.data) {
			err = io.ErrShortWrite
		}
	}
	done <- err
}

// Called before closing either track. Detaching before draining prevents a
// late connection from writing into the next recording or a closed channel.
func (w *webRecording) stop() error {
	w.mu.Lock()
	frames, done, dropped := w.frames, w.done, w.dropped
	w.active, w.frames, w.done, w.dropped = nil, nil, nil, 0
	w.mu.Unlock()
	if frames == nil {
		return nil
	}
	close(frames)
	if dropped > 0 {
		log.Printf("web recording storage lag: skipped %d frames", dropped)
	}
	return <-done
}
