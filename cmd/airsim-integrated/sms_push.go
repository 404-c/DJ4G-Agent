// sms_push.go：新短信到达时向 relay 发送 APNs 推送事件。
//
// 原独立 cloud-agent 的短信推送依赖它的 AT/URC 通道；集成后 AT 归本进程，
// 推送改在短信入库处直接触发（POST <relay_url>/v1/events/sms）。
package main

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"airsim.local/dj4g/internal/cloudagent"
)

const pushRegistrationPath = "/opt/airsim/data/push.json"

type smsPushRegistration struct {
	RelayMode    string `json:"relay_mode,omitempty"`
	CloudEnabled bool   `json:"cloud_enabled"`
	DeviceID     string `json:"device_id"`
	DeviceSecret string `json:"device_secret"`
	AgentID      string `json:"android_agent_id"`
	RelayURL     string `json:"relay_url"`
	AlertToken   string `json:"alert_token"`
}

const smsDataDir = "/opt/airsim/data"

type smsJob struct {
	Scope, SIM, State string
	Received, Next    int64
	Attempts          int
	Receipt           string `json:"receipt,omitempty"`
	LastAttempt       int64  `json:"last_attempt_ms,omitempty"`
}
type smsDestination struct {
	smsPushRegistration
	policy cloudagent.SMSSecrets
	notice bool
}

func (d smsDestination) scope() string {
	return smsDigest(d.DeviceID, d.AgentID, d.DeviceSecret, d.RelayURL, d.policy.Epoch, d.policy.Mode, d.notice)
}

// Only these fixed reason codes cross the management boundary. Never send
// raw filesystem, credential or relay errors to LuCI.
type notificationIssue string

func (e notificationIssue) Error() string { return string(e) }
func readDestination(dir string) (smsDestination, error) {
	var d smsDestination
	if dir == "" || cloudagent.LocalModeBlocked(dir) {
		return d, notificationIssue("local")
	}
	b, err := os.ReadFile(filepath.Join(dir, "push.json"))
	if err != nil || json.Unmarshal(b, &d.smsPushRegistration) != nil || d.AgentID == "" || d.DeviceID == "" || d.DeviceSecret == "" {
		return d, notificationIssue("registration")
	}
	if !d.CloudEnabled {
		return d, notificationIssue("disabled")
	}
	d.policy, err = cloudagent.ReadSMSSecrets(dir)
	switch {
	case errors.Is(err, cloudagent.ErrSMSPending):
		return d, notificationIssue("pairing")
	case errors.Is(err, cloudagent.ErrSMSRevoked):
		return d, notificationIssue("revoked")
	case err != nil:
		return d, notificationIssue("key")
	case d.policy.Epoch != "" && (d.policy.Device != d.DeviceID || d.policy.Agent != d.AgentID):
		return d, notificationIssue("binding")
	}
	d.RelayURL = pushRelayBase(d.RelayURL)
	if d.RelayURL == "" {
		return d, notificationIssue("relay")
	}
	if d.RelayMode != "" && (d.RelayMode != "private_v1" || d.policy.Mode != "encrypted") {
		return d, notificationIssue("key")
	}
	if d.AlertToken == "" && d.RelayMode == "" {
		return d, notificationIssue("token")
	}
	b, err = os.ReadFile(filepath.Join(dir, "sms-notice.json"))
	if !os.IsNotExist(err) && (err != nil || json.Unmarshal(b, &d.notice) != nil || string(bytes.TrimSpace(b)) == "null") {
		return d, notificationIssue("privacy")
	}
	return d, nil
}
func (s *store) newNotification(owner string, received time.Time) *smsJob {
	if s.pushDir == "" || owner == "" {
		return nil
	}
	d, err := readDestination(s.pushDir)
	if err != nil {
		if err == notificationIssue("local") || err == notificationIssue("disabled") {
			return nil
		}
		return &smsJob{Received: received.UnixMilli(), State: "blocked", Receipt: pushIssue(err)}
	}
	return &smsJob{Scope: d.scope(), SIM: owner, State: "pending", Received: received.UnixMilli()}
}
func sealSMS(key []byte, device, agent, id, sender, content, stamp string, item smsItem) (map[string]any, error) {
	const label = "AirSIM-E2E/v1"
	derive := func(purpose string) ([]byte, error) {
		return hkdf.Key(sha256.New, key, make([]byte, 32), label+"/"+purpose, 32)
	}
	kid, err := derive("kid")
	if err != nil {
		return nil, err
	}
	sub, err := derive("sms-in")
	if err != nil {
		return nil, err
	}
	defer clear(sub)
	block, err := aes.NewCipher(sub)
	if err != nil {
		return nil, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err = rand.Read(nonce); err != nil {
		return nil, err
	}
	runes := []rune(content)
	pack := func(n int) []byte {
		fields := map[string]any{"sender": sender, "content": string(runes[:n]), "timestamp": stamp, "truncated": n < len(runes)}
		if item.SimSlot != "" {
			fields["sim_slot"] = item.SimSlot
		}
		if item.SimSubID > 0 {
			fields["sim_sub_id"] = item.SimSubID
		}
		if item.SimNumber != "" {
			fields["sim_number"] = item.SimNumber
		}
		if item.SimCarrier != "" {
			fields["sim_carrier"] = item.SimCarrier
		}
		raw, _ := json.Marshal(fields)
		return raw
	}
	lo, hi := 0, min(len(runes), 2000)
	for lo < hi {
		mid := (lo + hi + 1) / 2
		if len(pack(mid)) <= 2000 {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	if lo == 0 {
		return nil, errors.New("invalid SMS size")
	}
	plain := pack(lo)
	defer clear(plain)
	ct := aead.Seal(nil, nonce, plain, []byte(label+"|incoming_sms|"+device+"|"+agent+"|"+id))
	enc := base64.RawURLEncoding.EncodeToString
	return map[string]any{"v": 1, "kid": fmt.Sprintf("%x", kid[:4]), "n": enc(nonce), "ct": enc(ct)}, nil
}
func (d smsDestination) body(m *smsMessage) ([]byte, error) {
	item := phoneSMS(m)
	if d.notice {
		// iOS rejects plaintext from an encrypted pairing, even for a generic
		// alert. Replace all sensitive fields before selecting the envelope.
		item = smsItem{
			DeliveryID: "notice-" + smsDigest(m.webID(), m.Push.Received)[:20],
			Sender:     "AirSIM", Content: "收到新短信，请在设备上查看",
		}
	}
	stamp := m.Timestamp
	if t, err := time.Parse(time.RFC3339, stamp); err == nil {
		stamp = t.UTC().Format(time.RFC3339Nano)
	}
	p := map[string]any{"agent_id": d.AgentID, "device_id": d.DeviceID, "device_secret": d.DeviceSecret, "event": "incoming_sms", "timestamp": stamp, "received_at_ms": m.Push.Received, "delivery_id": item.DeliveryID}
	switch d.policy.Mode {
	case "encrypted":
		key, err := d.policy.Decode()
		if err != nil {
			return nil, err
		}
		defer clear(key)
		env, err := sealSMS(key, d.DeviceID, d.AgentID, item.DeliveryID, item.Sender, item.Content, stamp, item)
		if err != nil {
			return nil, err
		}
		p["e2e"] = env
	case "legacy":
		p["sender"] = item.Sender
		p["content"] = item.Content
		if item.SimSlot != "" {
			p["sim_slot"] = item.SimSlot
		}
		if item.Code != "" {
			p["code"] = item.Code
		}
	default:
		return nil, errors.New("unknown SMS mode")
	}
	return json.Marshal(p)
}

var smsPushWake = make(chan struct{}, 1)

func pushIncomingSMS(m *smsMessage) {
	if m != nil && m.Push != nil && m.Push.State == "pending" {
		select {
		case smsPushWake <- struct{}{}:
		default:
		}
	}
}

func pushIssue(err error) string {
	if code, ok := err.(notificationIssue); ok {
		return string(code)
	}
	return "configuration"
}

// Only fixed codes reach disk and LuCI. A Relay acknowledgement does not
// imply display on an iPhone. An ambiguous 2xx must never trigger a resend.
func classifySMSPush(status int, raw []byte) (state, receipt string) {
	var fields map[string]json.RawMessage
	if len(raw) > 4096 || json.Unmarshal(raw, &fields) != nil {
		fields = nil
	}
	if status >= 200 && status < 300 {
		if status == http.StatusAccepted && fields["error"] == nil {
			p, d := string(fields["pushed"]), string(fields["duplicate"])
			switch {
			case p == "true" && (d == "" || d == "false"):
				return "accepted", "pushed"
			case d == "true" && (p == "" || p == "false"):
				return "accepted", "duplicate"
			}
		}
		return "accepted", "unknown"
	}
	var detail string
	switch {
	case status == 502 && json.Unmarshal(fields["error"], &detail) == nil && detail == "APNs delivery failed":
		return "pending", "apns_failed"
	case status == 408:
		return "pending", "timeout"
	case status == 429:
		return "pending", "rate_limit"
	case status >= 500:
		return "pending", "relay_unavailable"
	case status == 401 || status == 403:
		return "rejected", "unauthorized"
	default:
		return "rejected", "rejected"
	}
}

// One HTTP attempt per durable transition. Never repeat a carrier operation.
func submitSMSPush(client *http.Client, raw string, body []byte) (string, string, time.Duration) {
	base := pushRelayBase(raw)
	if base == "" {
		return "blocked", "relay", 0
	}
	resp, err := client.Post(base+"/v1/events/sms", "application/json", bytes.NewReader(body))
	if err != nil {
		log.Print("sms push deferred")
		return "pending", "network", 0
	}
	defer resp.Body.Close()
	log.Printf("sms push status=%d", resp.StatusCode)
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4097))
	if err != nil {
		data = nil
	}
	state, receipt := classifySMSPush(resp.StatusCode, data)
	if state != "pending" {
		return state, receipt, 0
	}
	retry := resp.Header.Get("Retry-After")
	var delay time.Duration
	if secs, e := strconv.ParseUint(retry, 10, 32); e == nil {
		delay = time.Duration(secs) * time.Second
	} else if at, e := http.ParseTime(retry); e == nil {
		delay = time.Until(at)
	}
	return state, receipt, delay
}

// Snapshots are immutable. A late HTTP result cannot resurrect a deleted SMS
// or overwrite its read state. Persist references in the same commit as the SMS.
func (s *store) updateSMS(m *smsMessage, change func(*smsMessage)) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	old := s.msgs[m.key]
	if s.failed || old == nil || old.ID != m.ID {
		return false
	}
	next := *old
	change(&next)
	s.msgs[m.key] = &next
	if e := savePrivateJSON(s.path, s.msgs); e != nil {
		if errors.Is(e, errSMSCommitUncertain) {
			s.failed = true
		}
		s.msgs[m.key] = old
		return false
	}
	return true
}
func (s *store) attemptSMS(m *smsMessage, sim string, now time.Time, client *http.Client) bool {
	j := *m.Push
	if j.State != "pending" || j.Next > now.UnixMilli() {
		return false
	}
	cloudagent.SMSPolicyMu.RLock()
	defer cloudagent.SMSPolicyMu.RUnlock()
	s.mu.Lock()
	live := !s.failed && s.msgs[m.key] != nil && s.msgs[m.key].Push == m.Push
	s.mu.Unlock()
	if !live {
		return false
	}
	d, err := readDestination(s.pushDir)
	var delay time.Duration
	switch {
	case now.Sub(time.UnixMilli(j.Received)) >= 24*time.Hour:
		j.State = "expired"
	case err != nil:
		j.State, j.Receipt = "blocked", pushIssue(err)
	case d.scope() != j.Scope:
		j.State, j.Receipt = "blocked", "destination_changed"
	case sim != j.SIM:
		j.State, j.Receipt = "blocked", "sim_changed"
	default:
		started := time.Now()
		body, e := d.body(m)
		if e != nil {
			j.State, j.Receipt = "blocked", "payload"
		} else {
			j.Attempts++
			j.LastAttempt = now.UnixMilli()
			j.State, j.Receipt, delay = submitSMSPush(client, d.RelayURL, body)
			clear(body)
		}
		if j.State == "pending" {
			if j.Attempts >= 32 {
				j.State = "failed"
			} else {
				j.Next = min(time.UnixMilli(j.Received).Add(24*time.Hour).UnixMilli(), now.Add(time.Since(started)).Add(max(delay, min(time.Hour, time.Second<<min(12, j.Attempts)))).UnixMilli())
			}
		}
	}
	if j.State != "pending" {
		j.SIM = ""
		j.Scope = ""
		j.Next = 0
	}
	return s.updateSMS(m, func(n *smsMessage) {
		if n.Push == m.Push {
			n.Push = &j
		}
	})
}
func (s *store) notificationLoop() {
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	client := eventClient()
	var nextProbe time.Time
	for {
		s.mu.Lock()
		var due *smsMessage
		now := time.Now()
		for _, m := range s.msgs {
			if j := m.Push; j != nil && j.State == "pending" && j.Next <= now.UnixMilli() && (due == nil || j.Received < due.Push.Received) {
				due = m
			}
		}
		s.mu.Unlock()
		if due != nil {
			card := currentCard.Load()
			if (card == nil || card.id == "" || time.Since(card.at) > 2*time.Minute) && !callActiveFlag.Load() && !now.Before(nextProbe) {
				nextProbe = now.Add(30 * time.Second)
				smsScope()
				card = currentCard.Load()
			}
			if card != nil && card.id != "" && time.Since(card.at) <= 2*time.Minute && s.attemptSMS(due, card.id, now, client) {
				continue
			}
		}
		select {
		case <-smsPushWake:
		case <-tick.C:
		}
	}
}
