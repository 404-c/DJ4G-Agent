package cloudagent

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type relayFake func(*http.Request) (*http.Response, error)

func (f relayFake) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSealedRelayLifecycle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "push.json")
	p := newPushManager(path)
	yes := true
	standard := pushRegistration{DeviceID: "prior", DeviceSecret: strings.Repeat("a", 64), AndroidAgentID: "agent", RelayURL: "https://standard.example", AlertToken: strings.Repeat("7", 64), Environment: "production", BundleID: "org.example.test", CloudEnabled: &yes}
	if err := p.store(standard); err != nil {
		t.Fatal(err)
	}
	calls := 0
	accept := true
	p.client.Transport = relayFake(func(req *http.Request) (*http.Response, error) {
		calls++
		body, _ := io.ReadAll(req.Body)
		var data map[string]any
		if json.Unmarshal(body, &data) != nil || data["relay_mode"] != privateMode || !strings.HasSuffix(req.URL.Host, ".example") || req.URL.Path != "/v1/devices/register" {
			t.Fatal("registration shape")
		}
		for _, field := range []string{"alert_token", "voip_token", "android_agent_id", "e2e_key", "relay_url", "vowlan_secret"} {
			if _, ok := data[field]; ok {
				t.Fatal(field)
			}
		}
		reply := `{"registered":true}`
		if !accept {
			reply = `{"registered":false}`
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(reply))}, nil
	})
	sole, idle := true, true
	secret := bytes.Repeat([]byte{11}, 32)
	reg := pushRegistration{RelayMode: privateMode, DeviceID: strings.Repeat("1", 32), DeviceSecret: strings.Repeat("b", 64), RelayURL: "https://private.example", BundleID: standard.BundleID, Environment: "production", CloudEnabled: &yes, ForceLegacyPCM: true, MediaTransport: "legacy_pcm", AppMediaCapabilities: []string{"legacy_pcm"}}
	key := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{12}, 32))
	command := relayCommand{Request: strings.Repeat("0", 32)}
	run := func(op string, ok bool) {
		t.Helper()
		command.Op = op
		plain, _ := json.Marshal(command)
		box, e := sealBox(secret, plain, false)
		if e != nil {
			t.Fatal(e)
		}
		if _, e = openBox(secret, box, true); e == nil {
			t.Fatal("accepted reflected request")
		}
		out, e := p.privateRelay(context.Background(), "agent", secret, box, func() bool { return idle }, func() bool { return sole })
		if (e == nil) != ok {
			t.Fatalf("%s expected success=%t got %v", op, ok, e)
		}
		if !ok {
			return
		}
		raw, e := openBox(secret, out, true)
		var r map[string]any
		if e != nil || json.Unmarshal(raw, &r) != nil || r["request_id"] != command.Request || r["agent_id"] != "agent" || r["op"] != op {
			t.Fatal("reply binding")
		}
		if op != "probe" && (r["device_id"] != command.Device || r["configured"] != true) {
			t.Fatal("device binding")
		}
		if op != "restore" && op != "probe" && r["relay_url"] != reg.RelayURL {
			t.Fatal("origin")
		}
	}
	sole = false
	run("probe", false)
	sole = true
	run("probe", true)
	if policy, _ := ReadSMSSecrets(filepath.Dir(path)); policy.Owner != "" {
		t.Fatal("probe wrote profile")
	}
	command.Agent = "agent"
	command.Device = reg.DeviceID
	command.Key = key
	command.Registration, _ = json.Marshal(reg)
	idle = false
	run("apply", false)
	idle = true
	command.Agent = "other"
	run("apply", false)
	command.Agent = "agent"
	reg.AlertToken = standard.AlertToken
	command.Registration, _ = json.Marshal(reg)
	run("apply", false)
	reg.AlertToken = ""
	command.Registration, _ = json.Marshal(reg)
	if calls != 0 {
		t.Fatal("unapproved egress")
	}
	accept = false
	run("apply", false)
	if p.config.DeviceID != "prior" {
		t.Fatal("rejected profile activated")
	}
	accept = true
	run("apply", true)
	run("apply", true)
	if calls != 2 || !p.status().Configured {
		t.Fatal("not idempotent")
	}
	if p.store(standard) == nil {
		t.Fatal("unsealed replacement")
	}
	transport := p.client.Transport
	p = newPushManager(path)
	p.client.Transport = transport
	if p.config.RelayMode != privateMode {
		t.Fatal("lost private state")
	}
	secret[0]++
	run("check_replace", false)
	secret[0]--
	run("check_replace", true)
	command.Key = ""
	run("check_replace", false)
	command.Previous = reg.DeviceID
	reg.DeviceID = strings.Repeat("2", 32)
	reg.DeviceSecret = strings.Repeat("c", 64)
	reg.RelayURL = "https://replacement.example"
	command.Device = reg.DeviceID
	command.Key = base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{23}, 32))
	command.Registration, _ = json.Marshal(reg)
	run("replace", true)
	command.Previous = ""
	command.Registration = nil
	command.Key = ""
	run("restore", true)
	policy, e := ReadSMSSecrets(filepath.Dir(path))
	if e != nil || policy.Mode != "legacy" || policy.Key != "" || p.config.DeviceID != "prior" || p.config.AlertToken != standard.AlertToken {
		t.Fatal("restore")
	}
	snap, e := p.snapshotRelay("agent", policy.Owner, func() bool { return true })
	if e != nil || writeSnapshot(path+".switch", snap) != nil || os.WriteFile(path, []byte("{"), 0600) != nil {
		t.Fatal("journal")
	}
	if got := newPushManager(path); got.config.DeviceID != "prior" {
		t.Fatal("interrupted switch")
	}
}

func TestPrivateRelayOrigin(t *testing.T) {
	for _, bad := range []string{"http://relay.example", "https://localhost", "https://127.0.0.1", "https://127.1", "https://user@relay.example", "https://relay.example/path", "https://relay.example?token", "https://relay.example:99999", "https://relay.example#test"} {
		if privateOrigin(bad) {
			t.Errorf("accepted %s", bad)
		}
	}
}
