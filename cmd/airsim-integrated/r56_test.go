package main

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestRelayReceipts(t *testing.T) {
	for _, tc := range []struct {
		code                int
		body, state, reason string
	}{
		{202, `{"pushed":true}`, "accepted", "pushed"},
		{202, `{"pushed":false,"duplicate":true}`, "accepted", "duplicate"},
		{202, `{"pushed":false}`, "accepted", "unknown"},
		{202, `{"pushed":true,"duplicate":true}`, "accepted", "unknown"},
		{202, `{"pushed":true,"error":"failed"}`, "accepted", "unknown"},
		{202, `{"pushed":true,"duplicate":null}`, "accepted", "unknown"},
		{202, `{"pushed":"true"}`, "accepted", "unknown"},
		{202, `{"pushed":true}` + strings.Repeat(" ", 4096), "accepted", "unknown"},
		{200, `{"pushed":true}`, "accepted", "unknown"},
		{204, "", "accepted", "unknown"},
		{202, "malformed", "accepted", "unknown"},
		{502, `{"error":"APNs delivery failed"}`, "pending", "apns_failed"},
		{502, `{"error":"private detail"}`, "pending", "relay_unavailable"},
		{408, "", "pending", "timeout"},
		{429, "", "pending", "rate_limit"},
		{403, "", "rejected", "unauthorized"},
		{400, "", "rejected", "rejected"},
	} {
		if s, r := classifySMSPush(tc.code, []byte(tc.body)); s != tc.state || r != tc.reason {
			t.Errorf("%d: %s %s, want %s %s", tc.code, s, r, tc.state, tc.reason)
		}
	}
}
func isolateCard(t *testing.T) {
	old, meta := currentCard.Swap(nil), observedSMSLine.Swap(nil)
	t.Cleanup(func() { currentCard.Store(old); observedSMSLine.Store(meta) })
}
func TestLineSnapshotAndBoundReplies(t *testing.T) {
	isolateCard(t)
	s := newSMSStore(filepath.Join(t.TempDir(), "sms.json"))
	now := time.Now()
	a := rememberCard(strings.Repeat("A1", 10))
	observeLine(a, "1234567", "fixture carrier")
	m, err := s.receive(a, "10086", "fixture", now, concatInfo{}, now)
	if err != nil || m == nil {
		t.Fatal(err)
	}
	b := rememberCard(strings.Repeat("B2", 10))
	if lineSnapshot(b).Number != "" {
		t.Fatal("number carried over")
	}
	observeLine(b, "6789012", "other")
	n, err := s.receive(b, "10086", "fixture", now, concatInfo{}, now)
	if err != nil || n == nil {
		t.Fatal("merged across lines", err)
	}
	s = newSMSStore(s.path)
	if s.load() != nil {
		t.Fatal("reload")
	}
	m = s.webMessage(m.webID())
	orig := phoneSMS(m)
	if orig.SimNumber != "1234567" || orig.SimCarrier != "fixture carrier" || orig.SimSubID <= 0 || orig.AgentID != localAgentID || orig.SimSubID == phoneSMS(n).SimSubID {
		t.Fatal("lost historical source")
	}
	filter := func(body string) []map[string]any {
		w := httptest.NewRecorder()
		s.listWeb(w, httptest.NewRequest("POST", "/", strings.NewReader(body)))
		var v struct {
			Msgs    []map[string]any
			Current string `json:"current_line"`
		}
		if json.Unmarshal(w.Body.Bytes(), &v) != nil || v.Current != lineFor(b).Account || strings.Contains(w.Body.String(), "1234567\"") || strings.Contains(w.Body.String(), a) {
			t.Fatal("bad web projection")
		}
		return v.Msgs
	}
	if rows := filter(`{"threads":true}`); len(rows) != 2 {
		t.Fatal("merged threads")
	}
	acc := lineFor(a).Account
	if rows := filter(`{"peer":"10086","line":"` + acc + `"}`); len(rows) != 1 || rows[0]["id"] != m.webID() {
		t.Fatal("line filter")
	}
	reply := smsTargetLine{Account: acc, ReplyID: m.webID(), TargetAgent: localAgentID}
	if want, e := s.expectedLine("10086", reply); e != nil || want != acc {
		t.Fatal("bound line")
	}
	check := func(peer string, target smsTargetLine) {
		if _, e := s.expectedLine(peer, target); !errors.Is(e, errSMSLine) {
			t.Fatal("unverified reply accepted")
		}
	}
	check("12345", reply)
	check("10086", smsTargetLine{TargetAgent: "different"})
	check("10086", smsTargetLine{Account: lineFor(b).Account, ReplyID: m.webID(), ConfirmUnbound: true})
	check("10086", smsTargetLine{Account: "sim1", ReplyID: m.webID()})
	check("10086", smsTargetLine{Account: acc, ReplyID: strings.Repeat("f", 32)})
	run := func(card string) error {
		return verifySMSLine(acc, func(cmd string, _ time.Duration) (string, error) {
			if cmd != "AT+QCCID" {
				t.Fatalf("unexpected modem operation")
			}
			return "+QCCID: " + card, nil
		})
	}
	if run(strings.Repeat("A1", 10)) != nil || run(strings.Repeat("B2", 10)) != errSMSLine || run("") != errSMSLine {
		t.Fatal("card switch or missing card accepted")
	}
	if !s.updateSMS(m, func(n *smsMessage) { n.Line = nil }) {
		t.Fatal("legacy fixture")
	}
	check("10086", reply)
	reply.ConfirmUnbound = true
	if want, e := s.expectedLine("10086", reply); e != nil || want != acc {
		t.Fatal("legacy confirmation")
	}
}
func TestProfileAndScopedCache(t *testing.T) {
	isolateCard(t)
	id := strings.Repeat("0C", 10)
	owner := rememberCard(id)
	now := time.Now()
	hc := &hideck{phone: "23456", info: devInfo{iccid: id, imei: "fixture", simInserted: true}, infoAt: now, numAt: now, numScope: smsDigest(id)}
	operatorCache.mu.Lock()
	before, name, at := operatorCache.owner, operatorCache.name, operatorCache.at
	operatorCache.owner, operatorCache.name, operatorCache.at = owner, "fixture", now
	operatorCache.mu.Unlock()
	defer func() {
		operatorCache.mu.Lock()
		defer operatorCache.mu.Unlock()
		operatorCache.owner, operatorCache.name, operatorCache.at = before, name, at
	}()
	out := deviceStatusIdentity(hc)
	if out["phone_number"] != "" || out["device_name"] != "DJ4G" || out["model"] != "QDC507" || out["manufacturer"] != "DJI" || out["agent_id"] != localAgentID {
		t.Fatal("wrong public identity or configured number attached")
	}
	slot := out["sim_slots"].([]any)[0].(map[string]any)
	if slot["id"] != lineFor(owner).Account || slot["sub_id"] != lineFor(owner).SubID || slot["slot_index"] != 0 || slot["is_default_sms"] != true || slot["is_default_voice"] != true || slot["carrier_name"] != "fixture" {
		t.Fatal("incomplete SIM fields")
	}
	hc.info.simInserted = false
	if len(deviceStatusIdentity(hc)["sim_slots"].([]any)) != 0 {
		t.Fatal("SIM absent")
	}
}

func TestCommandRoutingAndPartialReceipts(t *testing.T) {
	for _, tc := range []struct {
		cmd map[string]any
		ok  bool
	}{
		{map[string]any{}, true},
		{map[string]any{"target_agent_id": localAgentID, "sim_account": "line-A"}, true},
		{map[string]any{"target_agent_id": "other"}, false},
		{map[string]any{"sim_account": 17}, false},
		{map[string]any{"target_agent_id": false}, false},
	} {
		acc, ok := relayLine(tc.cmd, localAgentID)
		if ok != tc.ok || (ok && tc.cmd["sim_account"] != nil && acc != tc.cmd["sim_account"]) {
			t.Fatal("invalid relay routing")
		}
	}
	for _, n := range []int{0, 1} {
		result := smsFailure(n, errSMSLine)
		if result["line_changed"] != true || result["sent"] != false || result["uncertain"] != (n > 0) || result["segments"] != n {
			t.Fatal("lost partial send status")
		}
	}
}

func TestNoticeDeadline(t *testing.T) {
	s := newSMSStore(filepath.Join(t.TempDir(), "sms.json"))
	now := time.Now().Truncate(time.Millisecond)
	m, err := s.receive("sim", "10086", "fixture", now, concatInfo{}, now)
	if err != nil || m == nil {
		t.Fatal("fixture")
	}
	if !s.updateSMS(m, func(n *smsMessage) {
		n.Push = &smsJob{State: "pending", Receipt: "apns_failed", Attempts: 4, Received: now.UnixMilli(), Next: now.Add(24 * time.Hour).UnixMilli(), LastAttempt: now.UnixMilli()}
	}) {
		t.Fatal("fixture job")
	}
	m = s.webMessage(m.webID())
	w := httptest.NewRecorder()
	s.listWeb(w, httptest.NewRequest("GET", "/", nil))
	var result struct {
		Msgs []struct {
			Receipt  string `json:"receipt"`
			Next     int64  `json:"next_ms"`
			Last     int64  `json:"last_ms"`
			Attempts int    `json:"attempts"`
		} `json:"msgs"`
	}
	if json.Unmarshal(w.Body.Bytes(), &result) != nil || len(result.Msgs) != 1 {
		t.Fatal("web details")
	}
	v := result.Msgs[0]
	if v.Receipt != "apns_failed" || v.Last != now.UnixMilli() || v.Attempts != 4 || v.Next != 0 {
		t.Fatal("invalid retry projected at deadline")
	}
	if !s.attemptSMS(m, "sim", now.Add(24*time.Hour), nil) || s.webMessage(m.webID()).Push.State != "expired" {
		t.Fatal("expired notice retried")
	}
}
