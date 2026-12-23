package main

// relay 地址 scheme 自愈。
//
// App 回写的 relay_url 可能是 http://<公网 IP>:19446，但本机 relay 转发层
// （以及维护者 ECS）实际只监听 HTTPS；直接按 http 请求/升级会得到
//   400 "Client sent an HTTP request to an HTTPS server"
// 或 gorilla 的 "bad handshake"，导致命令 WS 和 HTTP 兜底轮询同时失效。
// 这里在第一次命中上述特征时把 origin 升级为 https，并给 IP 形式的目标
// 补上证书 SNI（AIRSIM_RELAY_OUR_HOSTS 里的域名），本进程内生效。

import (
	"crypto/tls"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

var (
	relayOriginMu    sync.Mutex
	relayUpgradedURL string // 自愈后的 base，例如 https://203.0.113.16:19446
)

func effectiveRelayBase() string {
	base := deviceRelayBaseURL()
	relayOriginMu.Lock()
	up := relayUpgradedURL
	if up != "" && !sameURLHost(up, base) {
		// push.json/App 在宽带重拨后改了 relay，旧的自愈地址作废。
		up = ""
		relayUpgradedURL = ""
	}
	relayOriginMu.Unlock()
	if up != "" {
		return up
	}
	return base
}

func sameURLHost(a, b string) bool {
	ua, ea := url.Parse(a)
	ub, eb := url.Parse(b)
	return ea == nil && eb == nil && strings.EqualFold(ua.Host, ub.Host)
}

func effectiveRelayWSBase() string {
	base := effectiveRelayBase()
	if strings.HasPrefix(base, "https://") {
		return "wss://" + strings.TrimPrefix(base, "https://")
	}
	if strings.HasPrefix(base, "http://") {
		return "ws://" + strings.TrimPrefix(base, "http://")
	}
	return base
}

// upgradeRelaySchemeToHTTPS 把 http:// base 换成 https://；已经 https 返回 false。
func upgradeRelaySchemeToHTTPS() bool {
	base := effectiveRelayBase()
	u, err := url.Parse(base)
	if err != nil || u.Scheme == "https" {
		return false
	}
	u.Scheme = "https"
	next := strings.TrimRight(u.String(), "/")
	relayOriginMu.Lock()
	relayUpgradedURL = next
	relayOriginMu.Unlock()
	return true
}

// relayTLSName 给 TLS 证书选 SNI：域名直接用；IP 用我们自己的公网域名
// （AIRSIM_RELAY_OUR_HOSTS 第一项），否则留空交给默认校验。
func relayTLSName(base string) string {
	u, err := url.Parse(base)
	if err != nil {
		return ""
	}
	host := u.Hostname()
	if host == "" || net.ParseIP(host) != nil {
		// IP 形式的目标（如维护者 relay 118.178.109.247）按 IP 证书校验，
		// 不能拿我们的域名去覆盖 SNI，否则会把正常的上游 TLS 校验搞坏。
		return ""
	}
	return host
}

func relayTLSConfig() *tls.Config {
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	if name := relayTLSName(effectiveRelayBase()); name != "" {
		cfg.ServerName = name
	}
	return cfg
}

// relayHTTPClient 用于访问 relay 的 HTTP 兜底接口（TLS 配置按当前自愈后的 base）。
func relayHTTPClient(timeout time.Duration) *http.Client {
	tr := &http.Transport{
		Proxy:               nil,
		ForceAttemptHTTP2:   true,
		MaxIdleConns:        8,
		IdleConnTimeout:     60 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
		TLSClientConfig:     relayTLSConfig(),
	}
	return &http.Client{Transport: tr, Timeout: timeout, CheckRedirect: noRelayRedirect}
}

// isHTTPServerMismatch 判断响应是不是“把 HTTP 打到了 HTTPS 端口”。
func isHTTPServerMismatch(status int, body string) bool {
	if status != http.StatusBadRequest && status != http.StatusUpgradeRequired {
		return false
	}
	lower := strings.ToLower(body)
	return strings.Contains(lower, "https server") || strings.Contains(lower, "https://")
}
