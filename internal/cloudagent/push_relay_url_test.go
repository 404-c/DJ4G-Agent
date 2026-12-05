package cloudagent

import "testing"

func TestNormalizePushRelayURL(t *testing.T) {
	t.Setenv("AIRSIM_RELAY_PUBLIC_URL", "https://relay.example.test:19446")
	cases := map[string]string{
		"http://203.0.113.16:19446":        "https://relay.example.test:19446",
		"http://203.0.113.16:19446/":       "https://relay.example.test:19446",
		"https://relay.example.test:19446": "https://relay.example.test:19446",
		"http://203.0.113.16:8443":         "http://203.0.113.16:8443", // 端口不同不猜
		"http://relay.example.com":         "http://relay.example.com", // 无端口不猜
		"":                                 "",
	}
	for in, want := range cases {
		if got := normalizePushRelayURL(in); got != want {
			t.Fatalf("normalizePushRelayURL(%q) = %q, want %q", in, got, want)
		}
	}
	t.Setenv("AIRSIM_RELAY_PUBLIC_URL", "")
	if got := normalizePushRelayURL("http://203.0.113.16:19446"); got != "http://203.0.113.16:19446" {
		t.Fatalf("without public url must not rewrite, got %q", got)
	}
}
