package cloudagent

import "testing"

func TestNormalizePushRelayURL(t *testing.T) {
	t.Setenv("AIRSIM_RELAY_PUBLIC_URL", "https://relay.example.test:19446")
	t.Setenv("AIRSIM_RELAY_UPSTREAM", "https://118.178.109.247")
	t.Setenv("AIRSIM_RELAY_OUR_HOSTS", "relay.example.test")
	cases := map[string]string{
		"http://203.0.113.16:19446":        "https://relay.example.test:19446",
		"http://203.0.113.16:19446/":       "https://relay.example.test:19446",
		"https://203.0.113.164:19446":      "https://relay.example.test:19446", // 旧 WAN IP + 同端口
		"https://118.178.109.247":          "https://relay.example.test:19446", // 配置的上游 ECS
		"http://118.178.109.247":           "https://relay.example.test:19446",
		"https://relay.example.test:19446": "https://relay.example.test:19446",
		"http://203.0.113.17:19446":        "https://relay.example.test:19446",
		"https://203.0.113.17:19446":       "https://relay.example.test:19446",
		"https://other-relay.example:443":  "https://other-relay.example:443",
		"http://203.0.113.16:8443":         "http://203.0.113.16:8443",
		"":                                 "",
	}
	for in, want := range cases {
		if got := normalizePushRelayURL(in); got != want {
			t.Fatalf("normalizePushRelayURL(%q) = %q, want %q", in, got, want)
		}
	}
	t.Setenv("AIRSIM_RELAY_PUBLIC_URL", "")
	if got := normalizePushRelayURL("https://118.178.109.247"); got != "https://118.178.109.247" {
		t.Fatalf("without public url must not rewrite, got %q", got)
	}
}
