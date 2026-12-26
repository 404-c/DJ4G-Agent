package main

import (
	"errors"
	"maps"
	"time"
)

// A periodic scan cannot establish when the modem first received a stored
// message. Only treat it as backfill when even the newest plausible timestamp
// is old. Live modem indications may have an old carrier timestamp.
const alertWindow = 15 * time.Minute

func arrivalTime(scanned bool, sent, now time.Time) (time.Time, bool) {
	if scanned && now.Sub(sent) > alertWindow {
		return sent, true
	}
	return now, false
}

func partKey(owner, sender, text string, ts time.Time, part concatInfo) string {
	if !part.IsConcat {
		return "r50:" + smsDigest(owner, sender, ts.Unix(), text)
	}
	return smsDigest(smsDigest(owner, sender, part.Ref, part.Bits, part.Total), part.Seq, ts.Unix(), text)
}

type slotStates map[string]string

func (states slotStates) summary() string {
	if len(states) == 0 {
		return ""
	}
	retained, unknown := false, false
	for _, state := range states {
		switch state {
		case "released":
		case "retained":
			retained = true
		case "deferred":
			return "deferred"
		default:
			unknown = true
		}
	}
	if unknown {
		return "unknown"
	}
	if retained {
		return "retained"
	}
	return "released"
}

// Use an opaque receipt, never an inherently reusable SIM/ME index, to
// reconcile the result of the guarded modem command with a committed row.
func (s *store) recordSlot(receipt, state string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failed {
		return errors.New("sms store unavailable")
	}
	for k, m := range s.msgs {
		if previous, ok := m.Slots[receipt]; ok {
			if previous == state || previous == "released" {
				return nil
			}
			next := *m
			next.Slots = maps.Clone(m.Slots)
			next.Slots[receipt] = state
			s.msgs[k] = &next
			if err := savePrivateJSON(s.path, s.msgs); err != nil {
				s.msgs[k] = m
				if errors.Is(err, errSMSCommitUncertain) {
					s.failed = true
				}
				return err
			}
			return nil
		}
	}
	// A segment may be released after durable journaling, before the other
	// segments arrive. Its result will travel into the completed message.
	for k, g := range s.pending {
		if previous, ok := g.Slots[receipt]; ok && !g.Done {
			if previous == state || previous == "released" {
				return nil
			}
			next := *g
			next.Slots = maps.Clone(g.Slots)
			next.Slots[receipt] = state
			return s.writePendingLocked(k, &next)
		}
	}
	return nil // older archive or record explicitly deleted
}

func (s *store) receive(owner, sender, text string, ts time.Time, c concatInfo, now time.Time) (*smsMessage, error) {
	return s.receiveFrom(owner, sender, text, ts, c, now, false)
}
