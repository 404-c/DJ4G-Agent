package cloudagent

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestApplyLocalHeartbeat(t *testing.T) {
	dir := t.TempDir()
	dbm := -51
	hb := localHeartbeat{
		PhoneNumber: "+8613800000000", CellularState: "registered",
		CellularRegistration: "已注册", SignalDBM: &dbm, SignalObservedAtMS: time.Now().UnixMilli(),
		SimSlots:  []map[string]any{{"id": "sim1", "number": "+8613800000000"}},
		UpdatedAt: time.Now().UTC(),
	}
	data, _ := json.Marshal(hb)
	if err := os.WriteFile(filepath.Join(dir, "sim-heartbeat.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	event := agentHeartbeatEvent{CellularState: "unregistered"}
	applyLocalHeartbeat(dir, &event)
	if event.PhoneNumber != hb.PhoneNumber || event.CellularState != "registered" || len(event.SimSlots) != 1 || event.SignalDBM == nil || *event.SignalDBM != dbm {
		t.Fatalf("unexpected event after merge: %+v", event)
	}
	hb.SignalObservedAtMS = time.Now().Add(-61 * time.Second).UnixMilli()
	hb.SimSlots[0]["signal"] = map[string]any{"level": 4, "observed_at_ms": hb.SignalObservedAtMS}
	data, _ = json.Marshal(hb)
	if err := os.WriteFile(filepath.Join(dir, "sim-heartbeat.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	applyLocalHeartbeat(dir, &event)
	if event.SignalDBM != nil || event.SignalObservedAtMS != 0 || event.SimSlots[0]["signal"] != nil {
		t.Fatal("expired sample")
	}
	// 过期快照不能覆盖真实状态。
	hb.UpdatedAt = time.Now().Add(-10 * time.Minute)
	data, _ = json.Marshal(hb)
	_ = os.WriteFile(filepath.Join(dir, "sim-heartbeat.json"), data, 0o600)
	stale := agentHeartbeatEvent{CellularState: "unregistered"}
	applyLocalHeartbeat(dir, &stale)
	if stale.CellularState != "unregistered" || len(stale.SimSlots) != 0 {
		t.Fatalf("stale snapshot must be ignored: %+v", stale)
	}
}
