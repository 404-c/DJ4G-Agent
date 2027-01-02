package cloudagent

// integrated 部署里 cloudagent 没有自己的 AT/Telecom，心跳里的蜂窝状态和
// SIM 列表天然是空的；而 relay 的「云端 SIM 确认」依赖心跳里带 sim_slots。
// 主进程每 20 秒把真实 SIM/信号写入 <data>/sim-heartbeat.json，这里在发心跳
// 前合并进去（文件不存在/过期时完全不影响原有行为）。

import (
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"airsim.local/dj4g/internal/deviceprofile"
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
	if age := time.Since(hb.UpdatedAt); hb.UpdatedAt.IsZero() || age < 0 || age > 2*time.Minute {
		return
	}
	event.PhoneNumber = hb.PhoneNumber
	event.AgentKind = "standalone"
	event.DeviceName = deviceprofile.Name
	event.Manufacturer = deviceprofile.Manufacturer
	event.Model = deviceprofile.Model
	event.SimSlots = hb.SimSlots
	switch hb.CellularState {
	case "registered", "searching", "denied", "unregistered":
		event.CellularState = hb.CellularState
	}
	if hb.CellularRegistration != "" {
		event.CellularRegistration = hb.CellularRegistration
	}
	// A freshly written heartbeat may still carry an older radio sample.
	event.SignalDBM = nil
	event.SignalObservedAtMS = 0
	age := time.Now().UnixMilli() - hb.SignalObservedAtMS
	if len(hb.SimSlots) == 1 && hb.SignalDBM != nil && age >= 0 && age <= 60000 {
		event.SignalDBM = hb.SignalDBM
		event.SignalObservedAtMS = hb.SignalObservedAtMS
	} else {
		for _, slot := range hb.SimSlots {
			delete(slot, "signal")
		}
	}
	if len(hb.SimSlots) > 0 {
		event.ATOK = true
	}
	// 状态变化时打一行，便于确认 relay 心跳确实带上了 SIM 列表（不刷屏）。
	mark := event.CellularState + "/" + itoa(len(event.SimSlots))
	localMergeMu.Lock()
	changed := mark != localMergeLast
	localMergeLast = mark
	localMergeMu.Unlock()
	if changed {
		log.Printf("heartbeat: local SIM applied state=%s slots=%d", event.CellularState, len(event.SimSlots))
	}
}

var (
	localMergeMu   sync.Mutex
	localMergeLast string
)

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	buf := [4]byte{}
	pos := len(buf)
	for n > 0 {
		pos--
		buf[pos] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[pos:])
}
