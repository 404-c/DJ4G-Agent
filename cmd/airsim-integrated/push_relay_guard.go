package main

// push.json relay_url 守护：App/旧 shim 在宽带重拨后会把 relay 写成
// http://<WAN IP>:19446；虽然后续命令通道和推送都有兜底，但磁盘配置会一直
// 是错的、日志也会反复出现旧地址。这里每 30 秒检查一次，发现是 IP/明文/
// 自己域名以外的异常写法就改回稳定公网 HTTPS 地址（保留其它字段）。
//
// 稳定地址优先 AIRSIM_RELAY_OUR_HOSTS:19446，其次 AIRSIM_RELAY_PUBLIC_URL。

import (
	"encoding/json"
	"log"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// stablePushRelayURL 返回应该写进 push.json 的稳定 relay 地址。
func stablePushRelayURL() string {
	for _, raw := range strings.Split(os.Getenv("AIRSIM_RELAY_OUR_HOSTS"), ",") {
		if host := strings.TrimSpace(raw); host != "" {
			return "https://" + host + ":19446"
		}
	}
	public := strings.TrimRight(strings.TrimSpace(os.Getenv("AIRSIM_RELAY_PUBLIC_URL")), "/")
	if strings.HasPrefix(public, "https://") {
		return public
	}
	return strings.TrimRight(relayBaseURL(), "/")
}

// shouldRewriteRelay 判断 push.json 当前地址是否是我们不想保留的写法。
func shouldRewriteRelay(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return false
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return true
	}
	if net.ParseIP(u.Hostname()) != nil {
		// 上游 relay 本身就是 https://118.178.109.247（有 IP 证书），保留；
		// 其余 IP 地址（旧 WAN IP/本地 shim）需要换成公网域名。
		if up, err := url.Parse(relayBaseURL()); err == nil && strings.EqualFold(up.Hostname(), u.Hostname()) {
			return false
		}
		return true
	}
	if u.Port() == "19446" && !relayIsOurPublicURL(raw) {
		return true
	}
	return false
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
	cur, _ := doc["relay_url"].(string)
	if !shouldRewriteRelay(cur) {
		return false, nil
	}
	target := stablePushRelayURL()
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
	log.Printf("push guard: relay_url %q -> %q", cur, target)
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
