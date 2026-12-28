package audio

// 上行回声消除（AEC）。
//
// 场景：手机开外放时，对方声音从扬声器出来又被手机麦克风拾取，随上行一起
// 回到模组，对方就听到自己的回声。设备侧拿得到两路信号——已经发给 App 的
// 下行（参考信号）和 App 回来的上行（混合信号），所以可以在这里把它减掉。
//
// 实现是 8kHz 单声道时域 NLMS 自适应滤波（同 speexdsp 的 MDF 前身思路）：
//   y(n) = Σ w_k · x(n-k)       用参考信号预测回声
//   e(n) = mic(n) - y(n)        残差就是近端语音
//   w   += μ · e · x / ‖x‖²     归一化最小均方更新
//
// 使用约束与保护：
//   - 参考信号取「delay 帧之前」的下行，覆盖手机播放缓冲 + 声学 + 编码延迟；
//     滤波器长度（taps）负责吃掉 delay 估计的误差。
//   - 步长限幅 + 权重泄漏，防止双讲（双方同时说话）时发散把近端语音吃掉。
//   - 参考与近端都无能量时直接跳过，几乎不耗 CPU。
//
// 开关：AIRSIM_AEC=0 关闭；AIRSIM_AEC_TAPS 调整滤波器长度；
// AIRSIM_AEC_DELAY 调整参考延迟（帧）。

import (
	"encoding/binary"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
)

const (
	aecDefaultTaps        = 1024 // 128ms，覆盖 80~208ms 的回声路径
	aecDefaultDelayFrames = 4    // 80ms
	aecRefDepth           = 50   // 参考帧环形缓冲 1 秒
)

func aecEnabled() bool {
	switch os.Getenv("AIRSIM_AEC") {
	case "0", "off", "false", "no":
		return false
	}
	return true
}

func aecTaps() int {
	if v := os.Getenv("AIRSIM_AEC_TAPS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 128 && n <= 4096 {
			return n
		}
	}
	return aecDefaultTaps
}

func aecDelayFrames() int {
	if v := os.Getenv("AIRSIM_AEC_DELAY"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 0 && n <= 25 {
			return n
		}
	}
	return aecDefaultDelayFrames
}

// refRing 保存最近若干帧下行，供 AEC 取延迟参考。
type refRing struct {
	mu   sync.Mutex
	buf  [][]byte
	max  int
	last atomic.Uint64
}

func newRefRing(max int) *refRing { return &refRing{max: max} }

func (r *refRing) push(frame []byte) {
	cp := make([]byte, len(frame))
	copy(cp, frame)
	r.mu.Lock()
	r.buf = append(r.buf, cp)
	if len(r.buf) > r.max {
		r.buf = r.buf[1:]
	}
	r.mu.Unlock()
	r.last.Add(1)
}

// at 返回 delay 帧之前的下行帧；数据不足返回 nil。
func (r *refRing) at(delay int) []byte {
	r.mu.Lock()
	defer r.mu.Unlock()
	idx := len(r.buf) - 1 - delay
	if idx < 0 {
		return nil
	}
	return r.buf[idx]
}

type echoCanceller struct {
	taps int
	w    []float32
	x    []float32

	processed atomic.Uint64
	updated   atomic.Uint64
}

func newEchoCanceller(taps int) *echoCanceller {
	return &echoCanceller{
		taps: taps,
		w:    make([]float32, taps),
		x:    make([]float32, taps),
	}
}

// process 原地消除 frame（上行）中的回声，ref 为对应的下行参考帧。
// Returns true if a candidate residual was rejected. Never feed an
// unstable estimate to the gain stage. The dry PCM stays in this call.
func (a *echoCanceller) process(frame, ref []byte) bool {
	n := len(frame) / 2
	if len(ref) < len(frame) {
		n = len(ref) / 2
	}
	if n == 0 || n > FrameBytes/2 {
		return false
	}
	var candidate [FrameBytes]byte
	var micEnergy, outEnergy float64
	var micPeak, outPeak float32
	for i := 0; i < n; i++ {
		x := float64(int16(binary.LittleEndian.Uint16(frame[2*i:])))
		micEnergy += x * x
	}
	// Long quiet references can make the normalized update enormous.
	// Freeze learning below -48 dBFS or with dominant near-end speech.
	powerFloor := max(float32(128*128), float32(micEnergy/float64(n))*.25) * float32(a.taps)
	const mu = 0.12     // 步长
	const leak = 0.9999 // 权重泄漏，抑制发散
	for i := 0; i < n; i++ {
		// 推入参考样本（整体左移一位）
		copy(a.x, a.x[1:])
		a.x[a.taps-1] = float32(int16(binary.LittleEndian.Uint16(ref[i*2:])))

		var y, xn float32
		for j := 0; j < a.taps; j++ {
			xv := a.x[j]
			y += a.w[j] * xv
			xn += xv * xv
		}

		mic := float32(int16(binary.LittleEndian.Uint16(frame[i*2:])))
		e := mic - y

		// 参考能量足够才更新，避免静音段把权重带偏。
		if xn > powerFloor {
			g := mu * e / (xn + 1e3)
			if g > 0.6 {
				g = 0.6
			} else if g < -0.6 {
				g = -0.6
			}
			for j := 0; j < a.taps; j++ {
				a.w[j] = a.w[j]*leak + g*a.x[j]
			}
			a.updated.Add(1)
		}

		micPeak = max(micPeak, mic, -mic)
		outPeak = max(outPeak, e, -e)
		outEnergy += float64(e) * float64(e)
		if e > 32767 || e < -32768 {
			continue
		}
		v := int16(e + 0.5)
		if e < 0 {
			v = int16(e - 0.5)
		}
		binary.LittleEndian.PutUint16(candidate[i*2:], uint16(v))
	}
	a.processed.Add(uint64(n))
	// Compare whole frames, before integer saturation or user gain.
	// Keep learning on modest residual overshoot, reset on divergence.
	if outPeak > 32767 || outPeak > micPeak*1.25+16 || outEnergy > micEnergy*1.12 {
		if outPeak > 32767 || outPeak > micPeak*3+512 {
			clear(a.w)
		}
		return true
	}
	copy(frame[:2*n], candidate[:2*n])
	return false
}

func (a *echoCanceller) stats() map[string]any {
	return map[string]any{
		"enabled":   true,
		"taps":      a.taps,
		"processed": a.processed.Load(),
		"updated":   a.updated.Load(),
	}
}

// currentAEC 供 Status 观测。
var currentAEC atomic.Pointer[echoCanceller]
