package gatewayd

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"airsim.local/dj4g/internal/cloudagent"
)

func TestClaimStoresPrivateSMSKeySeparately(t *testing.T) {
	dir := t.TempDir()
	key := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{9}, 32))
	calls := 0
	d := pairingFixture(t, func(r *http.Request) (*http.Response, error) {
		b, _ := io.ReadAll(r.Body)
		if bytes.Contains(b, []byte(key)) || bytes.Contains(b, []byte("e2e_key")) || bytes.Contains(b, []byte("pairing_client_id")) {
			t.Fatal("key or phone identifier leaked")
		}
		if _, e := cloudagent.ReadSMSSecrets(dir); e == nil {
			t.Fatal("not blocked during pairing")
		}
		calls++
		return callResponse(200, `{"configured":true}`), nil
	})
	d.dataDir = dir
	reg := pairingRegistrationFixture(3)
	reg["cloud_enabled"] = true
	reg["e2e_key"] = key
	reg["pairing_client_id"] = "private"
	rr := pairFixtureClaim(t, d, reg)
	if rr.Code != 200 || !bytes.Contains(rr.Body.Bytes(), []byte("registration_proof")) || bytes.Contains(rr.Body.Bytes(), []byte(key)) {
		t.Fatal("pairing receipt", rr.Code)
	}
	policy, err := cloudagent.ReadSMSSecrets(dir)
	if err != nil || policy.Key != key || policy.Mode != "encrypted" || policy.Device != "iphone-test" || policy.Owner != d.gateway.Clients()[0].ID {
		t.Fatal("missing binding")
	}
	if fi, e := os.Stat(filepath.Join(dir, "sms-private.json")); e != nil || fi.Mode().Perm() != 0600 {
		t.Fatal("private file permissions")
	}
	reg["e2e_key"] = "wrong"
	if pairFixtureClaim(t, d, reg).Code == 200 {
		t.Fatal("invalid key accepted")
	}
	delete(reg, "e2e_key")
	if pairFixtureClaim(t, d, reg).Code == 200 || calls != 1 {
		t.Fatal("implicit downgrade")
	}
	if cloudagent.RevokeSMSOwner(dir, policy.Owner) != nil {
		t.Fatal("revoke")
	}
	if _, err = cloudagent.ReadSMSSecrets(dir); err == nil {
		t.Fatal("key survived revocation")
	}
}
func TestWebDTMFAndMissedCalls(t *testing.T) {
	n := 0
	d := pairingFixture(t, func(r *http.Request) (*http.Response, error) {
		if r.Method == "GET" {
			if r.Header.Get("X-AirSIM-UI") != "missed" {
				t.Fatal("no ui snapshot")
			}
			return callResponse(200, `{"active":null,"calls":[],"recent_missed":[{"number":"12345","ended_at":"earlier"},{"number":"bad-link"}]}`), nil
		}
		var in map[string]string
		if r.URL.Path != "/api/calls/dtmf" || json.NewDecoder(r.Body).Decode(&in) != nil || in["digit"] != "#" || in["call_id"] != "mu300-1" || len(in) != 2 {
			t.Fatal("bad action")
		}
		n++
		return callResponse(200, `{"ok":true}`), nil
	})
	state := d.callsSnapshot(context.Background())
	if len(state.Missed) != 2 || state.Missed[1].Number != "" || state.Missed[0].Number != "12345" {
		t.Fatal("missed calls")
	}
	for _, digit := range []string{"#", "1;", "AA", "A", "", "01"} {
		rr := httptest.NewRecorder()
		d.callAction(rr, httptest.NewRequest("POST", "/", strings.NewReader(`{"action":"dtmf","number":"`+digit+`","call_id":"mu300-1"}`)))
		if strings.Contains(rr.Body.String(), `"ok":true`) != (digit == "#") {
			t.Fatal("wrong response")
		}
	}
	if n != 1 {
		t.Fatal("duplicate or invalid command")
	}
}
