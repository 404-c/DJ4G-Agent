package main

// 设备身份的单一来源：网关把 agent-id 持久化在 <data>/agent-id，
// 语音/短信/Relay 必须使用同一个 ID，App 才能按来源归属消息和通话。
// 之前这里写死了作者设备的 ID，换设备会冒充别人的身份，这里改为读文件。

import (
	"crypto/rand"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
)

// localAgentID 在包初始化时解析；AIRSIM_AGENT_ID 可显式覆盖（测试/迁移用）。
var localAgentID = loadLocalAgentID()

func loadLocalAgentID() string {
	if v := strings.TrimSpace(os.Getenv("AIRSIM_AGENT_ID")); validAgentID(v) {
		return v
	}
	dir := envOr("AIRSIM_DATA_DIR", "/opt/airsim/data")
	path := filepath.Join(dir, "agent-id")
	if b, e := os.ReadFile(path); e == nil {
		if v := strings.TrimSpace(string(b)); validAgentID(v) {
			return v
		}
	}
	id := newAgentID()
	if e := os.MkdirAll(dir, 0700); e == nil {
		// O_EXCL：如果 gatewayd 同时创建过，保留已存在的那个身份。
		f, e := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if e == nil {
			_, _ = f.WriteString(id)
			_ = f.Close()
		} else if b, e := os.ReadFile(path); e == nil {
			if v := strings.TrimSpace(string(b)); validAgentID(v) {
				return v
			}
		}
	}
	return id
}

func validAgentID(v string) bool {
	return strings.HasPrefix(v, "mu300-") && len(v) > len("mu300-")
}

func newAgentID() string {
	b := make([]byte, 16)
	if _, e := rand.Read(b); e != nil {
		return "mu300-unknown"
	}
	return "mu300-" + base64.RawURLEncoding.EncodeToString(b)
}
