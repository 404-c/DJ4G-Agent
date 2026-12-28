package audio

import (
	"encoding/binary"
	"math"
)

// A clipped plateau has lost information. Estimate only short, smooth
// crests bounded on both sides in the same 20 ms frame. Use calibration
// headroom, never wrap S16 or boost an entire frame. The caller meters the
// original module signal before any edits.
func calibrateQDC(frame []byte, gain float64, rails int64) (limited uint64, rounded int64) {
	var raw [FrameBytes]byte
	estimate := rails > 0 && gain > 0 && gain <= 0.8 && len(frame) <= len(raw)
	if estimate {
		copy(raw[:], frame)
	}
	limited = softenDownlinkPeaks(frame)
	applyDownlinkAttenuation(frame, gain)
	if !estimate {
		return
	}
	at := func(i int) int { return int(int16(binary.LittleEndian.Uint16(raw[2*i:]))) }
	n := len(frame) / 2
	for i := 2; i+2 < n; {
		v := at(i)
		if v != 32767 && v != -32768 {
			i++
			continue
		}
		start := i
		for i < n && at(i) == v {
			i++
		}
		if i-start > 6 || i+1 >= n {
			continue
		}
		sign := 1
		if v < 0 {
			sign = -1
		}
		left, right := sign*at(start-1), sign*at(i)
		rise, fall := left-sign*at(start-2), right-sign*at(i+1)
		// Reject a step, isolated dropout, rail crossing or a badly
		// asymmetric transient. Leave the ordinary soft knee in place.
		if min(left, right) < 20000 || max(left, right) >= 32767 || min(rise, fall) <= 0 || max(rise, fall) > 3*min(rise, fall) {
			continue
		}
		span := i - start + 1
		// Average the slopes just outside the plateau to approximate
		// curvature. Limit the estimate to 15% above the original rail.
		curve := float64(rise+fall) / (2 * float64(span+1))
		for j := 1; j < span; j++ {
			y := float64(left) + float64((right-left)*j)/float64(span) + curve*float64(j*(span-j))
			if y <= 32768 {
				continue
			}
			value := int(math.Round(min(y, 32768*1.15) * gain))
			binary.LittleEndian.PutUint16(frame[2*(start+j-1):], uint16(int16(sign*value)))
			rounded++
		}
	}
	return
}
