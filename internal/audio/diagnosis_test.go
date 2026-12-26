package audio

import (
	"slices"
	"testing"
)

func TestQualityHints(t *testing.T) {
	s := map[string]any{"running": true, "elapsed_ms": int64(3000), "input_peak": 0, "received_frames": int64(150), "sent_downlink_frames": int64(150)}
	check := func(want ...string) {
		t.Helper()
		if got := qualityHints(s, nil); !slices.Equal(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
	check()
	s["receive_age_ms"] = int64(-1)
	s["capture_age_ms"] = int64(2000)
	check("client_input", "device_input")
	if got := qualityHints(s, map[string]any{"age_ms": int64(2100)}); got[0] != "cloud_input" {
		t.Fatal(got)
	}
	s["receive_age_ms"] = 0
	s["capture_age_ms"] = 0
	s["write_age_ms"] = 2200
	s["send_age_ms"] = -1
	check("device_output", "client_output")
	s["running"] = false
	check()
	s["raw_downlink_full_scale_samples"] = uint64(62)
	s["raw_downlink_samples"] = int64(60000)
	s["uplink_full_scale_samples"] = int64(40)
	s["read_gaps_80ms"] = 3
	s["downlink_pacer"] = map[string]any{"dropped": uint64(8)}
	check("up_jitter", "down_jitter", "up_clip", "down_clip")
	s["elapsed_ms"] = 1999
	check()
}
