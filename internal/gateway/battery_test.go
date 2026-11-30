package gateway

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 电量已从 /v1/health 移除（模组没有电池，App 显示「电量待刷新」）；
// 这里锁定新契约：无论 8575 上报什么 battery 内容，健康响应都不再带 battery，
// 也不能因为可选的 battery 字段影响身份/健康结果。
func TestHealthNeverReportsBattery(t *testing.T) {
	now := time.Now().UnixMilli()
	for _, tc := range []struct {
		name, battery string
	}{
		{"zero", fmt.Sprintf(`{"percent":0,"charging":false,"observed_at_ms":%d}`, now)},
		{"charging", fmt.Sprintf(`{"percent":82,"charging":true,"observed_at_ms":%d}`, now)},
		{"missing", `null`},
		{"malformed", `{"percent":"invalid"}`},
		{"not object", `[]`},
		{"missing charging", fmt.Sprintf(`{"percent":82,"observed_at_ms":%d}`, now)},
		{"missing percent", fmt.Sprintf(`{"charging":false,"observed_at_ms":%d}`, now)},
		{"range", fmt.Sprintf(`{"percent":101,"charging":false,"observed_at_ms":%d}`, now)},
		{"stale", fmt.Sprintf(`{"percent":82,"charging":false,"observed_at_ms":%d}`, now-300_000)},
		{"future", fmt.Sprintf(`{"percent":82,"charging":false,"observed_at_ms":%d}`, now+120_000)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g, err := New(filepath.Join(t.TempDir(), "clients.json"), "mu300-test")
			if err != nil {
				t.Fatal(err)
			}
			key := []byte(strings.Repeat("s", 32))
			if err := g.Add(base64.RawURLEncoding.EncodeToString(key)); err != nil {
				t.Fatal(err)
			}
			queries := 0
			g.client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				queries++
				if r.Method != "GET" || r.URL.String() != "http://127.0.0.1:8575/api/health" {
					t.Error("unexpected battery IO")
				}
				body := `{"ok":true,"canonical_call_ids":true,"runtime_profile":"mu300-openwrt","battery":` + tc.battery + `}`
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
			})}
			w := httptest.NewRecorder()
			g.ServeHTTP(w, httptest.NewRequest("GET", "/v1/health", nil))
			if w.Code != 401 || queries != 0 {
				t.Fatal("unauthenticated battery query")
			}
			w = signed(g, "/v1/health", "battery-test-nonce", key)
			var body map[string]json.RawMessage
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if w.Code != 200 || string(body["canonical_call_ids"]) != "true" || queries != 1 {
				t.Fatal("optional battery broke health")
			}
			if raw, ok := body["battery"]; ok {
				t.Fatalf("battery must not be reported any more, got %s", raw)
			}
			if signed(g, "/v1/health", "battery-test-nonce", key).Code != 401 {
				t.Fatal("battery request replay allowed")
			}
		})
	}
}

func TestBatteryFreshnessBoundaries(t *testing.T) {
	now := time.UnixMilli(1800000000000)
	for _, tc := range []struct {
		delta int64
		valid bool
	}{{-300000, false}, {-299999, true}, {60000, true}, {60001, false}} {
		raw := json.RawMessage(fmt.Sprintf(`{"percent":50,"charging":false,"observed_at_ms":%d}`, now.UnixMilli()+tc.delta))
		if (validBattery(raw, now) != nil) != tc.valid {
			t.Fatalf("freshness boundary %d", tc.delta)
		}
	}
}
