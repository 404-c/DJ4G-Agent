package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"airsim.local/dj4g/internal/cloudagent"
)

func TestPhoneSMSCompleteAndStablePages(t *testing.T) {
	prev := db
	defer func() { db = prev }()
	db = newSMSStore(filepath.Join(t.TempDir(), "sms.json"))
	add := func(i int) {
		peer := "sender"
		if i > 51 {
			peer = fmt.Sprintf("fixture-%d", i)
		}
		db.msgs[fmt.Sprint(i)] = &smsMessage{ID: int64(i), Sender: peer, Peer: peer, Type: 1, Content: "same", Timestamp: "2026-01-01T10:00:00Z"}
	}
	for i := 1; i <= 72; i++ {
		add(i)
	}
	db.msgs["partial"] = &smsMessage{ID: 100, total: 2}
	srv := &server{smsSet: &smsSettingsStore{}}
	read := func(q string, n int) string {
		t.Helper()
		w := httptest.NewRecorder()
		srv.handleSMS(w, httptest.NewRequest("GET", "/api/sms"+q, nil))
		var out []smsItem
		if json.Unmarshal(w.Body.Bytes(), &out) != nil || len(out) != n {
			t.Fatalf("count=%d want=%d", len(out), n)
		}
		seen := map[string]bool{}
		for _, m := range out {
			if seen[m.DeliveryID] {
				t.Fatal("collapsed IDs")
			}
			seen[m.DeliveryID] = true
		}
		return w.Header().Get("X-Next-ID")
	}
	read("", 72)
	cursor := read("?limit=60", 60)
	add(73)
	if cursor != "60" || read("?limit=60&after_id="+cursor, 13) != "73" {
		t.Fatal("unstable cursor")
	}
	w := httptest.NewRecorder()
	srv.handleSMSStatus(w, httptest.NewRequest("GET", "/", nil))
	if !strings.Contains(w.Body.String(), `"auto_cleanup_me":false`) {
		t.Fatal("false setting not reflected")
	}
}

func TestDelayedRescanStaysOnScheduledQueue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		original := smsRescan
		defer func() { smsRescan = original }()
		pending := make(chan string, 1)
		smsRescan = pending
		kickSMSRescan(time.Second, "call ended")
		smsRescan = make(chan string, 1)
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if len(pending) != 1 || <-pending != "call ended" || len(smsRescan) != 0 {
			t.Fatal("delayed rescan escaped its original queue")
		}
	})
}

func TestManualRescanQueuesOnceWhileBusy(t *testing.T) {
	old := smsRescan
	smsRescan = make(chan string, 1)
	previous := callActiveFlag.Swap(true)
	defer func() { smsRescan = old; callActiveFlag.Store(previous) }()
	for i := 0; i < 2; i++ {
		w := httptest.NewRecorder()
		requestSMSRefresh(w, nil)
		if !strings.Contains(w.Body.String(), `"deferred":true`) {
			t.Fatal("not deferred")
		}
	}
	if len(smsRescan) != 1 {
		t.Fatal("not coalesced")
	}
}
func TestWebFilterFullTextAndRead(t *testing.T) {
	s := newSMSStore(filepath.Join(t.TempDir(), "sms.json"))
	now := time.Now()
	var id string
	for i := 0; i < 23; i++ {
		m, e := s.receive("test", "fixture", strings.Repeat("a", 45)+fmt.Sprint(i)+"Tail", now.Add(time.Duration(i)*time.Second), concatInfo{}, now)
		if e != nil {
			t.Fatal(e)
		}
		id = m.webID()
	}
	mux := http.NewServeMux()
	registerWebSMS(mux, s)
	do := func(path, payload string) map[string]any {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("POST", "/maintenance/sms/"+path, strings.NewReader(payload)))
		var out map[string]any
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &out) != nil {
			t.Fatal(w.Code)
		}
		return out
	}
	if v := do("filter", `{"threads":true}`); v["total"] != float64(1) || v["unread"] != float64(23) || v["revision"] != "" {
		t.Fatal("grouping")
	}
	if v := do("filter", `{"query":"22tail"}`); v["total"] != float64(1) || v["revision"] != "" {
		t.Fatal("full text search")
	}
	if do("read/"+id, "{}")["ok"] != true {
		t.Fatal("cannot mark read")
	}
	if do("filter", `{"unread":true,"peer":"fixture"}`)["total"] != float64(22) {
		t.Fatal("unread filter")
	}
	reloaded := newSMSStore(s.path)
	if reloaded.load() != nil || reloaded.webMessage(id).Unread {
		t.Fatal("read state lost")
	}
}
func TestNotificationJournalAndPrivacy(t *testing.T) {
	isolateCard(t)
	currentCard.Store(&simScopeCache{"sim", time.Now()})
	observeLine("sim", "1234567", "fixture-carrier")
	t.Setenv("AIRSIM_RELAY_OUR_HOSTS", "")
	dir := t.TempDir()
	seen := atomic.Int32{}
	var deliveries []map[string]any
	events := make(chan map[string]any, 5)
	relay := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/events/sms" {
			t.Error("unexpected path")
		}
		b, _ := io.ReadAll(r.Body)
		var v map[string]any
		if json.Unmarshal(b, &v) != nil || bytes.Contains(b, []byte("fixture-text")) || v["code"] != nil || v["sender"] != nil || v["content"] != nil || v["sim_slot"] != nil || v["e2e"] == nil || v["sim_sub_id"] != nil || v["sim_number"] != nil || v["sim_carrier"] != nil || bytes.Contains(b, []byte("fixture-carrier")) {
			t.Error("plaintext escaped")
		}
		if _, ok := injectSimSlot(b, "SIM 1"); ok {
			t.Error("shim added slot")
		}
		events <- v
		switch seen.Add(1) {
		case 1:
			w.Header().Set("Retry-After", "30")
			w.WriteHeader(429)
		case 2:
			w.WriteHeader(503)
		default:
			w.WriteHeader(202)
		}
	}))
	defer relay.Close()
	reg := smsPushRegistration{CloudEnabled: true, DeviceID: "iphone-test", DeviceSecret: "synthetic-secret", AgentID: "device-test", RelayURL: relay.URL, AlertToken: "fixture"}
	if e := savePrivateJSON(filepath.Join(dir, "push.json"), reg); e != nil {
		t.Fatal(e)
	}
	enc := base64.RawURLEncoding.EncodeToString
	p, e := cloudagent.StageSMSPair(dir, reg.DeviceID, reg.AgentID, "epoch", enc(bytes.Repeat([]byte{1}, 32)), enc(bytes.Repeat([]byte{2}, 32)), true)
	if e != nil || p.Store(dir) != nil {
		t.Fatal("pairing failed")
	}
	s := newSMSStore(filepath.Join(dir, "sms.json"))
	s.pushDir = dir
	now := time.Now().Truncate(time.Millisecond)
	m, e := s.receive("sim", "fixture", "fixture-text", now, concatInfo{}, now)
	if e != nil || m.Push == nil {
		t.Fatal("no durable job", e)
	}
	if !s.attemptSMS(m, "sim", now, relay.Client()) {
		t.Fatal("first attempt")
	}
	m = s.webMessage(m.webID())
	if m.Push.Receipt != "rate_limit" || m.Push.Attempts != 1 || m.Push.LastAttempt != now.UnixMilli() {
		t.Fatal("retry details missing")
	}
	if m.Push.Next < now.Add(30*time.Second).UnixMilli() || s.attemptSMS(m, "sim", now.Add(time.Second), relay.Client()) {
		t.Fatal("retry-after ignored")
	}
	for _, elapsed := range []time.Duration{time.Minute, 20 * time.Minute} {
		fresh := newSMSStore(s.path)
		fresh.pushDir = dir
		if fresh.load() != nil {
			t.Fatal("reload")
		}
		s = fresh
		m = s.webMessage(m.webID())
		if !s.attemptSMS(m, "sim", now.Add(elapsed), relay.Client()) {
			t.Fatal("retry lost")
		}
	}
	m = s.webMessage(m.webID())
	if m.Push.Receipt != "unknown" || m.Push.Next != 0 || m.Push.State != "accepted" || m.Push.Attempts != 3 || seen.Load() != 3 {
		t.Fatal("delivery receipt")
	}
	for i := 0; i < 3; i++ {
		deliveries = append(deliveries, <-events)
	}
	for _, v := range deliveries {
		if v["delivery_id"] != phoneSMS(m).DeliveryID || int64(v["received_at_ms"].(float64)) != now.UnixMilli() {
			t.Fatal("unstable receipt")
		}
	}
	if deliveries[0]["e2e"].(map[string]any)["n"] == deliveries[1]["e2e"].(map[string]any)["n"] {
		t.Fatal("reused nonce")
	}
	if s.attemptSMS(m, "sim", now.Add(time.Hour), relay.Client()) {
		t.Fatal("duplicate accepted message")
	}
	d, e := readDestination(dir)
	if e != nil {
		t.Fatal(e)
	}
	d.notice = true
	b, err := d.body(m)
	var notification map[string]any
	if err != nil || json.Unmarshal(b, &notification) != nil || notification["e2e"] == nil || notification["sender"] != nil || notification["content"] != nil || notification["delivery_id"] == phoneSMS(m).DeliveryID {
		t.Fatal("notice must remain encrypted and separate from real delivery")
	}
	d.policy = cloudagent.SMSSecrets{Mode: "legacy"}
	if b, e := d.body(m); e != nil || bytes.Contains(b, []byte("fixture")) || bytes.Contains(b, []byte("code")) || !bytes.Contains(b, []byte("收到新短信")) {
		t.Fatal("legacy notice privacy")
	}
	for i, kind := range []string{"deleted", "sim", "registration", "lostkey"} {
		n, err := s.receive("sim", "fixture", kind, now.Add(time.Duration(i)*time.Second), concatInfo{}, now)
		if err != nil || n.Push == nil {
			t.Fatal(kind)
		}
		card := "sim"
		switch kind {
		case "deleted":
			s.deleteByID(n.ID)
		case "sim":
			card = "new"
		case "registration":
			reg.DeviceID = "different"
			savePrivateJSON(filepath.Join(dir, "push.json"), reg)
		case "lostkey":
			os.Remove(filepath.Join(dir, "sms-private.json"))
		}
		s.attemptSMS(n, card, now, relay.Client())
		if seen.Load() != 3 {
			t.Fatal("sent after " + kind)
		}
		reg.DeviceID = "iphone-test"
		savePrivateJSON(filepath.Join(dir, "push.json"), reg)
	}
}
func TestRecoveryIdentityAndLimit(t *testing.T) {
	id := creds{CallID: "local", PeerID: "outgoing-request", CallUUID: "fixture", Generation: 7, Secret: "example", Direction: "outgoing"}
	if !id.qualified() || sessionControlID(id, id.PeerID, id.CallUUID) != id.CallID {
		t.Fatal("identity lost")
	}
	var m map[string]any
	json.Unmarshal(id.statusBody("uplink_stalled"), &m)
	if m["call_id"] != id.PeerID || m["generation"] != float64(7) || m["call_uuid"] != id.CallUUID || len(m) != 4 {
		t.Fatal("invalid hint")
	}
	changed := id
	changed.Generation++
	if changed.sameMedia(id) {
		t.Fatal("stale generation")
	}
	var count atomic.Int32
	watch := cloudStall{budget: &count}
	now := time.Now()
	for i := 0; i < 25; i++ {
		if watch.due(now.Add(time.Duration(i)*time.Second), uint64(i), true) {
			t.Fatal("silent PCM is still progress")
		}
	}
	at := func(seconds int, ready bool) bool {
		return watch.due(now.Add(time.Duration(seconds)*time.Second), 24, ready)
	}
	if at(29, false) || at(39, true) || at(43, true) || !at(44, true) || !at(49, true) {
		t.Fatal("held/active clock")
	}
	watch = cloudStall{budget: &count}
	if at(60, true) || !at(65, true) || at(70, true) || count.Load() != 3 {
		t.Fatal("reconnect reset budget")
	}
}

func TestLegacyPhoneDrainsInboxPerPairing(t *testing.T) {
	s := newSMSStore(filepath.Join(t.TempDir(), "sms.json"))
	for i := 1; i <= 207; i++ {
		k := fmt.Sprint(i)
		s.msgs[k] = &smsMessage{ID: int64(i), key: k, Timestamp: "2026-01-01T00:00:00Z", Type: 1, Delivery: "sample-" + k}
	}
	for _, size := range []int{100, 100, 7} {
		msgs := s.inbox("reader1")
		if len(msgs) != size {
			t.Fatalf("batch %d want %d", len(msgs), size)
		}
		ids := []string{}
		for _, m := range msgs {
			ids = append(ids, phoneSMS(m).DeliveryID)
		}
		for range 2 {
			if n, err := s.confirm("reader1", ids); err != nil || n != size {
				t.Fatal("ack")
			}
		}
		next := newSMSStore(s.path)
		if next.load() != nil {
			t.Fatal("reload")
		}
		s = next
	}
	if _, n := s.progress("reader1"); n != 0 {
		t.Fatal("already saved")
	}
	if _, n := s.progress("reader2"); n != 207 || len(s.list()) != 207 {
		t.Fatal("another device or archive affected")
	}
	if n, err := s.confirm("reader2", []string{"sample-1-wrong"}); n != 0 || err != nil {
		t.Fatal("accepted changed ID")
	}
}

func TestSMSArchiveCursorSurvivesDeletionAndRestart(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sms.json")
	s := newSMSStore(path)
	now := time.Now()
	for i := 0; i < 3; i++ {
		m, err := s.receive("sim", "fixture", "sample", now.Add(time.Duration(i)*time.Minute), concatInfo{}, now)
		if err != nil || m == nil || m.ID != int64(i+1) {
			t.Fatal("cursor reused", i, err)
		}
		switch i {
		case 0:
			if !s.deleteByID(m.ID) {
				t.Fatal("delete")
			}
		case 1:
			if n, ok := s.clearWeb(webRevision(s.list())); !ok || n != 1 {
				t.Fatal("clear")
			}
		}
		s = newSMSStore(path)
		if err = s.load(); err != nil {
			t.Fatal(err)
		}
	}
}
