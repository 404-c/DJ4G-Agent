package main

import "testing"

func TestPushRelayBase(t *testing.T) {
	t.Setenv("AIRSIM_RELAY_PUBLIC_URL", "https://118.178.109.247")
	t.Setenv("AIRSIM_RELAY_OUR_HOSTS", "xocen.cc.cd")
	cases := map[string]string{
		"https://118.178.109.247":     "https://118.178.109.247",
		"http://175.30.219.182:19446": "https://xocen.cc.cd:19446",
		"http://175.30.218.5:19446/":  "https://xocen.cc.cd:19446",
		"http://relay.example.com":    "https://118.178.109.247",
		"https://xocen.cc.cd:19446/":  "https://xocen.cc.cd:19446",
	}
	for in, want := range cases {
		if got := pushRelayBase(in); got != want {
			t.Fatalf("pushRelayBase(%q) = %q, want %q", in, got, want)
		}
	}
	t.Setenv("AIRSIM_RELAY_PUBLIC_URL", "")
	if got := pushRelayBase("http://1.2.3.4:8080"); got != "https://118.178.109.247" {
		t.Fatalf("empty public fallback = %q", got)
	}
}
