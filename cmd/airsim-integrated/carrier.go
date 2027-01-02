package main

import (
	"github.com/iniwex5/quectel-qmi-go/pkg/qmi"
	"sync/atomic"
)

// A QMI call id can be reused and need not equal the CLCC index. Bind
// explicit dial acknowledgements to the logical call, never by number.
var voiceBook atomic.Pointer[callBook]

func (b *callBook) bindDial(id string, handle uint8) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if handle == 0 || id == "" || len(b.seen) != 1 {
		return
	}
	for _, call := range b.seen {
		if call.Direction == "outgoing" && call.ID == id {
			call.qmiHandle = handle
		}
	}
}

// libqmi VoiceCallEndReason, not raw 3GPP cause numbers.
// https://freedesktop.org/software/libqmi/libqmi-glib/latest/enum.VoiceCallEndReason.html
func carrierIssue(reason uint16) string {
	switch reason {
	case 140, 157, 162, 163, 220:
		return "resources"
	case 146:
		return "busy"
	case 148:
		return "no_answer"
	case 160, 209:
		return "congestion"
	}
	return ""
}

func (b *callBook) observeVoice(info *qmi.VoiceAllCallInfo) {
	if b == nil || info == nil || len(info.Calls) != 1 {
		return
	}
	v := info.Calls[0]
	if v.ID == 0 || v.Direction != 1 || v.State != 9 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.seen) != 1 {
		return
	}
	for _, c := range b.seen {
		if c.qmiHandle != v.ID || c.Direction != "outgoing" {
			continue
		}
		for _, r := range info.EndReasons {
			if r.CallID == v.ID && c.endIssue == "" {
				c.endIssue = carrierIssue(r.Reason)
			}
		}
		c.qmiHandle = 0
		if c.ConnectedAt.IsZero() {
			c.qmiEnded = true
			pokeCallRefresh()
		}
	}
}
