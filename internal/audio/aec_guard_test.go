package audio

import (
	"encoding/binary"
	"math"
	"math/rand"
	"testing"
)

func TestAECWeakReferenceTransition(t *testing.T) {
	for _, vol := range []int{0, 2, 5, 12, 24, 50, 100, 800, 4000} {
		a := newEchoCanceller(1024)
		rng := rand.New(rand.NewSource(1024))
		peak, rails := 0, 0
		var e0, e1 float64
		for f := 0; f < 70; f++ {
			m, r := make([]byte, 320), make([]byte, 320)
			v := vol
			if f >= 30 {
				v = 9000
			}
			for j := 0; j < 160; j++ {
				x := int16(7500 * math.Sin(2*math.Pi*419*float64(j+160*f)/8000))
				binary.LittleEndian.PutUint16(m[2*j:], uint16(x))
				binary.LittleEndian.PutUint16(r[2*j:], uint16(int16(rng.Intn(2*v+1)-v)))
			}
			if f >= 30 {
				e0 += pcmEnergy(m)
			}
			a.process(m, r)
			if f >= 30 {
				e1 += pcmEnergy(m)
			}
			lev := pcmLevel(m)
			peak = max(peak, lev.peak)
			rails += int(lev.fullScale)
		}
		if rails != 0 || peak > 9400 || e1 > 1.13*e0 || e1 < .70*e0 {
			t.Fatalf("level %d: peak %d full scale %d energy ratio %.2f", vol, peak, rails, e1/e0)
		}
		t.Logf("reference=%d peak=%d rails=%d excess=%.1fdB", vol, peak, rails, 10*math.Log10(e1/e0))
	}
}

func TestAECRejectsDivergentResidualBeforeGain(t *testing.T) {
	a := newEchoCanceller(1024)
	a.w[a.taps-1] = 25
	mic, ref := make([]byte, FrameBytes), make([]byte, FrameBytes)
	for i := 0; i < FrameBytes; i += 2 {
		binary.LittleEndian.PutUint16(mic[i:], 1100)
		binary.LittleEndian.PutUint16(ref[i:], 4000)
	}
	if !a.process(mic, ref) {
		t.Fatal("divergence was not rejected")
	}
	for i := 0; i < FrameBytes; i += 2 {
		if binary.LittleEndian.Uint16(mic[i:]) != 1100 {
			t.Fatal("altered dry samples")
		}
	}
	for _, w := range a.w {
		if w != 0 {
			t.Fatal("filter did not reset")
		}
	}
}
