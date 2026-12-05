package cloudagent

// 统一把 App 回写的 relay 地址规范到我们的公开转发层（AIRSIM_RELAY_PUBLIC_URL）。
//
// 背景：
//   - App 可能写 http://<WAN IP>:19446，而 19446/上游只监听 HTTPS；
//   - App 也可能直接写维护者 ECS（https://118.178.109.247），这样心跳会绕过
//     本机 relay-shim；shim 里负责给心跳注入 sim_slots/cellular_state/signal，
//     绕过之后 relay 就认为“蜂窝 unregistered / 无 SIM 列表”，App 的
//     Cloud Self-Test「云端 SIM 确认」会失败。
//
// 因此：同一 relay 的 http/HTTPS-IP/配置上游地址统一换成公开的 HTTPS 域名；
// 其它自建 relay 原样保留。

import (
	"net"
	"net/url"
	"os"
	"strings"
)

const relayUpstreamFile = "/opt/airsim/data/relay-upstream"

func publicRelayURL() string {
	return strings.TrimRight(strings.TrimSpace(os.Getenv("AIRSIM_RELAY_PUBLIC_URL")), "/")
}

func configuredUpstreamHost() string {
	candidates := []string{strings.TrimSpace(os.Getenv("AIRSIM_RELAY_UPSTREAM"))}
	if raw, err := os.ReadFile(relayUpstreamFile); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			candidates = append(candidates, line)
			break
		}
	}
	for _, raw := range candidates {
		if raw == "" {
			continue
		}
		if u, err := url.Parse(raw); err == nil && u.Hostname() != "" {
			return u.Hostname()
		}
	}
	return ""
}

func normalizePushRelayURL(raw string) string {
	raw = strings.TrimRight(strings.TrimSpace(raw), "/")
	if raw == "" {
		return raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil {
		return raw
	}
	public := publicRelayURL()
	if public == "" {
		return raw
	}
	pu, err := url.Parse(public)
	if err != nil || !strings.EqualFold(pu.Scheme, "https") || pu.Host == "" {
		return raw
	}
	if strings.EqualFold(u.Host, pu.Host) {
		return public
	}
	upstream := configuredUpstreamHost()
	ip := net.ParseIP(u.Hostname()) != nil
	samePort := u.Port() != "" && u.Port() == pu.Port()

	switch {
	case strings.EqualFold(u.Scheme, "https"):
		// 直连 IP：旧 WAN IP:19446 或配置的上游 ECS；证书都不含 IP SAN，
		// 且需要经过本机 shim 注入 SIM/信号数据。
		if ip && (samePort || (upstream != "" && strings.EqualFold(u.Hostname(), upstream))) {
			return public
		}
	case strings.EqualFold(u.Scheme, "http"):
		if samePort || (upstream != "" && strings.EqualFold(u.Hostname(), upstream)) {
			return public
		}
	}
	return raw
}
