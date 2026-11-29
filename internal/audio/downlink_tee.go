// downlink_tee.go：把活动会话的下行帧广播给早媒体流。
//
// QDC507 的 UAC 采集只有一个端点：早媒体自己开采集会和 App 的常规 PCM
// 会话互抢，导致早媒体拿到静音（运营商提示音听不到）。这里改为让早媒体
// 订阅会话的下行帧，单一采集、两路消费。
package audio

import "sync"

var (
	teeMu   sync.Mutex
	teeSubs = map[chan []byte]struct{}{}
)

// SubscribeDownlink 订阅会话下行帧；取消函数用于退订。
func SubscribeDownlink() (<-chan []byte, func()) {
	ch := make(chan []byte, 64)
	teeMu.Lock()
	teeSubs[ch] = struct{}{}
	teeMu.Unlock()
	return ch, func() {
		teeMu.Lock()
		delete(teeSubs, ch)
		teeMu.Unlock()
	}
}

// publishDownlink 复制一帧给所有订阅者（非阻塞，慢消费者丢帧）。
func publishDownlink(frame []byte) {
	teeMu.Lock()
	defer teeMu.Unlock()
	if len(teeSubs) == 0 {
		return
	}
	for ch := range teeSubs {
		cp := make([]byte, len(frame))
		copy(cp, frame)
		select {
		case ch <- cp:
		default:
		}
	}
}
