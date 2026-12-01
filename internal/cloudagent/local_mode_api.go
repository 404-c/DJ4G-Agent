package cloudagent

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
)

// 本地模式策略文件与 cloudagent 自己的 localModePath 一致：
// <data>/push.json.local-mode（见 main.go 的 newAgent）。
const localModePolicyFileName = "push.json.local-mode"

// localModeAgentFallback 在既没有推送注册、也没有网关身份文件时使用的
// agent_id；满足 localModeAgentPattern 且保持稳定。
const localModeAgentFallback = "gatewayd"

func localModePolicyPath(dataDir string) string {
	return filepath.Join(dataDir, localModePolicyFileName)
}

// SetLocalModeBlocked 把 App 配对选择的本地模式写入 cloudagent 的本地模式
// 记录，复用 localModeStore 的 JSON 信封（payload + sha256）和 localModeRecord
// 字段，供 relay 拨号与下一次 cloudagent 启动判断是否允许云端出口。
//
// 记录必须是 localModeRecord.valid() 认可的形态，否则 cloudagent 会把策略
// 当作损坏并永久失败关闭；因此缺失的必填字段（revision / operation_id /
// owner_fingerprint / prior_registration）在这里补齐，并保留已有记录的
// agent_id、owner 与 source。重复写入同一状态是幂等的。
func SetLocalModeBlocked(dataDir string, blocked bool) error {
	dataDir = strings.TrimSpace(dataDir)
	if dataDir == "" {
		return errors.New("本地模式数据目录为空")
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return err
	}
	store := localModeStore{path: localModePolicyPath(dataDir)}
	record, readErr := store.read()
	// 只有 revision>0 的记录才是可用的历史状态；文件缺失或损坏时从头写一份
	// 合法记录，避免云端 agent 继续把策略判成损坏而失败关闭。
	current := readErr == nil && record.Revision > 0
	if current && record.Blocked == blocked {
		return nil
	}
	if !current {
		record = localModeRecord{}
	}
	if record.Revision >= math.MaxInt64 {
		return errors.New("本地模式 revision 已耗尽")
	}
	next := record
	next.Version = 1
	next.Revision = record.Revision + 1
	operationID, err := newLocalModeOperationID()
	if err != nil {
		return err
	}
	next.OperationID = operationID
	next.AgentID = localModeAgentID(dataDir, record.AgentID)
	next.Owner = localModeOwnerFingerprint(record.Owner, next.AgentID)
	next.Source = record.Source
	if next.Source != "remote" && next.Source != "android_local" {
		next.Source = "android_local"
	}
	next.Blocked = blocked
	next.Enabled = blocked
	if blocked {
		if record.Prior != nil {
			next.Prior = record.Prior
		} else {
			// 保存当前推送注册作为退出本地模式时的还原快照；没有配置时保存
			// 空注册，valid() 只要求快照存在。
			prior := loadPushRegistrationForLocalMode(filepath.Join(dataDir, "push.json"))
			next.Prior = &prior
		}
	} else {
		next.Prior = nil
	}
	return store.commit(next)
}

// LocalModeBlocked 读取本地模式记录，blocked 表示云端出口应被阻断。
// 数据目录为空、策略文件不可读或损坏时失败关闭（返回 true），与
// cloudagent 启动时 relayGate 的 fail-closed 语义保持一致。
func LocalModeBlocked(dataDir string) bool {
	dataDir = strings.TrimSpace(dataDir)
	if dataDir == "" {
		return true
	}
	record, err := (localModeStore{path: localModePolicyPath(dataDir)}).read()
	if err != nil {
		return true
	}
	return record.Blocked
}

// localModeAgentID 优先沿用历史记录的 agent_id，其次是 push.json 里的
// android_agent_id、网关身份文件，最后回退固定值。
func localModeAgentID(dataDir, existing string) string {
	if localModeAgentPattern.MatchString(existing) {
		return existing
	}
	if registration := loadPushRegistrationForLocalMode(filepath.Join(dataDir, "push.json")); registration.AndroidAgentID != "" &&
		localModeAgentPattern.MatchString(registration.AndroidAgentID) {
		return registration.AndroidAgentID
	}
	if raw, err := os.ReadFile(filepath.Join(dataDir, "agent-id")); err == nil {
		if identity := strings.TrimSpace(string(raw)); localModeAgentPattern.MatchString(identity) {
			return identity
		}
	}
	return localModeAgentFallback
}

// localModeOwnerFingerprint 沿用已有 owner；新建记录时用 agent_id 派生一个
// 稳定的 64 位十六进制指纹，满足 localModeRecord 的 owner 格式约束。
func localModeOwnerFingerprint(existing, agentID string) string {
	if localModeOwnerPattern.MatchString(existing) {
		return existing
	}
	sum := sha256.Sum256([]byte("airsim-gatewayd/local-mode\x00" + agentID))
	return hex.EncodeToString(sum[:])
}

// newLocalModeOperationID 生成符合 localModeOperationPattern 的 UUID v4。
func newLocalModeOperationID() (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", err
	}
	id[6] = id[6]&0x0f | 0x40
	id[8] = id[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", id[0:4], id[4:6], id[6:8], id[8:10], id[10:16]), nil
}

// loadPushRegistrationForLocalMode 读取 push.json 作为本地模式快照；文件不存在
// 或无法解析时返回零值，调用方只在 blocked 记录里保存它。
func loadPushRegistrationForLocalMode(path string) pushRegistration {
	raw, err := os.ReadFile(path)
	if err != nil {
		return pushRegistration{}
	}
	var registration pushRegistration
	if json.Unmarshal(raw, &registration) != nil {
		return pushRegistration{}
	}
	return registration
}
