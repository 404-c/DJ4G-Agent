package audio

// 早媒体的生命周期跟踪。
//
// 早媒体（recvonly）在 App 接听时必须立刻让出音频端点：它同时持有
// b.busy 和网关侧的 earlyStreamDone。一旦它的 Close 卡住，接听的双向会话
// 就拿不到端点，而后续每一通都会因为端点被占而彻底无声（必须重启 Agent
// 才能恢复）。这里把当前早媒体登记下来，双向会话在等端点时可以把已过期
// 的那一路直接关掉，让端点回到可用状态。

import (
	"io"
	"log"
	"sync"
	"sync/atomic"
	"time"
)

// trackedEarly 包装早媒体读流：Read 透传，Close 只执行一次并注销登记。
type trackedEarly struct {
	inner   io.ReadCloser
	started time.Time
	once    sync.Once
	err     error
}

var earlyCurrent atomic.Pointer[trackedEarly]

func trackEarly(inner io.ReadCloser) *trackedEarly {
	t := &trackedEarly{inner: inner, started: time.Now()}
	earlyCurrent.Store(t)
	return t
}

func (t *trackedEarly) Read(p []byte) (int, error) { return t.inner.Read(p) }

func (t *trackedEarly) Close() error {
	t.once.Do(func() {
		if earlyCurrent.Load() == t {
			earlyCurrent.Store(nil)
		}
		t.err = t.inner.Close()
	})
	return t.err
}

// earlyOpenFor 返回当前早媒体已经打开了多久；没有早媒体时返回 0。
func earlyOpenFor() time.Duration {
	t := earlyCurrent.Load()
	if t == nil {
		return 0
	}
	return time.Since(t.started)
}

// kickStaleEarly 关闭已经打开至少 minAge 的早媒体流。
// 只有双向会话在等端点时才会调用：此时 App 已经接听，早媒体早已没有用途，
// 关掉它不会影响任何提示音播放（振铃阶段不会有双向会话）。
func kickStaleEarly(minAge time.Duration) bool {
	t := earlyCurrent.Load()
	if t == nil {
		return false
	}
	age := time.Since(t.started)
	if age < minAge {
		return false
	}
	log.Printf("[early] kicking stale early media (open %s) to free the audio endpoint", age.Round(100*time.Millisecond))
	if err := t.Close(); err != nil {
		log.Printf("[early] stale early media close: %v", err)
	}
	return true
}
