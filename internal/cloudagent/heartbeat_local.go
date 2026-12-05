package cloudagent

// integrated 部署里 cloudagent 没有自己的 AT/Telecom，心跳里的蜂窝状态和
// SIM 列表天然是空的；而 relay 的「云端 SIM 确认」依赖心跳里带 sim_slots。
// 主进程每 20 秒把真实 SIM/信号写入 <data>/sim-heartbeat.json，这里在发心跳
// 前合并进去（文件不存在/过期时完全不影响原有行为）。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"time"
)

type localHeartbeat struct {
	PhoneNumber          string           `json:"phone_number"`
	CellularState        string           `json:"cellular_state"`
	CellularRegistration string           `json:"cellular_registration"`
	SignalDBM            *int             `json:"signal_dbm"`
	SignalObservedAtMS   int64            `json:"signal_observed_at_ms"`
	SimSlots             []map[string]any `json:"sim_slots"`
	UpdatedAt            time.Time        `json:"updated_at"`
}

func heartbeatDataDir() string {
	if dir := os.Getenv("AIRSIM_DATA_DIR"); dir != "" {
		return dir
	}
	return "/opt/airsim/data"
}

func applyLocalHeartbeat(dataDir string, event *agentHeartbeatEvent) {
	if event == nil {
		return
	}
	raw, err := os.ReadFile(filepath.Join(dataDir, "sim-heartbeat.json"))
	if err != nil || len(raw) > 65536 {
		return
	}
	var hb localHeartbeat
	if json.Unmarshal(raw, &hb) != nil {
		return
	}
	if hb.UpdatedAt.IsZero() || time.Since(hb.UpdatedAt) > 2*time.Minute {
		return
	}
	if hb.PhoneNumber != "" {
		event.PhoneNumber = hb.PhoneNumber
	}
	switch hb.CellularState {
	case "registered", "searching", "denied", "unregistered":
		event.CellularState = hb.CellularState
	}
	if hb.CellularRegistration != "" {
		event.CellularRegistration = hb.CellularRegistration
	}
	if hb.SignalDBM != nil {
		dbm := *hb.SignalDBM
		event.SignalDBM = &dbm
	}
	if hb.SignalObservedAtMS > 0 {
		event.SignalObservedAtMS = hb.SignalObservedAtMS
	}
	if len(hb.SimSlots) > 0 {
		event.SimSlots = hb.SimSlots
		event.ATOK = true
	}
}
