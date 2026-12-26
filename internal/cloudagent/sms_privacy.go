package cloudagent

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// SMSSecrets never participates in pushRegistration: that object is forwarded
// to the relay on every token refresh. Only authenticated pairing can set keys.
type SMSSecrets struct {
	Device, Agent, Owner, Epoch, Mode, Key string
}

var SMSPolicyMu sync.RWMutex
var (
	errPolicy     = errors.New("SMS pairing unavailable")
	ErrSMSPending = errors.New("SMS pairing incomplete")
	ErrSMSRevoked = errors.New("SMS pairing revoked")
)

func (p SMSSecrets) Decode() ([]byte, error) {
	key, err := base64.RawURLEncoding.Strict().DecodeString(p.Key)
	if err != nil || len(key) != 32 || len(p.Key) != 43 {
		return nil, errPolicy
	}
	return key, nil
}
func (p SMSSecrets) Store(dir string) error {
	if dir == "" {
		return errPolicy
	}
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	// A missing policy after provisioning must not fall back to legacy plaintext.
	marker := filepath.Join(dir, "sms-provisioned")
	if err := writePushConfigAtomically(marker, []byte("1\n")); err != nil {
		return err
	}
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return writePushConfigAtomically(filepath.Join(dir, "sms-private.json"), b)
}
func ReadSMSSecrets(dir string) (SMSSecrets, error) {
	return readSMSSecrets(dir, false)
}

func readSMSSecrets(dir string, pairing bool) (SMSSecrets, error) {
	var p SMSSecrets
	b, err := os.ReadFile(filepath.Join(dir, "sms-private.json"))
	if os.IsNotExist(err) {
		if _, e := os.Stat(filepath.Join(dir, "sms-provisioned")); os.IsNotExist(e) {
			return SMSSecrets{Mode: "legacy"}, nil
		}
	}
	if err != nil || json.Unmarshal(b, &p) != nil {
		return SMSSecrets{}, errPolicy
	}
	// These tombstones are never usable for delivery. Allow another signed
	// legacy claim only if the prior policy never negotiated encryption.
	if pairing && (p.Mode == "pending-legacy" || p.Mode == "revoked-legacy") && p.Key == "" {
		return SMSSecrets{Mode: "legacy"}, nil
	}
	switch p.Mode {
	case "pending-legacy", "pending-encrypted":
		return SMSSecrets{}, ErrSMSPending
	case "revoked-legacy", "revoked-encrypted":
		return SMSSecrets{}, ErrSMSRevoked
	}
	if p.Epoch == "" || p.Owner == "" || p.Agent == "" || p.Device == "" {
		return SMSSecrets{}, errPolicy
	}
	switch p.Mode {
	case "encrypted":
		if _, err := p.Decode(); err != nil {
			return SMSSecrets{}, err
		}
	case "legacy":
		if p.Key != "" {
			return SMSSecrets{}, errPolicy
		}
	default:
		return SMSSecrets{}, errPolicy
	}
	return p, nil
}

// Stage a fail-closed record before the phone registration can change.
// A failed or interrupted pairing cannot expose SMS to the new destination.
func StageSMSPair(dir, device, agent, epoch, secret string, raw any, offered bool) (SMSSecrets, error) {
	if dir == "" || device == "" || agent == "" || epoch == "" {
		return SMSSecrets{}, errPolicy
	}
	k, err := base64.RawURLEncoding.DecodeString(secret)
	if err != nil || len(k) == 0 {
		return SMSSecrets{}, errPolicy
	}
	defer clear(k)
	p := SMSSecrets{Owner: fmt.Sprintf("%x", sha256.Sum256(k)), Device: device, Agent: agent, Epoch: epoch, Mode: "legacy"}
	if offered {
		p.Mode = "encrypted"
		p.Key, _ = raw.(string)
		if _, err := p.Decode(); err != nil {
			return SMSSecrets{}, err
		}
	} else if old, e := readSMSSecrets(dir, true); e != nil || old.Mode == "encrypted" {
		// An older client must not implicitly disable an existing encryption requirement.
		return SMSSecrets{}, errPolicy
	}
	return p, (SMSSecrets{Mode: "pending-" + p.Mode}).Store(dir)
}
func RevokeSMSOwner(dir, id string) error {
	if dir == "" {
		return nil
	}
	p, e := ReadSMSSecrets(dir)
	if e != nil || p.Owner != id {
		return nil
	}
	return (SMSSecrets{Mode: "revoked-" + p.Mode}).Store(dir)
}
