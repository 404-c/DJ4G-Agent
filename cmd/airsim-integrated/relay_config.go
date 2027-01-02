// relay_config.go：relay 上游地址可配置。
//
// 自建转发层仅使用明确指定的上游，配置缺失或异常时停用。配置二选一：
//  1. 环境变量 AIRSIM_RELAY_UPSTREAM=https://your.relay
//  2. 文件 /opt/airsim/data/relay-upstream（一行地址，支持 # 注释）
//
// 不需要重新编译；命令通道、call-state、媒体桥会一起切换。
package main

import (
	"encoding/json"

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
		return secureBase(v)
	}
	if raw, err := os.ReadFile(relayConfigPath); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			return secureBase(line)
		}
	}
	return ""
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
func boundRelay(id, secret string) string {
	if id == "" || secret == "" || relayLocalModeBlocked() {
		return ""
	}
	raw, err := os.ReadFile(pushRegistrationPath)
	if err != nil {
		return ""
	}
	return relayForRegistration(raw, id, secret)
}

func relayForRegistration(raw []byte, id, secret string) string {
	var r struct {
		smsPushRegistration
		Enabled *bool `json:"cloud_enabled"`
		Local   bool  `json:"local_mode"`
	}
	if json.Unmarshal(raw, &r) != nil || r.Local || r.Enabled != nil && !*r.Enabled || r.DeviceID != id || r.DeviceSecret != secret {
		return ""
	}
	return registrationBase(r.smsPushRegistration)
}

func registrationBase(r smsPushRegistration) string {
	if r.RelayMode == "private_v1" {
		return secureBase(r.RelayURL)
	}
	if r.RelayMode != "" {
		return ""
	}
	base := pushRelayBase(r.RelayURL)
	if base != "" && relayIsOurPublicURL(base) {
		return relayBaseURL()
	}
	return base
}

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
	return pushRelayBase(v.RelayURL)
}

// Compare exact hosts. A similar domain, URL path or userinfo is not our proxy.
func relayIsOurPublicURL(p string) bool {
	u, err := url.Parse(p)
	if err != nil || u.Hostname() == "" || u.User != nil {
		return false
	}
	if public := secureBase(os.Getenv("AIRSIM_RELAY_PUBLIC_URL")); public != "" {
		if v, _ := url.Parse(public); strings.EqualFold(v.Host, u.Host) {
			return true
		}
	}
	if u.Port() != "19446" {
		return false
	}
	for _, h := range strings.Split(os.Getenv("AIRSIM_RELAY_OUR_HOSTS"), ",") {
		if strings.EqualFold(strings.TrimSpace(h), u.Hostname()) {
			return true
		}
	}
	return false
}

func deviceRelayBaseURL() string {
	raw, err := os.ReadFile(pushRegistrationPath)
	var r smsPushRegistration
	if err != nil || json.Unmarshal(raw, &r) != nil {
		return ""
	}
	return registrationBase(r)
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
