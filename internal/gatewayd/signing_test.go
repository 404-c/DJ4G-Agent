package gatewayd

import (
	"crypto/ed25519"
	"crypto/rand"
	"testing"
)

func TestUpdateManifestSignature(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	manifest := []byte("d160078b  dj4g-agent_0.1.2-r4_aarch64_cortex-a53.ipk\n")
	sig := ed25519.Sign(priv, manifest)
	if err := verifyUpdateManifest(pub, manifest, sig); err != nil {
		t.Fatal(err)
	}
	if err := verifyUpdateManifest(pub, append(manifest, '\n'), sig); err == nil {
		t.Fatal("tampered manifest accepted")
	}
	if err := verifyUpdateManifest(pub, manifest, sig[:len(sig)-1]); err == nil {
		t.Fatal("truncated signature accepted")
	}
	if err := verifyUpdateManifest(pub, manifest, make([]byte, ed25519.SignatureSize)); err == nil {
		t.Fatal("zero signature accepted")
	}
}
