package main

// 给 cloudagent 心跳提供真实 SIM/信号快照。
// integrated 部署里 cloudagent 没有自己的 AT/Telecom，若不注入，发到 relay 的
// 心跳会一直是 cellular=unregistered 且没有 sim_slots，App 的 Cloud Self-Test
// 「云端 SIM 确认」就会失败。这里每 20 秒从本机 voice API 取一次并原子落盘，
// cloudagent 发心跳前读取合并。

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

type simHeartbeatFile struct {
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

func fetchJSON(url string, out any) bool {
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get(url)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return json.NewDecoder(resp.Body).Decode(out) == nil
}

func buildSIMHeartbeat() (*simHeartbeatFile, bool) {
	var st struct {
		OK              bool   `json:"ok"`
		CellularState   string `json:"cellular_state"`
		PhoneNumber     string `json:"phone_number"`
		Operator        string `json:"operator"`
		ATOK            bool   `json:"at_ok"`
		SignalLevel     *int   `json:"signal_level"`
		SignalDBM       *int   `json:"signal_dbm"`
		ObservedAtMS    int64  `json:"signal_observed_at_ms"`
		DefaultVoiceSIM string `json:"default_voice_sim"`
	}
	if !fetchJSON("http://127.0.0.1:8575/api/status", &st) {
		return nil, false
	}
	var sig struct {
		Level        int   `json:"level"`
		DBM          int   `json:"dbm"`
		ObservedAtMS int64 `json:"observed_at_ms"`
	}
	haveSignal := fetchJSON("http://127.0.0.1:8575/api/sim/signal", &sig) && sig.ObservedAtMS > 0
	hb := &simHeartbeatFile{
		PhoneNumber: st.PhoneNumber,
		UpdatedAt:   time.Now().UTC(),
	}
	if st.CellularState != "" {
		hb.CellularState = st.CellularState
	}
	switch hb.CellularState {
	case "registered":
		hb.CellularRegistration = "已注册"
	case "searching":
		hb.CellularRegistration = "搜索中"
	case "denied":
		hb.CellularRegistration = "被拒绝"
	default:
		if hb.CellularState != "" {
			hb.CellularRegistration = "未注册"
		}
	}
	if haveSignal {
		level := sig.Level
		if level > 4 {
			level = 4
		}
		if level < 0 {
			level = 0
		}
		dbm := sig.DBM
		hb.SignalDBM = &dbm
		hb.SignalObservedAtMS = sig.ObservedAtMS
		hb.SimSlots = []map[string]any{{
			"id": "sim1", "label": "SIM 1", "number": st.PhoneNumber,
			"default": true, "slot_index": 0,
			"is_default_voice": true, "is_default_sms": true,
			"carrier_name": st.Operator,
			"signal":       map[string]any{"level": level, "observed_at_ms": sig.ObservedAtMS},
		}}
	} else if st.PhoneNumber != "" {
		hb.SimSlots = []map[string]any{{
			"id": "sim1", "label": "SIM 1", "number": st.PhoneNumber,
			"default": true, "slot_index": 0,
			"is_default_voice": true, "is_default_sms": true,
			"carrier_name": st.Operator,
		}}
	}
	return hb, hb.CellularState != "" || len(hb.SimSlots) > 0
}

func writeSIMHeartbeat(hb *simHeartbeatFile) error {
	dir := heartbeatDataDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	data, err := json.Marshal(hb)
	if err != nil {
		return err
	}
	tmp := filepath.Join(dir, ".sim-heartbeat.tmp")
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(dir, "sim-heartbeat.json"))
}

func runSIMHeartbeatPublisher() {
	log.Printf("sim heartbeat: publisher started (dir=%s)", heartbeatDataDir())
	lastState := ""
	first := true
	lastFailLog := time.Time{}
	publish := func() {
		hb, ok := buildSIMHeartbeat()
		if !ok {
			if time.Since(lastFailLog) > 2*time.Minute {
				log.Printf("sim heartbeat: voice API unavailable, retrying")
				lastFailLog = time.Now()
			}
			return
		}
		if err := writeSIMHeartbeat(hb); err != nil {
			log.Printf("sim heartbeat: write: %v", err)
			return
		}
		state := fmt.Sprintf("%s/%d", hb.CellularState, len(hb.SimSlots))
		if first || state != lastState {
			log.Printf("sim heartbeat: state=%s slots=%d phone=%v", hb.CellularState, len(hb.SimSlots), hb.PhoneNumber != "")
			first = false
			lastState = state
		}
	}
	publish()
	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()
	for range ticker.C {
		publish()
	}
}
