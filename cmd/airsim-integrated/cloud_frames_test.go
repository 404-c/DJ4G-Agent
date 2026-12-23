package main

import (
	"airsim.local/dj4g/internal/audio"
	"bytes"
	"context"
	"errors"
	"io"
	"testing"
	"time"
)

func TestCloudFramesPreservePartialAndCoalesced(t *testing.T) {
	t.Setenv("AIRSIM_PROFILE", "qdc507")
	t.Setenv("AIRSIM_UPLINK_JITTER", "1")
	t.Setenv("AIRSIM_DOWNLINK_PACER", "1")
	for _, up := range []bool{true, false} {
		q := newCloudFrames()
		var b bytes.Buffer
		for i := 1; i <= 6; i++ {
			b.Write(bytes.Repeat([]byte{byte(i)}, audio.FrameBytes))
		}
		in := b.Bytes()
		q.push(in[:41])
		q.push(in[41:1021])
		q.push(in[1021:])
		if len(q.frames) != 6 || q.used != 0 || q.dropped.Load() != 0 {
			t.Fatal("burst lost")
		}
		close(q.frames)
		var got bytes.Buffer
		err := audio.RelayPCM(context.Background(), q.frames, up, func(frame []byte) error { _, e := got.Write(frame); return e })
		if !errors.Is(err, io.EOF) || !bytes.Equal(in, got.Bytes()) {
			t.Fatal("cloud order changed")
		}
	}
}
func TestCloudSingleFrameDoesNotWaitForNext(t *testing.T) {
	t.Setenv("AIRSIM_PROFILE", "qdc507")
	for _, buffered := range []string{"0", "1"} {
		t.Setenv("AIRSIM_UPLINK_JITTER", buffered)
		q := newCloudFrames()
		q.push(bytes.Repeat([]byte{7}, audio.FrameBytes))
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		err := audio.RelayPCM(ctx, q.frames, true, func(f []byte) error {
			if f[0] == 7 {
				return io.EOF
			}
			return nil
		})
		cancel()
		if !errors.Is(err, io.EOF) {
			t.Fatal("blocked awaiting another packet", err)
		}
	}
}
func TestCloudOverflowDropsOnlyOldest(t *testing.T) {
	q := newCloudFrames()
	for i := 1; i <= 20; i++ {
		q.push(bytes.Repeat([]byte{byte(i)}, audio.FrameBytes))
	}
	if q.dropped.Load() != 8 || len(q.frames) != 12 {
		t.Fatal("queue limit")
	}
	for i := 9; i <= 20; i++ {
		if (<-q.frames)[0] != byte(i) {
			t.Fatal("reordered")
		}
	}
}
