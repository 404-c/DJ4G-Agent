package main

// Only repair the explicitly configured legacy WAN shim. Never rewrite
// an unrelated self-hosted HTTPS address or invent a default destination.
import (
	"encoding/json"
	"log"

	"os"
	"path/filepath"
	"strings"
	"time"
)

func shouldRewriteRelay(raw string) bool {
	target := legacyShim(raw)
	return target != "" && target != strings.TrimRight(strings.TrimSpace(raw), "/")
}

// normalizePushRelayFile 检查并原地修正 push.json，返回是否修改。
func normalizePushRelayFile(path string) (bool, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	var doc map[string]any
	if json.Unmarshal(raw, &doc) != nil {
		return false, nil
	}
	if doc["relay_mode"] == "private_v1" {
		return false, nil
	}
	cur, _ := doc["relay_url"].(string)
	if !shouldRewriteRelay(cur) {
		return false, nil
	}
	target := legacyShim(cur)
	if target == "" || target == strings.TrimRight(cur, "/") {
		return false, nil
	}
	doc["relay_url"] = target
	out, err := json.Marshal(doc)
	if err != nil {
		return false, err
	}
	tmp := filepath.Join(filepath.Dir(path), ".push.json.tmp")
	if err := os.WriteFile(tmp, out, 0o600); err != nil {
		return false, err
	}
	if err := os.Rename(tmp, path); err != nil {
		return false, err
	}
	log.Print("push guard: restored configured HTTPS endpoint")
	return true, nil
}

func runPushRelayGuard() {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for range ticker.C {
		if _, err := normalizePushRelayFile(pushRegistrationPath); err != nil && !os.IsNotExist(err) {
			log.Printf("push guard: %v", err)
		}
	}
}
