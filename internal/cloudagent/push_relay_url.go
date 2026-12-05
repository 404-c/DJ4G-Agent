package cloudagent

// App 回写的 relay_url 可能是 http://<WAN IP>:19446（私网/域名混淆、或旧版
// App 自动发现），但推送中继实际只提供 HTTPS；而 validatePushRegistration
// 只接受 https，结果就是 App 的 /api/push/register 一直 400、令牌永远存不
// 下来、短信/来电全部静默。
//
// 这里在“存配置/校验/加载配置”三处把这种地址规范成我们的公开 HTTPS 地址
// （AIRSIM_RELAY_PUBLIC_URL，端口必须一致才算同一个 relay）。地址本身由
// App 声明，我们只纠正 scheme，不改变 relay 选择。

import (
	"net/url"
	"os"
	"strings"
)

func normalizePushRelayURL(raw string) string {
	raw = strings.TrimRight(strings.TrimSpace(raw), "/")
	if raw == "" {
		return raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	if strings.EqualFold(u.Scheme, "https") {
		return raw
	}
	if !strings.EqualFold(u.Scheme, "http") {
		return raw
	}
	public := strings.TrimRight(strings.TrimSpace(os.Getenv("AIRSIM_RELAY_PUBLIC_URL")), "/")
	if public == "" {
		return raw
	}
	pu, err := url.Parse(public)
	if err != nil || !strings.EqualFold(pu.Scheme, "https") || pu.Host == "" {
		return raw
	}
	// 端口相同才认为是同一个 relay（App 可能写 WAN IP，而公开地址是域名）。
	if u.Port() == "" || u.Port() != pu.Port() {
		return raw
	}
	return public
}
