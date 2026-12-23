package audio

import "encoding/binary"

// Use the last voiced period to bridge at most two lost 20ms frames.
// Reject low energy, noise and DC. For an unvoiced frame the caller uses
// a short fade instead of looping consonants or generating background noise.
// Only called on underrun, never on the normal path.
func voicedGap(dst, previous []byte, miss int) bool {
	const samples = FrameBytes / 2
	const window = 48
	if miss < 1 || miss > 2 || len(previous) != FrameBytes || len(dst) != FrameBytes {
		return false
	}
	var x [samples]int32
	for i := range x {
		x[i] = int32(int16(binary.LittleEndian.Uint16(previous[2*i:])))
	}
	var a, a2 int64
	for _, v := range x[samples-window:] {
		a += int64(v)
		a2 += int64(v) * int64(v)
	}
	energy := window*a2 - a*a
	if energy < window*window*80*80 {
		return false
	}
	// Normalized correlation of the last 6ms against 2.5..14ms delays.
	best := 0
	score := 0.72
	for lag := 20; lag <= samples-window; lag++ {
		var b, b2, c int64
		for j := samples - window; j < samples; j++ {
			y := int64(x[j-lag])
			b += y
			b2 += y * y
			c += int64(x[j]) * y
		}
		cov := window*c - a*b
		e := window*b2 - b*b
		if cov <= 0 || e < energy/3 || e > energy*3 {
			continue
		}
		r := float64(cov) * float64(cov) / (float64(energy) * float64(e))
		if r > score+0.0001 {
			best = lag
			score = r
		}
	}
	if best == 0 {
		return false
	}
	for j := 0; j < samples; j++ {
		i := (miss-1)*samples + j
		v := x[samples-best+i%best]
		// Taper across both frames and meet zero at 40ms.
		v = v * int32(2*samples-1-i) / int32(2*samples)
		binary.LittleEndian.PutUint16(dst[2*j:], uint16(int16(v)))
	}
	return true
}
