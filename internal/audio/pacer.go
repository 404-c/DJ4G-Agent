package audio

// 下行弹性缓冲（pacer）。
//
// 为什么需要它：模组 USB 采集是突发式的——qdc507.go 里 arecord 之所以要给
// 500ms 的 ALSA 缓冲，就是因为 UAC 包成块到达。当前实现「读到一帧就立刻写
// 给 App」，于是 App 收到的帧节奏是一紧一松的。App 侧抖动缓冲要独立吸收这种
// 冲击，缓冲一空就听成「卡一下」。
//
// 这里把下行改成固定 20ms 节奏输出，用自适应水位吸收突发：
//   - 起步攒 target 帧（默认 3 帧 ≈ 60ms）再开闸，相当于给 App 前置一个
//     60ms 的弹性池；
//   - 队列积压超过 target+3 时丢掉最旧一帧追平，避免延迟越攒越大；
//   - 队列空了就重复上一帧并按 0.7 衰减，再接静音，避免断崖式跳变
//     （直接补零在听感上就是一记「咔」）。
//
// 默认关闭：用户要求通话零额外延迟，下行透明转发（0 帧缓冲）。
// 网络抖动明显时再显式开启：
//   AIRSIM_DOWNLINK_PACER=1     开启 pacer
//   AIRSIM_PACER_TARGET=3       起步水位（帧，1~20，仅开启时生效）

import (
	"context"
	"encoding/binary"
	"io"
	"log"
	"os"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

const (
	pacerDefaultTarget = 3
	pacerMaxDepth      = 40 // 1 秒，超过说明上游在狂灌，直接丢最旧
)

type downlinkPacer struct {
	mu      sync.Mutex
	ring    [][]byte
	target  int
	last    []byte
	hasLast bool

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

func newDownlinkPacer() *downlinkPacer {
	target := pacerDefaultTarget
	if v := os.Getenv("AIRSIM_PACER_TARGET"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n >= 1 && n <= 20 {
			target = n
		}
	}
	return &downlinkPacer{target: target}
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
	if len(p.ring) >= pacerMaxDepth {
		// 上游灌得太猛：丢最旧，保证延迟不无界增长。
		p.ring = p.ring[1:]
		p.dropped.Add(1)
	}
	p.ring = append(p.ring, frame)
	p.pushed.Add(1)
	if d := len(p.ring); int64(d) > p.depthMax.Load() {
		p.depthMax.Store(int64(d))
	}
}

// pop 取出下一帧；队列空时返回重复帧（衰减）或静音。
func (p *downlinkPacer) pop() []byte {
	p.mu.Lock()
	defer p.mu.Unlock()

	p.depthSum.Add(int64(len(p.ring)))
	p.depthN.Add(1)

	if len(p.ring) > 0 {
		frame := p.ring[0]
		p.ring = p.ring[1:]
		p.last = frame
		p.hasLast = true
		// 水位偏高：多丢一帧追平，把积压延迟吃掉。
		if len(p.ring) > p.target+3 {
			p.ring = p.ring[1:]
			p.dropped.Add(1)
		}
		return frame
	}

	p.repeats.Add(1)
	if !p.hasLast || len(p.last) == 0 {
		return make([]byte, FrameBytes)
	}
	// 重复上一帧，10 帧内线性衰减到零，听感上像自然收尾而不是断崖。
	decay := p.repeats.Load()
	factor := int64(1)
	if decay < 4 {
		factor = int64(70)
	} else if decay < 8 {
		factor = int64(35)
	} else {
		factor = 0
	}
	out := make([]byte, len(p.last))
	if factor > 0 {
		for i := 0; i+1 < len(p.last); i += 2 {
			v := int64(int16(binary.LittleEndian.Uint16(p.last[i:])))
			v = v * factor / 100
			binary.LittleEndian.PutUint16(out[i:], uint16(int16(v)))
		}
	}
	return out
}

// run 以 20ms 节奏把队列里的帧写给 App。
func (p *downlinkPacer) run(ctx context.Context, dst io.Writer, onWrite func()) {
	// 起步先攒够 target 帧，最多等 200ms：媒体还没建好时不要空转补零。
	start := time.Now()
	for time.Since(start) < 200*time.Millisecond {
		if p.depth() >= p.target {
			break
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(5 * time.Millisecond):
		}
	}

	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	type deadlineSetter interface{ SetWriteDeadline(time.Time) error }
	setter, _ := dst.(deadlineSetter)

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			frame := p.pop()
			if setter != nil {
				_ = setter.SetWriteDeadline(time.Now().Add(2 * time.Second))
			}
			if err := writeFull(dst, frame); err != nil {
				return
			}
			p.sent.Add(1)
			if onWrite != nil {
				onWrite()
			}
		}
	}
}

func (p *downlinkPacer) stats() map[string]any {
	p.mu.Lock()
	depth := len(p.ring)
	p.mu.Unlock()
	avg := 0.0
	if n := p.depthN.Load(); n > 0 {
		avg = float64(p.depthSum.Load()) / float64(n)
	}
	return map[string]any{
		"enabled":   true,
		"target":    p.target,
		"depth":     depth,
		"depth_max": p.depthMax.Load(),
		"depth_avg": avg,
		"pushed":    p.pushed.Load(),
		"sent":      p.sent.Load(),
		"dropped":   p.dropped.Load(),
		"repeated":  p.repeats.Load(),
	}
}

// currentPacer 供 Status 观测当前会话的缓冲状态（无会话时为 nil）。
var currentPacer atomic.Pointer[downlinkPacer]

func startDownlinkPacer(ctx context.Context, dst io.Writer, onWrite func()) *downlinkPacer {
	p := newDownlinkPacer()
	currentPacer.Store(p)
	go func() {
		defer currentPacer.CompareAndSwap(p, nil)
		p.run(ctx, dst, onWrite)
	}()
	log.Printf("[pcm] downlink pacer enabled (target=%d frames)", p.target)
	return p
}
