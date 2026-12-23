package main

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

const pduA = "004005812143F5000862213210000000080500034202010041"
const pduB = "004005812143F5000862213210000000080500034202020042"

func deliverTest(t *testing.T, s *store, card, pdu string, now time.Time) *smsMessage {
	t.Helper()
	b, err := hex.DecodeString(pdu)
	if err != nil {
		t.Fatal(err)
	}
	sender, text, ts, seg, err := decodeATDeliver(b)
	if err != nil || seg.Bits != 8 || seg.Total != 2 || seg.Ref != 66 {
		t.Fatalf("decode %v %+v", err, seg)
	}
	m, err := s.receive(card, sender, text, ts, seg, now)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestDurableFragments(t *testing.T) {
	now := time.Now()
	path := filepath.Join(t.TempDir(), "sms.json")
	s := newSMSStore(path)
	if deliverTest(t, s, "a", pduB, now) != nil || deliverTest(t, s, "b", pduA, now) != nil || len(s.list()) != 0 {
		t.Fatal("cross-card merge")
	}
	s = newSMSStore(path)
	if err := s.load(); err != nil {
		t.Fatal(err)
	}
	if deliverTest(t, s, "a", pduB, now) != nil {
		t.Fatal("duplicate")
	}
	if m := deliverTest(t, s, "a", pduA, now); m == nil || m.Content != "AB" {
		t.Fatal("missing or out of order", m)
	}
	if m := deliverTest(t, s, "b", pduB, now); m == nil || m.Content != "AB" {
		t.Fatal("second card", m)
	}
	s = newSMSStore(path)
	if err := s.load(); err != nil {
		t.Fatal(err)
	}
	if deliverTest(t, s, "a", pduA, now) != nil || len(s.list()) != 2 {
		t.Fatal("replay")
	}
	s.recoverPending(now.Add(2 * receiptTTL))
	if len(s.pending) != 0 {
		t.Fatal("receipts not purged")
	}
	deliverTest(t, s, "a", pduA, now)
	if deliverTest(t, s, "a", pduB, now) != nil || len(s.list()) != 2 {
		t.Fatal("idempotency after receipt expiry")
	}
	for _, name := range []string{path, path + ".pending"} {
		if info, e := os.Stat(name); e != nil || info.Mode().Perm() != 0600 {
			t.Fatal("not private")
		}
	}
}

func TestStorageErrorRecovery(t *testing.T) {
	now := time.Now()
	path := filepath.Join(t.TempDir(), "sms.json")
	s := newSMSStore(path)
	must := func(e error) {
		t.Helper()
		if e != nil {
			t.Fatal(e)
		}
	}
	a := concatInfo{IsConcat: true, Ref: 5, Bits: 8, Total: 2, Seq: 1}
	b := a
	b.Seq = 2
	must(os.Mkdir(path+".pending", 0700))
	if _, e := s.receive("a", "peer", "a", now, a, now); e == nil || len(s.pending) != 0 {
		t.Fatal("failed journal treated as durable")
	}
	must(os.Remove(path + ".pending"))
	_, e := s.receive("a", "peer", "a", now, a, now)
	must(e)
	must(os.Mkdir(path, 0700))
	if _, e = s.receive("a", "peer", "b", now, b, now); e == nil || len(s.list()) > 0 {
		t.Fatal("failed message treated as durable")
	}
	if _, e = s.receive("a", "peer", "single", now, concatInfo{}, now); e == nil {
		t.Fatal("lost single")
	}
	must(os.Remove(path))
	s = newSMSStore(path)
	must(s.load())
	if got := s.recoverPending(now); len(got) != 1 || got[0].Content != "ab" {
		t.Fatal("complete journal recovery")
	}
	before, err := os.ReadFile(path)
	must(err)
	must(os.WriteFile(path+".pending", []byte("{"), 0600))
	if s.load() == nil {
		t.Fatal("corrupt receipt accepted")
	}
	if _, err := s.receive("a", "peer", "foo", now, a, now); err == nil {
		t.Fatal("corruption overwritten")
	}
	after, err := os.ReadFile(path)
	must(err)
	if string(before) != string(after) {
		t.Fatal("overwrote original")
	}
}
func TestTimestampAndWidthIsolation(t *testing.T) {
	now := time.Now()
	s := newSMSStore(filepath.Join(t.TempDir(), "sms.json"))
	a := concatInfo{IsConcat: true, Ref: 1, Bits: 8, Total: 2, Seq: 1}
	b := a
	b.Seq = 2
	b.Bits = 16
	for _, part := range []concatInfo{a, b} {
		if m, e := s.receive("owner", "peer", "foo", now, part, now); e != nil || m != nil {
			t.Fatal("merged widths")
		}
	}
	if _, e := s.receive("owner", "peer", "collision", now, a, now); e == nil {
		t.Fatal("clobbered slot")
	}
	b.Bits = 8
	if m, e := s.receive("owner", "peer", "later", now.Add(time.Hour), b, now); m != nil || e != nil {
		t.Fatal("timestamp collision")
	}
	got := s.recoverPending(now.Add(fragmentWindow + time.Second))
	if len(got) != 3 || len(s.recoverPending(now.Add(time.Hour))) != 0 {
		t.Fatal("expiry not idempotent")
	}
	for _, m := range got {
		if !strings.HasPrefix(m.Content, "[分片未齐 1/2]") {
			t.Fatal("incomplete not flagged")
		}
	}
}
func TestDualPathAndSlotReuse(t *testing.T) {
	out := "+CMGR: 1,,24\r\n" + pduA + "\r\nOK\r\n"
	if !matchesStoredPDU(out, pduA) || matchesStoredPDU(out, pduB) || matchesStoredPDU(strings.Replace(out, "OK", "ERROR", 1), pduA) {
		t.Fatal("unsafe cleanup")
	}
	s := newSMSStore(filepath.Join(t.TempDir(), "sms.json"))
	now := time.Now()
	var n atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			m, e := s.receive("a", "peer", "once", now, concatInfo{}, now)
			if e != nil {
				t.Error(e)
			}
			if m != nil {
				n.Add(1)
			}
		}()
	}
	wg.Wait()
	if n.Load() != 1 || len(s.list()) != 1 {
		t.Fatal("duplicate commit")
	}
}
func TestSIMIdentityAndCache(t *testing.T) {
	if parseSIMID("+QCCID: \"00001111f22223333F\"\r\nOK") != "00001111F22223333F" || parseSIMID("+QCCID: 00001111x22223333") != "" {
		t.Fatal("bad ICCID parse")
	}
	for in, want := range map[string]string{"+CPIN: NOT READY": "unreadable", "+CPIN: READY": "ready", "+CPIN: SIM PIN": "locked", "+CME ERROR: 10": "absent", "+CME ERROR: SIM BUSY": "unreadable", "READY": "unknown"} {
		if simStateFromAT(in, nil) != want {
			t.Error(in, want)
		}
	}
	c := hideck{phone: "fallback"}
	d := devInfo{iccid: "first", simInserted: true}
	if c.cardNumber(d, func() string { return "first" }) != "first" {
		t.Fatal("initial")
	}
	d.iccid = "second"
	if c.cardNumber(d, func() string { return "" }) != "" || c.cardNumber(devInfo{}, func() string { return "invalid" }) != "" {
		t.Fatal("stale phone")
	}
}
func TestSubmissionOutcomes(t *testing.T) {
	for _, v := range []struct {
		n       int
		err     error
		unknown bool
	}{{0, errors.New("mock"), false}, {0, fmt.Errorf("wrap: %w", errSMSUnknown), true}, {1, errors.New("mock"), true}} {
		got := smsFailure(v.n, v.err)
		if got["uncertain"] != v.unknown || got["segments"] != v.n || got["sent"] != false {
			t.Fatal(got)
		}
	}
	for _, num := range []string{"10086", "+8610086"} {
		a, b := smsPDUAddress(num)
		if a != "10086" || b != 0x81 {
			t.Fatal(num)
		}
	}
	if a, b := smsPDUAddress("+86100860"); a != "86100860" || b != 0x91 {
		t.Fatal("overbroad rewrite")
	}
}
func TestWebSMSStableIdentity(t *testing.T) {
	s := newSMSStore(filepath.Join(t.TempDir(), "sms.json"))
	now := time.Now()
	m, e := s.receive("card", "peer", "first", now, concatInfo{}, now)
	if e != nil {
		t.Fatal(e)
	}
	mux := http.NewServeMux()
	registerWebSMS(mux, s)
	do := func(method, path string) map[string]any {
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, httptest.NewRequest(method, "/maintenance/sms/"+path, nil))
		var data map[string]any
		if json.Unmarshal(rr.Body.Bytes(), &data) != nil {
			t.Fatal(rr.Code)
		}
		return data
	}
	if do("GET", "list")["total"] != float64(1) || do("GET", "job")["none"] != true {
		t.Fatal("status")
	}
	smsSubmitMu.Lock()
	running := do("GET", "job")["running"]
	smsSubmitMu.Unlock()
	if running != true {
		t.Fatal("job falsely idle")
	}
	_, e = s.receive("card", "peer", "earlier", now.Add(-time.Minute), concatInfo{}, now)
	if e != nil {
		t.Fatal(e)
	}
	if do("GET", "show/"+m.webID())["text"] != "message\n---\nfirst" || do("POST", "delete/"+m.webID())["ok"] != true || s.list()[0].Content != "earlier" {
		t.Fatal("unstable ID")
	}
}

func TestWebClearIsAtomicAcrossPagesAndRejectsStaleConfirmation(t *testing.T) {
	s := newSMSStore(filepath.Join(t.TempDir(), "sms.json"))
	now := time.Now()
	add := func(i int) {
		t.Helper()
		_, err := s.receive("card", "peer", fmt.Sprint(i), now.Add(time.Duration(i)*time.Second), concatInfo{}, now)
		if err != nil {
			t.Fatal(err)
		}
	}
	for i := range 23 {
		add(i)
	}
	mux := http.NewServeMux()
	registerWebSMS(mux, s)
	do := func(method, path string, want int) map[string]any {
		t.Helper()
		rr := httptest.NewRecorder()
		mux.ServeHTTP(rr, httptest.NewRequest(method, "/maintenance/sms/"+path, nil))
		var data map[string]any
		if rr.Code != want || json.Unmarshal(rr.Body.Bytes(), &data) != nil {
			t.Fatal(rr.Code)
		}
		return data
	}
	first := do("GET", "list?page=2", 200)
	if len(first["msgs"].([]any)) != 3 || first["total"] != float64(23) {
		t.Fatal("wrong count")
	}
	rev := first["revision"].(string)
	if do("GET", "list?page=1", 200)["revision"] != rev {
		t.Fatal("revision depends on page")
	}
	add(23)
	do("POST", "clear/"+rev, 409)
	if len(s.list()) != 24 {
		t.Fatal("deleted a new message")
	}
	if !s.deleteByID(s.list()[0].ID) {
		t.Fatal("fixture")
	}
	do("POST", "clear/"+rev, 409)
	if len(s.list()) != 23 {
		t.Fatal("same count, different messages")
	}
	fresh := do("GET", "list", 200)["revision"].(string)
	path := s.path
	s.path = filepath.Join(path, "fail.json")
	do("POST", "clear/"+fresh, 409)
	s.path = path
	if len(s.list()) != 23 {
		t.Fatal("failed write affected live data")
	}
	if do("POST", "clear/"+fresh, 200)["deleted"] != float64(23) {
		t.Fatal("count mismatch")
	}
	do("POST", "clear/"+fresh, 409)
	next := newSMSStore(path)
	if err := next.load(); err != nil || len(next.list()) != 0 {
		t.Fatal("clear not durable")
	}
}
