package gateway

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestPrivateControlSignedAndBound(t *testing.T) {
	g, e := New(filepath.Join(t.TempDir(), "clients.json"), "agent")
	key := []byte(strings.Repeat("s", 32))
	if e != nil || g.Add(base64.RawURLEncoding.EncodeToString(key)) != nil {
		t.Fatal("test registration")
	}
	g.RelayIdle = func(context.Context) bool { return true }
	count := 0
	g.PrivateRelay = func(ctx context.Context, id string, k, b []byte, idle, sole func() bool) ([]byte, error) {
		count++
		if id != "agent" || string(k) != string(key) || !idle() || !sole() || string(b) != "sealed" {
			t.Fatal("authority")
		}
		return []byte("{}"), nil
	}
	path := "/api/push/private"
	ts, nonce := fmt.Sprint(time.Now().Unix()), "r64-signed"
	for i, body := range []string{"wrong", "sealed", "sealed"} {
		r := httptest.NewRequest("POST", path, strings.NewReader(body))
		r.Header.Set("X-AirSIM-VoWLAN-Version", "1")
		r.Header.Set("X-AirSIM-VoWLAN-Timestamp", ts)
		r.Header.Set("X-AirSIM-VoWLAN-Nonce", nonce)
		r.Header.Set("X-AirSIM-VoWLAN-Signature", Sign(key, canonical("POST", path, []byte("sealed"), ts, nonce)))
		w := httptest.NewRecorder()
		g.ServeHTTP(w, r)
		if w.Code != []int{401, 200, 401}[i] {
			t.Fatal(i, w.Code)
		}
	}
	if count != 1 {
		t.Fatal("replayed operation")
	}
}
