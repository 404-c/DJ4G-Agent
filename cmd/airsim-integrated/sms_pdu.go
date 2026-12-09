package main

// 接收：PDU 模式 + 长短信重组（hideck 同款思路）。
// 发送仍用文本模式（sms.go 的 sendSMS）。

import (
	"encoding/hex"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// callActiveFlag 表示当前是否在通话中。通话期间 AT 串口归语音路由，
// 短信快扫必然超时、还可能干扰音频，因此跳过；通话结束由 kickSMSRescan 补扫。
var callActiveFlag atomic.Bool

type smsSlot struct {
	Memory string
	Index  int
}

type fragGroup struct {
	Sender    string
	Ref       int
	Total     int
	Parts     map[int]string
	Slots     []smsSlot
	Timestamp time.Time
	FirstSeen time.Time
}

var (
	fragMu sync.Mutex
	frags  = map[string]*fragGroup{}
)

func fragKey(sender string, ref int) string { return fmt.Sprintf("%s|%d", sender, ref) }

// smsRescan 是兜底全量扫描的即时触发通道。通话期间模组 AT 串口被语音路由
// 占用，短信只能堆在存储里，通话结束必须马上补扫，不能等下一个周期。
// 通道里带触发原因，命中时打一行日志便于核对延迟。
var smsRescan = make(chan string, 1)

// kickSMSRescan 在 delay 之后请求一次兜底扫描（非阻塞、可重复调用）。
// 用于通话结束等「串口刚从语音手里拿回来」的时刻。
func kickSMSRescan(delay time.Duration, reason string) {
	time.AfterFunc(delay, func() {
		select {
		case smsRescan <- reason:
		default: // 已有待处理的请求，合并掉
		}
	})
}

// readSMSMemory 扫描单个存储（SM/ME）并入库，返回本轮是否读到了新短信。
// 只在有新短信时落盘，因此可以被高频调用而不磨损闪存。
func readSMSMemory(memory string) bool {
	if _, err := atOK("AT+CMGF=0", 3*time.Second); err != nil {
		setLastPollError(err.Error())
		return false
	}
	if _, err := atOK(fmt.Sprintf(`AT+CPMS="%s","%s","%s"`, memory, memory, memory), 5*time.Second); err != nil {
		setLastPollError(err.Error())
		return false
	}
	before := db.changeCount()
	out, err := at("AT+CMGL=4", 10*time.Second)
	if err != nil {
		setLastPollError(err.Error())
		return false
	}
	parsePDUList(out, memory)
	setLastPollError("")
	if db.changeCount() == before {
		return false
	}
	db.merge()
	db.save()
	return true
}

// readAllSMS 在 PDU 模式下列出 ME/SM 的全部短信。
// 顺序是先 ME 后 SM：CPMS 会把「当前存储」留在最后一个设置的存储上，
// 停在 SM（50 条）比停在 ME（23 条）更宽裕，新短信也落在这里。
func readAllSMS() {
	for _, memory := range []string{"ME", "SM"} {
		readSMSMemory(memory)
	}
}

// readStoredSMS 读单条（+CMTI 触发）。
// 这条快路径任何一步失败都必须能被兜底接住：模组常常在 +CMTI 之后才真正写完
// 存储，此时 CMGR 会拿到空响应或 ERROR。原来失败是静默返回，只能等 60 秒的
// 兜底周期，实测造成 43 秒延迟。现在失败即记日志并立刻请求一次全量扫描。
func readStoredSMS(memory string, index int) {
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
			ingestPDU(memory, index, ln)
			db.merge()
			db.save()
			return
		}
	}
	// 响应里没有 PDU：该槽位可能还没写完，交给全量扫描。
	log.Printf("cmgr %s/%d: no PDU in response", memory, index)
	kickSMSRescan(time.Second, "no pdu")
}

// parsePDUList 解析 PDU 模式的 CMGL 响应：+CMGL: <idx>,<stat>,,<len>\r\n<PDU>。
func parsePDUList(response, memory string) {
	lines := strings.Split(strings.ReplaceAll(response, "\r", ""), "\n")
	var pendingIndex = -1
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "+CMGL:") {
			fields := strings.Split(strings.TrimPrefix(line, "+CMGL:"), ",")
			if len(fields) > 0 {
				if idx, err := atoiSafe(fields[0]); err == nil {
					pendingIndex = idx
				}
			}
			continue
		}
		if pendingIndex >= 0 && isHexString(line) {
			ingestPDU(memory, pendingIndex, line)
			pendingIndex = -1
		}
	}
}

// ingestPDU 解码一条 PDU；普通短信直接入库，长短信分片等齐后合并。
// 返回 false 表示这条 PDU 没能解码（调用方可以改走 AT 读取）。
// 读完的槽位默认用 AT 删除（AT 路径的调用方）。
func ingestPDU(memory string, index int, pduHex string) bool {
	return ingestPDUWithDelete(memory, index, pduHex, nil)
}

// ingestPDUWithDelete 同 ingestPDU，但槽位释放方式由调用方决定：
// 走 QMI 读取时要配 QMI 删除，避免跟 AT 串口抢资源（通话中串口归语音）。
func ingestPDUWithDelete(memory string, index int, pduHex string, del func(memory string, index int)) bool {
	if del == nil {
		del = func(memory string, index int) { _ = deleteSMSAt(memory, index) }
	}
	raw, err := hex.DecodeString(pduHex)
	if err != nil || len(raw) < 2 {
		log.Printf("pdu decode failed %s/%d: bad hex (len=%d)", memory, index, len(pduHex))
		return false
	}
	sender, text, ts, concat, derr := decodeATDeliver(raw)
	if derr != nil {
		log.Printf("pdu decode failed %s/%d: %v", memory, index, derr)
		return false
	}
	if !concat.IsConcat {
		ingestSMS(&smsMessage{
			Peer: normPeer(sender), Sender: sender, Type: 1,
			Timestamp: ts.Format(time.RFC3339), Content: text,
			memory: memory, simIndex: index,
			slots: []smsSlot{{Memory: memory, Index: index}},
		})
		// 内容已进持久化库，立即释放模组槽位：模组存储只有 73 条，
		// 不释放会塞满导致新短信收不到；App 从我们的库拉取，不受影响。
		go del(memory, index)
		return true
	}
	key := fragKey(sender, concat.Ref)
	fragMu.Lock()
	g := frags[key]
	if g == nil {
		g = &fragGroup{Sender: sender, Ref: concat.Ref, Total: concat.Total,
			Parts: map[int]string{}, FirstSeen: time.Now()}
		frags[key] = g
	}
	if _, exists := g.Parts[concat.Seq]; !exists {
		g.Parts[concat.Seq] = text
		g.Slots = append(g.Slots, smsSlot{Memory: memory, Index: index})
		go del(memory, index)
		if g.Timestamp.IsZero() || ts.Before(g.Timestamp) {
			g.Timestamp = ts
		}
	}
	if len(g.Parts) < g.Total {
		fragMu.Unlock()
		return true
	}
	// 分片齐了：按序号拼接，作为一条消息入库
	var b strings.Builder
	for i := 1; i <= g.Total; i++ {
		b.WriteString(g.Parts[i])
	}
	slots := append([]smsSlot(nil), g.Slots...)
	tsMerged := g.Timestamp
	delete(frags, key)
	fragMu.Unlock()
	ingestSMS(&smsMessage{
		Peer: normPeer(sender), Sender: sender, Type: 1,
		Timestamp: tsMerged.Format(time.RFC3339), Content: b.String(),
		slots: slots,
	})
	log.Printf("sms merged %d parts from %s", g.Total, sender)
	return true
}

// flushStaleFragments 兜底：超过 10 分钟仍未齐的分片按已有内容拼成一条，
// 避免永久隐藏。
func flushStaleFragments() {
	fragMu.Lock()
	var ready []*fragGroup
	for key, g := range frags {
		if time.Since(g.FirstSeen) > 10*time.Minute {
			ready = append(ready, g)
			delete(frags, key)
		}
	}
	fragMu.Unlock()
	for _, g := range ready {
		seqs := make([]int, 0, len(g.Parts))
		for seq := range g.Parts {
			seqs = append(seqs, seq)
		}
		sort.Ints(seqs)
		var b strings.Builder
		for _, seq := range seqs {
			b.WriteString(g.Parts[seq])
		}
		ingestSMS(&smsMessage{
			Peer: normPeer(g.Sender), Sender: g.Sender, Type: 1,
			Timestamp: g.Timestamp.Format(time.RFC3339), Content: b.String(),
			slots: g.Slots,
		})
	}
	// 拼出来的消息也要落盘：高频扫描只在「读到新短信」时才 save，
	// 这里不加就可能在下次重启前丢合并结果。
	if len(ready) > 0 {
		db.merge()
		db.save()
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
