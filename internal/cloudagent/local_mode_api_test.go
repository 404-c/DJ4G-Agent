package cloudagent

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readLocalModeRecord(t *testing.T, dataDir string) localModeRecord {
	t.Helper()
	record, err := (localModeStore{path: filepath.Join(dataDir, localModePolicyFileName)}).read()
	if err != nil {
		t.Fatalf("cloudagent 严格校验读取本地模式记录失败: %v", err)
	}
	return record
}

func TestSetLocalModeBlockedRoundTrip(t *testing.T) {
	dataDir := t.TempDir()
	if LocalModeBlocked(dataDir) {
		t.Fatal("空数据目录不应报告 blocked")
	}
	if err := SetLocalModeBlocked(dataDir, true); err != nil {
		t.Fatal(err)
	}
	if !LocalModeBlocked(dataDir) {
		t.Fatal("写入 blocked=true 后应报告 blocked")
	}
	record := readLocalModeRecord(t, dataDir)
	if !record.Blocked || !record.Enabled || record.Revision != 1 {
		t.Fatalf("blocked 记录字段不正确: %#v", record)
	}
	if record.Prior == nil {
		t.Fatal("blocked 记录必须保留还原快照，否则 valid() 校验失败")
	}
	if !localModeOperationPattern.MatchString(record.OperationID) {
		t.Fatalf("operation_id 格式不匹配: %q", record.OperationID)
	}
	if !localModeOwnerPattern.MatchString(record.Owner) {
		t.Fatalf("owner_fingerprint 格式不匹配: %q", record.Owner)
	}
	manager := newPushManager(filepath.Join(dataDir, "push.json"))
	if manager.relayGate.current(manager.relayGate.generation()) {
		t.Fatal("blocked 状态下 cloudagent 重启后必须阻断 relay egress")
	}

	// 重复写入同一状态必须幂等，不改 revision。
	if err := SetLocalModeBlocked(dataDir, true); err != nil {
		t.Fatal(err)
	}
	if again := readLocalModeRecord(t, dataDir); again.Revision != record.Revision {
		t.Fatalf("幂等写入修改了 revision: %d -> %d", record.Revision, again.Revision)
	}

	if err := SetLocalModeBlocked(dataDir, false); err != nil {
		t.Fatal(err)
	}
	if LocalModeBlocked(dataDir) {
		t.Fatal("写入 blocked=false 后不应报告 blocked")
	}
	record = readLocalModeRecord(t, dataDir)
	if record.Blocked || record.Enabled || record.Prior != nil || record.Revision != 2 {
		t.Fatalf("解除本地模式后的记录不正确: %#v", record)
	}
	manager = newPushManager(filepath.Join(dataDir, "push.json"))
	if !manager.relayGate.current(manager.relayGate.generation()) {
		t.Fatal("blocked=false 后 cloudagent 重启必须放行 relay egress")
	}
}

func TestSetLocalModeBlockedSnapshotsPushRegistration(t *testing.T) {
	dataDir := t.TempDir()
	registration := map[string]any{
		"device_id": "iphone-fixture", "device_secret": strings.Repeat("s", 32),
		"android_agent_id": "mu300-fixture", "relay_url": "https://relay.example.test",
		"bundle_id": "com.example.airsim", "environment": "sandbox",
	}
	data, err := json.Marshal(registration)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dataDir, "push.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := SetLocalModeBlocked(dataDir, true); err != nil {
		t.Fatal(err)
	}
	record := readLocalModeRecord(t, dataDir)
	if record.AgentID != "mu300-fixture" {
		t.Fatalf("agent_id 未沿用 push.json: %q", record.AgentID)
	}
	if record.Prior == nil || record.Prior.RelayURL != "https://relay.example.test" {
		t.Fatalf("推送注册快照未保存: %#v", record.Prior)
	}
	if record.Source != "android_local" {
		t.Fatalf("source 不正确: %q", record.Source)
	}

	// 解除后保留原 agent_id / owner，只翻转 blocked 状态。
	owner := record.Owner
	if err := SetLocalModeBlocked(dataDir, false); err != nil {
		t.Fatal(err)
	}
	record = readLocalModeRecord(t, dataDir)
	if record.AgentID != "mu300-fixture" || record.Owner != owner {
		t.Fatalf("解除本地模式时丢失已有身份: %#v", record)
	}
}

func TestLocalModeBlockedFailsClosedAndRepairsCorruptPolicy(t *testing.T) {
	dataDir := t.TempDir()
	policyPath := filepath.Join(dataDir, localModePolicyFileName)
	if err := os.WriteFile(policyPath, []byte("{not valid json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !LocalModeBlocked(dataDir) {
		t.Fatal("损坏的本地模式策略必须失败关闭")
	}
	if err := SetLocalModeBlocked(dataDir, false); err != nil {
		t.Fatal(err)
	}
	if LocalModeBlocked(dataDir) {
		t.Fatal("重写合法记录后应解除 blocked")
	}
	if _, err := (localModeStore{path: policyPath}).read(); err != nil {
		t.Fatalf("重写后的记录未通过严格校验: %v", err)
	}

	if !LocalModeBlocked("") {
		t.Fatal("空数据目录必须失败关闭")
	}
	if err := SetLocalModeBlocked("", true); err == nil {
		t.Fatal("空数据目录写入应返回错误")
	}
}

func TestSetLocalModeBlockedRejectsExhaustedRevision(t *testing.T) {
	dataDir := t.TempDir()
	store := localModeStore{path: filepath.Join(dataDir, localModePolicyFileName)}
	record := localModeRecord{
		Version: 1, AgentID: "fixture-agent", Enabled: false, Blocked: false,
		Revision:    math.MaxInt64,
		OperationID: "00000000-0000-4000-8000-000000000001",
		Owner:       strings.Repeat("a", 64), Source: "android_local",
	}
	if err := store.commit(record); err != nil {
		t.Fatal(err)
	}
	if err := SetLocalModeBlocked(dataDir, true); err == nil {
		t.Fatal("revision 已耗尽时应报错而不是回绕")
	}
	if LocalModeBlocked(dataDir) {
		t.Fatal("写入失败不应改变 blocked 状态")
	}
}
