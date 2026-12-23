package main

import (
	"airsim.local/dj4g/internal/audio"
	"sync/atomic"
)

// Each WebSocket message may contain part of a frame or multiple frames.
// Keep the partial tail. Never drain a burst to just its last 20ms.
type cloudFrames struct {
	frames  chan []byte
	tail    [audio.FrameBytes]byte
	used    int
	dropped atomic.Uint64
}

func newCloudFrames() *cloudFrames { return &cloudFrames{frames: make(chan []byte, 12)} }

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
