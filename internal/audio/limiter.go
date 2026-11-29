package audio

import (
	"encoding/binary"
	"math"
)

// 下行软限幅。
//
// 实测录音：下行有 0.13%~1.7% 的样本贴在满刻度（32767），运营商音频本身就
// 很热，硬削波听起来发毛。这里用无记忆的软拐点传输曲线，把
// (limitKnee, 满刻度] 平滑压缩到 (limitKnee, limitCeiling]：
//   - 不引入前瞻、不增加缓冲，接通延迟不变（用户明确不要抖动缓冲）
//   - 拐点以下完全不动，音量不变
//   - 拐点以上最多压 ~0.8dB，听不出压缩，但削波消失
const (
	limitKnee    = 24576.0 // -2.5 dBFS，从这里开始软压缩
	limitCeiling = 31000.0 // -0.5 dBFS，上限
)

// limitDownlink 就地把一帧 S16LE 里超过软拐点的样本压下来，返回被压的样本数。
// 0 dB 增益时同样执行：满刻度样本本身就是硬削波，必须处理。
func limitDownlink(frame []byte) uint64 {
	var limited uint64
	for i := 0; i+1 < len(frame); i += 2 {
		x := float64(int16(binary.LittleEndian.Uint16(frame[i:])))
		a := math.Abs(x)
		if a <= limitKnee {
			continue
		}
		y := limitKnee + (limitCeiling-limitKnee)*math.Tanh((a-limitKnee)/(limitCeiling-limitKnee))
		if y > limitCeiling {
			y = limitCeiling
		}
		if x < 0 {
			y = -y
		}
		binary.LittleEndian.PutUint16(frame[i:], uint16(int16(math.Round(y))))
		limited++
	}
	return limited
}
