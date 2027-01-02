package gatewayd

import (
	"context"
	"net/http"
	"testing"
)

func TestR66RegistrationUnavailableIsDistinct(t *testing.T) {
	for _, tc := range []struct {
		status     int
		body, want string
	}{
		{504, `{}`, "语音接口超时，注册状态未知"},
		{503, `{"error":"sim_status_unavailable"}`, "语音接口未返回注册状态"},
		{200, `{}`, "注册状态未知"},
		{200, `{"reg_status_text":"注册被拒","iccid":"private"}`, "注册被拒"},
		{200, `{"reg_status_text":"已注册"}`, "已注册"},
	} {
		d := daemon{client: &http.Client{Transport: callTransport(func(*http.Request) (*http.Response, error) { return callResponse(tc.status, tc.body), nil })}}
		got := d.agentGet(context.Background(), "/api/status")
		if got["reg_status_text"] != tc.want || got["iccid"] != nil {
			t.Fatal(got)
		}
	}
}
