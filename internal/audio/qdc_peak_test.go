package audio

import (
	"bytes"
	"encoding/binary"
	"math"
	"testing"
)

func TestClippedCrests(t *testing.T) {
	const gain = 0.251188643150958
	var oldError, newError float64
	var changed int64
	for _, hz := range []float64{300, 440, 600, 800, 1150} {
		for _, amplitude := range []float64{34500, 37000} {
			var raw [FrameBytes]byte
			var want [FrameBytes / 2]float64
			for i := range want {
				x := amplitude * math.Sin(2*math.Pi*float64(i)*hz/8000+0.241)
				want[i] = gain * x
				binary.LittleEndian.PutUint16(raw[i*2:], uint16(int16(math.Round(min(32767., max(-32768., x))))))
			}
			old, current := raw, raw
			softenDownlinkPeaks(old[:])
			applyDownlinkAttenuation(old[:], gain)
			_, count := calibrateQDC(current[:], gain, pcmLevel(raw[:]).fullScale)
			changed += count
			for i, y := range want {
				prev := int16(binary.LittleEndian.Uint16(old[i*2:]))
				got := int16(binary.LittleEndian.Uint16(current[i*2:]))
				orig := int16(binary.LittleEndian.Uint16(raw[i*2:]))
				if orig != 32767 && orig != -32768 && got != prev {
					t.Fatal("changed unclipped sample")
				}
				if math.Abs(float64(got)) > 9467 {
					t.Fatal("unsafe peak", got)
				}
				oldError += math.Pow(y-float64(prev), 2)
				newError += math.Pow(y-float64(got), 2)
			}
		}
	}
	t.Logf("short crests adjusted=%d, synthetic RMS error ratio=%.3f", changed, math.Sqrt(newError/oldError))
	if changed == 0 || newError >= oldError*.80 {
		t.Fatal("insufficient synthetic improvement")
	}
}
func TestUnsafeCrestsRemainLimited(t *testing.T) {
	for _, gain := range []float64{1, .25} {
		for _, seq := range [][]int16{{32767, 32767, 30000, 24000}, {-100, 32767, 0, 0}, {18000, 25000, 32767, 32767, 32767, 32767, 32767, 32767, 32767, 25000, 18000}, {22000, 30000, 32767, 32767, 30000, 31000}, {0, 0, 0}} {
			f := make([]byte, len(seq)*2)
			for i, x := range seq {
				binary.LittleEndian.PutUint16(f[2*i:], uint16(x))
			}
			want := bytes.Clone(f)
			softenDownlinkPeaks(want)
			applyDownlinkAttenuation(want, gain)
			_, count := calibrateQDC(f, gain, pcmLevel(f).fullScale)
			if count != 0 || !bytes.Equal(f, want) {
				t.Fatal("changed untrusted crest")
			}
		}
	}
}
