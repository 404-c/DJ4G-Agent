package main

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// The public SMS list remains a flat r49-compatible map. A separate private
// journal stores partial deliveries and recent fragment receipts. Commit
// complete messages before retiring the journal so a crash can only replay.
const fragmentWindow = 10 * time.Minute
const receiptTTL = 24 * time.Hour

type pendingSMS struct {
	Owner            string `json:",omitempty"`
	Sender           string
	Total            int
	First, Timestamp time.Time
	Parts            map[int]string
	Receipts         map[int]string
	Done             bool
	Slots            slotStates `json:",omitempty"`
	Backfill         bool       `json:",omitempty"`
}

func newSMSStore(path string) *store {
	return &store{path: path, msgs: make(map[string]*smsMessage), next: 1, pending: make(map[string]*pendingSMS)}
}

// A failed directory sync happens after a successful rename. Do not
// overwrite that file with a stale in-memory copy on a later request.
var errSMSCommitUncertain = errors.New("SMS directory sync failed")

func savePrivateJSON(path string, value any) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".sms-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(value)
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return err
	}
	d, err := os.Open(dir)
	if err != nil {
		return errSMSCommitUncertain
	}
	defer d.Close()
	if d.Sync() != nil {
		return errSMSCommitUncertain
	}
	return nil
}

func readSMSJSON(path string, dst any) error {
	data, e := os.ReadFile(path)
	if os.IsNotExist(e) {
		return nil
	}
	if e != nil {
		return e
	}
	return json.Unmarshal(data, dst)
}

// Advance the durable lower bound before dropping the highest ID. A failed
// delete may leave gaps but cannot make a future message reuse an old cursor.
func (s *store) preserveCursorLocked() error {
	return savePrivateJSON(s.path+".next", s.next)
}

func (s *store) load() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failed = true
	messages := make(map[string]*smsMessage)
	pending := make(map[string]*pendingSMS)
	if err := readSMSJSON(s.path, &messages); err != nil {
		return err
	}
	if messages == nil {
		return errors.New("empty sms database")
	}
	// Keep after_id valid even if the latest row was deleted before restart.
	if err := readSMSJSON(s.path+".next", &s.next); err != nil {
		return err
	}
	if s.next < 1 {
		return errors.New("invalid sms cursor")
	}
	for _, m := range messages {
		if m == nil {
			return errors.New("nil message")
		}
		if m.ID >= s.next {
			s.next = m.ID + 1
		}
	}
	ids := make(map[int64]bool)
	for key, m := range messages {
		if ids[m.ID] || m.ID <= 0 {
			m.ID = s.next
			s.next++
		}
		ids[m.ID] = true
		m.key = key
	}
	s.msgs = messages
	if err := readSMSJSON(s.path+".pending", &pending); err != nil {
		return err
	}
	if pending == nil {
		return errors.New("invalid sms journal")
	}
	for _, g := range pending {
		if g == nil || g.Total < 2 || g.Total > 255 || g.First.IsZero() || g.Receipts == nil || (!g.Done && g.Parts == nil) {
			return errors.New("invalid sms group")
		}
		for seq := range g.Parts {
			if seq < 1 || seq > g.Total || g.Receipts[seq] == "" {
				return errors.New("invalid sms segment")
			}
		}
	}
	s.pending = pending
	s.failed = false
	return nil
}

// Length-prefixed JSON tuples avoid ambiguous joins. Scope is a local digest,
// never the SIM identifier itself. No message text appears in new map keys.
func smsDigest(values ...any) string {
	b, _ := json.Marshal(values)
	return fmt.Sprintf("%x", sha256.Sum256(b))
}

func (s *store) commitLocked(key, sender, text string, ts time.Time, owner string, received time.Time, scanned bool, slots slotStates) (*smsMessage, error) {
	if _, present := s.msgs[key]; present {
		return nil, nil
	}
	if result, ok := mmsNotifyContent(text); ok {
		text = result
	}
	stamp := ts.Format(time.RFC3339)
	// r49 used a plain key. Preserve existing messages and suppress replay.
	if _, ok := s.msgs[fmt.Sprintf("sms|%s|%s|1|%s", sender, stamp, text)]; ok {
		return nil, nil
	}
	m := &smsMessage{ID: s.next, key: key, Sender: sender, Peer: normPeer(sender), Content: text, Type: 1, Timestamp: stamp}
	line := lineSnapshot(owner)
	m.Line = &line
	m.Unread = true
	m.Delivery = "dj4g-" + rand.Text()
	arrival, old := arrivalTime(scanned, ts, received)
	m.Slots = slots
	m.Received = arrival.UnixMilli()
	if old {
		m.Push = &smsJob{State: "history", Received: m.Received}
	} else {
		m.Push = s.newNotification(owner, received)
	}
	s.msgs[key] = m
	if err := savePrivateJSON(s.path, s.msgs); err != nil {
		if errors.Is(err, errSMSCommitUncertain) {
			s.failed = true
		}
		delete(s.msgs, key)
		return nil, err
	}
	s.next++
	s.revision++
	return m, nil
}

func (s *store) writePendingLocked(key string, g *pendingSMS) error {
	prev := s.pending[key]
	if g == nil {
		delete(s.pending, key)
	} else {
		s.pending[key] = g
	}
	if err := savePrivateJSON(s.path+".pending", s.pending); err != nil {
		if errors.Is(err, errSMSCommitUncertain) {
			s.failed = true
		}
		if prev == nil {
			delete(s.pending, key)
		} else {
			s.pending[key] = prev
		}
		return err
	}
	return nil
}

func (s *store) finishLocked(key string, g *pendingSMS) (*smsMessage, error) {
	var b strings.Builder
	if len(g.Parts) < g.Total {
		fmt.Fprintf(&b, "[分片未齐 %d/%d] ", len(g.Parts), g.Total)
	}
	for i := 1; i <= g.Total; i++ {
		b.WriteString(g.Parts[i])
	}
	scope, _, _ := strings.Cut(key, ":")
	id := "r50:" + smsDigest(scope, g.Receipts)
	m, err := s.commitLocked(id, g.Sender, b.String(), g.Timestamp, g.Owner, g.First, g.Backfill, g.Slots)
	if err != nil {
		return nil, err
	}
	done := *g
	done.Done = true
	done.Parts = nil
	done.Slots = nil
	done.Sender = ""
	// Delivery is already durable. If writing this receipt fails, do not release
	// the module slot. Recovery retries idempotently using the same message key.
	return m, s.writePendingLocked(key, &done)
}

func (s *store) receiveFrom(owner, sender, text string, ts time.Time, c concatInfo, now time.Time, scanned bool) (*smsMessage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failed || owner == "" || sender == "" || ts.IsZero() {
		return nil, errors.New("SMS storage or SIM unavailable")
	}
	if !c.IsConcat {
		key := partKey(owner, sender, text, ts, c)
		return s.commitLocked(key, sender, text, ts, owner, now, scanned, slotStates{key: "unknown"})
	}
	if c.Total < 2 || c.Total > 255 || c.Seq < 1 || c.Seq > c.Total || (c.Bits != 8 && c.Bits != 16) {
		return nil, errors.New("invalid SMS sequence")
	}
	scope := smsDigest(owner, sender, c.Ref, c.Bits, c.Total)
	receipt := partKey(owner, sender, text, ts, c)
	var pending *pendingSMS
	var key string
	for k, g := range s.pending {
		if !strings.HasPrefix(k, scope+":") {
			continue
		}
		if g.Receipts[c.Seq] == receipt {
			if !g.Done && len(g.Parts) == g.Total {
				return s.finishLocked(k, g)
			}
			return nil, nil
		}
		if g.Done || now.Sub(g.First) > fragmentWindow || ts.Sub(g.Timestamp).Abs() > fragmentWindow {
			continue
		}
		if _, exists := g.Parts[c.Seq]; exists || pending != nil {
			return nil, errors.New("ambiguous SMS group")
		}
		pending = g
		key = k
	}
	if pending == nil {
		if len(s.pending) >= 4096 {
			return nil, errors.New("sms journal full")
		}
		key = scope + ":" + receipt
		pending = &pendingSMS{Backfill: scanned, Owner: owner, Sender: sender, First: now, Timestamp: ts, Total: c.Total, Parts: map[int]string{}, Receipts: map[int]string{}}
	}
	g := *pending
	g.Parts = maps.Clone(pending.Parts)
	g.Receipts = maps.Clone(pending.Receipts)
	g.Parts[c.Seq] = text
	g.Receipts[c.Seq] = receipt
	g.Backfill = g.Backfill && scanned
	g.Slots = maps.Clone(pending.Slots)
	if g.Slots == nil {
		g.Slots = slotStates{}
	}
	for _, key := range g.Receipts {
		if _, ok := g.Slots[key]; !ok {
			g.Slots[key] = "unknown"
		}
	}
	if ts.Before(g.Timestamp) {
		g.Timestamp = ts
	}
	if err := s.writePendingLocked(key, &g); err != nil {
		return nil, err
	}
	if len(g.Parts) == g.Total {
		return s.finishLocked(key, &g)
	}
	return nil, nil
}

func (s *store) recoverPending(now time.Time) []*smsMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failed {
		return nil
	}
	var out []*smsMessage
	for k, g := range s.pending {
		if s.failed {
			break
		}
		if g.Done {
			if now.Sub(g.First) > receiptTTL {
				_ = s.writePendingLocked(k, nil)
			}
			continue
		}
		if len(g.Parts) == g.Total || now.Sub(g.First) > fragmentWindow {
			if m, _ := s.finishLocked(k, g); m != nil {
				out = append(out, m)
			}
		}
	}
	return out
}
