package cloudagent

// AirSIM 0.9.13 PrivateRelayWire. The paired client claims the QR invite.
// This service sees only a signed, sealed command, never the invite or wake keys.
import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

var integratedPush atomic.Pointer[pushManager]
var errPrivate = errors.New("private relay unavailable")

const privateMode = "private_v1"

type relayBox struct {
	Version int    `json:"v"`
	Box     []byte `json:"box"`
}
type relayCommand struct {
	Op           string          `json:"op"`
	Request      string          `json:"request_id"`
	Agent        string          `json:"agent_id"`
	Device       string          `json:"device_id"`
	Previous     string          `json:"previous_device_id"`
	Registration json.RawMessage `json:"registration"`
	Key          string          `json:"e2e_key"`
}

func relayAEAD(secret []byte, reply bool) (cipher.AEAD, []byte, error) {
	if len(secret) < 32 {
		return nil, nil, errPrivate
	}
	side := "request"
	if reply {
		side = "reply"
	}
	label := []byte("AirSIM/private-config/v1/" + side)
	mac := hmac.New(sha256.New, secret)
	mac.Write(label)
	derived := mac.Sum(nil)
	defer clear(derived)
	block, err := aes.NewCipher(derived)
	if err != nil {
		return nil, nil, err
	}
	aead, err := cipher.NewGCM(block)
	return aead, label, err
}
func openBox(secret, raw []byte, reply bool) ([]byte, error) {
	var b relayBox
	a, label, err := relayAEAD(secret, reply)
	if err != nil || json.Unmarshal(raw, &b) != nil || b.Version != 1 || len(b.Box) > 24576 || len(b.Box) < a.NonceSize()+a.Overhead() {
		return nil, errPrivate
	}
	return a.Open(nil, b.Box[:a.NonceSize()], b.Box[a.NonceSize():], label)
}
func sealBox(secret, plain []byte, reply bool) ([]byte, error) {
	a, label, err := relayAEAD(secret, reply)
	if err != nil {
		return nil, err
	}
	n := make([]byte, a.NonceSize())
	if _, err = rand.Read(n); err != nil {
		return nil, err
	}
	return json.Marshal(relayBox{1, a.Seal(n, n, plain, label)})
}
func isHex(s string, n int) bool { return len(s) == n && strings.Trim(s, "0123456789abcdef") == "" }
func privateOrigin(raw string) bool {
	u, e := url.Parse(raw)
	if e != nil || len(raw) > 268 || raw != "https://"+u.Host || u.Hostname() == "" || len(u.Hostname()) > 253 || strings.Contains(u.Host, ":") && u.Port() == "" || normalizePushRelayURL(raw) != raw {
		return false
	}
	if port := u.Port(); port != "" {
		n, e := strconv.Atoi(port)
		if e != nil || n < 1 || n > 65535 || n == 443 || strconv.Itoa(n) != port {
			return false
		}
	}
	labels := strings.Split(u.Hostname(), ".")
	for _, s := range labels {
		if len(s) < 1 || len(s) > 63 || s[0] == '-' || s[len(s)-1] == '-' || strings.Trim(s, "abcdefghijklmnopqrstuvwxyz0123456789-") != "" {
			return false
		}
	}
	last := labels[len(labels)-1]
	if strings.Trim(last, "0123456789") == "" || strings.HasPrefix(last, "0x") {
		ip := net.ParseIP(u.Hostname())
		return u.Port() != "19446" && ip != nil && ip.To4() != nil && !ip.IsLoopback() && ip.IsGlobalUnicast()
	}
	return u.Hostname() != "localhost" && !strings.HasSuffix(u.Hostname(), ".localhost")
}

// Never serialize local routing secrets, tokens or the SMS key into a
// self-hosted registration. Project a fresh, closed set of fields.
func privatePayload(r pushRegistration) map[string]any {
	return map[string]any{"relay_mode": privateMode, "device_id": r.DeviceID, "device_secret": r.DeviceSecret, "bundle_id": r.BundleID, "environment": r.Environment, "media_transport": "legacy_pcm", "force_legacy_pcm": true, "app_media_capabilities": r.AppMediaCapabilities, "agent_media_capabilities": []string{"legacy_pcm"}, "live_activity_presentation": "agent_status"}
}
func validPrivate(r pushRegistration) bool {
	return isHex(r.DeviceID, 32) && isHex(r.DeviceSecret, 64) && privateOrigin(r.RelayURL) && r.RelayMode == privateMode && !r.LocalMode && r.CloudEnabled != nil && *r.CloudEnabled && r.VoIPToken == "" && r.AlertToken == "" && r.WatchVoIPToken == "" && r.WatchBundleID == "" && r.LiveActivityPushToStartToken == "" && r.VowLANSecret == "" && len(r.NotificationForwarding) == 0
}

type relaySnapshot struct {
	Registration pushRegistration
	Policy       SMSSecrets
}

func (p *pushManager) snapshotRelay(agent, owner string, sole func() bool) (relaySnapshot, error) {
	p.mu.Lock()
	r := p.config
	p.mu.Unlock()
	dir := filepath.Dir(p.configPath)
	policy, err := ReadSMSSecrets(dir)
	if err != nil || LocalModeBlocked(dir) || r.LocalMode || r.CloudEnabled != nil && !*r.CloudEnabled || r.AndroidAgentID != agent || validatePushRegistration(r) != nil {
		return relaySnapshot{}, errPrivate
	}
	// Older single-client installations predate the SMS ownership file.
	// Bind in memory only, and persist the original mode only on restore.
	if policy.Mode == "legacy" && policy.Owner == "" && r.RelayMode == "" && sole() {
		policy = SMSSecrets{Mode: "legacy", Owner: owner, Device: r.DeviceID, Agent: agent, Epoch: owner}
	}
	if policy.Device != r.DeviceID || policy.Agent != r.AndroidAgentID || policy.Owner == "" {
		return relaySnapshot{}, errPrivate
	}
	return relaySnapshot{r, policy}, nil
}
func writeSnapshot(path string, s relaySnapshot) error {
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	defer clear(b)
	return writePushConfigAtomically(path, b)
}

// A durable rollback point is kept until both files are committed. SMS
// stays blocked between writes. The original standard profile survives
// any number of private-to-private replacements.
func (p *pushManager) commitRelay(old, next relaySnapshot) error {
	dir := filepath.Dir(p.configPath)
	journal := p.configPath + ".switch"
	if err := writeSnapshot(journal, old); err != nil {
		return err
	}
	apply := func(s relaySnapshot) error {
		if err := (SMSSecrets{Mode: "pending-encrypted"}).Store(dir); err != nil {
			return err
		}
		if err := p.storeUnlocked(s.Registration); err != nil {
			return err
		}
		if err := s.Policy.Store(dir); err != nil {
			return err
		}
		return os.Remove(journal)
	}
	if err := apply(next); err != nil {
		_ = apply(old)
		return err
	}
	return syncPushConfigDirectory(dir)
}
func recoverRelay(path string) error {
	b, err := os.ReadFile(path + ".switch")
	if os.IsNotExist(err) {
		return nil
	}
	var s relaySnapshot
	if err != nil || json.Unmarshal(b, &s) != nil || s.Policy.Owner == "" || s.Policy.Device != s.Registration.DeviceID || s.Policy.Agent != s.Registration.AndroidAgentID {
		return errPrivate
	}
	raw, err := json.Marshal(s.Registration)
	if err != nil {
		return err
	}
	for _, dst := range []string{path + ".last-good", path} {
		if err = writePushConfigAtomically(dst, raw); err != nil {
			return err
		}
	}
	if err = s.Policy.Store(filepath.Dir(path)); err != nil {
		return err
	}
	return os.Remove(path + ".switch")
}

// The outer VoWLAN authentication checks timestamp, nonce and signed body.
func PrivateRelay(ctx context.Context, agent string, secret, raw []byte, idle, sole func() bool) ([]byte, error) {
	p := integratedPush.Load()
	if p == nil || os.Getenv("AIRSIM_RELAY_DISABLE") == "1" {
		return nil, errPrivate
	}
	return p.privateRelay(ctx, agent, secret, raw, idle, sole)
}
func (p *pushManager) privateRelay(ctx context.Context, agent string, secret, raw []byte, idle, sole func() bool) ([]byte, error) {
	plain, err := openBox(secret, raw, false)
	if err != nil {
		return nil, errPrivate
	}
	defer clear(plain)
	var cmd relayCommand
	if json.Unmarshal(plain, &cmd) != nil || !isHex(cmd.Request, 32) || agent == "" {
		return nil, errPrivate
	}
	digest := sha256.Sum256(secret)
	owner := hex.EncodeToString(digest[:])
	if !SMSPolicyMu.TryLock() {
		return nil, errPrivate
	}
	defer SMSPolicyMu.Unlock()
	if !p.registrationMu.TryLock() {
		return nil, errPrivate
	}
	defer p.registrationMu.Unlock()
	old, e := p.snapshotRelay(agent, owner, sole)
	if e != nil || old.Policy.Owner != owner || old.Policy.Agent != agent || ctx.Err() != nil {
		return nil, errPrivate
	}
	reply := map[string]any{"agent_id": agent, "request_id": cmd.Request, "op": cmd.Op}
	seal := func() ([]byte, error) { b, _ := json.Marshal(reply); return sealBox(secret, b, true) }
	if cmd.Op == "probe" && (cmd.Agent == "" || cmd.Agent == agent) {
		return seal()
	}
	if cmd.Agent != agent || !isHex(cmd.Device, 32) || !idle() {
		return nil, errPrivate
	}
	r := old.Registration
	private := r.RelayMode == privateMode
	same := cmd.Device == r.DeviceID
	if cmd.Op == "replace" {
		if !isHex(cmd.Previous, 32) || cmd.Previous == cmd.Device || !private || !same && cmd.Previous != r.DeviceID {
			return nil, errPrivate
		}
	} else if cmd.Previous != "" || private && !same {
		return nil, errPrivate
	}
	reply["device_id"] = cmd.Device
	reply["configured"] = true
	backup := p.configPath + ".before-private"
	var next relaySnapshot
	switch cmd.Op {
	case "check_replace":
		if !private || cmd.Key == "" || !hmac.Equal([]byte(cmd.Key), []byte(old.Policy.Key)) {
			return nil, errPrivate
		}
		reply["relay_url"] = r.RelayURL
		return seal()
	case "restore":
		if !private {
			return seal()
		}
		b, e := os.ReadFile(backup)
		if e != nil || json.Unmarshal(b, &next) != nil || next.Policy.Owner != owner || next.Policy.Agent != agent || next.Registration.RelayMode != "" || next.Policy.Device != next.Registration.DeviceID {
			return nil, errPrivate
		}
	case "replace", "apply":
		var fields map[string]json.RawMessage
		if json.Unmarshal(cmd.Registration, &fields) != nil {
			return nil, errPrivate
		}
		for name := range fields {
			switch name {
			case "relay_mode", "device_id", "device_secret", "bundle_id", "environment", "media_transport", "force_legacy_pcm", "app_media_capabilities", "live_activity_presentation", "relay_url", "cloud_enabled", "local_mode":
			default:
				return nil, errPrivate
			}
		}
		var reg pushRegistration
		dec := json.NewDecoder(bytes.NewReader(cmd.Registration))
		dec.DisallowUnknownFields()
		if dec.Decode(&reg) != nil || reg.DeviceID != cmd.Device || !validPrivate(reg) || validatePushRegistration(reg) != nil {
			return nil, errPrivate
		}
		reply["relay_url"] = reg.RelayURL
		if private && same {
			if reg.DeviceSecret != r.DeviceSecret || reg.RelayURL != r.RelayURL || cmd.Key != old.Policy.Key {
				return nil, errPrivate
			}
			return seal()
		}
		if same || reg.DeviceSecret == r.DeviceSecret || reg.RelayURL == r.RelayURL || cmd.Key == old.Policy.Key {
			return nil, errPrivate
		}
		reg.AndroidAgentID = agent
		reg.AndroidAgentKind = r.AndroidAgentKind
		reg.AndroidDeviceName = r.AndroidDeviceName
		reg.AndroidManufacturer = r.AndroidManufacturer
		reg.AndroidModel = r.AndroidModel
		reg.MediaTransport = "legacy_pcm"
		reg.ForceLegacyPCM = true
		next = relaySnapshot{reg, SMSSecrets{Owner: owner, Device: reg.DeviceID, Agent: agent, Mode: "encrypted", Key: cmd.Key, Epoch: cmd.Request}}
		if key, err := next.Policy.Decode(); err != nil {
			return nil, errPrivate
		} else {
			clear(key)
		}
		var result struct {
			Registered bool `json:"registered"`
		}
		client := *p.client
		client.Timeout = 7 * time.Second
		if p.postJSONResponse(&client, reg.RelayURL+"/v1/devices/register", privatePayload(reg), &result) != nil || !result.Registered {
			return nil, errPrivate
		}
		if !private && writeSnapshot(backup, old) != nil {
			return nil, errPrivate
		}
	default:
		return nil, errPrivate
	}
	if ctx.Err() != nil || LocalModeBlocked(filepath.Dir(p.configPath)) || !idle() || p.commitRelay(old, next) != nil {
		return nil, errPrivate
	}
	if cmd.Op == "restore" {
		_ = os.Remove(backup)
	}
	return seal()
}

func PrivateActive() bool {
	p := integratedPush.Load()
	if p == nil {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.config.RelayMode == privateMode
}
