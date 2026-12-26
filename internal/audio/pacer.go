package audio

// 下行弹性缓冲（pacer）。
//
// 为什么需要它：模组 USB 采集是突发式的——qdc507.go 里 arecord 之所以要给
// 500ms 的 ALSA 缓冲，就是因为 UAC 包成块到达。当前实现「读到一帧就立刻写
// 给 App」，于是 App 收到的帧节奏是一紧一松的。App 侧抖动缓冲要独立吸收这种
// 冲击，缓冲一空就听成「卡一下」。
//
// 下行按 20ms 送出。允许正常突发，积压时优先移除静音。
// 短缺时最多衔接两帧周期性语音，其他声音只衰减一帧，收到新帧后从头计数。
//
// 默认关闭：用户要求通话零额外延迟，下行透明转发（0 帧缓冲）。
// 网络抖动明显时再显式开启：
//   AIRSIM_DOWNLINK_PACER=1     开启 pacer
//   AIRSIM_PACER_TARGET=3       起步水位（帧，1~20，仅开启时生效）

import (
	"context"
	"encoding/binary"
	"io"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

const (
	pacerDefaultTarget = 3
	pacerExtraDepth    = 8 // Only eight additional 20ms frames beyond target.
)

type downlinkPacer struct {
	base, stable     int
	mu               sync.Mutex
	ring             [][]byte
	target           int
	last             []byte
	hasLast          bool
	missing          int
	join             bool
	tail             int16
	sinceDrop        int
	ready            chan struct{}
	readyOnce        sync.Once
	trace            *uplinkStats
	concealed        atomic.Uint64
	syntheticSilence atomic.Uint64

	pushed   atomic.Uint64
	sent     atomic.Uint64
	dropped  atomic.Uint64
	repeats  atomic.Uint64
	depthMax atomic.Int64
	depthSum atomic.Int64
	depthN   atomic.Int64
}

func pacerEnabled() bool {
	switch os.Getenv("AIRSIM_DOWNLINK_PACER") {
	case "1", "on", "true", "yes":
		return true
	}
	return false
}

func pacerTarget() int {
	target := pacerDefaultTarget
	if v := os.Getenv("AIRSIM_PACER_TARGET"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 1 && n <= 20 {
			target = n
		}
	}
	return target
}
func newDownlinkPacer() *downlinkPacer {
	target := pacerTarget()
	return &downlinkPacer{base: target, target: target, ready: make(chan struct{}), sinceDrop: 10}
}

func (p *downlinkPacer) depth() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.ring)
}

// push 投递一帧下行。帧所有权转移给 pacer（调用方不要再改）。
func (p *downlinkPacer) push(frame []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.ring) >= p.target+pacerExtraDepth {
		p.drop(0)
	}
	p.ring = append(p.ring, frame)
	if len(p.ring) >= p.target && p.ready != nil {
		p.readyOnce.Do(func() { close(p.ready) })
	}
	p.pushed.Add(1)
	if d := len(p.ring); int64(d) > p.depthMax.Load() {
		p.depthMax.Store(int64(d))
	}
}

// Suppress a discontinuity at a splice without smoothing normal speech.
// 16 samples at 8kHz cover 2ms. Convex interpolation cannot clip.
func smoothJoin(frame []byte, tail int16) {
	if len(frame) < 32 {
		return
	}
	first := int32(int16(binary.LittleEndian.Uint16(frame)))
	if diff := first - int32(tail); diff < 128 && diff > -128 {
		return
	}
	for i := 0; i < 16; i++ {
		v := int32(int16(binary.LittleEndian.Uint16(frame[2*i:])))
		v = (int32(tail)*int32(15-i) + v*int32(i+1)) / 16
		binary.LittleEndian.PutUint16(frame[2*i:], uint16(int16(v)))
	}
}

func (p *downlinkPacer) record(kind string, value int64) {
	if p.trace == nil {
		return
	}
	p.trace.mu.Lock()
	p.trace.eventLocked(time.Now(), kind, value)
	p.trace.mu.Unlock()
}

func (p *downlinkPacer) drop(index int) {
	copy(p.ring[index:], p.ring[index+1:])
	p.ring[len(p.ring)-1] = nil
	p.ring = p.ring[:len(p.ring)-1]
	p.record("downlink_drop", int64(p.dropped.Add(1)))
	if index == 0 {
		p.join = true
	}
	p.sinceDrop = 0
}

func (p *downlinkPacer) pop() []byte {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.depthSum.Add(int64(len(p.ring)))
	p.depthN.Add(1)
	if p.base > 0 {
		if len(p.ring) == 0 {
			if p.missing == 0 && p.hasLast {
				p.target = min(20, p.base+2, p.target+1)
			}
			p.stable = 0
		} else {
			p.stable++
			if p.stable >= 500 {
				p.target = max(p.base, p.target-1)
				p.stable = 0
			}
		}
	}
	if len(p.ring) > 0 {
		frame := p.ring[0]
		p.ring[0] = nil
		p.ring = p.ring[1:]
		if p.missing > 0 || p.join {
			smoothJoin(frame, p.tail)
		}
		p.missing = 0
		p.join = false
		p.last = frame
		p.hasLast = true
		p.tail = int16(binary.LittleEndian.Uint16(frame[len(frame)-2:]))
		p.sinceDrop++
		if len(p.ring) > p.target+3 {
			// Never cut alternate syllables after a large burst. Rate-limit
			// speech cuts and prefer an actual gap over dropping speech.
			slot := -1
			for i, f := range p.ring {
				if quietPCM(f) {
					slot = i
					break
				}
			}
			if slot >= 0 {
				p.drop(slot)
			} else if p.sinceDrop >= 10 {
				p.drop(0)
			}
		}
		return frame
	}
	p.repeats.Add(1)
	p.missing++
	out := make([]byte, FrameBytes)
	if voicedGap(out, p.last, p.missing) {
		if p.missing == 1 {
			p.record("downlink_gap", int64(p.repeats.Load()))
		}
		p.concealed.Add(1)
	} else if p.missing == 1 && p.hasLast && len(p.last) == FrameBytes {
		p.record("downlink_gap", int64(p.repeats.Load()))
		p.concealed.Add(1)
		for i := 0; i < FrameBytes; i += 2 {
			v := int32(int16(binary.LittleEndian.Uint16(p.last[i:])))
			v = v * int32(FrameBytes-2-i) * 3 / (4 * FrameBytes)
			binary.LittleEndian.PutUint16(out[i:], uint16(int16(v)))
		}
		smoothJoin(out, p.tail)
	} else {
		p.syntheticSilence.Add(1)
	}
	p.tail = int16(binary.LittleEndian.Uint16(out[FrameBytes-2:]))
	return out
}

func (p *downlinkPacer) run(ctx context.Context, dst io.Writer, onWrite func([]byte)) error {
	// Send the first frame as soon as the target is reached. Do not count
	// generated silence before the first real capture as a working device.
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-p.ready:
	case <-time.After(200 * time.Millisecond):
		for p.depth() == 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(10 * time.Millisecond):
			}
		}
	}
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	type deadlineSetter interface{ SetWriteDeadline(time.Time) error }
	setter, _ := dst.(deadlineSetter)
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		frame := p.pop()
		if setter != nil {
			_ = setter.SetWriteDeadline(time.Now().Add(2 * time.Second))
		}
		if err := writeFull(dst, frame); err != nil {
			return err
		}
		p.sent.Add(1)
		if onWrite != nil {
			onWrite(frame)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func (p *downlinkPacer) stats() map[string]any {
	p.mu.Lock()
	depth, target := len(p.ring), p.target
	p.mu.Unlock()
	avg := 0.0
	if n := p.depthN.Load(); n > 0 {
		avg = float64(p.depthSum.Load()) / float64(n)
	}
	return map[string]any{
		"enabled":   true,
		"target":    target,
		"depth":     depth,
		"depth_max": p.depthMax.Load(),
		"depth_avg": avg,
		"pushed":    p.pushed.Load(),
		"sent":      p.sent.Load(),
		"dropped":   p.dropped.Load(),
		"repeated":  p.repeats.Load(),
		"concealed": p.concealed.Load(), "silence": p.syntheticSilence.Load(),
	}
}

// currentPacer 供 Status 观测当前会话的缓冲状态（无会话时为 nil）。
var currentPacer atomic.Pointer[downlinkPacer]
