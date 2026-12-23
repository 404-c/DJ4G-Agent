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

// ourShimRelayURL 把「IP:端口」形式的 relay 换成我们自己的公网域名地址。
// App 在局域网自动发现时经常回写 http://<WAN IP>:19446，而 19446 只提供
// HTTPS（证书是 AIRSIM_RELAY_OUR_HOSTS 里的域名）；不换域名会导致短信推送
// 持续 400/证书错误，而 App 下次启动还会再写回来。
func ourShimRelayURL(port string) string {
	if port != "19446" {
		return ""
	}
	for _, raw := range strings.Split(os.Getenv("AIRSIM_RELAY_OUR_HOSTS"), ",") {
		host := strings.TrimSpace(raw)
		if host != "" {
			return "https://" + host + ":" + port
		}
	}
	return ""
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
		if ip && (samePort || (upstream != "" && strings.EqualFold(u.Hostname(), upstream))) {
			if shim := ourShimRelayURL(u.Port()); shim != "" {
				return shim
			}
			return public
		}
	case strings.EqualFold(u.Scheme, "http"):
		if (ip && samePort) || (upstream != "" && strings.EqualFold(u.Hostname(), upstream)) {
			return public
		}
		if ip {
			if shim := ourShimRelayURL(u.Port()); shim != "" {
				return shim
			}
		}
	}
	return raw
}
