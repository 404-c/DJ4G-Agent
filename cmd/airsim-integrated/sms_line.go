package main

import (
	"errors"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode"
)

// Account is scoped to this gateway and SIM. SubID is a local compatibility
// index, NOT an Android subscription, and is never used to authorize a send.
type smsLine struct {
	Account string `json:"account"`
	AgentID string `json:"source_agent_id,omitempty"`
	SubID   int    `json:"sub_id"`
	Number  string `json:"number,omitempty"`
	Carrier string `json:"carrier,omitempty"`
}
type observedLine struct {
	line smsLine
	at   time.Time
}

var observedSMSLine atomic.Pointer[observedLine]

func lineFor(owner string) smsLine {
	if owner == "" {
		return smsLine{}
	}
	key := smsDigest("dj4g-sms-line-v1", localAgentID, owner)
	n, _ := strconv.ParseUint(key[:8], 16, 32)
	return smsLine{Account: "dj4g-" + key[:24], AgentID: localAgentID, SubID: int(n%2147483646) + 1}
}
func currentOwner() string {
	if v := currentCard.Load(); v != nil && time.Since(v.at) < 2*time.Minute {
		return v.id
	}
	return ""
}
func lineSnapshot(owner string) smsLine {
	line := lineFor(owner)
	if meta := observedSMSLine.Load(); line.Account != "" && meta != nil && meta.line.Account == line.Account && time.Since(meta.at) < 2*time.Minute {
		return meta.line
	}
	return line
}

// Never fill an old delivery with today's phone number. Metadata is optional
// and can be attached only to the observed card at ingestion time.
func observeLine(owner, number, carrier string) {
	if owner == "" || currentOwner() != owner {
		return
	}
	line := lineFor(owner)
	v := strings.TrimSpace(number)
	digits := strings.TrimPrefix(v, "+")
	if len(digits) >= 7 && len(digits) <= 20 && digits == digitsOnly(v) {
		line.Number = v
	}
	if v := strings.TrimSpace(carrier); len(v) <= 100 && strings.IndexFunc(v, unicode.IsControl) < 0 {
		line.Carrier = v
	}
	observedSMSLine.Store(&observedLine{line, time.Now()})
}
func (m *smsMessage) line() smsLine {
	if m.Line == nil {
		return smsLine{}
	}
	return *m.Line
}
func (l smsLine) slot() map[string]any {
	slot := map[string]any{"id": l.Account, "label": "SIM 1", "number": l.Number, "carrier_name": l.Carrier, "slot_index": 0, "default": true, "is_embedded": false, "is_default_voice": true, "is_default_sms": true}
	if l.SubID > 0 {
		slot["sub_id"] = l.SubID
	}
	return slot
}

var errSMSLine = errors.New("SMS line unavailable or changed")

type smsTargetLine struct {
	Account        string `json:"sim_account"`
	ReplyID        string `json:"reply_id"`
	ConfirmUnbound bool   `json:"confirm_unbound"`
	TargetAgent    string `json:"target_agent_id"`
}

// The client may supply an opaque account, never a raw SIM identifier.
// Preserve the original single-slot protocol for older non-reply requests.
func (s *store) expectedLine(phone string, target smsTargetLine) (string, error) {
	if target.TargetAgent != "" && target.TargetAgent != localAgentID {
		return "", errSMSLine
	}
	if target.ReplyID == "" {
		if target.ConfirmUnbound {
			return "", errSMSLine
		}
		if target.Account == "sim1" {
			return "", nil
		}
		return target.Account, nil
	}
	if len(target.ReplyID) != 32 || target.Account == "" || target.Account == "sim1" {
		return "", errSMSLine
	}
	m := s.webMessage(target.ReplyID)
	if m == nil || normalizeDialNumber(m.smsPeer()) != phone {
		return "", errSMSLine
	}
	original := m.line().Account
	if original == "" && !target.ConfirmUnbound || original != "" && original != target.Account {
		return "", errSMSLine
	}
	return target.Account, nil
}
func (m *smsMessage) smsPeer() string {
	p := m.Sender
	if m.Type == 2 {
		p = m.Recipient
	}
	if p == "" {
		p = m.Peer
	}
	return p
}
func verifySMSLine(account string, run func(string, time.Duration) (string, error)) error {
	if account == "" {
		return nil
	}
	if callActiveFlag.Load() {
		return errSMSBusy
	}
	if lineFor(scopeFromModem(run)).Account != account {
		return errSMSLine
	}
	return nil
}
