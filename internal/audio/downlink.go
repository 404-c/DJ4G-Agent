package audio

// QDC507（UAC）语音下行电平校准。
//
// 实测模组 USB 语音输出比正常通话音量高约 12 dB：活动段 RMS 约 -9 dBFS，
// 软限幅前 7~12% 的样本超过 -2.5 dBFS、峰值贴满刻度。早媒体和双向通话
// 都要做同样的固定衰减，再走无延迟软限幅，否则听感是「又响又劈、听不清」。
// 可用 AIRSIM_DOWNLINK_ATTEN_DB 调整（-40..0），方便实机校准。

import (
	"encoding/binary"
	"math"
	"os"
	"strconv"
)

func downlinkAttenuation() (float64, string) {
	db := -12.0
	if v := os.Getenv("AIRSIM_DOWNLINK_ATTEN_DB"); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil && f >= -40 && f <= 0 {
			db = f
		}
	}
	return math.Pow(10, db/20), strconv.FormatFloat(db, 'f', 1, 64)
}

// Capture only numeric levels before calibration. Rounded, attenuated
// samples cannot reliably distinguish a near-rail value from a rail hit.
type captureLevels struct {
	samples, fullScale int64
	peak               int
}

// applyDownlinkAttenuation 逐样本乘固定增益（就地修改 S16LE 帧）。
// 无缓冲、无前瞻，不增加任何延迟。
func applyDownlinkAttenuation(frame []byte, gain float64) captureLevels {
	level := captureLevels{samples: int64(len(frame) / 2)}
	for i := 0; i+1 < len(frame); i += 2 {
		raw := int(int16(binary.LittleEndian.Uint16(frame[i:])))
		level.peak = max(level.peak, raw, -raw)
		if raw == -32768 || raw == 32767 {
			level.fullScale++
		}
		v := math.Round(float64(raw) * gain)
		if v > 32767 {
			v = 32767
		} else if v < -32768 {
			v = -32768
		}
		binary.LittleEndian.PutUint16(frame[i:], uint16(int16(v)))
	}
	return level
}
