package audio

// Use a single in-process session snapshot, never lifetime counters or PCM.
// A silent stream is still a stream. Only live sessions have meaningful ages.
func qualityHints(s, cloud map[string]any) []string {
	hints := []string{}
	count := func(m map[string]any, k string) int64 {
		switch v := m[k].(type) {
		case int64:
			return v
		case uint64:
			return int64(v)
		case int:
			return int64(v)
		}
		return 0
	}
	if count(s, "elapsed_ms") < 2000 {
		return hints
	}
	stalled := func(m map[string]any, key string) bool { age := count(m, key); return age < 0 || age >= 2000 }
	if s["running"] == true {
		if count(s, "up_quiet_ms") >= 4000 && count(s, "capture_peak") > 100 {
			hints = append(hints, "up_quiet")
		}
		// Both ends can be quiet. Do not require local speech to detect a
		// continuous silent downlink. A missing stream is handled below.
		if count(s, "down_quiet_ms") >= 8000 && count(s, "capture_age_ms") >= 0 && count(s, "capture_age_ms") < 80 {
			hints = append(hints, "down_sustained")
		} else if count(s, "down_quiet_ms") >= 4000 && count(s, "input_peak") > 100 {
			hints = append(hints, "down_quiet")
		}
		switch {
		case stalled(cloud, "age_ms"):
			hints = append(hints, "cloud_input")
		case stalled(s, "receive_age_ms"):
			hints = append(hints, "client_input")
		case stalled(s, "write_age_ms"):
			hints = append(hints, "device_output")
		}
		switch {
		case stalled(s, "capture_age_ms"):
			hints = append(hints, "device_input")
		case stalled(s, "send_age_ms"):
			hints = append(hints, "client_output")
		}
	}
	if count(s, "pipe_write_errors") > 0 || count(s, "slow_pipe_writes_40ms") >= 3 {
		hints = append(hints, "device_write")
	}
	// Buffered microphone callbacks routinely span 100 ms. Use actual
	// playout trouble for those sessions, and keep reporting raw gaps.
	unbufferedGaps := s["buffered"] != true && count(s, "read_gaps_80ms") >= 3
	if unbufferedGaps || count(s, "max_read_gap_ms") >= 250 || count(s, "dropped_frames") >= 5 || count(s, "underflows")-count(s, "underflows_after_quiet") >= 2 || count(s, "playout_fill_frames")-count(s, "reserve_frames") >= 5 {
		hints = append(hints, "up_jitter")
	}
	paced, _ := s["downlink_pacer"].(map[string]any)
	if count(s, "capture_gaps_80ms") >= 3 || count(paced, "dropped") >= 5 {
		hints = append(hints, "down_jitter")
	}
	// Multiple samples at full scale, at least 0.1% of samples in this leg.
	clipped := func(key string, n int64) bool { full := count(s, key); return n > 0 && full >= 16 && full*1000 >= n }
	if clipped("uplink_full_scale_samples", count(s, "received_frames")*(FrameBytes/2)) || clipped("output_full_scale_samples", count(s, "written_frames")*(FrameBytes/2)) {
		hints = append(hints, "up_clip")
	}
	if clipped("raw_downlink_full_scale_samples", count(s, "raw_downlink_samples")) {
		hints = append(hints, "down_clip")
	}
	return hints
}
