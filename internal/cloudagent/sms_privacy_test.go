package cloudagent

import (
	"bytes"
	"encoding/base64"
	"testing"
)

func TestSMSInterruptedClaimAndOwnerRevocation(t *testing.T) {
	dir := t.TempDir()
	secret := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{6}, 32))
	stage := func(encrypted bool) (SMSSecrets, error) {
		return StageSMSPair(dir, "phone", "agent", "epoch", secret, secret, encrypted)
	}
	blocked := func() {
		t.Helper()
		if _, err := ReadSMSSecrets(dir); err == nil {
			t.Fatal("uncommitted or revoked pairing allowed delivery")
		}
	}
	if _, err := stage(false); err != nil {
		t.Fatal(err)
	}
	blocked()
	p, err := stage(false)
	if err != nil || p.Store(dir) != nil {
		t.Fatal("cannot retry legacy registration")
	}
	if err := RevokeSMSOwner(dir, p.Owner); err != nil {
		t.Fatal(err)
	}
	blocked()
	if _, err := stage(false); err != nil {
		t.Fatal("cannot replace legacy registration")
	}
	if _, err := stage(true); err != nil {
		t.Fatal(err)
	}
	blocked()
	if _, err := stage(false); err == nil {
		t.Fatal("pending encrypted pairing downgraded")
	}
	encrypted, err := stage(true)
	if err != nil || encrypted.Store(dir) != nil {
		t.Fatal("encrypted retry failed")
	}
	if err := RevokeSMSOwner(dir, encrypted.Owner); err != nil {
		t.Fatal(err)
	}
	blocked()
	if _, err := stage(false); err == nil {
		t.Fatal("revocation allowed downgrade")
	}
}
