package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestShouldRewriteRelay(t *testing.T) {
	t.Setenv("AIRSIM_RELAY_OUR_HOSTS", "relay.example.test")
	cases := map[string]bool{
		"https://relay.example.test:19446": false,
		"https://118.178.109.247":          false, // 上游 ECS 保留
		"http://175.30.216.121:19446":      true,
		"https://175.30.216.121:19446":     true,
		"https://other.example.com":        false,
		"":                                 false,
	}
	for in, want := range cases {
		if got := shouldRewriteRelay(in); got != want {
			t.Fatalf("shouldRewriteRelay(%q)=%v want %v", in, got, want)
		}
	}
}

func TestNormalizePushRelayFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "push.json")
	t.Setenv("AIRSIM_RELAY_OUR_HOSTS", "relay.example.test")
	if err := os.WriteFile(path, []byte(`{"relay_url":"http://175.30.216.121:19446","cloud_enabled":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	changed, err := normalizePushRelayFile(path)
	if err != nil || !changed {
		t.Fatalf("changed=%v err=%v", changed, err)
	}
	raw, _ := os.ReadFile(path)
	var doc map[string]any
	_ = json.Unmarshal(raw, &doc)
	if doc["relay_url"] != "https://relay.example.test:19446" || doc["cloud_enabled"] != true {
		t.Fatalf("unexpected doc: %s", raw)
	}
	if changed, _ := normalizePushRelayFile(path); changed {
		t.Fatal("second pass should be stable")
	}
}
