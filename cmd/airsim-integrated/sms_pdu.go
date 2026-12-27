package main

// 接收：PDU 模式 + 长短信重组（hideck 同款思路）。
// 仅在收到存储确认且复核槽位后清除原件。

import (
	"encoding/hex"
	"fmt"
	"log"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// callActiveFlag 表示当前是否在通话中。通话期间 AT 串口归语音路由，
// 短信快扫必然超时、还可能干扰音频，因此跳过；通话结束由 kickSMSRescan 补扫。
var callActiveFlag atomic.Bool

// CPMS changes the selected memory on the whole modem.
var smsSlots sync.Mutex

// smsRescan 是兜底全量扫描的即时触发通道。通话期间模组 AT 串口被语音路由
// 占用，短信只能堆在存储里，通话结束必须马上补扫，不能等下一个周期。
// 通道里带触发原因，命中时打一行日志便于核对延迟。
var smsRescan = make(chan string, 1)

// kickSMSRescan 在 delay 之后请求一次兜底扫描（非阻塞、可重复调用）。
// 用于通话结束等「串口刚从语音手里拿回来」的时刻。
func kickSMSRescan(delay time.Duration, reason string) {
	// 绑定发起请求时的队列，避免延时任务误投到后来替换的队列。
	queue := smsRescan
	time.AfterFunc(delay, func() {
		select {
		case queue <- reason:
		default: // 已有待处理的请求，合并掉
		}
	})
}

// readSMSMemory 扫描单个存储（SM/ME）并入库，返回读取是否成功，空收件箱也算成功。
// 只在有新短信时落盘，因此可以被高频调用而不磨损闪存。
func readSMSMemory(memory string) bool {
	smsSlots.Lock()
	defer smsSlots.Unlock()
	if callActiveFlag.Load() {
		return false
	}
	if _, err := atOK("AT+CMGF=0", 3*time.Second); err != nil {
		return false
	}
	if _, err := atOK(fmt.Sprintf(`AT+CPMS="%s","%s","%s"`, memory, memory, memory), 5*time.Second); err != nil {
		return false
	}

	out, err := atOK("AT+CMGL=4", 10*time.Second)
	if err != nil {
		return false
	}
	return parsePDUList(out, memory)
}

// readAllSMS 在 PDU 模式下列出 ME/SM 的全部短信。
// 顺序是先 ME 后 SM：CPMS 会把「当前存储」留在最后一个设置的存储上，
// 停在 SM（50 条）比停在 ME（23 条）更宽裕，新短信也落在这里。
func readAllSMS() {
	smsHealth.scan(readSMSMemory)
}

// readStoredSMS 读单条（+CMTI 触发）。
// 这条快路径任何一步失败都必须能被兜底接住：模组常常在 +CMTI 之后才真正写完
// 存储，此时 CMGR 会拿到空响应或 ERROR。原来失败是静默返回，只能等 60 秒的
// 兜底周期，实测造成 43 秒延迟。现在失败即记日志并立刻请求一次全量扫描。
func readStoredSMS(memory string, index int) {
	smsSlots.Lock()
	defer smsSlots.Unlock()
	if callActiveFlag.Load() {
		return
	}
	if memory != "SM" && memory != "ME" {
		// 状态报告(SR)/广播(BM)等非普通存储，跳过是对的；但要留痕，
		// 否则「+CMTI 明明上报了却没入库」这种问题无从下手。
		log.Printf("cmgr %s/%d: memory not SM/ME, skipped", memory, index)
		return
	}
	if _, err := atOK("AT+CMGF=0", 3*time.Second); err != nil {
		log.Printf("cmgr %s/%d: CMGF failed: %v", memory, index, err)
		kickSMSRescan(time.Second, "cmgr failed")
		return
	}
	if _, err := atOK(fmt.Sprintf(`AT+CPMS="%s","%s","%s"`, memory, memory, memory), 5*time.Second); err != nil {
		log.Printf("cmgr %s/%d: CPMS failed: %v", memory, index, err)
		kickSMSRescan(time.Second, "cmgr failed")
		return
	}
	out, err := at(fmt.Sprintf("AT+CMGR=%d", index), 8*time.Second)
	if err != nil {
		log.Printf("cmgr %s/%d: %v", memory, index, err)
		kickSMSRescan(time.Second, "cmgr failed")
		return
	}
	for _, ln := range strings.Split(strings.ReplaceAll(out, "\r", ""), "\n") {
		ln = strings.TrimSpace(ln)
		if isHexString(ln) {
			if !ingestPDU(memory, index, ln, false) {
				kickSMSRescan(5*time.Second, "storage retry")
			}
			return
		}
	}
	// 响应里没有 PDU：该槽位可能还没写完，交给全量扫描。
	log.Printf("cmgr %s/%d: no PDU in response", memory, index)
	kickSMSRescan(time.Second, "no pdu")
}

// parsePDUList 解析 PDU 模式的 CMGL 响应：+CMGL: <idx>,<stat>,,<len>\r\n<PDU>。
func parsePDUList(response, memory string) bool {
	ok := true
	lines := strings.Split(strings.ReplaceAll(response, "\r", ""), "\n")
	var pendingIndex = -1
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "+CMGL:") {
			pendingIndex = -1
			fields := strings.Split(strings.TrimPrefix(line, "+CMGL:"), ",")
			if len(fields) > 0 {
				if idx, err := atoiSafe(fields[0]); err == nil {
					pendingIndex = idx
				}
			}
			continue
		}
		if pendingIndex >= 0 && isHexString(line) {
			if !ingestPDU(memory, pendingIndex, line, true) {
				ok = false
			}
			pendingIndex = -1
		}
	}
	return ok
}

// AT reads/cleanup are serialized by smsSlots. Re-select and re-read the
// exact slot just before deletion. A late notification can name a reused slot.
func ingestPDU(memory string, index int, encoded string, scanned bool) bool {
	if memory != "SM" && memory != "ME" || index < 0 {
		return false
	}
	raw, err := hex.DecodeString(encoded)
	if err != nil {
		return false
	}
	return acceptSMS(raw, scanned, func(owner string) bool {
		if callActiveFlag.Load() || modem == nil {
			return false
		}
		modem.mu.Lock()
		defer modem.mu.Unlock()
		if callActiveFlag.Load() {
			return false
		}
		cmd := modem.cmdLocked
		if _, err := cmd(fmt.Sprintf("AT+CPMS=\"%s\",\"%s\",\"%s\"", memory, memory, memory), 3*time.Second); err != nil {
			return false
		}
		out, err := cmd(fmt.Sprintf("AT+CMGR=%d", index), 3*time.Second)
		if err != nil || !matchesStoredPDU(out, encoded) {
			return false
		}
		if scopeFromModem(cmd) != owner || callActiveFlag.Load() {
			return false
		}
		if !sharedSMSSettings().get() {
			return false
		}
		if _, err = cmd(fmt.Sprintf("AT+CMGD=%d", index), 3*time.Second); err != nil {
			log.Print("sms slot cleanup deferred")
			return false
		}
		return true
	})
}

func matchesStoredPDU(out, want string) bool {
	rows := strings.Split(strings.TrimSpace(out), "\n")
	if len(rows) < 3 || strings.TrimSpace(rows[len(rows)-1]) != "OK" {
		return false
	}
	header := false
	matches := 0
	for _, row := range rows {
		row = strings.TrimSpace(row)
		if strings.HasPrefix(row, "+CMGR:") {
			header = true
			continue
		}
		if isHexString(row) {
			if !header || !strings.EqualFold(row, want) {
				return false
			}
			matches++
		}
	}
	return matches == 1
}

func acceptSMS(raw []byte, scanned bool, release func(string) bool) bool {
	sender, text, ts, part, err := decodeATDeliver(raw)
	if err != nil || sender == "" || ts.IsZero() {
		return false
	}
	owner := smsScope()
	if owner == "" {
		return false
	}
	m, err := db.receiveFrom(owner, sender, text, ts, part, time.Now(), scanned)
	notifySMS(m) // A complete message can be durable even if its receipt needs retry.
	if err != nil {
		log.Print("sms commit deferred; retained module slot")
		return false
	}
	state := "deferred"
	if !sharedSMSSettings().get() {
		state = "retained"
	} else if !callActiveFlag.Load() && release(owner) {
		state = "released"
	}
	if err := db.recordSlot(partKey(owner, sender, text, ts, part), state); err != nil {
		log.Print("sms cleanup receipt unavailable")
	}
	return true
}

func flushStaleFragments() {
	for _, m := range db.recoverPending(time.Now()) {
		notifySMS(m)
	}
}

func isHexString(s string) bool {
	if len(s) < 2 || len(s)%2 != 0 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func atoiSafe(s string) (int, error) {
	n := 0
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, fmt.Errorf("empty")
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, fmt.Errorf("bad int")
		}
		n = n*10 + int(r-'0')
	}
	return n, nil
}
