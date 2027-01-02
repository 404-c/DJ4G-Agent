// 集成版语音与短信接口，仅在 loopback 8575 提供。控制通过本进程串口和 QMI 实现。
package main

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"airsim.local/dj4g/internal/audio"
	"airsim.local/dj4g/internal/deviceprofile"
)

type hideck struct {
	base   string
	device string
	user   string
	pass   string
	phone  string
	mu     sync.Mutex
	token  string
	client *http.Client

	// SIM 号码：启动后通过 AT+CNUM 实时读取（换卡自动跟随），
	// 读不到时回退到配置里的号码。
	numMu        sync.Mutex
	numVal       string
	numScope     string
	initialScope string
	numAt        time.Time

	// 设备信息（IMEI/固件/ICCID/IMSI/网络制式/频段）同样实时读取并缓存。
	infoMu sync.Mutex
	info   devInfo
	infoAt time.Time

	regMu sync.Mutex
	regAt time.Time
}

type devInfo struct {
	imei         string
	manufacturer string
	model        string
	firmware     string
	iccid        string
	imsi         string
	networkMode  string
	radioBand    string
	simInserted  bool
	simState     string
}

// lastLineValue 取 AT 响应里最后一段有效内容行（跳过 OK/ERROR/回显）。
func lastLineValue(raw string) string {
	out := ""
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "", line == "OK", line == "ERROR", strings.HasPrefix(line, "AT+"),
			strings.HasPrefix(line, "+CME"), strings.HasPrefix(line, "+CMS"):
			continue
		}
		out = line
	}
	return out
}

// deviceInfo 实时读取模块信息（缓存 30 秒，换卡后失效）。
func (c *hideck) deviceInfo() devInfo {
	c.infoMu.Lock()
	defer c.infoMu.Unlock()
	if c.info.imei != "" && time.Since(c.infoAt) < 30*time.Second && (c.info.iccid == "" || currentOwner() == smsDigest("SIM", c.info.iccid)) {
		return c.info
	}
	var d devInfo
	if raw, err := c.at("AT+CGSN", 2000); err == nil {
		d.imei = digitsOnly(lastLineValue(raw))
	}
	if raw, err := c.at("AT+CGMI", 2000); err == nil {
		d.manufacturer = lastLineValue(raw)
	}
	if raw, err := c.at("AT+CGMM", 2000); err == nil {
		d.model = lastLineValue(raw)
	}
	if raw, err := c.at("AT+GMR", 2000); err == nil {
		d.firmware = lastLineValue(raw)
	}
	raw, err := c.at("AT+CPIN?", 2000)
	d.simState = simStateFromAT(raw, err)
	if d.simState == "ready" {
		if v, e := c.at("AT+QCCID", 2000); e == nil {
			d.iccid = parseSIMID(v)
		}
		if d.iccid != "" {
			d.simInserted = true
			if v, e := c.at("AT+CIMI", 2000); e == nil {
				d.imsi = digitsOnly(lastLineValue(v))
			}
		} else {
			d.simState = "unknown"
		}
	}
	if !callActiveFlag.Load() {
		rememberCard(d.iccid)
	}
	if raw, err := c.at("AT+QNWINFO", 2000); err == nil {
		if i := strings.Index(raw, "+QNWINFO:"); i >= 0 {
			parts := strings.Split(raw[i+len("+QNWINFO:"):], ",")
			if len(parts) > 0 {
				d.networkMode = strings.Trim(strings.TrimSpace(parts[0]), `"`)
			}
			if len(parts) > 2 {
				d.radioBand = strings.Trim(strings.TrimSpace(parts[2]), `"`)
			}
		}
	}
	c.info, c.infoAt = d, time.Now()
	return d
}

func digitsOnly(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// lastRegistered 记录最近一次处于 registered 的时间。
func (c *hideck) lastRegistered(state string) time.Time {
	c.regMu.Lock()
	defer c.regMu.Unlock()
	if (state == "registered" || state == "roaming") && c.regAt.IsZero() {
		c.regAt = time.Now()
	}
	if state != "" && state != "registered" && state != "roaming" && state != "searching" {
		c.regAt = time.Time{}
	}
	return c.regAt
}

var cnumNumberRe = regexp.MustCompile(`"(\+?[0-9][0-9 ]{4,})"`)

// parseCNUM 从 "+CNUM: \"<alpha>\",\"+8615...\",145" 里取号码。
func parseCNUM(raw string) string {
	for _, line := range strings.Split(raw, "\n") {
		if !strings.Contains(line, "+CNUM:") {
			continue
		}
		for _, m := range cnumNumberRe.FindAllStringSubmatch(line, -1) {
			num := strings.ReplaceAll(m[1], " ", "")
			if len(num) >= 6 {
				return num
			}
		}
	}
	return ""
}

// Number cache and fallback are bound to one card. Never expose the prior
// card's number when CNUM fails after a hot swap.
func (c *hideck) number() string {
	d := c.deviceInfo()
	return c.cardNumber(d, func() string {
		if raw, err := c.at("AT+CNUM", 2000); err == nil {
			return parseCNUM(raw)
		}
		return ""
	})
}
func (c *hideck) cardNumber(d devInfo, read func() string) string {
	c.numMu.Lock()
	defer c.numMu.Unlock()
	if d.iccid == "" || !d.simInserted {
		c.numVal, c.numScope, c.numAt = "", "", time.Time{}
		return ""
	}
	scope := smsDigest(d.iccid)
	if c.initialScope == "" {
		c.initialScope = scope
	}
	if scope != c.numScope {
		c.numScope, c.numVal, c.numAt = scope, "", time.Time{}
	}
	if time.Since(c.numAt) >= 30*time.Second {
		c.numAt = time.Now()
		c.numVal = read()
	}
	if c.numVal != "" {
		return c.numVal
	}
	if c.initialScope == scope {
		return c.phone
	}
	return ""
}

func (c *hideck) login() error { return nil }

// do 带鉴权地调用 hideck，返回原始 JSON
// do 在合并后不再走 HTTP：直接调用同进程内的实现。
func (c *hideck) do(method, path string, payload any) ([]byte, error) {
	switch {
	case strings.Contains(path, "/actions/at"):
		m, _ := payload.(map[string]any)
		cmd, _ := m["cmd"].(string)
		to := int64(10000)
		switch v := m["timeout_ms"].(type) {
		case int:
			to = int64(v)
		case int64:
			to = v
		case float64:
			to = int64(v)
		}
		out, err := at(cmd, time.Duration(to)*time.Millisecond)
		return []byte(out), err
	case strings.HasPrefix(path, "/api/sms/contacts"):
		b, _ := json.Marshal(contacts())
		return b, nil
	case strings.HasPrefix(path, "/api/sms/thread") && method == "GET":
		u, _ := url.Parse(path)
		peer := u.Query().Get("peer")
		b, _ := json.Marshal(thread(peer, 50))
		return b, nil
	case strings.HasPrefix(path, "/api/sms/messages/"):
		raw := strings.TrimPrefix(path, "/api/sms/messages/")
		id, _ := strconv.ParseInt(raw, 10, 64)
		db.deleteByID(id)
		return []byte(`{"ok":true}`), nil
	case strings.HasPrefix(path, "/api/sms/thread"):
		return []byte(`{"ok":true}`), nil
	case path == "/api/sms/send":
		m, _ := payload.(map[string]any)
		phone, _ := m["phone"].(string)
		msg, _ := m["message"].(string)
		_, err := sendSMS(phone, msg)
		return nil, err
	}
	return nil, fmt.Errorf("unsupported local path %s", path)
}

func (c *hideck) at(cmd string, timeoutMs int) (string, error) {
	return at(cmd, time.Duration(timeoutMs)*time.Millisecond)
}

// ---------- 通话 ----------

type liveCall struct {
	qmiHandle    uint8
	qmiEnded     bool
	emptySamples int
	endIssue     string
	ID           string
	Index        int
	Number       string
	Direction    string
	State        string
	StartedAt    time.Time
	UpdatedAt    time.Time
	ConnectedAt  time.Time
}

func (l liveCall) id() string {
	if l.ID != "" {
		return l.ID
	}
	return fmt.Sprintf("mu300-at%d", l.Index)
}

var clccLine = regexp.MustCompile(`^\+CLCC:\s*(\d+)\s*,\s*([01])\s*,\s*([0-5])\s*,\s*(\d+)\s*,\s*[01](?:\s*,\s*("[^"]*"|[^",]*)(?:\s*,\s*\d+(?:\s*,.*)?)?)?$`)

var clccState = map[string]string{
	"0": "active", "1": "held", "2": "dialing",
	"3": "ringing", "4": "incoming", "5": "waiting",
}

// CLCC 只接受完整的语音快照。保留不同槽位（同号码可能同时在通话和等待）。
func parseCLCC(resp string) ([]liveCall, error) {
	lines := strings.Split(strings.TrimSpace(resp), "\n")
	if strings.TrimSpace(lines[len(lines)-1]) != "OK" {
		return nil, fmt.Errorf("CLCC incomplete")
	}
	out := []liveCall{}
	seen := map[int]bool{}
	now := time.Now().UTC()
	for _, line := range lines[:len(lines)-1] {
		line = strings.TrimSpace(line)
		if line == "" || line == "AT+CLCC" || isURCLine(line) {
			continue
		}
		if !strings.HasPrefix(line, "+CLCC") && strings.HasPrefix(line, "+") && strings.Contains(line, ":") && !isFinalLine(line) {
			continue
		}
		m := clccLine.FindStringSubmatch(line)
		if m == nil {
			return nil, fmt.Errorf("invalid CLCC row")
		}
		idx, err := strconv.Atoi(m[1])
		if err != nil || idx <= 0 || seen[idx] {
			return nil, fmt.Errorf("invalid CLCC index")
		}
		seen[idx] = true
		if m[4] != "0" {
			continue
		}
		number := strings.Trim(strings.TrimSpace(m[5]), "\"")
		direction := "outgoing"
		if m[2] == "1" {
			direction = "incoming"
		}
		out = append(out, liveCall{Index: idx, Number: number, Direction: direction, State: clccState[m[3]], StartedAt: now, UpdatedAt: now})
	}
	return out, nil
}

// 方向改变、已接通后重新响铃、已知号码变化均表示槽位被复用。
func replacedCall(old, next liveCall) bool {
	if old.Direction != next.Direction {
		return true
	}
	if (old.State == "active" || old.State == "held") && next.State != "active" && next.State != "held" {
		return true
	}
	return old.Number != "" && next.Number != "" && !sameDialedNumber(old.Number, next.Number)
}

type callBook struct {
	mu sync.Mutex

	archive *callArchive
	history []callRecord
	missed  []callRecord
	seen    map[string]*liveCall
	missAt  map[string]time.Time
	rev     uint64
	seq     uint64
	// 最近一次新建的呼出记录：handleDial 在 CLCC 号码格式变化时用它认领刚
	// 拨出的 call id（拨号流程已串行化，拨号开始后新建的呼出记录必属本通）。
	newOutID string
	newOutAt time.Time
}

type callRecord struct {
	ResourceUnavailable bool    `json:"carrier_resource_unavailable,omitempty"`
	EndIssue            string  `json:"end_issue,omitempty"`
	ID                  string  `json:"id"`
	Index               int     `json:"index"`
	Direction           string  `json:"direction"`
	State               string  `json:"state"`
	Number              string  `json:"number,omitempty"`
	StartedAt           string  `json:"started_at"`
	UpdatedAt           string  `json:"updated_at"`
	EndedAt             *string `json:"ended_at,omitempty"`
	Missed              bool    `json:"missed"`
	ConnectedAt         *string `json:"connected_at,omitempty"`
	SlotIndex           int     `json:"slot_index"`
	AndroidID           string  `json:"android_id,omitempty"`
	SourceAgentID       string  `json:"source_agent_id,omitempty"`
	SourceCallID        string  `json:"source_call_id,omitempty"`
}

// ts 统一输出中国时间（+08:00）RFC3339。以前用 "…Z" 会把本地时间当 UTC
// 写出，导致 connected_at 比 ended_at 快 8 小时、App 显示“通话时长未记录”。
func ts(t time.Time) string { return t.In(time.Local).Format(time.RFC3339) }

// update 用最新一次 CLCC 结果刷新通话簿（记录开始/结束时间与历史）
func (b *callBook) update(calls []liveCall) {
	b.updateAt(calls, time.Now())
}

func (b *callBook) updateAt(calls []liveCall, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.seen == nil {
		b.seen = map[string]*liveCall{}
	}
	present := map[string]bool{}
	changed := false
	for i := range calls {
		id := calls[i].id()
		if prev := b.seen[id]; prev != nil && replacedCall(*prev, calls[i]) {
			b.endLocked(id)
			changed = true
		}
		present[id] = true
		if prev, ok := b.seen[id]; ok {
			previousState, previousNumber := prev.State, prev.Number
			if calls[i].Number == "" {
				calls[i].Number = previousNumber
			}
			if prev.State != calls[i].State || prev.Number != calls[i].Number {
				changed = true
				prev.UpdatedAt = calls[i].UpdatedAt
			}
			if calls[i].State == "active" && prev.ConnectedAt.IsZero() {
				prev.ConnectedAt = time.Now()
			}
			prev.State = calls[i].State
			prev.Number = calls[i].Number
			if previousState != prev.State || previousNumber != prev.Number {
				debugCallChanged(prev, previousState, previousNumber)
			}
		} else {
			c := calls[i]
			if c.State == "active" {
				c.ConnectedAt = time.Now()
			}
			// 每个“新通话”都给唯一 id：iOS 端按 callID 去重/缓存生命周期，模组
			// slot 复用导致 id 重复时，新通话会被当成上一通的迟到事件而忽略。
			b.seq++
			// id 里必须带毫秒时间戳：只靠自增 seq 的话，桥重启后 seq 归零会再次产出
			// mu300-at3-1 这种和上一轮完全相同的 id，iOS 端缓存的“该 id 已结束”
			// 会把重启后的新通话直接判为结束。
			c.ID = fmt.Sprintf("mu300-at%d-%d-%d", c.Index, time.Now().UnixMilli(), b.seq)
			b.seen[id] = &c
			debugCallStarted(&c)
			if c.Direction == "outgoing" {
				b.newOutID = c.ID
				b.newOutAt = time.Now()
			}
			changed = true
			// 新来电：触发云端 VoIP 推送（CallKit 锁屏来电）。
			if c.Direction == "incoming" && (c.State == "incoming" || c.State == "ringing" || c.State == "waiting") {
				go pushIncomingCall(c.ID, c.Number)
			}
		}
	}
	if b.missAt == nil {
		b.missAt = map[string]time.Time{}
	}
	singleEmpty := len(calls) == 0 && len(b.seen) == 1
	for id, prev := range b.seen {
		if present[id] {
			delete(b.missAt, id)
			continue
		}
		// Count only independent valid CLCC snapshots. A failed poll clears
		// missAt, a cached poll never enters updateAt. A QMI end indication
		// alone cannot end a call, even if the modem reuses a handle.
		first, missing := b.missAt[id]
		if !missing {
			first = now
			b.missAt[id] = now
			prev.emptySamples = 0
		}
		window := 4 * time.Second
		switch prev.State {
		case "dialing", "ringing", "incoming", "waiting":
			window = 10 * time.Second
		}
		if singleEmpty && prev.Direction == "outgoing" &&
			prev.ConnectedAt.IsZero() && (prev.State == "dialing" || prev.State == "ringing") {
			prev.emptySamples++
			if prev.emptySamples == 1 {
				first = now
				b.missAt[id] = now
			}
			// Deliver the real terminal event while iOS is still connecting.
			// Keep the old grace period for established and ambiguous calls.
			if prev.qmiEnded && prev.emptySamples >= 2 {
				window = 300 * time.Millisecond
			} else if prev.emptySamples >= 3 {
				window = time.Second
			}
		} else {
			prev.emptySamples = 0
		}
		if now.Sub(first) < window {
			continue
		}
		b.endLocked(id)
		changed = true
	}
	if changed {
		b.rev++
	}
	// 通话期间 AT 串口归语音路由，短信快扫只会超时、还可能干扰音频，
	// 由调用方跳过；通话一结束 kickSMSRescan 会补扫。
	callActiveFlag.Store(len(b.seen) > 0)
}

// 只有完整 ID 匹配才结束记录。延迟回执不能结束复用了同一槽位的下一通。
func (b *callBook) forceEndTarget(target string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for key, c := range b.seen {
		if target != "" && c.ID == target {
			b.endLocked(key)
			b.rev++
			callActiveFlag.Store(len(b.seen) > 0)
			return
		}
	}
}

func (b *callBook) endLocked(id string) {
	prev := b.seen[id]
	ended := ts(time.Now())
	endID := prev.id()
	var connected *string
	if !prev.ConnectedAt.IsZero() {
		v := ts(prev.ConnectedAt)
		connected = &v
	}
	b.history = append(b.history, callRecord{
		ResourceUnavailable: prev.endIssue == "resources" && connected != nil && prev.Direction == "outgoing", EndIssue: prev.endIssue,
		ID: endID, Index: prev.Index, Direction: prev.Direction, State: "ended",
		Number: prev.Number, StartedAt: ts(prev.StartedAt), UpdatedAt: ended, EndedAt: &ended,
		Missed: prev.Direction == "incoming" && connected == nil && (prev.State == "incoming" || prev.State == "ringing" || prev.State == "waiting"), ConnectedAt: connected, AndroidID: endID,
		SourceAgentID: localAgentID, SourceCallID: endID,
	})
	h := b.history[len(b.history)-1]
	end := b.missAt[id]
	if end.IsZero() {
		end = time.Now()
	}
	b.archive.add(h, end)
	if b.archive == nil && h.Missed {
		b.missed = append([]callRecord{h}, b.missed...)
		b.missed = b.missed[:min(5, len(b.missed))]
	}
	if len(b.history) > 30 {
		b.history = b.history[len(b.history)-30:]
	}
	debugCallEnded(prev)
	kickSMSRescan(2*time.Second, "call ended")
	delete(b.seen, id)
	delete(b.missAt, id)
}

// newestOutgoingSince 返回 since 之后新建的呼出记录 id（CLCC 号码格式变化、
// 按号码匹配不到时，handleDial 用它认领本通电话）。
func (b *callBook) newestOutgoingSince(since time.Time) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.newOutID != "" && b.newOutAt.After(since) {
		return b.newOutID
	}
	return ""
}

// ack 删除 App 已经本地确认过的历史记录。ID 对不上就原样保留，
// 避免误删正在通话或刚结束未同步的记录。
func (b *callBook) ack(ids []string) int {
	if len(ids) == 0 {
		return 0
	}
	drop := map[string]bool{}
	for _, id := range ids {
		if id = strings.TrimSpace(id); id != "" {
			drop[id] = true
		}
	}
	if len(drop) == 0 {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	kept := b.history[:0]
	removed := 0
	for _, h := range b.history {
		if drop[h.ID] || (h.AndroidID != "" && drop[h.AndroidID]) {
			removed++
			continue
		}
		kept = append(kept, h)
	}
	b.history = kept
	if removed > 0 {
		b.rev++
	}
	return removed
}

func (b *callBook) snapshot() ([]callRecord, []liveCall, uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	live := []liveCall{}
	for _, c := range b.seen {
		live = append(live, *c)
	}
	sort.Slice(live, func(i, j int) bool { return live[i].Index < live[j].Index })
	// active 选择优先级：已接通/保持 > 拨号/振铃 > 来电；多通并存时不能
	// 只按 slot 号取第一个（否则会一直把响铃中的另一路当成当前通话）。
	priority := func(state string) int {
		switch state {
		case "active":
			return 0
		case "held":
			return 1
		case "dialing":
			return 2
		case "ringing":
			return 3
		case "waiting":
			return 4
		case "incoming":
			return 5
		}
		return 99
	}
	best := -1
	for i := range live {
		if priority(live[i].State) >= 99 {
			continue
		}
		if best < 0 || priority(live[i].State) < priority(live[best].State) {
			best = i
		}
	}
	var active *callRecord
	if best >= 0 {
		c := live[best]
		var connected *string
		if !c.ConnectedAt.IsZero() {
			v := ts(c.ConnectedAt)
			connected = &v
		}
		active = &callRecord{
			ID: c.id(), Index: c.Index, Direction: c.Direction, State: c.State,
			Number: c.Number, StartedAt: ts(c.StartedAt), UpdatedAt: ts(c.UpdatedAt),
			ConnectedAt: connected, AndroidID: c.id(), SourceAgentID: localAgentID, SourceCallID: c.id(),
		}
	}
	hist := append([]callRecord(nil), b.history...)
	// 同一 id 不允许同时出现在“进行中”和“历史已结束”里：iOS 用 callID 匹配结束事件，
	// 只要历史里有一条同 id 的 ended，就会把真正在通话中的那通判为已结束。
	liveIDs := map[string]bool{}
	for i := range live {
		liveIDs[live[i].id()] = true
	}
	out := []callRecord{}
	for i := len(hist) - 1; i >= 0; i-- {
		if liveIDs[hist[i].ID] {
			continue
		}
		out = append(out, hist[i])
	}
	if active != nil {
		out = append([]callRecord{*active}, out...)
	}
	return out, live, b.rev
}

// ---------- 短信 ----------

type smsItem struct {
	Received   int64  `json:"received_at_ms,omitempty"`
	Sender     string `json:"sender"`
	Content    string `json:"content"`
	Code       string `json:"code,omitempty"`
	Timestamp  string `json:"timestamp"`
	DeliveryID string `json:"delivery_id,omitempty"`
	Direction  string `json:"direction,omitempty"`
	SimSlot    string `json:"sim_slot,omitempty"`
	SimNumber  string `json:"sim_number,omitempty"`
	SimCarrier string `json:"sim_carrier,omitempty"`
	SimSubID   int    `json:"sim_sub_id,omitempty"`
	AgentID    string `json:"source_agent_id,omitempty"`
}

type hideckSMS struct {
	ID        int64  `json:"id"`
	Peer      string `json:"peer"`
	Sender    string `json:"sender"`
	Recipient string `json:"recipient"`
	Content   string `json:"content"`
	Type      int    `json:"type"`
	Timestamp string `json:"timestamp"`
}

type hideckContact struct {
	Peer        string `json:"peer"`
	LastSMSID   int64  `json:"last_sms_id"`
	LastContent string `json:"last_content"`
	Unread      int    `json:"unread_count"`
}

var smsCode = regexp.MustCompile(`\b(\d{4,8})\b`)

func (c *hideck) smsContacts() ([]hideckContact, error) {
	b, err := c.do("GET", "/api/sms/contacts?device_id="+c.device, nil)
	if err != nil {
		return nil, err
	}
	var out []hideckContact
	if json.Unmarshal(b, &out) != nil {
		return nil, fmt.Errorf("hideck contacts invalid")
	}
	return out, nil
}

func (c *hideck) smsThread(peer string) ([]hideckSMS, error) {
	// peer 可能是 +86 开头的国际格式，直接拼进 query 时 '+' 会被服务端解码成空格，
	// 导致线程永远查不到（表现为除 10086 外的短信都收不到）。必须转义。
	b, err := c.do("GET", "/api/sms/thread?device_id="+c.device+"&peer="+url.QueryEscape(peer)+"&limit=50", nil)
	if err != nil {
		return nil, err
	}
	var out []hideckSMS
	if json.Unmarshal(b, &out) != nil {
		return nil, fmt.Errorf("hideck thread invalid")
	}
	return out, nil
}

// smsDelete 永久删除一条 Hideck 历史（规格：只删历史，不动设备槽位）。
func (c *hideck) smsDelete(id string) error {
	_, err := c.do("DELETE", "/api/sms/messages/"+id, nil)
	return err
}

// smsDeleteThread 删除某个号码的整段会话历史。
func (c *hideck) smsDeleteThread(peer string) error {
	_, err := c.do("DELETE", "/api/sms/thread?device_id="+c.device+"&peer="+url.QueryEscape(peer), nil)
	return err
}

func (c *hideck) smsSend(phone, message string) error {
	_, err := c.do("POST", "/api/sms/send", map[string]any{"phone": phone, "message": message, "device_id": c.device})
	return err
}

// ---------- 模组短信直读（hideck 的 /api/sms 在本机一直返回空，短信其实都在
// 模组 SM 存储里，只能走 AT+CMGL 读；CMGF=1 文本模式下中文正文是 UCS2 hex） ----------

type moduleSMS struct {
	Index     int
	Status    string
	Sender    string
	Timestamp string
	Body      string
}

var cmglLine = regexp.MustCompile(`^\+CMGL:\s*(\d+),\s*"([^"]*)",\s*"([^"]*)",\s*(?:"[^"]*"|),\s*"([^"]*)"`)

func decodeSMSBody(body string) string {
	trimmed := strings.TrimSpace(body)
	if len(trimmed)%2 != 0 || len(trimmed) == 0 {
		return trimmed
	}
	for _, r := range trimmed {
		if !strings.ContainsRune("0123456789ABCDEFabcdef", r) {
			return trimmed
		}
	}
	raw := make([]byte, len(trimmed)/2)
	for i := 0; i < len(raw); i++ {
		v, err := strconv.ParseUint(trimmed[i*2:i*2+2], 16, 8)
		if err != nil {
			return trimmed
		}
		raw[i] = byte(v)
	}
	var b strings.Builder
	for i := 0; i+1 < len(raw); i += 2 {
		r := rune(raw[i])<<8 | rune(raw[i+1])
		if r == 0 {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func parseCMGL(raw string) []moduleSMS {
	out := []moduleSMS{}
	lines := strings.Split(raw, "\n")
	for i := 0; i < len(lines); i++ {
		m := cmglLine.FindStringSubmatch(strings.TrimSpace(lines[i]))
		if m == nil {
			continue
		}
		idx, _ := strconv.Atoi(m[1])
		item := moduleSMS{Index: idx, Status: m[2], Sender: m[3], Timestamp: m[4]}
		if i+1 < len(lines) {
			item.Body = decodeSMSBody(lines[i+1])
		}
		out = append(out, item)
	}
	return out
}

func gsmTimestamp(v string) string {
	layout := "06/01/02,15:04:05"
	base := v
	tzMinutes := 0
	if len(v) >= 5 {
		sign := v[len(v)-3]
		if sign == '+' || sign == '-' {
			q, err := strconv.Atoi(v[len(v)-2:])
			if err == nil {
				tzMinutes = q * 15
				if sign == '-' {
					tzMinutes = -tzMinutes
				}
			}
			base = v[:len(v)-3]
		}
	}
	t, err := time.ParseInLocation(layout, base, time.FixedZone("GSM", tzMinutes*60))
	if err != nil {
		return time.Now().UTC().Format("2006-01-02T15:04:05Z")
	}
	return t.UTC().Format("2006-01-02T15:04:05Z")
}

func (c *hideck) moduleSMSList() ([]moduleSMS, error) {
	if _, err := c.at("AT+CMGF=1", 4000); err != nil {
		return nil, err
	}
	raw, err := c.at(`AT+CMGL="ALL"`, 9000)
	if err != nil {
		return nil, err
	}
	return parseCMGL(raw), nil
}

func toSMS(app *hideckSMS) smsItem {
	direction := "incoming"
	if app.Type == 2 {
		direction = "outgoing"
	}
	sender := app.Sender
	if app.Type == 2 && strings.TrimSpace(app.Recipient) != "" {
		// 已发送记录的联系人应是收件人，不能回退成设备名 DJ4G。
		sender = app.Recipient
	}
	if sender == "" {
		sender = app.Peer
	}
	item := smsItem{
		Sender: sender, Content: app.Content, Timestamp: normalizeTS(app.Timestamp),
		DeliveryID: smsDeliveryID(app.ID, sender, app.Timestamp, app.Content, direction), Direction: direction,
		SimSlot: "SIM 1", AgentID: localAgentID,
	}
	if m := smsCode.FindStringSubmatch(app.Content); m != nil {
		item.Code = m[1]
	}
	return item
}

func normalizeTS(v string) string {
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05Z07:00", "2006-01-02T15:04:05", "2006-01-02 15:04:05"} {
		if t, err := time.Parse(layout, v); err == nil {
			// 统一输出中国时间，和通话记录、App 显示保持一致。
			return t.In(time.Local).Format(time.RFC3339)
		}
	}
	return time.Now().In(time.Local).Format(time.RFC3339)
}

// ---------- HTTP ----------

func vWriteJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

type server struct {
	hc   *hideck
	book *callBook
	mu   sync.Mutex
	// 同一模组的控制命令串行执行。每次写入前重新核对目标。
	controlMu sync.Mutex
	voiceAT   func(string, int) (string, error)
	callProbe statusProbe[string]
	simProbe  statusProbe[simReading]
	cAt       time.Time
	cRes      []liveCall
	cErr      string
	smsMu     sync.Mutex
	smsAt     time.Time
	smsCache  []smsItem
	smsSet    *smsSettingsStore
}

// callRefreshPoke：模组 RING/+CLIP 上报时立即刷新通话簿（毫秒级来电检测）。
var dialPreparing atomic.Bool
var callRefreshPoke = make(chan struct{}, 1)

func pokeCallRefresh() {
	select {
	case callRefreshPoke <- struct{}{}:
	default:
	}
}

// 轮询与入账保持同一顺序，缓存命中不重复入账，避免过期快照回滚状态。
func (s *server) refreshCalls(fresh bool) ([]liveCall, string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !fresh && time.Since(s.cAt) < 500*time.Millisecond {
		return s.cRes, s.cErr, s.cErr == ""
	}
	raw, err := s.voiceAT("AT+CLCC", 3000)
	if err != nil && !fresh {
		time.Sleep(120 * time.Millisecond)
		raw, err = s.voiceAT("AT+CLCC", 3000)
	}
	var calls []liveCall
	if err == nil {
		calls, err = parseCLCC(raw)
	}
	s.cAt = time.Now()
	if err != nil {
		s.book.mu.Lock()
		clear(s.book.missAt)
		s.book.mu.Unlock()
		s.cRes, s.cErr = nil, "暂时无法确认通话状态"
		return nil, s.cErr, false
	}
	// QDC507 空闲时有无号码、方向为来电的 active 幽灵槽。已观察到的
	// 隐藏来电接通后仍要跟踪，不能把它误判为空闲。
	s.book.mu.Lock()
	live := calls[:0]
	for _, c := range calls {
		if c.Direction == "incoming" && c.Number == "" && c.State == "active" && s.book.seen[c.id()] == nil {
			continue
		}
		live = append(live, c)
	}
	s.book.mu.Unlock()
	s.book.update(live)
	s.cRes, s.cErr = live, ""
	return live, "", true
}

func queryUint(r *http.Request, name string) uint64 {
	v, err := strconv.ParseUint(strings.TrimSpace(r.URL.Query().Get(name)), 10, 64)
	if err != nil {
		return 0
	}
	return v
}

func (s *server) callStatusPayload() map[string]any {
	return s.clientCallStatus(nil)
}

func (s *server) clientCallStatus(r *http.Request) map[string]any {
	var errText string
	if r == nil {
		_, errText, _ = s.refreshCalls(false)
	} else {
		var ok bool
		errText, ok = s.callProbe.read(r.Context(), 1200*time.Millisecond, func() string {
			_, msg, _ := s.refreshCalls(false)
			return msg
		})
		if !ok {
			errText = "通话状态查询超时"
		}
	}
	history, _, rev := s.book.snapshot()
	var active any
	// Only translate the snapshot sent through the authenticated App proxy.
	// Local controllers and modem guards use the native CLCC state.
	app := r != nil && strings.HasPrefix(r.Header.Get("X-AirSIM-Internal-Call-Owner"), "wlan:")
	for i := range history {
		if app && history[i].Direction == "outgoing" && history[i].State == "ringing" {
			history[i].State = "alerting"
		}
		if history[i].State == "active" || history[i].State == "dialing" || history[i].State == "ringing" || history[i].State == "alerting" || history[i].State == "incoming" || history[i].State == "waiting" || history[i].State == "held" {
			active = history[i]
			break
		}
	}
	// 同时给 agent 自带 luci 面板使用的兼容字段
	compat := []map[string]any{}
	for _, c := range history {
		compat = append(compat, map[string]any{"id": c.ID, "number": c.Number, "state": c.State, "direction": c.Direction})
	}
	persistRevision(sessionBase + rev)
	return map[string]any{
		"active":          active,
		"history":         history,
		"calls":           compat,
		"polling":         true,
		"event_driven":    true,
		"poll_interval_s": 2,
		"last_poll_error": errText,
		"dial_preparing":  dialPreparing.Load(),
		"revision":        sessionBase + rev,
	}
}

// payloadActiveID 取出 /api/calls/status 结构里的当前通话 id。
func payloadActiveID(payload map[string]any) string {
	if rec, ok := payload["active"].(callRecord); ok {
		return rec.ID
	}
	return ""
}

// parseLocalPresentationCallID 解析 App 的本地呈现身份：
//
//	local:<base64(agent_id)>:<generation>:<system_uuid>
//
// 这种 id 只在 App 内部用于 CallKit 呈现，设备端没有同名记录。
func parseLocalPresentationCallID(id string) (string, bool) {
	if !strings.HasPrefix(id, "local:") {
		return "", false
	}
	parts := strings.SplitN(id, ":", 4)
	if len(parts) < 2 || parts[1] == "" {
		return "", false
	}
	raw, err := base64.StdEncoding.DecodeString(parts[1])
	if err != nil || len(raw) == 0 {
		return "", false
	}
	return string(raw), true
}

// uniqueRingingIncomingID 返回当前唯一的响铃中来电 id；没有或多通时返回 false
// （多通时不猜，避免把 A 的推送绑定到 B 的通话上）。
func (s *server) uniqueRingingIncomingID() (string, bool) {
	_, live, _ := s.book.snapshot()
	found := ""
	for i := range live {
		c := live[i]
		if c.Direction != "incoming" {
			continue
		}
		switch c.State {
		case "incoming", "ringing", "waiting":
		default:
			continue
		}
		if found != "" {
			return "", false
		}
		found = c.id()
	}
	return found, found != ""
}

func (s *server) handleCallsStatus(w http.ResponseWriter, r *http.Request) {
	payload := s.clientCallStatus(r)
	if kind := r.Header.Get("X-AirSIM-UI"); kind == "live" || kind == "missed" {
		_, live, _ := s.book.snapshot()
		calls := make([]map[string]any, 0, len(live))
		for _, m := range live {
			calls = append(calls, map[string]any{"id": m.id(), "state": m.State, "number": m.Number, "direction": m.Direction})
		}
		payload["calls"] = calls
		if len(live) == 0 {
			payload["active"] = nil
		}
	}
	if r.Header.Get("X-AirSIM-UI") == "missed" {
		if a := s.book.archive; a != nil {
			payload["recent_missed"] = a.missed()
		} else {
			s.book.mu.Lock()
			payload["recent_missed"] = append([]callRecord(nil), s.book.missed...)
			s.book.mu.Unlock()
		}
	}
	vWriteJSON(w, 200, payload)
}

// sessionBase 取“启动时刻毫秒数”与上一轮基线的较大值，保证重启后 revision 仍单调、
// 客户端光标永远不会领先于服务端（否则会退化成立即返回、空转）。
var sessionBase uint64
var lastPersist uint64
var persistMu sync.Mutex

const baseStatePath = "/var/lib/mu300voice.revbase"

// localAgentID 必须与网关/云端心跳的 agent_id 一致：App 按来源归属短信和通话，
// 用自造的 "mu300-at" 会让消息在 App 侧找不到归属而不显示。取值来自
// <data>/agent-id（identity.go），不再写死某台设备的 ID。

// persistRevision 把“已经发给客户端的最大 revision”落盘。
// 重启时基准取 max(现在, 落盘值)，保证 revision 单调、客户端游标不会领先。
func persistRevision(v uint64) {
	persistMu.Lock()
	defer persistMu.Unlock()
	if v <= lastPersist+2 {
		return
	}
	lastPersist = v
	_ = os.WriteFile(baseStatePath, []byte(fmt.Sprintf("%d", v)), 0o644)
}

func initSessionBase() {
	sessionBase = uint64(time.Now().UnixMilli())
	if b, err := os.ReadFile(baseStatePath); err == nil {
		var v uint64
		if _, err := fmt.Sscanf(strings.TrimSpace(string(b)), "%d", &v); err == nil && v > sessionBase {
			sessionBase = v
		}
	}
	sessionBase += 1000 // 留一点余量，避免同毫秒重启
	_ = os.MkdirAll("/var/lib", 0o755)
	_ = os.WriteFile(baseStatePath, []byte(fmt.Sprintf("%d", sessionBase)), 0o644)
}

var dialNumber = regexp.MustCompile(`^[+0-9*#]{3,20}$`)

// sameDialedNumber 比较拨号输入与 CLCC 上报号码：模组可能把 +86 前缀省略、
// 把 SIP/TEL 地址改回普通号码或补 0，按后 11 位数字兜底比较（短号仍精确比较）。
func sameDialedNumber(dialed, reported string) bool {
	if dialed == reported {
		return true
	}
	if reported == "" {
		return false
	}
	a, b := last11Digits(dialed), last11Digits(reported)
	return a != "" && a == b
}

// last11Digits 取号码后 11 位（忽略 +86/0 前缀），用于判断本机号码。
func last11Digits(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	d := b.String()
	if len(d) > 11 {
		d = d[len(d)-11:]
	}
	if len(d) < 7 {
		return ""
	}
	return d
}

// 仅 loopback 提供维护探测。只返回状态码，不返回号码、短信或配对信息。
// 不能在占用期间等待控制锁再报告空闲，调用方会把迟到的结果当成当前状态。
func (s *server) maintenanceIdle(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.controlMu.TryLock() {
		w.WriteHeader(http.StatusConflict)
		return
	}
	defer s.controlMu.Unlock()
	if !smsSubmitMu.TryLock() {
		w.WriteHeader(http.StatusConflict)
		return
	}
	defer smsSubmitMu.Unlock()
	if !s.readyForDial() || audio.PrewarmReady() || recordersInUse.Load() != 0 || r.Context().Err() != nil {
		w.WriteHeader(http.StatusConflict)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// 保护在途通话，包含预热期间刚打进来的来电及轮询短暂缺失。
func (s *server) readyForDial() bool {
	calls, _, ok := s.refreshCalls(true)
	_, tracked, _ := s.book.snapshot()
	return ok && len(calls) == 0 && len(tracked) == 0 && !audio.SessionActive()
}

func (s *server) handleDial(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Number      string `json:"number"`
		OperationID string `json:"operation_id"`
		Account     string `json:"sim_account"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	if dec.Decode(&in) != nil {
		vWriteJSON(w, 409, map[string]any{"error": "通话请求格式无效"})
		return
	}
	number := strings.NewReplacer(" ", "", "-", "", "(", "", ")", "").Replace(strings.TrimSpace(in.Number))
	if !dialNumber.MatchString(number) {
		vWriteJSON(w, 409, map[string]any{"error": "请输入有效电话号码"})
		return
	}
	debugAdd("voice", "request", "拨号 "+maskPhone(number), "", traceFields(r))
	// 串行化来自云端与 VoWLAN 的重复请求。
	s.controlMu.Lock()
	defer s.controlMu.Unlock()
	if modeChanging() {
		vWriteJSON(w, 409, map[string]any{"error": "设备正在维护，未拨出"})
		return
	}
	// 同一 operation_id 重试：已成功拨出过就直接回原 call id，避免重复拨号。
	if in.OperationID != "" {
		if op, ok := lookupOperation(in.OperationID); ok {
			id := op.id
			if id == "" {
				vWriteJSON(w, 409, map[string]any{"error": "先前的拨号未确认，未重复拨号", "operation_id": in.OperationID})
				return
			}
			log.Print("duplicate dial suppressed")
			// 网关的 signedDialReceipt 要求 operation_id + android_id + backend_id
			// 齐全，缺一个就 502；重试回执必须和首次回执同形。
			fields := traceFields(r)
			if fields == nil {
				fields = map[string]string{}
			}
			fields["call_id"] = id
			fields["idempotent"] = "true"
			debugAdd("voice", "result", "拨号幂等重试 "+maskPhone(number), "", fields)
			vWriteJSON(w, 200, map[string]any{"dialing": true, "operation_id": in.OperationID, "call_id": id, "android_id": id, "backend_id": id, "idempotent": true})
			return
		}
	}
	if !s.readyForDial() || r.Context().Err() != nil {
		rememberOperation(in.OperationID, "", true)
		vWriteJSON(w, 409, map[string]any{"error": "通话尚未结束或状态未知，请稍后再拨", "operation_id": in.OperationID})
		return
	}
	dialPreparing.Store(true)
	defer dialPreparing.Store(false)
	// hideck 的顺序：每通电话都要重建一次模块语音路由（模组 PCM 不跨通话复用），
	// 然后立刻预热 ALSA 采集/播放，再下发 VOICEDial。必须先重建再预热：
	// 路由未重建时预热采到的是静音，随后再重建也救不回来；只依赖
	// guardRouteReady 判断会因 adbd 被 f_audio 隐藏而漏掉重建。
	// 纯 UAC 模式跳过模组 adb/路由，直接由 ALSA 承接。
	guardPOST(guardPrewarm + "/prewarm/stop")
	if !audio.UACOnly() {
		if _, ready := guardPrepareRoute(); !ready {
			rememberOperation(in.OperationID, "", true)
			vWriteJSON(w, 503, map[string]any{"error": "模块语音通道未就绪，未拨号", "operation_id": in.OperationID})
			return
		}
	}
	guardPOST(guardPrewarm + "/prewarm")
	if !s.readyForDial() || r.Context().Err() != nil {
		rememberOperation(in.OperationID, "", true)
		vWriteJSON(w, 409, map[string]any{"error": "通话状态已变化，已取消本次拨号", "operation_id": in.OperationID})
		return
	}
	if in.Account != "" && in.Account != "sim1" && verifySMSLine(in.Account, at) != nil {
		rememberOperation(in.OperationID, "", true)
		vWriteJSON(w, 409, map[string]any{"error": "拨号线路已变化，请核对 SIM 卡", "operation_id": in.OperationID})
		return
	}
	dialStart := time.Now()
	// 只有 QMI 未提交时才走 ATD。已发出却未收到确认时只查询，不重复拨号。
	handle, qerr := qmiDial(number)
	if qerr == errQMINotReady {
		if !s.readyForDial() || r.Context().Err() != nil {
			rememberOperation(in.OperationID, "", true)
			vWriteJSON(w, 409, map[string]any{"error": "当前无法安全拨号", "operation_id": in.OperationID})
			return
		}
		_, _ = s.voiceAT("ATD"+number+";", 20000)
	}
	// 让通话簿登记这通电话，取回它分配的唯一 id；App 之后在 /api/calls/status
	// 看到的 id 必须与回执一致，否则会被当作另一通电话而拒绝接管。
	// 号码按归一化比较（+86/SIP 格式变化）；仍匹配不上时，认领本次拨号开始后
	// 新建的呼出记录——绝不能拿"号码为空的旧 slot"或假 id 充数。
	recordID := ""
	bookDeadline := time.Now().Add(4 * time.Second)
	for time.Now().Before(bookDeadline) {
		_ = s.callStatusPayload()
		s.book.mu.Lock()
		for _, c := range s.book.seen {
			if c.Direction == "outgoing" && !c.StartedAt.Before(dialStart) && sameDialedNumber(number, c.Number) {
				recordID = c.ID
				break
			}
		}
		s.book.mu.Unlock()
		if recordID == "" {
			if id := s.book.newestOutgoingSince(dialStart); id != "" {
				recordID = id
				log.Print("outgoing call matched")
			}
		}
		if recordID != "" {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if recordID == "" {
		// 没有绑定的呼出时绝不清空其它来电，也不把超时等同于未拨出。
		rememberOperation(in.OperationID, "", false)
		vWriteJSON(w, 502, map[string]any{"error": "未确认拨号结果，请检查通话状态，勿重复拨号", "operation_id": in.OperationID})
		return
	}
	if qerr == nil {
		s.book.bindDial(recordID, handle)
	}
	rememberOperation(in.OperationID, recordID, false)
	if strings.EqualFold(r.Header.Get("X-AirSIM-Command-Source"), "cloud") {
		noteMediaSource(recordID, "cloud")
	}
	log.Print("outgoing call submitted")
	fields := traceFields(r)
	if fields == nil {
		fields = map[string]string{}
	}
	fields["call_id"] = recordID
	debugAdd("voice", "result", "拨号已发起 "+maskPhone(number), "", fields)
	vWriteJSON(w, 200, map[string]any{
		"dialing": true, "operation_id": in.OperationID,
		"android_id": recordID, "backend_id": recordID, "call_id": recordID,
	})
}

// 每条控制命令同时核对当前 CLCC 和通话簿的完整生命周期 ID。
func (s *server) controlTarget(calls []liveCall, id string) (liveCall, bool) {
	_, tracked, _ := s.book.snapshot()
	for _, current := range tracked {
		if id == "" || current.ID != id {
			continue
		}
		for _, c := range calls {
			if c.Index == current.Index && !replacedCall(current, c) {
				c.ID = id
				return c, true
			}
		}
	}
	return liveCall{}, false
}

// 已发送的命令只复查，不能仅因串口超时就对新的通话补发全局挂断。
func (s *server) confirmAction(action string, target liveCall) bool {
	absent := 0
	for _, delay := range []time.Duration{60, 120, 180, 260, 400, 500} {
		time.Sleep(delay * time.Millisecond)
		live, _, ok := s.refreshCalls(true)
		if !ok {
			return false
		}
		c, found := s.controlTarget(live, target.ID)
		if action == "answer" {
			if found && c.State == "active" {
				return true
			}
		} else if !found {
			absent++
			if absent >= 2 {
				s.book.forceEndTarget(target.ID)
				return true
			}
		} else {
			absent = 0
		}
	}
	return false
}

func (s *server) handleControl(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			CallID string `json:"call_id"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048)).Decode(&in) != nil {
			vWriteJSON(w, 400, map[string]any{"error": "通话请求格式无效"})
			return
		}
		s.controlMu.Lock()
		defer s.controlMu.Unlock()
		fail := func(msg string) { vWriteJSON(w, 409, map[string]any{"error": msg, "call_id": in.CallID}) }
		cloud := strings.EqualFold(r.Header.Get("X-AirSIM-Command-Source"), "cloud")
		live, _, ok := s.refreshCalls(true)
		if !ok || r.Context().Err() != nil {
			fail("通话状态暂不可用")
			return
		}
		// 上游 iOS 的后台本地接听路径可能省略 ID，仅兼容唯一响铃来电。
		if in.CallID == "" && !cloud && action == "answer" && len(live) == 1 {
			in.CallID, _ = s.uniqueRingingIncomingID()
		}
		if in.CallID == "" {
			fail("缺少目标通话")
			return
		}
		field := map[string]string{"hangup": "hung_up", "reject": "rejected", "answer": "answered"}[action]
		target, found := s.controlTarget(live, in.CallID)
		if !found {
			if action != "answer" {
				history, _, _ := s.book.snapshot()
				for _, h := range history {
					if h.ID == in.CallID && h.State == "ended" {
						vWriteJSON(w, 200, map[string]any{field: true, "call_id": in.CallID, "already_ended": true})
						return
					}
				}
			}
			fail("目标通话不存在或已结束")
			return
		}
		ringing := target.Direction == "incoming" && (target.State == "incoming" || target.State == "waiting" || target.State == "ringing")
		cmd := "ATH"
		if action == "answer" {
			if len(live) != 1 {
				fail("多通电话并存，请先结束另一通")
				return
			}
			if target.Direction == "outgoing" || target.State == "active" || target.State == "held" {
				// 云端向呼出发送 answer 仅用于接管媒体。重复接听不能改写另一条链路的媒体归属。
				if target.Direction == "outgoing" && cloud {
					noteMediaSource(in.CallID, "cloud")
				}
				vWriteJSON(w, 200, map[string]any{field: true, "backend_id": in.CallID, "call_id": in.CallID, "already_active": true})
				return
			}
			if !ringing {
				fail("没有可接听的来电")
				return
			}
			source := "vowlan"
			if cloud {
				source = "cloud"
				_ = os.Remove("/run/airsim-audio-host")
			}
			_ = os.WriteFile("/run/airsim-answer-source", []byte(source), 0600)
			noteMediaSource(in.CallID, source)
			go guardPOST(guardPrewarm + "/prewarm")
			cmd = "ATA"
		} else {
			if action == "reject" && !ringing {
				fail("来电已不在响铃，拒接已取消")
				return
			}
			if len(live) > 1 {
				cmd = fmt.Sprintf("AT+CHLD=1%d", target.Index)
			}
		}
		_, err := s.voiceAT(cmd, 5000)
		// 仅在 ATH 明确被拒且再次确认是同一通单路呼叫时才回退。
		if cmd == "ATH" && err != nil && strings.HasPrefix(err.Error(), "AT error:") {
			now, _, valid := s.refreshCalls(true)
			cur, same := s.controlTarget(now, in.CallID)
			if valid && len(now) == 1 && same && cur.State == target.State && r.Context().Err() == nil {
				_, _ = s.voiceAT("AT+CHUP", 4000)
			}
		}
		if !s.confirmAction(action, target) {
			fail("尚未确认通话状态变化，请查看当前通话")
			return
		}
		debugAdd("voice", "result", controlActionLabel(action)+"已确认", "", debugCallFields(r, in.CallID))
		vWriteJSON(w, 200, map[string]any{field: true, "backend_id": in.CallID, "call_id": in.CallID})
	}
}

func (s *server) handleDTMF(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Digit  string `json:"digit"`
		CallID string `json:"call_id"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 512)).Decode(&in) != nil || len(in.Digit) != 1 || !strings.Contains("0123456789*#ABCD", in.Digit) {
		vWriteJSON(w, 400, map[string]any{"error": "无效的电话按键"})
		return
	}
	s.controlMu.Lock()
	defer s.controlMu.Unlock()
	live, _, ok := s.refreshCalls(true)
	_, match := s.controlTarget(live, in.CallID)
	if !ok || len(live) != 1 || live[0].State != "active" || (in.CallID != "" && !match) || r.Context().Err() != nil {
		vWriteJSON(w, 409, map[string]any{"error": "当前通话无法发送按键"})
		return
	}
	if out, err := s.voiceAT("AT+VTS="+in.Digit, 4000); err != nil || strings.TrimSpace(out) != "OK" {
		vWriteJSON(w, 502, map[string]any{"error": "按键发送未确认"})
		return
	}
	vWriteJSON(w, 200, map[string]any{"ok": true})
}

// ---------- 短信设置（auto_cleanup_me） ----------

const smsSettingsPath = "/root/mu300voice-sms-settings.json"

type smsSettingsStore struct {
	mu   sync.Mutex
	Auto bool
}

var sharedSMSSettings = sync.OnceValue(loadSMSSettings)

func loadSMSSettings() *smsSettingsStore {
	st := &smsSettingsStore{Auto: true}
	if b, err := os.ReadFile(smsSettingsPath); !os.IsNotExist(err) {
		st.Auto = false
		var v struct {
			AutoCleanup *bool `json:"auto_cleanup_me"`
		}
		if json.Unmarshal(b, &v) == nil && v.AutoCleanup != nil {
			st.Auto = *v.AutoCleanup
		}
	}
	return st
}

func (st *smsSettingsStore) get() bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.Auto
}

func (st *smsSettingsStore) set(v bool) error {
	st.mu.Lock()
	defer st.mu.Unlock()
	if err := savePrivateJSON(smsSettingsPath, map[string]bool{"auto_cleanup_me": v}); err != nil {
		return err
	}
	st.Auto = v
	return nil
}

func (s *server) handleSMS(w http.ResponseWriter, r *http.Request) {
	msgs, ok := writePhoneInbox(w, r)
	if !ok {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Write([]byte("["))
	enc := json.NewEncoder(w)
	for i, m := range msgs {
		if i > 0 {
			w.Write([]byte(","))
		}
		if enc.Encode(phoneSMS(m)) != nil {
			return
		}
	}
	w.Write([]byte("]"))
}

func requestSMSRefresh(w http.ResponseWriter, r *http.Request) {
	select {
	case smsRescan <- "phone":
	default:
	}
	vWriteJSON(w, 200, map[string]any{"ok": true, "queued": true, "deferred": callActiveFlag.Load()})
}

func (s *server) handleSMSStatus(w http.ResponseWriter, r *http.Request) {
	pollErr, last := smsHealth.status()
	vWriteJSON(w, 200, map[string]any{
		"auto_cleanup_me": s.smsSet == nil || s.smsSet.get(), "count": len(db.list()), "last_poll_error": pollErr,
		"backend": map[string]any{"source": "native", "last_success_at": last},
	})
}

func (s *server) handleSMSSend(w http.ResponseWriter, r *http.Request) {
	var in struct {
		smsTargetLine
		Phone   string `json:"phone"`
		Message string `json:"message"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&in) != nil {
		vWriteJSON(w, 200, map[string]any{"error": "短信内容格式无效"})
		return
	}
	phone := strings.NewReplacer(" ", "", "-", "", "(", "", ")", "").Replace(strings.TrimSpace(in.Phone))
	if !smsTarget.MatchString(phone) || strings.TrimSpace(in.Message) == "" {
		vWriteJSON(w, 400, map[string]any{"error": "号码或短信内容无效"})
		return
	}
	segments, err := sendSMSOnLine(phone, in.Message, in.smsTargetLine)
	if err != nil {
		result := smsFailure(segments, err)
		debugAdd("sms", "error", "短信未确认", result["error"].(string), traceFields(r))
		// AirSIM reads the error message only for non-2xx responses.
		vWriteJSON(w, 502, result)
		return
	}
	runes := len([]rune(in.Message))
	log.Printf("sms submitted chars=%d segments=%d", runes, segments)
	fields := traceFields(r)
	if fields == nil {
		fields = map[string]string{}
	}
	fields["segments"] = strconv.Itoa(segments)
	fields["chars"] = strconv.Itoa(runes)
	debugAdd("sms", "result", "短信提交成功", "", fields)
	vWriteJSON(w, 200, map[string]any{"sent": true, "segments": segments})
}

// runVoiceServer 在同一进程内提供 App 协议（原本独立进程的 mu300voice）。
func runVoiceServer(listen, phone string) {
	hc := &hideck{device: "DJ4G", phone: phone}
	initSessionBase()
	a := openArchive(filepath.Join(envOr("AIRSIM_DATA_DIR", smsDataDir), "call-history.json"))
	recordingArchive.Store(a)
	s := &server{hc: hc, voiceAT: hc.at, book: &callBook{archive: a}, smsSet: sharedSMSSettings()}
	voiceBook.Store(s.book)
	a.current = s.book.uniqueAudioID
	audio.SetReportObserver(a.current, a.saveQuality)
	go func() {
		for range callRefreshPoke {
			_ = s.callStatusPayload()
		}
	}()

	cloudAgentTarget, _ := url.Parse("http://127.0.0.1:8576")
	cloudAgentProxy := httputil.NewSingleHostReverseProxy(cloudAgentTarget)
	cloudAgentProxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		log.Printf("cloud agent proxy %s failed: %v", r.URL.Path, err)
		vWriteJSON(w, 502, map[string]any{"error": "cloud_agent_unavailable"})
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) {
		out := healthIdentity()
		out["call_status_timeouts"] = s.callProbe.timeouts.Load()
		out["sim_status_timeouts"] = s.simProbe.timeouts.Load()
		_, failures, _ := modemHealth()
		out["at_consecutive_failures"] = failures
		vWriteJSON(w, 200, out)
	})
	// App「Verbose 日志调试」的手动读取入口（网关鉴权后转发到本机 8575）。
	mux.HandleFunc("/api/debug", s.handleDebug)
	mux.HandleFunc("/api/debug/clear", s.handleDebugClear)
	mux.HandleFunc("/api/debug/end", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			ID string `json:"id"`
		}
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 512)).Decode(&in)
		if in.ID == "" {
			vWriteJSON(w, 200, map[string]any{"error": "缺少 id"})
			return
		}
		now := ts(time.Now().UTC())
		s.book.mu.Lock()
		s.book.history = append(s.book.history, callRecord{ID: in.ID, Index: 0, Direction: "outgoing", State: "ended", StartedAt: now, UpdatedAt: now, EndedAt: &now, AndroidID: in.ID})
		for k, v := range s.book.seen {
			if v.id() == in.ID {
				delete(s.book.seen, k)
			}
		}
		s.book.rev++
		s.book.mu.Unlock()
		vWriteJSON(w, 200, map[string]any{"ok": true})
	})
	mux.HandleFunc("/api/calls/status", s.handleCallsStatus)
	mux.HandleFunc("GET /maintenance/idle", s.maintenanceIdle)
	registerWebSMS(mux, db)
	a.register(mux)
	registerLibrary(mux, recordDir)
	mux.HandleFunc("/api/calls/early-media", func(w http.ResponseWriter, r *http.Request) {
		callID := r.URL.Query().Get("call_id")
		s.refreshCalls(false)
		history, _, _ := s.book.snapshot()
		for _, c := range history {
			if c.ID != callID {
				continue
			}
			if c.Direction == "outgoing" && (c.State == "dialing" || c.State == "alerting" || c.State == "ringing") {
				// 前置条件：守护已用 hideck adb 建立随行号同款模块语音路由
				// （mavo-pcm-bridge + f_audio），UAC 采集才能拿到接通前的
				// 回铃音/运营商提示音。路由就绪时开放早媒体。
				vWriteJSON(w, 200, map[string]any{
					"call_id": callID, "native_early_media": true, "state": c.State,
				})
				return
			}
			vWriteJSON(w, 410, map[string]any{"error": "no early media", "state": c.State})
			return
		}
		vWriteJSON(w, 404, map[string]any{"error": "call not found"})
	})
	mux.HandleFunc("/api/calls/dial", s.handleDial)
	mux.HandleFunc("/api/calls/answer", s.handleControl("answer"))
	mux.HandleFunc("/api/calls/hangup", s.handleControl("hangup"))
	mux.HandleFunc("/api/calls/reject", s.handleControl("reject"))
	mux.HandleFunc("/api/calls/dtmf", s.handleDTMF)
	mux.HandleFunc("/api/calls/audio/record", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Action string `json:"action"`
		}
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, 512)).Decode(&in) != nil || (in.Action != "start" && in.Action != "stop") {
			vWriteJSON(w, 200, map[string]any{"recording": false, "error": "invalid recording action"})
			return
		}
		req, _ := http.NewRequestWithContext(r.Context(), http.MethodPost, "http://127.0.0.1:8593/"+in.Action, nil)
		resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
		if err != nil {
			vWriteJSON(w, 502, map[string]any{"recording": false, "error": err.Error()})
			return
		}
		defer resp.Body.Close()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	})
	mux.HandleFunc("/api/calls/operation", func(w http.ResponseWriter, r *http.Request) {
		op := r.URL.Query().Get("operation_id")
		record, ok := lookupOperation(op)
		callID := record.id
		if !ok || callID == "" {
			// 未确认或拨号被拒：协议要求身份字段留空、状态 unknown。
			status := "unknown"
			if record.rejected {
				status = "rejected"
			}
			vWriteJSON(w, 200, map[string]any{"version": 1, "operation_id": op, "status": status, "call_state": "unknown"})
			return
		}
		payload := s.clientCallStatus(r)
		if active, isCall := payload["active"].(callRecord); isCall && active.ID == callID {
			vWriteJSON(w, 200, map[string]any{
				"version": 1, "operation_id": op, "status": "confirmed",
				"android_id": callID, "backend_id": callID,
				"call_state": operationCallState(active.State),
			})
			return
		}
		if history, isHist := payload["history"].([]callRecord); isHist {
			for _, h := range history {
				if h.ID != callID {
					continue
				}
				ended := ""
				if h.EndedAt != nil {
					ended = *h.EndedAt
				}
				vWriteJSON(w, 200, map[string]any{
					"version": 1, "operation_id": op, "status": "confirmed",
					"android_id": callID, "backend_id": callID,
					"call_state": "ended", "ended_at": ended,
				})
				return
			}
		}
		// 已确认但当前查不到该通话：不能带身份声称 unknown，否则网关拒绝签名。
		vWriteJSON(w, 200, map[string]any{"version": 1, "operation_id": op, "status": "unknown", "call_state": "unknown"})
	})
	mux.HandleFunc("/api/calls/audio/mute", func(w http.ResponseWriter, r *http.Request) {
		// 麦克风静音由 App 本地执行；这里只确认状态，避免 App 收到 404。
		var in struct {
			Muted bool `json:"muted"`
		}
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&in)
		vWriteJSON(w, 200, map[string]any{"ok": true, "muted": in.Muted})
	})
	var warmRequest atomic.Bool
	mux.HandleFunc("/api/calls/audio/host/warmup", func(w http.ResponseWriter, r *http.Request) {
		host := audioHostConfig()
		if r.Method == http.MethodPost && callActiveFlag.Load() && !audio.SessionActive() && host["warmup_state"] == "idle" && os.Getenv("AIRSIM_NO_PREWARM") == "" && warmRequest.CompareAndSwap(false, true) {
			// Never hold up answer signalling while the audio guard starts.
			go func() {
				defer warmRequest.Store(false)
				if callActiveFlag.Load() && !audio.SessionActive() && audio.WarmupState() == "idle" {
					guardPOST(guardPrewarm + "/prewarm")
				}
			}()
			host["warmup_requested"] = true
			host["warmup_state"] = "requested"
		} else {
			host["warmup_requested"] = warmRequest.Load() || host["warmup_state"] == "requested"
		}
		vWriteJSON(w, 200, host)
	})
	mux.HandleFunc("/api/calls/media-owner", func(w http.ResponseWriter, r *http.Request) {
		callID := r.URL.Query().Get("call_id")
		owner, reason := mediaOwner(callID)
		vWriteJSON(w, 200, map[string]any{"owner": owner, "reason": reason, "call_id": callID})
	})
	mux.HandleFunc("/api/calls/audio/host/register", func(w http.ResponseWriter, r *http.Request) {
		// App 用 enabled 声明是否由 iPhone 接管音频（VoWLAN 通话时 enabled=true）。
		// 云端媒体桥据此让路，避免抢占唯一的 PCM 端点——这是原版协议里的媒体归属信号。
		var in struct {
			Enabled bool `json:"enabled"`
		}
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048)).Decode(&in)
		if in.Enabled {
			noteHostRegistered()
			_ = os.WriteFile("/run/airsim-audio-host", []byte("iphone"), 0644)
		} else {
			_ = os.Remove("/run/airsim-audio-host")
		}
		vWriteJSON(w, 200, map[string]any{"ok": true, "audio_available": audioHostConfig()["audio_available"], "registered": in.Enabled})
	})
	mux.HandleFunc("/api/calls/audio/host/config", func(w http.ResponseWriter, r *http.Request) {
		vWriteJSON(w, 200, audioHostConfig())
	})
	mux.HandleFunc("/api/system/power", func(w http.ResponseWriter, r *http.Request) {
		// 移植自作者 agent 的 /api/system/power：只读 sysfs 的温度/电源遥测。
		vWriteJSON(w, 200, cachedPower())
	})
	mux.HandleFunc("/api/status", s.handleSIMStatus)
	// 长轮询：等到 revision 变化或超时才返回，避免 App 端空转高频重连（也避免把
	// 网关连接数打满）。
	mux.HandleFunc("/api/calls/events", func(w http.ResponseWriter, r *http.Request) {
		after := queryUint(r, "after")
		timeout := queryUint(r, "timeout_ms")
		if timeout == 0 || timeout > 25000 {
			timeout = 25000
		}
		deadline := time.Now().Add(time.Duration(timeout) * time.Millisecond)
		for {
			payload := s.clientCallStatus(r)
			// after != rev 时立即返回：
			//  - rev > after：有新数据
			//  - rev < after：App 用了无效游标（如 18446744073709551615），
			//    此时应立刻给当前状态，否则 App 要等满整个长轮询超时（25 秒），
			//    界面会一直停在「尚未接通」。
			if rev, _ := payload["revision"].(uint64); rev != after || !time.Now().Before(deadline) {
				vWriteJSON(w, 200, payload)
				return
			}
			select {
			case <-r.Context().Done():
				return
			case <-time.After(300 * time.Millisecond):
			}
		}
	})
	mux.HandleFunc("/api/events", func(w http.ResponseWriter, r *http.Request) {
		after := queryUint(r, "after")
		timeout := queryUint(r, "timeout_ms")
		if timeout == 0 || timeout > 25000 {
			timeout = 25000
		}
		deadline := time.Now().Add(time.Duration(timeout) * time.Millisecond)
		for {
			call := s.clientCallStatus(r)
			rev, _ := call["revision"].(uint64)
			smsVersion := db.smsRevision()
			rev += smsVersion
			persistRevision(rev)
			// rev != after 立即返回（含 App 用无效游标 MAX 的情况，见 /api/calls/events）。
			if rev != after || !time.Now().Before(deadline) {
				_, pending := db.progress(smsReader(r))
				vWriteJSON(w, 200, map[string]any{
					"revision": rev, "sms_revision": sessionBase + smsVersion, "sms_pending": pending, "call": call,
				})
				return
			}
			select {
			case <-r.Context().Done():
				return
			case <-time.After(300 * time.Millisecond):
			}
		}
	})
	// App 在处理云端来电前会调用这里，把云端 call_id/call_uuid 映射到本地在途通话。
	// 缺少该接口时 App 会报「当前网关缺少云端与局域网通话身份映射接口」并拒绝接听。
	mux.HandleFunc("/api/calls/resolve", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			CallID     string `json:"call_id"`
			CallUUID   string `json:"call_uuid"`
			Generation string `json:"generation"`
		}
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in)
		payload := s.clientCallStatus(r)
		activeID := payloadActiveID(payload)
		if activeID != "" && activeID == in.CallID && payload["last_poll_error"] == "" {
			vWriteJSON(w, 200, payload)
			return
		}
		// App 对“本机呈现”的来电会发 local:<base64(agent)>:<generation>:<uuid> 这种
		// 展示身份（CallKit 侧 UUID 由 App 持有），设备端没有同 id 的记录。原来的
		// 严格比较会 409，App 随即判定身份未绑定、复用会话再上报一次 CallKit，
		// 触发 incomingcall 2（UUID 已存在），之后按钮就是 requesttransaction 4/5。
		// 这里按“agent 归属 + 当前唯一响铃来电”绑定；有多通或没有则不猜，保持 409。
		if agentID, ok := parseLocalPresentationCallID(in.CallID); ok {
			if agentID != localAgentID {
				log.Print("call identity not confirmed")
				vWriteJSON(w, 409, map[string]any{"error": "call identity mismatch"})
				return
			}
			deadline := time.Now().Add(1500 * time.Millisecond)
			for {
				// 每次重查 CLCC：推送和 CLCC/URC 落账之间有几百毫秒窗口，
				// 只读缓存会把这个竞态又变成 409。
				payload = s.clientCallStatus(r)
				if id, ok := s.uniqueRingingIncomingID(); ok && id == payloadActiveID(payload) && payload["last_poll_error"] == "" {
					log.Print("incoming call bound")
					vWriteJSON(w, 200, payload)
					return
				}
				if time.Now().After(deadline) {
					break
				}
				time.Sleep(150 * time.Millisecond)
			}
			log.Print("call identity not confirmed")
			vWriteJSON(w, 409, map[string]any{"error": "call identity mismatch"})
			return
		}
		if activeID == "" {
			log.Print("call identity not confirmed")
			vWriteJSON(w, 409, map[string]any{"error": "call not found"})
			return
		}
		log.Print("call identity not confirmed")
		vWriteJSON(w, 409, map[string]any{"error": "call identity mismatch"})
	})

	mux.HandleFunc("/api/sms/delete", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Index int  `json:"index"`
			All   bool `json:"all"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		del := db.deleteByID
		deleted := 0
		list := db.list()
		if in.All {
			for _, m := range list {
				if del(m.ID) {
					deleted++
				}
			}
		} else if in.Index >= 1 && in.Index <= len(list) {
			if del(list[in.Index-1].ID) {
				deleted = 1
			}
		}
		writeJSON(w, 200, map[string]any{"ok": true, "deleted": deleted})
	})
	mux.HandleFunc("/api/sms", s.handleSMS)
	mux.HandleFunc("/api/sms/status", s.handleSMSStatus)
	mux.HandleFunc("/api/sms/send", s.handleSMSSend)
	mux.HandleFunc("/api/sms/ack", s.handleSMSAck)
	mux.HandleFunc("/api/sms/refresh", requestSMSRefresh)
	mux.HandleFunc("/api/sms/settings", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch || r.Method == http.MethodPost {
			var in struct {
				AutoCleanup *bool `json:"auto_cleanup_me"`
			}
			if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in) == nil && in.AutoCleanup != nil {
				if s.smsSet.set(*in.AutoCleanup) != nil {
					vWriteJSON(w, 500, map[string]string{"error": "无法保存短信设置"})
					return
				}
				log.Printf("sms settings: auto_cleanup_me=%v", *in.AutoCleanup)
			}
		}
		vWriteJSON(w, 200, map[string]any{"auto_cleanup_me": s.smsSet.get()})
	})
	mux.HandleFunc("/api/sms/clear-module", func(w http.ResponseWriter, r *http.Request) {
		// 真清空：逐个会话删除 Hideck 历史。
		contacts, err := s.hc.smsContacts()
		if err != nil {
			vWriteJSON(w, 502, map[string]any{"ok": false, "error": err.Error()})
			return
		}
		deleted := 0
		for _, ct := range contacts {
			if err := s.hc.smsDeleteThread(ct.Peer); err != nil {
				continue
			}
			deleted++
		}
		log.Printf("sms clear-module: threads=%d", deleted)
		vWriteJSON(w, 200, map[string]any{"ok": true, "threads": deleted})
	})
	// 云端注册、心跳状态与模式由完整官方 Agent 侧车处理；其余本地 API 仍走本桥。
	for _, path := range []string{"/api/push/register", "/api/push/status", "/api/push/heartbeat", "/api/push/mode"} {
		mux.HandleFunc(path, cloudAgentProxy.ServeHTTP)
	}
	mux.HandleFunc("/api/calls/history/ack", func(w http.ResponseWriter, r *http.Request) {
		// iOS 删除通话记录后调用这里，之前是空实现，导致记录被下一次 /api/calls/status 原样带回。
		var in struct {
			IDs []string `json:"ids"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&in)
		removed := s.book.ack(in.IDs)
		vWriteJSON(w, 200, map[string]any{"ok": true, "removed": removed})
	})
	mux.HandleFunc("/api/sim/identity", func(w http.ResponseWriter, r *http.Request) {
		vWriteJSON(w, 200, map[string]any{"phone_number": hc.number()})
	})
	mux.HandleFunc("/api/sim/signal", func(w http.ResponseWriter, r *http.Request) {
		owner := currentOwner()
		resp, err := hc.at("AT+CSQ", 4000)
		if err != nil {
			vWriteJSON(w, 502, map[string]any{"error": err.Error()})
			return
		}
		rssi, ber := -1, -1
		if i := strings.Index(resp, "+CSQ:"); i >= 0 {
			fields := strings.FieldsFunc(resp[i+5:], func(c rune) bool { return c == ',' || c == '\n' || c == '\r' || c == ' ' })
			if len(fields) >= 2 {
				if v, e := strconv.Atoi(strings.TrimSpace(fields[0])); e == nil {
					rssi = v
				}
				ber, _ = strconv.Atoi(strings.TrimSpace(fields[1]))
			}
		}
		if rssi < 0 || rssi > 31 {
			vWriteJSON(w, 502, map[string]any{"error": "csq unavailable", "raw": strings.TrimSpace(resp)})
			return
		}
		level := radioLevel(-113 + 2*rssi)
		rememberSignal(owner, -113+2*rssi, time.Now())
		vWriteJSON(w, 200, map[string]any{
			"rssi": rssi, "ber": ber, "level": level,
			"dbm":            -113 + 2*rssi,
			"observed_at_ms": time.Now().UnixMilli(),
		})
	})
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) { vWriteJSON(w, 200, map[string]string{"status": "ok"}) })
	srv := &http.Server{Addr: listen, Handler: mux, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 90 * time.Second}
	log.Fatal(serveVoice(srv, func() { go supervise("simheartbeat", runSIMHeartbeatPublisher) }))
}

// Bind the loopback port before starting the first SIM heartbeat. Starting
// it alongside the modem used to miss the first 20-second publishing cycle.
func serveVoice(srv *http.Server, ready func()) error {
	ln, err := net.Listen("tcp", srv.Addr)
	if err != nil {
		return err
	}
	defer ln.Close()
	log.Printf("voice server listening on %s (in-process AT)", ln.Addr())
	ready()
	return srv.Serve(ln)
}

type dialResult struct {
	id       string
	rejected bool
}

var (
	opMu  sync.Mutex
	opLog = map[string]dialResult{} // operation_id -> call_id（空串表示未取得确认，禁止重拨）
	opSeq []string
)

func rememberOperation(op, callID string, rejected bool) {
	if op == "" {
		return
	}
	opMu.Lock()
	opLog[op] = dialResult{callID, rejected}
	opSeq = append(opSeq, op)
	if len(opSeq) > 32 {
		delete(opLog, opSeq[0])
		opSeq = opSeq[1:]
	}
	opMu.Unlock()
}

func lookupOperation(op string) (dialResult, bool) {
	opMu.Lock()
	defer opMu.Unlock()
	v, ok := opLog[op]
	return v, ok
}

func operationCallState(state string) string {
	switch state {
	case "dialing":
		return "dialing"
	case "ringing", "incoming", "waiting", "alerting":
		return "alerting"
	case "active":
		return "active"
	case "held":
		return "held"
	default:
		return "unknown"
	}
}

// smsDeliveryID 生成全局唯一且稳定的投递 ID。
// 不能用 agent 的数值 ID：agent 重启后 ID 会从头再来，App 会把它当成
// 以前删除过的旧消息而过滤掉（表现为“发出去的短信不显示”）。
func smsDeliveryID(agentID int64, sender, timestamp, content, direction string) string {
	sum := sha256.Sum256([]byte(sender + "\x00" + timestamp + "\x00" + content + "\x00" + direction))
	// Older archives retain the original ID across upgrades.
	return fmt.Sprintf("hideck-%d-%s", agentID, hex.EncodeToString(sum[:8]))
}

// parseCSQSignal 解析 AT+CSQ：rssi 0..31 → dBm = -113 + 2*rssi；99 表示未知。
func parseCSQSignal(raw string) (int, bool) {
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "+CSQ:") {
			continue
		}
		fields := strings.Split(strings.TrimPrefix(line, "+CSQ:"), ",")
		if len(fields) == 0 {
			return 0, false
		}
		rssi, err := strconv.Atoi(strings.TrimSpace(fields[0]))
		if err != nil || rssi < 0 || rssi > 31 {
			return 0, false
		}
		return -113 + 2*rssi, true
	}
	return 0, false
}

// parseCREGStatus 解析 AT+CREG?：stat 1/5 为已注册。
func parseCREGStatus(raw string) (text, state string, ok bool) {
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "+CREG:") {
			continue
		}
		fields := strings.Split(strings.TrimPrefix(line, "+CREG:"), ",")
		if len(fields) < 2 {
			return "", "", false
		}
		stat, err := strconv.Atoi(strings.TrimSpace(fields[1]))
		if err != nil {
			return "", "", false
		}
		switch stat {
		case 1, 5:
			return "已注册", "registered", true
		case 2:
			return "搜索中", "searching", true
		case 3:
			return "注册被拒", "denied", true
		case 0:
			return "未注册", "unregistered", true
		default:
			return "状态未知", "unknown", true
		}
	}
	return "", "", false
}

var operatorCache struct {
	owner string
	mu    sync.Mutex
	at    time.Time
	name  string
}

// cachedOperator 每 60 秒读一次 AT+COPS?，避免状态轮询频繁占用串口。
func cachedOperator(c *hideck) string {
	operatorCache.mu.Lock()
	defer operatorCache.mu.Unlock()
	owner := currentOwner()
	if owner == operatorCache.owner && time.Since(operatorCache.at) < time.Minute {
		return operatorCache.name
	}
	operatorCache.owner = owner
	operatorCache.at = time.Now()
	operatorCache.name = ""
	raw, err := c.at("AT+COPS?", 2000)
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "+COPS:") {
			continue
		}
		fields := strings.Split(strings.TrimPrefix(line, "+COPS:"), ",")
		if len(fields) >= 3 {
			name := strings.Trim(strings.TrimSpace(fields[2]), `"`)
			operatorCache.name = operatorDisplayName(name)
		}
	}
	return operatorCache.name
}

// operatorDisplayName 把 PLMN 数字映射成可显示的名称。
func operatorDisplayName(name string) string {
	switch name {
	case "46000", "46002", "46004", "46007", "46008":
		return "中国移动"
	case "46001", "46006", "46009":
		return "中国联通"
	case "46003", "46005", "46011":
		return "中国电信"
	}
	return name
}

// ---------- 媒体归属（VoWLAN vs 云端） ----------
// 单一裁决者：mu300voice 按 call_id 记录「谁拥有这通的 PCM」，云端媒体桥直接
// 询问本服务，不再依赖 /run 下的临时文件与时效猜测。

var (
	mediaMu      sync.Mutex
	mediaPerCall = map[string]string{} // call_id -> "cloud" | "vowlan"
	mediaHostAt  time.Time
)

func noteMediaSource(callID, source string) {
	mediaMu.Lock()
	defer mediaMu.Unlock()
	if callID != "" {
		mediaPerCall[callID] = source
		if len(mediaPerCall) > 64 {
			for k := range mediaPerCall {
				delete(mediaPerCall, k)
				break
			}
		}
	}
	if source == "cloud" {
		mediaHostAt = time.Time{}
	}
}

func noteHostRegistered() {
	mediaMu.Lock()
	mediaHostAt = time.Now()
	mediaMu.Unlock()
}

// mediaOwner 返回 "cloud" 或 "app"：app 表示 iPhone 自己接管 PCM（VoWLAN）。
func mediaOwner(callID string) (owner, reason string) {
	mediaMu.Lock()
	defer mediaMu.Unlock()
	src := mediaPerCall[callID]
	hostFresh := !mediaHostAt.IsZero() && time.Since(mediaHostAt) < 2*time.Minute
	switch {
	case src == "cloud":
		return "cloud", "call answered via relay"
	case hostFresh:
		return "app", "iPhone registered as audio host"
	case src == "vowlan":
		return "app", "answered via VoWLAN"
	default:
		return "cloud", "default (cloud bridge only runs for cloud media)"
	}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}

// The signed direct pairing supplies the network endpoint. Do not invent
// another PCM host. The route and actual frame counters have separate states.
func audioHostConfig() map[string]any {
	_, err := audio.Discover()
	available := err == nil && audio.CheckTools() == nil
	warmState := audio.WarmupState()
	warm := warmState == "ready"
	counts := audio.HostStatistics()
	running := counts != nil
	ready := running && counts["uplink_frames"] != int64(0) && counts["downlink_frames"] != int64(0)
	problem := ""
	if warmState == "failed" && !running {
		problem = "音频预热未成功"
	} else if !available && !warm && !running {
		problem = "未检测到可用音频设备或工具"
	}
	return map[string]any{
		"ok": true, "audio_available": available || running || warm, "vendor_id": 0x2c7c, "product_id": 0x0125, "location_id": 0x001d0000,
		"route_ready": warm || running, "route_session_ready": ready, "route_running": running, "route_error": problem,
		"statistics_available": running, "statistics": counts, "warmed_up": warm, "warmup_state": warmState,
		"channels": 1, "frame_ms": 20, "codec": "pcm_s16le", "sample_rate": 8000, "frame_bytes": 320, "mode": "local",
	}
}

// Product metadata is identical on LAN and Relay. Do not use the SIM number,
// the router hostname or a serial number as the device name.
func baseIdentity() map[string]any {
	return map[string]any{"ok": true, "version": 1, "phone_number": "", "agent_id": localAgentID, "device_name": deviceprofile.Name, "manufacturer": deviceprofile.Manufacturer, "model": deviceprofile.Model, "agent_kind": "standalone", "runtime_profile": "mu300-openwrt", "canonical_call_ids": true, "sim_slots": []any{}}
}

func deviceStatusIdentity(hc *hideck) map[string]any {
	out := baseIdentity()
	d := hc.deviceInfo()
	if d.iccid == "" || !d.simInserted {
		return out
	}
	owner := smsDigest("SIM", d.iccid)
	if currentOwner() != owner {
		return out
	}
	// A configured fallback may belong to a previous SIM after reboot.
	// Only persist the modem observation for this exact card.
	hc.number()
	hc.numMu.Lock()
	number := ""
	if hc.numScope == smsDigest(d.iccid) {
		number = hc.numVal
	}
	hc.numMu.Unlock()
	carrier := cachedOperator(hc)
	if currentOwner() != owner {
		return out
	}
	observeLine(owner, number, carrier)
	attachLine(out, lineSnapshot(owner), owner)
	return out
}
func attachLine(out map[string]any, line smsLine, owner string) {
	out["phone_number"] = line.Number
	if line.Carrier != "" {
		out["operator"] = line.Carrier
	}
	out["sim_slots"] = []any{line.slot()}
	attachSignal(out, owner, time.Now())
}

func (s *server) readSIMStatus() simReading {
	hc := s.hc
	initial := currentOwner()
	raw, err := hc.at("AT+CREG?", 1500)
	if err != nil && raw == "" {
		return simReading{}
	}
	out := deviceStatusIdentity(hc)
	if text, state, ok := parseCREGStatus(raw); err == nil && ok {
		out["reg_status_text"] = text
		out["cellular_state"] = state
	} else {
		out["reg_status_text"] = "注册状态未知"
	}
	owner := currentOwner()
	if initial != "" && owner != initial {
		return simReading{}
	}
	// App 的 /api/status 会解码 signal_dbm / cellular_state 等字段用于显示信号强度。
	if raw, err := hc.at("AT+CSQ", 2000); err == nil {
		if dbm, ok := parseCSQSignal(raw); ok {
			rememberSignal(owner, dbm, time.Now())
			attachSignal(out, owner, time.Now())
		}
	}
	d := hc.deviceInfo()
	if d.iccid != "" && owner != smsDigest("SIM", d.iccid) {
		return simReading{}
	}
	if d.imei != "" {
		out["imei"] = d.imei
	}
	if d.manufacturer != "" {
		out["modem_manufacturer"] = d.manufacturer
	}
	if d.model != "" {
		out["modem_model"] = d.model
	}
	if d.firmware != "" {
		out["firmware"] = d.firmware
	}
	if d.iccid != "" {
		out["iccid"] = d.iccid
	}
	if d.imsi != "" {
		out["imsi"] = d.imsi
	}
	if d.networkMode != "" {
		out["network_mode"] = d.networkMode
	}
	if d.radioBand != "" {
		out["radio_band"] = d.radioBand
	}
	out["sim_inserted"] = d.simInserted
	out["sim_state"] = d.simState
	if st, _ := out["cellular_state"].(string); st != "" {
		if t := hc.lastRegistered(st); !t.IsZero() {
			out["last_registered_at"] = t.UTC().Format(time.RFC3339)
		}
	}
	return simReading{owner, out}
}
