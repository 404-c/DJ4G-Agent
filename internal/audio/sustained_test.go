package audio

import (
	"slices"
	"testing"
)

func TestSustainedDownlinkSilence(t *testing.T) {
	s := map[string]any{"running": true, "elapsed_ms": 12000, "capture_age_ms": 0, "input_peak": 0}
	for _, tc := range []struct {
		quiet, age int
		live, want bool
	}{{7999, 0, true, false}, {8000, 0, true, true}, {9000, 80, true, false}, {9000, 0, false, false}, {0, 0, true, false}} {
		s["down_quiet_ms"], s["capture_age_ms"], s["running"] = tc.quiet, tc.age, tc.live
		if slices.Contains(qualityHints(s, nil), "down_sustained") != tc.want {
			t.Fatal(tc)
		}
	}
}
