package audio

import (
	"encoding/binary"
	"math"
	"math/rand"
	"testing"
)

func pcmEnergy(f []byte) float64 {
	var e float64
	for i := 0; i+1 < len(f); i += 2 {
		v := float64(int16(binary.LittleEndian.Uint16(f[i:])))
		e += v * v
	}
	return e
}

// 构造一个 80ms 延迟、半幅衰减的回声路径，验证 AEC 能把它压下去。
func TestAECSuppressesDelayedEcho(t *testing.T) {
	const (
		frames = 240
		delay  = 4 // 帧
	)
	rng := rand.New(rand.NewSource(42))
	ref := make([][]byte, frames)
	for i := range ref {
		f := make([]byte, FrameBytes)
		for j := 0; j < FrameBytes/2; j++ {
			binary.LittleEndian.PutUint16(f[j*2:], uint16(int16(rng.Intn(20000)-10000)))
		}
		ref[i] = f
	}

	a := newEchoCanceller(1024)
	var inE, outE float64
	for i := 0; i < frames; i++ {
		mic := make([]byte, FrameBytes)
		if i >= delay {
			src := ref[i-delay]
			for j := 0; j < FrameBytes/2; j++ {
				v := int16(binary.LittleEndian.Uint16(src[j*2:])) / 2
				binary.LittleEndian.PutUint16(mic[j*2:], uint16(v))
			}
		}
		before := pcmEnergy(mic)
		a.process(mic, ref[i])
		if i >= frames-60 { // 只统计收敛后的稳定段
			inE += before
			outE += pcmEnergy(mic)
		}
	}
	if inE == 0 {
		t.Fatal("no echo energy in test signal")
	}
	erle := 10 * (math.Log10(inE) - math.Log10(outE))
	if erle < 6 {
		t.Fatalf("ERLE = %.1f dB, want >= 6 dB (in=%0.f out=%0.f)", erle, inE, outE)
	}
	t.Logf("ERLE = %.1f dB", erle)
}

// 没有回声时（上行只有近端语音）AEC 不能把语音吃掉。
func TestAECPreservesNearEndWithoutEcho(t *testing.T) {
	const frames = 120
	rng := rand.New(rand.NewSource(7))
	a := newEchoCanceller(1024)
	var inE, outE float64
	for i := 0; i < frames; i++ {
		ref := make([]byte, FrameBytes) // 下行静音
		mic := make([]byte, FrameBytes)
		for j := 0; j < FrameBytes/2; j++ {
			binary.LittleEndian.PutUint16(mic[j*2:], uint16(int16(rng.Intn(12000)-6000)))
		}
		before := pcmEnergy(mic)
		a.process(mic, ref)
		if i >= 40 {
			inE += before
			outE += pcmEnergy(mic)
		}
	}
	ratio := outE / inE
	if ratio < 0.7 {
		t.Fatalf("near-end attenuated to %.2f of input, want >= 0.70", ratio)
	}
}
