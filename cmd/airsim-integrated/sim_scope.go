package main

import (
	"strings"
	"sync/atomic"
	"time"
)

// Only an exact positive CPIN line proves readiness. Unknown and absent
// states never authorize a reset.
func simStateFromAT(raw string, err error) string {
	for _, line := range strings.Split(strings.ToUpper(raw), "\n") {
		line = strings.TrimSpace(line)
		if val, ok := strings.CutPrefix(line, "+CPIN:"); ok {
			switch strings.TrimSpace(val) {
			case "READY":
				if err == nil {
					return "ready"
				}
			case "SIM PIN", "SIM PUK", "SIM PIN2", "SIM PUK2", "PH-NET PIN", "PH-NET PUK":
				return "locked"
			case "NOT READY":
				return "unreadable"
			}
		}
		if val, ok := strings.CutPrefix(line, "+CME ERROR:"); ok {
			switch strings.TrimSpace(val) {
			case "10", "SIM NOT INSERTED":
				return "absent"
			case "11", "12", "SIM PIN REQUIRED", "SIM PUK REQUIRED":
				return "locked"
			case "13", "14", "SIM FAILURE", "SIM BUSY":
				return "unreadable"
			}
		}
	}
	return "unknown"
}

func parseSIMID(raw string) string {
	for _, row := range strings.Split(raw, "\n") {
		if value, ok := strings.CutPrefix(strings.TrimSpace(row), "+QCCID:"); ok {
			// This modem can return hexadecimal nibbles inside the ICCID.
			// Preserve all nibbles (including padding) and canonicalize case only.
			v := strings.ToUpper(strings.Trim(strings.TrimSpace(value), "\""))
			if len(v) >= 16 && len(v) <= 22 && strings.Trim(v, "0123456789ABCDEF") == "" && strings.Trim(v, "0F") != "" {
				return v
			}
		}
	}
	return ""
}

type simScopeCache struct {
	id string
	at time.Time
}

var currentCard atomic.Pointer[simScopeCache]

func rememberCard(id string) string {
	owner := ""
	if id != "" {
		owner = smsDigest("SIM", id)
	}
	currentCard.Store(&simScopeCache{owner, time.Now()})
	return owner
}
func scopeFromModem(run func(string, time.Duration) (string, error)) string {
	raw, e := run("AT+QCCID", 2*time.Second)
	if e != nil {
		return rememberCard("")
	}
	return rememberCard(parseSIMID(raw))
}
func smsScope() string {
	if callActiveFlag.Load() {
		if c := currentCard.Load(); c != nil && time.Since(c.at) < 2*time.Minute {
			return c.id
		}
		return ""
	}
	return scopeFromModem(at)
}
