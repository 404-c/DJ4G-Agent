package pairing

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
)

// RegistrationProof acknowledges durable registration, not a usable call route.
// Call only after persistence; original must be the exact decrypted claim bytes,
// before removing gateway-only fields or replacing the device identity.
func RegistrationProof(secret []byte, session, clientPublic, agentID string, original []byte) string {
	digest := sha256.Sum256(original)
	mac := hmac.New(sha256.New, secret)
	fmt.Fprintf(mac, "AIRSIM-PAIR-ACK1\n%s\n%s\n%s\n%x", session, clientPublic, agentID, digest)
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}
