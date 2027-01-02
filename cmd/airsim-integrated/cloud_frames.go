package main

import (
	"airsim.local/dj4g/internal/audio"
	"sync/atomic"
	"time"
)

// Each WebSocket message may contain part of a frame or multiple frames.
// Keep the partial tail. Never drain a burst to just its last 20ms.
type cloudFrames struct {
	last    time.Time
	frames  chan []byte
	tail    [audio.FrameBytes]byte
	used    int
	dropped atomic.Uint64
}

func newCloudFrames() *cloudFrames { return &cloudFrames{frames: make(chan []byte, 12)} }

// After a network stall do not splice pre-stall PCM into new speech.
// An odd byte boundary must keep the sample alignment of the stream.
func (f *cloudFrames) pushAt(data []byte, now time.Time) uint64 {
	if len(data) == 0 {
		return 0
	}
	if !f.last.IsZero() && now.Sub(f.last) >= time.Second && f.used > 0 {
		if f.used%2 != 0 && len(data) > 0 {
			data = data[1:]
		}
		f.used = 0
		f.dropped.Add(1)
	}
	f.last = now
	n := uint64((f.used + len(data)) / audio.FrameBytes)
	f.push(data)
	return n
}

// One producer per direction. The consumer can only reduce queue depth.
func (f *cloudFrames) push(data []byte) {
	for len(data) > 0 {
		n := copy(f.tail[f.used:], data)
		f.used += n
		data = data[n:]
		if f.used != len(f.tail) {
			continue
		}
		frame := append([]byte(nil), f.tail[:]...)
		f.used = 0
		select {
		case f.frames <- frame:
		default:
			select {
			case <-f.frames:
				f.dropped.Add(1)
			default:
			}
			f.frames <- frame
		}
	}
}
