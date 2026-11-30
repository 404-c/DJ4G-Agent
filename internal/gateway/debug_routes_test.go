package gateway

import "testing"

// /api/debug 与 /api/debug/clear 是 App「Verbose 日志调试」的手动读取入口，
// 必须走 VoWLAN HMAC 鉴权后转发到本机 8575；其余 debug 路径不开放。
func TestDebugRoutesAllowed(t *testing.T) {
	if !allowed("GET", "/api/debug") {
		t.Fatal("GET /api/debug should be allowed")
	}
	if !allowed("POST", "/api/debug/clear") {
		t.Fatal("POST /api/debug/clear should be allowed")
	}
	for _, tc := range []struct {
		method string
		path   string
	}{
		{"GET", "/api/debug/clear"},
		{"POST", "/api/debug"},
		{"GET", "/api/debug/end"},
		{"DELETE", "/api/debug"},
	} {
		if allowed(tc.method, tc.path) {
			t.Fatalf("%s %s must not be allowed", tc.method, tc.path)
		}
	}
}
