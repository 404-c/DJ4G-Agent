package main

import (
	"io"
	"log"
	"os"
	"sync"
	"syscall"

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
	size   int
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
	w.enqueue(id, uplink, frame)
}

// LAN and relay already own their sessions. Web calls additionally supply a
// checked identity. TCP reads may be fragmented or span several PCM packets.
func (w *webRecording) enqueue(id string, uplink bool, data []byte) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.active == nil || (id != "" && w.active.callID != id) {
		return
	}
	if w.dropped > 0 {
		w.dropped++
		return
	}
	if w.frames == nil {
		w.frames = make(chan webSample, 100) // one second of duplex audio
		w.done = make(chan error, 1)
		go saveWebFrames(w.active.up, w.active.down, w.frames, w.done)
	}
	for len(data) > 0 {
		var f webSample
		f.uplink = uplink
		f.size = copy(f.data[:], data)
		data = data[f.size:]
		select {
		case w.frames <- f:
		default:
			w.dropped++
			// Stop accepting after partial loss; never splice raw bytes out of phase.
			return
		}
	}
}

func saveWebFrames(up, down io.Writer, frames <-chan webSample, done chan<- error) {
	var err error
	file, _ := up.(*os.File)
	var written, nextCheck int64
	for f := range frames {
		// Check on the disk worker, including room for exporting both tracks.
		if err == nil && file != nil && written >= nextCheck {
			if free := recordFree(file.Name()); free >= 0 && free < reserveBytes+written*3+(1<<20) {
				err = syscall.ENOSPC
			}
			nextCheck = written + (128 << 10)
		}
		if err != nil {
			continue
		}
		dst := down
		if f.uplink {
			dst = up
		}
		var n int
		n, err = dst.Write(f.data[:f.size])
		written += int64(n)
		if err == nil && n != f.size {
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
		log.Printf("recording storage lag: dropped %d chunks", dropped)
	}
	err := <-done
	if err == nil && dropped > 0 {
		return io.ErrShortWrite
	}
	return err
}
