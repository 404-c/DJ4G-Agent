package pairing

import (
	"bytes"
	"testing"
)

func TestRegistrationProofCrossPlatformVector(t *testing.T) {
	secret := make([]byte, 32)
	for i := range secret {
		secret[i] = byte(i)
	}
	original := []byte(`{"device_id":"iphone-air","e2e_key":"synthetic-test-key"}`)
	want := "jDibwkIUVIvvdoIXT0eaJn0l4zNz-U-HJxitic-U6xo"
	if got := RegistrationProof(secret, "session-one", "client-key", "android-A", original); got != want {
		t.Fatalf("cross-platform HMAC mismatch: %s", got)
	}
	for _, field := range []string{"secret", "session", "client", "agent", "registration", "format"} {
		t.Run(field, func(t *testing.T) {
			key := bytes.Clone(secret)
			data := bytes.Clone(original)
			session, client, agent := "session-one", "client-key", "android-A"
			switch field {
			case "secret":
				key[0]++
			case "session":
				session += "x"
			case "client":
				client += "x"
			case "agent":
				agent += "x"
			case "registration":
				data = append(data, 'x')
			case "format":
				data = append([]byte(" \n"), data...)
			}
			if RegistrationProof(key, session, client, agent, data) == want {
				t.Fatal("changed claim retained proof")
			}
		})
	}
}
