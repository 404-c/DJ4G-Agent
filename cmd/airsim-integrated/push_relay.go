package main

// 推送用的 relay 基地址：push.json 的 relay_url 可能被 App 在宽带重拨后
// 改写成 http://<WAN IP>:19446，而该端口只接受 TLS；明文 POST 会被 relay
// 以 400 "Client sent an HTTP request to an HTTPS server" 拒绝，短信/来电
// 推送就整体静默。这里在真正发推送前再兜底一次：
//   - 已经是 https 原样使用；
//   - IP:19446 优先换成我们的公网域名（AIRSIM_RELAY_OUR_HOSTS）；
//   - 否则回落到 AIRSIM_RELAY_PUBLIC_URL（必须是 https）。

import (
	"net/url"
	"os"
	"strings"
)

func pushRelayBase(relayURL string) string {
	base := strings.TrimRight(strings.TrimSpace(relayURL), "/")
	if strings.HasPrefix(base, "https://") {
		return base
	}
	if u, err := url.Parse(base); err == nil && u.Port() == "19446" {
		for _, raw := range strings.Split(os.Getenv("AIRSIM_RELAY_OUR_HOSTS"), ",") {
			if host := strings.TrimSpace(raw); host != "" {
				return "https://" + host + ":19446"
			}
		}
	}
	public := strings.TrimRight(strings.TrimSpace(os.Getenv("AIRSIM_RELAY_PUBLIC_URL")), "/")
	if strings.HasPrefix(public, "https://") {
		return public
	}
	return "https://118.178.109.247"
}
