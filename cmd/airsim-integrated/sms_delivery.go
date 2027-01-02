package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
)

// Only the signed gateway injects this header. Do not keep a client secret,
// phone number, or address in the local acknowledgement set.
func smsReader(r *http.Request) string {
	return smsDigest("inbox", r.Header.Get("X-AirSIM-Internal-Call-Owner"))[:32]
}

const inboxBatch = 100

func (s *store) inbox(owner string) []*smsMessage {
	msgs := s.list()
	pending := msgs[:0]
	for _, m := range msgs {
		if !slices.Contains(m.Ack, owner) {
			pending = append(pending, m)
		}
	}
	// Serve a bounded array even to clients without paging parameters. Their
	// next poll after a successful save advances to the next unacknowledged set.
	if len(pending) > inboxBatch {
		pending = pending[:inboxBatch]
	}
	return pending
}
func (s *store) smsRevision() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.revision
}

func (s *store) progress(owner string) (uint64, int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	count := 0
	for _, m := range s.msgs {
		if m.total <= 1 && !slices.Contains(m.Ack, owner) {
			count++
		}
	}
	return s.revision, count
}
func (s *store) confirm(owner string, ids []string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failed {
		return 0, errors.New("unavailable")
	}
	wanted := map[string]bool{}
	for _, id := range ids {
		wanted[id] = true
	}
	old := map[string]*smsMessage{}
	n := 0
	for k, m := range s.msgs {
		if m.total > 1 {
			continue
		}
		id := m.Delivery
		if id == "" {
			id = phoneSMS(m).DeliveryID
		}
		if !wanted[id] {
			continue
		}
		n++
		delete(wanted, id)
		if slices.Contains(m.Ack, owner) {
			continue
		}
		next := *m
		next.Ack = append(slices.Clone(m.Ack), owner)
		old[k] = m
		s.msgs[k] = &next
	}
	if len(old) > 0 {
		if err := savePrivateJSON(s.path, s.msgs); err != nil {
			for k, m := range old {
				s.msgs[k] = m
			}
			if errors.Is(err, errSMSCommitUncertain) {
				s.failed = true
			}
			return 0, err
		}
		s.revision++
	}
	return n, nil
}
func (s *server) handleSMSAck(w http.ResponseWriter, r *http.Request) {
	var in struct {
		IDs []string `json:"ids"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in) != nil {
		http.Error(w, "invalid receipt", 400)
		return
	}
	ack, err := db.confirm(smsReader(r), in.IDs)
	if err != nil {
		http.Error(w, "receipt unavailable", 503)
		return
	}
	vWriteJSON(w, 200, map[string]any{"ok": true, "acknowledged": ack, "failed": len(in.IDs) - ack, "deleted": 0})
}

// New opaque delivery identifiers do not encode sender, timestamp or body.
// Keep older identifiers stable when upgrading an existing archive.
func phoneSMS(m *smsMessage) smsItem {
	v := toSMS(&hideckSMS{m.ID, m.Peer, m.Sender, m.Recipient, m.Content, m.Type, m.Timestamp})
	v.Received = m.Received
	line := m.line()
	// Slot 1 alone cannot identify a historical SIM. Do not let iOS merge
	// unbound legacy deliveries into the current subscription.
	if line.Account == "" {
		v.SimSlot = ""
		line = smsLine{}
	}
	if line.Account != "" && line.AgentID == localAgentID && line.SubID == 0 {
		if known := lineFor(currentOwner()); known.Account == line.Account {
			line.SubID = known.SubID
		}
	}
	if line.AgentID != "" {
		v.AgentID = line.AgentID
	}
	v.SimNumber, v.SimCarrier, v.SimSubID = line.Number, line.Carrier, line.SubID
	if m.Delivery != "" {
		v.DeliveryID = m.Delivery
	}
	return v
}
func writePhoneInbox(w http.ResponseWriter, r *http.Request) ([]*smsMessage, bool) {
	q := r.URL.Query()
	if !q.Has("after_id") && !q.Has("limit") {
		return db.inbox(smsReader(r)), true
	}
	after, limit := int64(0), inboxBatch
	var err error
	if q.Has("after_id") {
		after, err = strconv.ParseInt(q.Get("after_id"), 10, 64)
	}
	if err == nil && q.Has("limit") {
		limit, err = strconv.Atoi(q.Get("limit"))
	}
	if err != nil || after < 0 || limit < 1 || limit > 200 {
		http.Error(w, "invalid cursor", 400)
		return nil, false
	}
	msgs := db.list()
	slices.SortFunc(msgs, func(a, b *smsMessage) int {
		if a.ID < b.ID {
			return -1
		}
		if a.ID > b.ID {
			return 1
		}
		return 0
	})
	start := 0
	for start < len(msgs) && msgs[start].ID <= after {
		start++
	}
	msgs = msgs[start:min(len(msgs), start+limit)]
	if len(msgs) > 0 {
		w.Header().Set("X-Next-ID", strconv.FormatInt(msgs[len(msgs)-1].ID, 10))
	}
	return msgs, true
}
