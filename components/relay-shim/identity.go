package main

// 历史拆分版的设备身份：优先 AIRSIM_AGENT_ID，其次 <AIRSIM_DATA_DIR>/agent-id
// （与集成版网关一致），都没有时用中性占位，避免把某台设备的 ID 写死在源码里。
import (
	"os"
	"path/filepath"
	"strings"
)

func componentAgentID() string {
	if v := strings.TrimSpace(os.Getenv("AIRSIM_AGENT_ID")); v != "" {
		return v
	}
	dir := strings.TrimSpace(os.Getenv("AIRSIM_DATA_DIR"))
	if dir == "" {
		dir = "/opt/airsim/data"
	}
	if b, err := os.ReadFile(filepath.Join(dir, "agent-id")); err == nil {
		if v := strings.TrimSpace(string(b)); v != "" {
			return v
		}
	}
	return "mu300-unknown"
}
