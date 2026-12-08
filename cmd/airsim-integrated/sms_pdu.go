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
	"time"
)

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

// readAllSMS 在 PDU 模式下列出 SM/ME 的全部短信。
func readAllSMS() {
	if _, err := atOK("AT+CMGF=0", 3*time.Second); err != nil {
		setLastPollError(err.Error())
		return
	}
	for _, memory := range []string{"SM", "ME"} {
		if _, err := atOK(fmt.Sprintf(`AT+CPMS="%s","%s","%s"`, memory, memory, memory), 5*time.Second); err != nil {
			setLastPollError(err.Error())
			continue
		}
		out, err := at("AT+CMGL=4", 10*time.Second)
		if err != nil {
			setLastPollError(err.Error())
			continue
		}
		parsePDUList(out, memory)
		setLastPollError("")
	}
	db.merge()
	db.save()
}

// readStoredSMS 读单条（+CMTI 触发）。
// 这条快路径任何一步失败都必须能被兜底接住：模组常常在 +CMTI 之后才真正写完
// 存储，此时 CMGR 会拿到空响应或 ERROR。原来失败是静默返回，只能等 60 秒的
// 兜底周期，实测造成 43 秒延迟。现在失败即记日志并立刻请求一次全量扫描。
func readStoredSMS(memory string, index int) {
	if memory != "SM" && memory != "ME" {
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
func ingestPDU(memory string, index int, pduHex string) {
	raw, err := hex.DecodeString(pduHex)
	if err != nil || len(raw) < 2 {
		return
	}
	sender, text, ts, concat, derr := decodeATDeliver(raw)
	if derr != nil {
		log.Printf("pdu decode failed %s/%d: %v", memory, index, derr)
		return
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
		go func() { _ = deleteSMSAt(memory, index) }()
		return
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
		go func() { _ = deleteSMSAt(memory, index) }()
		if g.Timestamp.IsZero() || ts.Before(g.Timestamp) {
			g.Timestamp = ts
		}
	}
	if len(g.Parts) < g.Total {
		fragMu.Unlock()
		return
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
