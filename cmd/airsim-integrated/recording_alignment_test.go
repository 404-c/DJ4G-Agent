package main

import (
	"bytes"
	"io"
	"testing"
	"time"
)

// The disk worker sees a burst even if the PCM callbacks were seconds apart.
func TestEarlyMediaAlignment(t *testing.T) {
	for _, firstUp := range []bool{false, true} {
		for _, leadFrames := range []int{0, 5, 221} {
			ch := make(chan webSample, 240)
			start := time.Now()
			f := webSample{uplink: firstUp, size: 320, at: start}
			for i := 0; i < leadFrames; i++ {
				f.data[0] = 11
				f.at = start.Add(time.Duration(i) * 20 * time.Millisecond)
				ch <- f
			}
			// The other track begins with a fragmented sample.
			f.uplink = !firstUp
			f.at = start.Add(time.Duration(leadFrames) * 20 * time.Millisecond)
			f.size = 1
			f.data[0] = 17
			ch <- f
			f.data[0] = 23
			f.at = f.at.Add(2 * time.Second)
			ch <- f
			close(ch)
			done := make(chan error, 1)
			var early, late bytes.Buffer
			u, d := &early, &late
			if !firstUp {
				u, d = d, u
			}
			saveWebFrames(u, d, ch, done)
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			expected := 0
			if leadFrames >= 10 {
				expected = 320 * leadFrames
			}
			if early.Len() != leadFrames*320 || !bytes.Equal(late.Bytes(), append(make([]byte, expected), 17, 23)) {
				t.Fatalf("firstUp %t lead %d: lengths %d, %d", firstUp, leadFrames, early.Len(), late.Len())
			}
		}
	}
}
func TestAlignmentPaddingShortWrite(t *testing.T) {
	ch := make(chan webSample, 13)
	start := time.Now()
	for i := 0; i < 12; i++ {
		ch <- webSample{size: 320, at: start}
	}
	ch <- webSample{size: 320, uplink: true, at: start.Add(time.Second)}
	close(ch)
	done := make(chan error, 1)
	saveWebFrames(webShortWrite{}, io.Discard, ch, done)
	if err := <-done; err != io.ErrShortWrite {
		t.Fatal(err)
	}
}

func TestAlignedRecordingExport(t *testing.T) {
	// 4.42 s of network announcements, followed by 32.6 s of duplex audio.
	const lead = 221
	const duplex = 1630
	for _, stereo := range []bool{false, true} {
		r := recordingFixture(t, "local-fixture")
		s := r.active
		ch := make(chan webSample, lead+duplex*2)
		now := time.Now()
		var down, up, mix bytes.Buffer
		for i := 0; i < lead+duplex; i++ {
			f := webSample{size: 320, at: now.Add(time.Duration(i) * 20 * time.Millisecond)}
			copy(f.data[:], bytes.Repeat(recFixture(500), 160))
			ch <- f
			down.Write(f.data[:])
			x := 0
			if i >= lead {
				x = 12000
				f.uplink = true
				copy(f.data[:], bytes.Repeat(recFixture(x), 160))
				ch <- f
			}
			up.Write(bytes.Repeat(recFixture(x), 160))
			if stereo {
				mix.Write(bytes.Repeat(recFixture(x, 500), 160))
			} else {
				mix.Write(bytes.Repeat(recFixture(x+500), 160))
			}
		}
		close(ch)
		done := make(chan error, 1)
		saveWebFrames(s.up, s.down, ch, done)
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		s.up.Close()
		s.down.Close()
		path, err := exportRecording(s.base, stereo)
		if err != nil {
			t.Fatal(err)
		}
		channels := 1
		if stereo {
			channels = 2
		}
		recAssertFile(t, path, channels, mix.Bytes())
		recAssertFile(t, s.base+"-local.wav", 1, up.Bytes())
		recAssertFile(t, s.base+"-remote.wav", 1, down.Bytes())
	}
}
