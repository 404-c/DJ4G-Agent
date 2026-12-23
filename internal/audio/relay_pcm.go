package audio

import (
	"context"
	"io"
	"time"
)

// RelayPCM is the clock boundary for unpaced installations. If the QDC507
// bridge already owns that clock, forward the original complete frames in
// order. A second jitter buffer adds latency and hides the true arrival gaps.
// Before the first microphone frame the module needs playback clocking to
// open its capture path. No audible pilot tone is injected.
func RelayPCM(ctx context.Context, frames <-chan []byte, uplink bool, send func([]byte) error) error {
	inner := qdc507Profile() && ((uplink && bufferedUplink()) || (!uplink && pacerEnabled()))
	var pacer *downlinkPacer
	if !inner {
		pacer = newDownlinkPacer()
		if uplink {
			pacer.target = 2
		}
	}
	zero := make([]byte, FrameBytes)
	var last time.Time
	var started bool
	var ticks <-chan time.Time
	if uplink || !inner {
		tick := time.NewTicker(20 * time.Millisecond)
		defer tick.Stop()
		ticks = tick.C
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case f, ok := <-frames:
			if !ok {
				return io.EOF
			}
			if len(f) != FrameBytes {
				return io.ErrUnexpectedEOF
			}
			last = time.Now()
			if inner {
				if err := send(f); err != nil {
					return err
				}
			} else {
				pacer.push(f)
			}
		case now := <-ticks:
			if inner {
				// Preserve an idle receive-only call without placeholder
				// frames in normal network gaps. The inner clock drives ALSA.
				if !last.IsZero() && now.Sub(last) < time.Second {
					continue
				}
				if err := send(zero); err != nil {
					return err
				}
				if !last.IsZero() {
					last = now
				}
				continue
			}
			if !started && (pacer.depth() >= pacer.target || (pacer.depth() > 0 && now.Sub(last) > 40*time.Millisecond)) {
				started = true
			}
			if started {
				if err := send(pacer.pop()); err != nil {
					return err
				}
			} else if uplink {
				if err := send(zero); err != nil {
					return err
				}
			}
		}
	}
}
