package main

import (
	"sync/atomic"
	"time"
)

// Never refresh the timestamp of a cached radio reading, or assign it to
// another subscription on a single-slot modem.
type radioSample struct {
	owner      string
	dbm, level int
	at         int64
}

var widgetSignal atomic.Pointer[radioSample]

func radioLevel(dbm int) int {
	for i, minDBM := range []int{-79, -89, -99, -109} {
		if dbm >= minDBM {
			return 4 - i
		}
	}
	return 0
}
func rememberSignal(owner string, dbm int, now time.Time) {
	if owner == "" || owner != currentOwner() || dbm < -113 || dbm > -51 {
		return
	}
	widgetSignal.Store(&radioSample{owner, dbm, radioLevel(dbm), now.UnixMilli()})
}
func attachSignal(out map[string]any, owner string, now time.Time) {
	sample := widgetSignal.Load()
	if sample == nil || sample.owner != owner || currentOwner() != owner || now.UnixMilli() < sample.at || now.UnixMilli()-sample.at > 60000 {
		return
	}
	slots, _ := out["sim_slots"].([]any)
	if len(slots) != 1 {
		return
	}
	slot, _ := slots[0].(map[string]any)
	if slot["id"] != lineFor(owner).Account {
		return
	}
	out["signal_dbm"] = sample.dbm
	out["signal_level"] = sample.level
	out["signal_observed_at_ms"] = sample.at
	slot["signal"] = map[string]any{"level": sample.level, "observed_at_ms": sample.at}
}
