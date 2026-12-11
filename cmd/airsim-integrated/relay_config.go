// relay_config.go：relay 上游地址可配置。
//
// 默认仍是维护者的 ECS（https://118.178.109.247）。更换自建 relay 时二选一：
//  1. 环境变量 AIRSIM_RELAY_UPSTREAM=https://your.relay
//  2. 文件 /opt/airsim/data/relay-upstream（一行地址，支持 # 注释）
//
// 不需要重新编译；命令通道、call-state、媒体桥会一起切换。
package main

import (
	"encoding/json"
	"net"
	"net/url"
	"os"
	"strings"
)

const (
	relayConfigPath    = "/opt/airsim/data/relay-upstream"
	defaultRelayOrigin = "https://118.178.109.247"
)

func relayBaseURL() string {
	if v := strings.TrimSpace(os.Getenv("AIRSIM_RELAY_UPSTREAM")); v != "" {
		return strings.TrimRight(v, "/")
	}
	if raw, err := os.ReadFile(relayConfigPath); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			return strings.TrimRight(line, "/")
		}
	}
	return defaultRelayOrigin
}

// relayWSBaseURL 把 http(s) 地址转换成 ws(s)（媒体桥/命令 WS 用）。
func relayWSBaseURL() string {
	base := relayBaseURL()
	if strings.HasPrefix(base, "https://") {
		return "wss://" + strings.TrimPrefix(base, "https://")
	}
	if strings.HasPrefix(base, "http://") {
		return "ws://" + strings.TrimPrefix(base, "http://")
	}
	return base
}

// pushRelayURL 读取 push.json 里 App 实际选择的 relay 地址。
func pushRelayURL() string {
	raw, err := os.ReadFile("/opt/airsim/data/push.json")
	if err != nil {
		return ""
	}
	var v struct {
		RelayURL string `json:"relay_url"`
	}
	if json.Unmarshal(raw, &v) != nil {
		return ""
	}
	value := strings.TrimRight(strings.TrimSpace(v.RelayURL), "/")
	u, err := url.Parse(value)
	if err != nil || u.Host == "" {
		return ""
	}
	// App 在宽带重拨后会把 relay_url 写成 http://<WAN IP>:19446，或写回我们的
	// 公网域名；这两种都跟随「本机配置的上游 relay」，不能直接拿来当命令通道，
	// 否则 PPPoE 换 IP 后 WS/轮询会一直打旧地址。只有用户显式配置的第三方
	// relay（非 IP、非我们域名）才跟随 App。
	if net.ParseIP(u.Hostname()) != nil || strings.HasSuffix(strings.ToLower(u.Hostname()), ".local") {
		return ""
	}
	if relayIsOurPublicURL(value) {
		return ""
	}
	return value
}

// relayIsOurPublicURL 判断 App 侧回写的 relay 是否就是我们自己的转发层。
// 域名通过 AIRSIM_RELAY_OUR_HOSTS（逗号分隔）配置，默认 airsim.example.com。
func relayIsOurPublicURL(p string) bool {
	hosts := strings.TrimSpace(os.Getenv("AIRSIM_RELAY_OUR_HOSTS"))
	if hosts == "" {
		hosts = "airsim.example.com"
	}
	for _, h := range strings.Split(hosts, ",") {
		if h = strings.TrimSpace(h); h != "" && strings.Contains(p, h) {
			return true
		}
	}
	return false
}

// deviceRelayBaseURL 决定设备侧实际连的 relay：
//   - App 在设置里选了自定义 relay（不是我们的 airsim.example.com 转发层）→ 跟随 App 的选择，
//     这与原版 agent 的行为一致：改 App 的 Relay 地址即可整体切换；
//   - 否则使用本机配置/默认地址（我们的转发层负责注入信号/电量/SIM）。
func deviceRelayBaseURL() string {
	if p := pushRelayURL(); p != "" && !relayIsOurPublicURL(p) {
		return p
	}
	return relayBaseURL()
}

func deviceRelayWSBaseURL() string {
	base := deviceRelayBaseURL()
	if strings.HasPrefix(base, "https://") {
		return "wss://" + strings.TrimPrefix(base, "https://")
	}
	if strings.HasPrefix(base, "http://") {
		return "ws://" + strings.TrimPrefix(base, "http://")
	}
	return base
}
