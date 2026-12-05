package main

import "testing"

func TestRelayTLSName(t *testing.T) {
	t.Setenv("AIRSIM_RELAY_OUR_HOSTS", "relay.example.test")
	if got := relayTLSName("https://relay.example.test:19446"); got != "relay.example.test" {
		t.Fatalf("domain SNI = %q", got)
	}
	// IP 目标不能覆盖 SNI（维护者 ECS 是 IP 证书）。
	if got := relayTLSName("https://118.178.109.247"); got != "" {
		t.Fatalf("IP target must not override SNI, got %q", got)
	}
}

func TestIsHTTPServerMismatch(t *testing.T) {
	if !isHTTPServerMismatch(400, "Client sent an HTTP request to an HTTPS server.") {
		t.Fatal("expected mismatch detection")
	}
	if isHTTPServerMismatch(200, "") || isHTTPServerMismatch(400, "bad request") {
		t.Fatal("unexpected mismatch detection")
	}
}
