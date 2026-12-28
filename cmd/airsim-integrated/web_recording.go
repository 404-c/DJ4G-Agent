package main

import (
	"io"
	"log"
	"os"
	"sync"
	"syscall"
	"time"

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
	at     time.Time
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
	at := time.Now()
	for len(data) > 0 {
		var f webSample
		f.at = at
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
	write := func(dst io.Writer, buf []byte) {
		if err != nil {
			return
		}
		if file != nil && written >= nextCheck {
			if free := recordFree(file.Name()); free >= 0 && free < reserveBytes+written*3+(1<<20) {
				err = syscall.ENOSPC
				return
			}
			nextCheck = written + (128 << 10)
		}
		var n int
		n, err = dst.Write(buf)
		written += int64(n)
		if err == nil && n != len(buf) {
			err = io.ErrShortWrite
		}
	}
	// Early media often starts seconds before the microphone. Measure that
	// lead in actual recorded bytes, not call duration or disk write times.
	// Require elapsed time too, so a single burst cannot skew both tracks.
	var first time.Time
	var bytes [2]int64
	var silence [4096]byte
	for f := range frames {
		if err != nil {
			continue
		}
		if first.IsZero() {
			first = f.at
		}
		i, dst := 0, down
		if f.uplink {
			i, dst = 1, up
		}
		if bytes[i] == 0 && f.at.Sub(first) >= 200*time.Millisecond && bytes[1-i] >= 10*audio.FrameBytes {
			// Only on first data. No synthetic sidecar for a missing leg,
			// no re-padding on reconnect or on fragmented TCP writes.
			// The first duplex downlink may already be in the queue.
			// Cap by monotonic elapsed time, rounded to the nearest frame.
			ticks := (f.at.Sub(first) + 10*time.Millisecond) / (20 * time.Millisecond)
			lead := min(bytes[1-i]&^1, int64(ticks)*audio.FrameBytes)
			for bytes[i] < lead && err == nil {
				n := min(lead-bytes[i], int64(len(silence)))
				write(dst, silence[:n])
				bytes[i] += n
			}
		}
		write(dst, f.data[:f.size])
		bytes[i] += int64(f.size)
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
