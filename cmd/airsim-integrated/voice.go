// mu300voice —— AirSIM agent 的本地 API 适配层（8575）
//
// 职责：把 AirSIM iOS/Mac 客户端（经 agent 的 VoWLAN 控制通道转发到 8575）
// 需要的 /api/calls/* 与 /api/sms/* 翻译成对 hideck（7575）的调用：
//   - 通话：hideck 的 AT 透传 -> AT+CLCC / ATD / ATA / ATH
//   - 短信：hideck 的短信 API -> /sms/contacts + /sms/thread + /sms/send
//
// AT 一律经 hideck 串行下发，不单独占用模组串口。
package main

import (
	"airsim.local/dj4g/internal/audio"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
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
	numMu  sync.Mutex
	numVal string
	numAt  time.Time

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

// deviceInfo 实时读取模块信息（缓存 10 分钟，换卡后最多 10 分钟跟随）。
func (c *hideck) deviceInfo() devInfo {
	c.infoMu.Lock()
	defer c.infoMu.Unlock()
	if c.info.imei != "" && time.Since(c.infoAt) < 30*time.Second {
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
	if raw, err := c.at("AT+QCCID", 2000); err == nil {
		if i := strings.Index(raw, "+QCCID:"); i >= 0 {
			d.iccid = strings.TrimSpace(strings.Split(raw[i+len("+QCCID:"):], "\n")[0])
		}
	}
	if raw, err := c.at("AT+CIMI", 2000); err == nil {
		d.imsi = digitsOnly(lastLineValue(raw))
	}
	if raw, err := c.at("AT+CPIN?", 2000); err == nil {
		d.simInserted = strings.Contains(raw, "READY")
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

// number 返回实时 SIM 号码（缓存 5 分钟），失败时用配置值兜底。
func (c *hideck) number() string {
	c.numMu.Lock()
	defer c.numMu.Unlock()
	if c.numVal != "" && time.Since(c.numAt) < 30*time.Second {
		return c.numVal
	}
	if raw, err := c.at("AT+CNUM", 2000); err == nil {
		if n := parseCNUM(raw); n != "" {
			c.numVal, c.numAt = n, time.Now()
			return c.numVal
		}
	}
	if c.numVal != "" {
		return c.numVal
	}
	return c.phone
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
		db.deleteByID(id, func(memory string, index int) error { return deleteSMSAt(memory, index) })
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
	ID          string
	Index       int
	Number      string
	Direction   string
	State       string
	StartedAt   time.Time
	UpdatedAt   time.Time
	ConnectedAt time.Time
}

func (l liveCall) id() string {
	if l.ID != "" {
		return l.ID
	}
	return fmt.Sprintf("mu300-at%d", l.Index)
}

var clccLine = regexp.MustCompile(`\+CLCC:\s*(\d+),(\d+),(\d+),(\d+),(\d+),(".*"|[^,]*),(\d+)`)

var clccState = map[string]string{
	"0": "active", "1": "held", "2": "dialing",
	"3": "ringing", "4": "incoming", "5": "waiting",
}

func parseCLCC(resp string) []liveCall {
	out := []liveCall{}
	seen := map[string]bool{}
	now := time.Now().UTC()
	for _, line := range strings.Split(resp, "\n") {
		m := clccLine.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil {
			continue
		}
		idx := 0
		fmt.Sscanf(m[1], "%d", &idx)
		number := strings.Trim(strings.TrimSpace(m[6]), `"`)
		state, ok := clccState[m[3]]
		if !ok {
			continue
		}
		// 该模组常驻若干 number 为空的幽灵槽位（dir=1 stat=0），过滤掉
		if number == "" && m[3] != "4" {
			continue
		}
		direction := "incoming"
		if m[2] == "0" {
			direction = "outgoing"
		}
		// QDC507 会把同一通电话在多个 slot 上重复上报（如 3 与 5 同时出现同一号码），
		// 若逐个 slot 建记录，App 会看到两条并存、并在某一 slot 短暂消失时误判“通话结束”，
		// 进而把本地语音链路拆掉。这里按 方向+号码 去重，保留最先出现的 slot。
		dupKey := direction + "|" + number
		if _, ok := seen[dupKey]; ok {
			continue
		}
		seen[dupKey] = true
		out = append(out, liveCall{Index: idx, Number: number, Direction: direction, State: state, StartedAt: now, UpdatedAt: now})
	}
	return out
}

// callIDIndex 从通话 id（mu300-at<slot>-<ms>-<seq>）里取出模组 CLCC 槽位号。
// 多通并存时 snapshot 只暴露一路 active，另一路在 history 里看不到；定向
// 挂断/拒接需要靠这个槽位号去匹配实时 CLCC，避免误拒或退化成全局 CHUP。
var callIDIndexRe = regexp.MustCompile(`^mu300-at(\d+)(?:-|$)`)

func callIDIndex(id string) (int, bool) {
	m := callIDIndexRe.FindStringSubmatch(strings.TrimSpace(id))
	if m == nil {
		return 0, false
	}
	idx, err := strconv.Atoi(m[1])
	if err != nil || idx <= 0 {
		return 0, false
	}
	return idx, true
}

type callBook struct {
	mu      sync.Mutex
	forced  map[string]time.Time
	history []callRecord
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
	ID            string  `json:"id"`
	Index         int     `json:"index"`
	Direction     string  `json:"direction"`
	State         string  `json:"state"`
	Number        string  `json:"number,omitempty"`
	StartedAt     string  `json:"started_at"`
	UpdatedAt     string  `json:"updated_at"`
	EndedAt       *string `json:"ended_at,omitempty"`
	Missed        bool    `json:"missed"`
	ConnectedAt   *string `json:"connected_at,omitempty"`
	SlotIndex     int     `json:"slot_index"`
	AndroidID     string  `json:"android_id,omitempty"`
	SourceAgentID string  `json:"source_agent_id,omitempty"`
	SourceCallID  string  `json:"source_call_id,omitempty"`
}

// ts 统一输出中国时间（+08:00）RFC3339。以前用 "…Z" 会把本地时间当 UTC
// 写出，导致 connected_at 比 ended_at 快 8 小时、App 显示“通话时长未记录”。
func ts(t time.Time) string { return t.In(time.Local).Format(time.RFC3339) }

// update 用最新一次 CLCC 结果刷新通话簿（记录开始/结束时间与历史）
func (b *callBook) update(calls []liveCall) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.seen == nil {
		b.seen = map[string]*liveCall{}
	}
	present := map[string]bool{}
	changed := false
	for i := range calls {
		id := calls[i].id()
		// 刚被用户挂断的呼叫：CLCC 可能残留几十毫秒，忽略它避免把
		// 已结束的通话重新变成在途（App 会一直等不到终态）。
		if t, ok := b.forced[id]; ok && time.Since(t) < 3*time.Second {
			continue
		}
		present[id] = true
		if prev, ok := b.seen[id]; ok {
			previousState, previousNumber := prev.State, prev.Number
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
			// 模组 slot 会复用：同一 AT 槽位下一通电话的 id 与上一通相同。若 history
			// 里还留着同 id 的 ended 记录，iOS 会把它当成当前这通“已结束”，直接把
			// 通话与语音链路拆掉。新通话出现时清掉同 id 的历史残留。
			kept := b.history[:0]
			for _, h := range b.history {
				if h.ID != id {
					kept = append(kept, h)
				}
			}
			b.history = kept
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
	for id, prev := range b.seen {
		if present[id] {
			delete(b.missAt, id)
			continue
		}
		// 通话缺失确认窗口按状态区分：拨号/振铃 10 秒、已接通 4 秒（与上游
		// MU300_OUTGOING_FOLLOWUP 一致）。仅"连续可靠查询"都看不到该 slot
		// 超过窗口才收尾；查询失败已在 callStatusPayload 侧被排除。
		first, missing := b.missAt[id]
		if !missing {
			b.missAt[id] = time.Now()
			continue
		}
		window := 4 * time.Second
		switch prev.State {
		case "dialing", "ringing", "incoming", "waiting":
			window = 10 * time.Second
		}
		if time.Since(first) < window {
			continue
		}
		delete(b.missAt, id)
		ended := ts(time.Now().UTC())
		// 历史记录的 id 必须与通话进行中上报给 App 的唯一 id 一致，
		// 否则 iOS 用 callID 匹配“已结束”会失败，界面卡在通话中并继续占用麦克风。
		endID := prev.id()
		var connected *string
		if !prev.ConnectedAt.IsZero() {
			v := ts(prev.ConnectedAt)
			connected = &v
		}
		b.history = append(b.history, callRecord{
			ID: endID, Index: prev.Index, Direction: prev.Direction, State: "ended",
			Number: prev.Number, StartedAt: ts(prev.StartedAt), UpdatedAt: ended, EndedAt: &ended,
			Missed: prev.State == "incoming", ConnectedAt: connected, AndroidID: endID,
			SourceAgentID: localAgentID, SourceCallID: endID,
		})
		if len(b.history) > 30 {
			b.history = b.history[len(b.history)-30:]
		}
		debugCallEnded(prev)
		// 通话期间串口归语音路由，短信只能在模组里排队；一结束立刻补扫。
		kickSMSRescan(2*time.Second, "call ended")
		delete(b.seen, id)
		changed = true
	}
	if changed {
		b.rev++
	}
	// 通话期间 AT 串口归语音路由，短信快扫只会超时、还可能干扰音频，
	// 由调用方跳过；通话一结束 kickSMSRescan 会补扫。
	callActiveFlag.Store(len(b.seen) > 0)
}

// forceEnd 用户显式挂断后立即结束所有在途通话（仅单路/兜底调用使用）。
func (b *callBook) forceEnd() {
	b.forceEndTarget("")
}

// forceEndTarget 用户显式挂断后立即结束目标通话：不依赖 2 秒的 CLCC 轮询，
// 让 App 在命令 ACK 前就能从事件流看到终态，避免「Agent 未确认通话结束」。
// 多通并存时只结束目标（按 id / 槽位号匹配），不能把另一路也标成 ended。
func (b *callBook) forceEndTarget(target string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.seen) == 0 {
		return
	}
	var keys []string
	if target != "" {
		if _, ok := b.seen[target]; ok {
			keys = append(keys, target)
		} else {
			for id, prev := range b.seen {
				if prev.id() == target {
					keys = append(keys, id)
					break
				}
			}
		}
		if len(keys) == 0 {
			if idx, ok := callIDIndex(target); ok {
				for id, prev := range b.seen {
					if prev.Index == idx {
						keys = append(keys, id)
					}
				}
			}
		}
	}
	if len(keys) == 0 {
		// 目标无法精确匹配：仅在一路在途时兜底，多通时不猜、不误伤。
		if len(b.seen) != 1 {
			return
		}
		for id := range b.seen {
			keys = append(keys, id)
		}
	}
	ended := ts(time.Now())
	for _, id := range keys {
		prev, ok := b.seen[id]
		if !ok {
			continue
		}
		endID := prev.id()
		var connected *string
		if !prev.ConnectedAt.IsZero() {
			v := ts(prev.ConnectedAt)
			connected = &v
		}
		b.history = append(b.history, callRecord{
			ID: endID, Index: prev.Index, Direction: prev.Direction, State: "ended",
			Number: prev.Number, StartedAt: ts(prev.StartedAt), UpdatedAt: ended, EndedAt: &ended,
			Missed: prev.State == "incoming", ConnectedAt: connected, AndroidID: endID,
			SourceAgentID: localAgentID, SourceCallID: endID,
		})
		if len(b.history) > 30 {
			b.history = b.history[len(b.history)-30:]
		}
		if b.forced == nil {
			b.forced = map[string]time.Time{}
		}
		// 必须在删除 seen 之前记录，否则 update() 会把 CLCC 残留的呼叫重新加回来。
		b.forced[id] = time.Now()
		debugCallEnded(prev)
		kickSMSRescan(2*time.Second, "call ended")
		delete(b.seen, id)
		delete(b.missAt, id)
	}
	callActiveFlag.Store(len(b.seen) > 0)
	b.rev++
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
	Sender     string `json:"sender"`
	Content    string `json:"content"`
	Code       string `json:"code,omitempty"`
	Timestamp  string `json:"timestamp"`
	DeliveryID string `json:"delivery_id,omitempty"`
	Direction  string `json:"direction,omitempty"`
	SimSlot    string `json:"sim_slot,omitempty"`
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
	// dialMu 串行化拨号请求：App/云端可能同时或快速重拨，两个 handleDial 交错
	// 会把对方刚建立的通话当成"在途通话"挂断，并产生 mu300-atN 这类假 call id。
	dialMu   sync.Mutex
	cAt      time.Time
	cRes     []liveCall
	cErr     string
	smsMu    sync.Mutex
	smsAt    time.Time
	smsCache []smsItem
	smsSet   *smsSettingsStore
}

// callRefreshPoke：模组 RING/+CLIP 上报时立即刷新通话簿（毫秒级来电检测）。
var callRefreshPoke = make(chan struct{}, 1)

func pokeCallRefresh() {
	select {
	case callRefreshPoke <- struct{}{}:
	default:
	}
}

func (s *server) refreshCalls() ([]liveCall, string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if time.Since(s.cAt) < 500*time.Millisecond {
		return s.cRes, s.cErr, s.cErr == ""
	}
	raw, err := s.hc.at("AT+CLCC", 4000)
	if err != nil {
		// AT 会话在短信/URC 突发时可能瞬时忙；重试一次再判定失败，
		// 否则 App 会把 last_poll_error 当作「当前不能挂断」而报错。
		time.Sleep(120 * time.Millisecond)
		raw, err = s.hc.at("AT+CLCC", 3000)
	}
	if err != nil {
		s.cRes, s.cErr, s.cAt = []liveCall{}, "无法读取通话状态: "+err.Error(), time.Now()
		return s.cRes, s.cErr, false
	}
	s.cRes, s.cErr, s.cAt = parseCLCC(raw), "", time.Now()
	return s.cRes, s.cErr, true
}

func queryUint(r *http.Request, name string) uint64 {
	v, err := strconv.ParseUint(strings.TrimSpace(r.URL.Query().Get(name)), 10, 64)
	if err != nil {
		return 0
	}
	return v
}

func (s *server) callStatusPayload() map[string]any {
	live, errText, ok := s.refreshCalls()
	// 查询失败不能当成"通话消失"：AT/URC 瞬时忙时若拿空快照 update，连续两轮
	// 就会写假 ended、让 App 拆掉语音链路（MU300_OUTGOING_FOLLOWUP 明确要求
	// AT 超时/无效 CLCC 打断缺失确认计时，不把未知时间算作挂断证据）。
	if ok {
		s.book.update(live)
	}
	history, _, rev := s.book.snapshot()
	var active any
	for i := range history {
		if history[i].State == "active" || history[i].State == "dialing" || history[i].State == "ringing" || history[i].State == "incoming" || history[i].State == "held" {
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
	vWriteJSON(w, 200, s.callStatusPayload())
}

// sessionBase 取“启动时刻毫秒数”与上一轮基线的较大值，保证重启后 revision 仍单调、
// 客户端光标永远不会领先于服务端（否则会退化成立即返回、空转）。
var sessionBase uint64
var lastPersist uint64

const baseStatePath = "/var/lib/mu300voice.revbase"

// localAgentID 必须与网关/云端心跳的 agent_id 一致：App 按来源归属短信和通话，
// 用自造的 "mu300-at" 会让消息在 App 侧找不到归属而不显示。取值来自
// <data>/agent-id（identity.go），不再写死某台设备的 ID。

// persistRevision 把“已经发给客户端的最大 revision”落盘。
// 重启时基准取 max(现在, 落盘值)，保证 revision 单调、客户端游标不会领先。
func persistRevision(v uint64) {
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

// clearCallForDial 挂断在途通话并用实时 CLCC 确认所有 slot 清空。
// 返回 true 表示可以安全发起新拨号。
func (s *server) clearCallForDial() bool {
	_, _ = s.hc.at("AT+CHUP", 5000)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		raw, err := s.hc.at("AT+CLCC", 3000)
		if err == nil && len(parseCLCC(raw)) == 0 {
			return true
		}
		time.Sleep(100 * time.Millisecond)
	}
	return false
}

func (s *server) handleDial(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Number      string `json:"number"`
		OperationID string `json:"operation_id"`
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
	if dec.Decode(&in) != nil {
		vWriteJSON(w, 200, map[string]any{"error": "通话请求格式无效"})
		return
	}
	number := strings.NewReplacer(" ", "", "-", "", "(", "", ")", "").Replace(strings.TrimSpace(in.Number))
	if !dialNumber.MatchString(number) {
		vWriteJSON(w, 200, map[string]any{"error": "请输入有效电话号码"})
		return
	}
	debugAdd("voice", "request", "拨号 "+number, "", traceFields(r))
	// 同一时刻只允许一个拨号流程：App 重试/云端与 VoWLAN 双通道同时拨号时，
	// 交错的 handleDial 会互相挂断对方刚建立的呼叫。
	s.dialMu.Lock()
	defer s.dialMu.Unlock()
	// 同一 operation_id 重试：已成功拨出过就直接回原 call id，避免重复拨号。
	if in.OperationID != "" {
		if id, ok := lookupOperation(in.OperationID); ok && id != "" {
			log.Printf("dial %s: duplicate operation %s -> %s", number, in.OperationID, id)
			// 网关的 signedDialReceipt 要求 operation_id + android_id + backend_id
			// 齐全，缺一个就 502；重试回执必须和首次回执同形。
			fields := traceFields(r)
			if fields == nil {
				fields = map[string]string{}
			}
			fields["call_id"] = id
			fields["idempotent"] = "true"
			debugAdd("voice", "result", "拨号幂等重试 "+number, "", fields)
			vWriteJSON(w, 200, map[string]any{"dialing": true, "operation_id": in.OperationID, "call_id": id, "android_id": id, "backend_id": id, "idempotent": true})
			return
		}
	}
	// 允许拨打本机号码（与随行号一致，便于测试运营商提示音）。
	// 已有在途通话时先挂断，并用实时 CLCC 确认槽位清空后再拨，避免把新呼叫
	// 建在旧通话还没释放的 slot 上（表现为 id 错配、接不通或没声音）。
	// 这里直接读实时 CLCC：callStatusPayload 只暴露一路 active，多通时可能漏掉
	// 另一路（来电/呼叫等待），只清一路会留下两路同时活跃。
	if raw, err := s.hc.at("AT+CLCC", 3000); err == nil && len(parseCLCC(raw)) > 0 {
		if !s.clearCallForDial() {
			debugAdd("voice", "error", "拨号被拒: 上一通电话还未结束", "", traceFields(r))
			vWriteJSON(w, 200, map[string]any{"error": "上一通电话还未结束，请稍后再拨"})
			return
		}
		_ = s.callStatusPayload()
	}
	if st := s.callStatusPayload(); st["active"] != nil {
		if !s.clearCallForDial() {
			debugAdd("voice", "error", "拨号被拒: 上一通电话还未结束", "", traceFields(r))
			vWriteJSON(w, 200, map[string]any{"error": "上一通电话还未结束，请稍后再拨"})
			return
		}
	}
	// hideck 的顺序：每通电话都要重建一次模块语音路由（模组 PCM 不跨通话复用），
	// 然后立刻预热 ALSA 采集/播放，再下发 VOICEDial。必须先重建再预热：
	// 路由未重建时预热采到的是静音，随后再重建也救不回来；只依赖
	// guardRouteReady 判断会因 adbd 被 f_audio 隐藏而漏掉重建。
	// 纯 UAC 模式跳过模组 adb/路由，直接由 ALSA 承接。
	guardPOST(guardPrewarm + "/prewarm/stop")
	if !audio.UACOnly() {
		guardRebuildFast()
	}
	guardPOST(guardPrewarm + "/prewarm")
	// 重建路由/预热这几百毫秒里可能来了新来电（呼叫等待/对拨）：下发 VOICEDial
	// 前再查一次实时 CLCC 并清槽，保证模组里只有本次呼出这一路。
	if raw, err := s.hc.at("AT+CLCC", 3000); err == nil && len(parseCLCC(raw)) > 0 {
		log.Printf("dial %s: %d live call(s) appeared during setup, clearing before dial", number, len(parseCLCC(raw)))
		if !s.clearCallForDial() {
			debugAdd("voice", "error", "拨号取消: 来电未清掉 "+number, "", traceFields(r))
			vWriteJSON(w, 200, map[string]any{"error": "当前有来电，请先处理后再拨"})
			return
		}
		_ = s.callStatusPayload()
	}
	dialStart := time.Now()
	// 优先 QMI VoLTE 拨号（接通前就有媒体，运营商提示音可听）；失败回退 ATD。
	dialed := false
	if _, qerr := qmiDial(number); qerr == nil {
		dialed = true
	} else if _, isNotReady := qerr.(qmiNotReady); !isNotReady {
		log.Printf("qmi dial unavailable (%v), fallback ATD", qerr)
	}
	if !dialed {
		if _, err := s.hc.at("ATD"+number+";", 20000); err != nil {
			rememberOperation(in.OperationID, "")
			debugAdd("voice", "error", "拨号失败 "+number, err.Error(), traceFields(r))
			vWriteJSON(w, 200, map[string]any{"error": "拨号失败: " + err.Error()})
			return
		}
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
			if c.Direction == "outgoing" && sameDialedNumber(number, c.Number) {
				recordID = c.ID
				break
			}
		}
		s.book.mu.Unlock()
		if recordID == "" {
			if id := s.book.newestOutgoingSince(dialStart); id != "" {
				recordID = id
				log.Printf("dial %s matched new outgoing slot %s (CLCC number unresolved)", number, id)
			}
		}
		if recordID != "" {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if recordID == "" {
		// 网络立即拒绝（无效短号/空号被拒）时不会登记通话记录。先确认基带没有
		// 残留呼出并清掉，再明确回拨号失败；不要回假 call id 让 App 去等终态。
		if raw, err := s.hc.at("AT+CLCC", 3000); err == nil && len(parseCLCC(raw)) > 0 {
			_, _ = s.hc.at("AT+CHUP", 3000)
		}
		rememberOperation(in.OperationID, "")
		log.Printf("dial %s failed: no call record (network rejected or no CLCC slot)", number)
		debugAdd("voice", "error", "拨号未建立通话 "+number, "network rejected or no CLCC slot", traceFields(r))
		vWriteJSON(w, 200, map[string]any{"error": "拨号未能建立通话（号码无效或网络拒绝）", "operation_id": in.OperationID})
		return
	}
	rememberOperation(in.OperationID, recordID)
	if strings.EqualFold(r.Header.Get("X-AirSIM-Command-Source"), "cloud") {
		noteMediaSource(recordID, "cloud")
	}
	log.Printf("dial %s -> %s (source=%s)", number, recordID, strings.TrimSpace(r.Header.Get("X-AirSIM-Command-Source")))
	fields := traceFields(r)
	if fields == nil {
		fields = map[string]string{}
	}
	fields["call_id"] = recordID
	debugAdd("voice", "result", "拨号已发起 "+number, "", fields)
	vWriteJSON(w, 200, map[string]any{
		"dialing": true, "operation_id": in.OperationID,
		"android_id": recordID, "backend_id": recordID, "call_id": recordID,
	})
}

func (s *server) handleControl(action string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			CallID string `json:"call_id"`
		}
		dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 2048))
		_ = dec.Decode(&in)
		cmd, field := "ATA", "answered"
		// 控制前取实时 CLCC：relay 重投递的旧命令、或上一条命令的迟到重试，不能
		// 在下一通电话上执行 ATA/ATH（会把当前无关通话接起/挂断）。
		rawCLCC, clccErr := s.hc.at("AT+CLCC", 3000)
		var live []liveCall
		if clccErr == nil {
			live = parseCLCC(rawCLCC)
		}
		if clccErr != nil {
			log.Printf("%s %s rejected: CLCC unavailable: %v", action, in.CallID, clccErr)
			vWriteJSON(w, 200, map[string]any{"error": "通话状态暂不可用，请稍后重试"})
			return
		}
		if action == "hangup" || action == "reject" {
			if len(live) == 0 {
				log.Printf("%s %s: no active call, treat as already ended", action, in.CallID)
				key := "hung_up"
				if action == "reject" {
					key = "rejected"
				}
				vWriteJSON(w, 200, map[string]any{key: true, "call_id": in.CallID, "already_ended": true})
				return
			}
			matched := false
			history, _, _ := s.book.snapshot()
			for i := range history {
				if history[i].ID == in.CallID {
					matched = true
					break
				}
			}
			if !matched && len(live) == 1 {
				switch live[0].State {
				case "active", "held", "incoming", "ringing", "waiting":
					matched = true
				}
			}
			if !matched {
				// 多通并存时 snapshot 只暴露一路 active，另一路的 id 不在
				// history 里；按通话 id 里的模组槽位号匹配实时 CLCC。
				if idx, ok := callIDIndex(in.CallID); ok {
					for i := range live {
						if live[i].Index == idx {
							matched = true
							break
						}
					}
				}
			}
			if !matched {
				log.Printf("%s %s rejected: target not current (live=%d)", action, in.CallID, len(live))
				vWriteJSON(w, 200, map[string]any{"error": "目标通话不存在或已结束", "call_id": in.CallID})
				return
			}
		}
		if action == "answer" {
			// App 的早期提交会同时打 relay 和局域网两条通道；第二条 ATA 必然 ERROR，
			// 而 App 会把 ERROR 当失败并马上挂断。同一 call_id 的重复应答直接返回成功。
			if last, ok := recentlyAnswered(in.CallID); ok {
				log.Printf("answer %s already active (%s), idempotent ok", in.CallID, last.Format("15:04:05"))
				vWriteJSON(w, 200, map[string]any{field: true, "backend_id": in.CallID, "call_id": in.CallID, "already_active": true})
				return
			}
			// 单 PCM 通道，两路同时活跃会把通话音频搅乱（双方都卡/听不清）。
			// 多通并存时拒绝接听，让用户先挂断另一通；不能发出 ATA 让两路都 active。
			if len(live) > 1 {
				log.Printf("answer %s rejected: %d live calls, hang up the other call first", in.CallID, len(live))
				debugAdd("voice", "error", "接听被拒: 当前有多通电话 "+in.CallID, "先挂断另一通", debugCallFields(r, in.CallID))
				vWriteJSON(w, 200, map[string]any{"error": "当前有多通电话，请先挂断另一通后再接听", "call_id": in.CallID, "live_calls": len(live)})
				return
			}
			// 云端模式对呼出电话也会发一次 answer；对正在拨号的呼出发 ATA
			// 会得到 NO CARRIER 并把呼叫打断（表现为「打不了电话」）。
			// 但「接听来源」必须记录：云端媒体桥靠它判断是否接管音频管道，
			// 呼出时若留下上一通 VoWLAN 的来源，云端就会让出管道导致没声音。
			source := "vowlan"
			if strings.EqualFold(r.Header.Get("X-AirSIM-Command-Source"), "cloud") {
				source = "cloud"
			}
			_ = os.WriteFile("/run/airsim-answer-source", []byte(source), 0644)
			if source == "cloud" {
				_ = os.Remove("/run/airsim-audio-host")
			}
			activeID := ""
			if st := s.callStatusPayload(); st != nil {
				if rec, ok := st["active"].(callRecord); ok {
					activeID = rec.ID
				}
			}
			normalizedSource := source
			if normalizedSource == "vowlan" {
				normalizedSource = "vowlan"
			}
			noteMediaSource(firstNonEmpty(activeID, in.CallID), normalizedSource)
			log.Printf("answer source=%s call=%s active=%s", source, in.CallID, activeID)
			if st := s.callStatusPayload(); st != nil {
				if rec, ok := st["active"].(callRecord); ok && rec.Direction == "outgoing" {
					log.Printf("answer %s skipped: outgoing call state=%s", in.CallID, rec.State)
					vWriteJSON(w, 200, map[string]any{field: true, "backend_id": in.CallID, "call_id": in.CallID, "skipped": "outgoing"})
					return
				}
			}
		}
		// 只有确实存在响铃中的来电才发 ATA：否则迟到/重投递的 answer 会接起
		// 之后打进来的电话（云端/自动模式双通道重试时常见）。
		if action == "answer" {
			incoming := false
			for _, c := range live {
				if c.Direction == "incoming" && (c.State == "incoming" || c.State == "ringing" || c.State == "waiting") {
					incoming = true
					break
				}
			}
			if !incoming {
				// 同一通接听可能同时走 relay 命令和云媒体 WS 两条通道：如果目标
				// 已经接通，后到的那条按幂等成功返回，不能再回 error 让 App 回滚。
				answered := false
				for _, c := range live {
					if c.State == "active" || c.State == "held" {
						answered = true
						break
					}
				}
				if answered {
					log.Printf("answer %s: call already active, idempotent ok", in.CallID)
					markAnswered(in.CallID)
					vWriteJSON(w, 200, map[string]any{field: true, "backend_id": in.CallID, "call_id": in.CallID, "already_active": true})
					return
				}
				log.Printf("answer %s rejected: no ringing incoming call", in.CallID)
				vWriteJSON(w, 200, map[string]any{"error": "没有可接听的来电"})
				return
			}
		}
		if action == "answer" {
			// 接听前先拉起 UAC 预热：采集从接通瞬间开始，避免开头几百毫秒丢失。
			go func() {
				req, err := http.NewRequest(http.MethodPost, "http://127.0.0.1:8598/prewarm", nil)
				if err != nil {
					return
				}
				if resp, err := (&http.Client{Timeout: 2 * time.Second}).Do(req); err == nil {
					resp.Body.Close()
				}
			}()
		}
		switch action {
		case "hangup":
			cmd, field = "ATH", "hung_up"
		case "reject":
			cmd, field = "ATH", "rejected"
		}
		// 多通并存时必须定向释放目标路：CHLD=1<slot> 只挂目标，ATH/CHUP 可能
		// 影响另一路。单路仍走 ATH（部分模组响铃拒接只认 ATH）。
		if (action == "hangup" || action == "reject") && len(live) > 1 {
			if idx, ok := callIDIndex(in.CallID); ok {
				cmd = fmt.Sprintf("AT+CHLD=1%d", idx)
			}
		}
		resp, err := s.hc.at(cmd, 8000)
		if err != nil {
			// 部分模组在“响铃中拒绝”时不认 ATH，会静默失败，呼叫方那边继续听到振铃。
			// 记下原始错误并用 CHUP 兜底一次，避免用户以为已经挂断。
			log.Printf("%s %s %s failed: %v; fallback AT+CHUP", action, in.CallID, cmd, err)
			// 接听失败绝不能兜底挂断：重复的 answer 命令会以 ERROR 失败，
			// 此时通话其实已经接通，CHUP 会把用户刚接起来的电话挂掉。
			if action == "answer" || len(live) > 1 {
				// 多通并存时绝不能回退 AT+CHUP：会连另一路一起挂掉。
				debugAdd("voice", "error", controlActionLabel(action)+"失败 "+in.CallID, err.Error(), debugCallFields(r, in.CallID))
				vWriteJSON(w, 200, map[string]any{"error": "通话操作失败: " + err.Error()})
				return
			}
			if _, err2 := s.hc.at("AT+CHUP", 8000); err2 != nil {
				log.Printf("%s %s AT+CHUP failed: %v", action, in.CallID, err2)
				debugAdd("voice", "error", controlActionLabel(action)+"失败 "+in.CallID, err2.Error(), debugCallFields(r, in.CallID))
				vWriteJSON(w, 200, map[string]any{"error": "通话操作失败: " + err.Error()})
				return
			}
			resp = "CHUP"
		}
		if action == "answer" {
			markAnswered(in.CallID)
		}
		if action == "hangup" || action == "reject" {
			// App 挂断后要立刻看到终态，否则报「Agent 未确认通话结束」。
			// 多通并存时只结束目标路，另一路必须保持原状态。
			s.book.forceEndTarget(in.CallID)
			_ = s.callStatusPayload() // 刷新 active：让后续 guard 立刻指向剩下那一路
		}
		log.Printf("%s %s ok (%s)", action, in.CallID, strings.TrimSpace(resp))
		debugAdd("voice", "result", controlActionLabel(action)+"成功 "+in.CallID, strings.TrimSpace(resp), debugCallFields(r, in.CallID))
		vWriteJSON(w, 200, map[string]any{field: true, "backend_id": in.CallID, "call_id": in.CallID})
	}
}

// ---------- 短信设置（auto_cleanup_me） ----------

const smsSettingsPath = "/root/mu300voice-sms-settings.json"

type smsSettingsStore struct {
	mu   sync.Mutex
	Auto bool
}

func loadSMSSettings() *smsSettingsStore {
	st := &smsSettingsStore{Auto: true}
	if b, err := os.ReadFile(smsSettingsPath); err == nil {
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

func (st *smsSettingsStore) set(v bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	st.Auto = v
	b, _ := json.Marshal(map[string]bool{"auto_cleanup_me": v})
	_ = os.WriteFile(smsSettingsPath, b, 0600)
}

func (s *server) handleSMS(w http.ResponseWriter, r *http.Request) {
	all := []smsItem{}
	// Hideck 统一以 PDU 模式接收并持久化短信；不要再直读模组切换 CMGF，
	// 否则新回复可能落在文本模式，被 Hideck 当成完整 TPDU 而解析失败。
	contacts, contactErr := s.hc.smsContacts()
	if contactErr == nil {
		for i, ct := range contacts {
			if i >= 20 {
				break
			}
			thread, err := s.hc.smsThread(ct.Peer)
			if err != nil {
				continue
			}
			for j := range thread {
				all = append(all, toSMS(&thread[j]))
			}
		}
	}
	if len(all) == 0 && contactErr != nil {
		vWriteJSON(w, 502, map[string]any{"error": contactErr.Error()})
		return
	}
	seen := make(map[string]bool, len(all))
	unique := all[:0]
	for _, item := range all {
		key := item.Sender + "\x00" + item.Content + "\x00" + item.Timestamp
		if seen[key] {
			continue
		}
		seen[key] = true
		unique = append(unique, item)
	}
	sort.SliceStable(unique, func(i, j int) bool { return unique[i].Timestamp < unique[j].Timestamp })
	vWriteJSON(w, 200, unique)
}

func (s *server) handleSMSStatus(w http.ResponseWriter, r *http.Request) {
	contacts, err := s.hc.smsContacts()
	if err != nil {
		vWriteJSON(w, 200, map[string]any{"auto_cleanup_me": true, "count": 0, "last_poll_error": err.Error()})
		return
	}
	vWriteJSON(w, 200, map[string]any{"auto_cleanup_me": true, "count": len(contacts), "last_poll_error": ""})
}

func (s *server) handleSMSSend(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Phone   string `json:"phone"`
		Message string `json:"message"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192)).Decode(&in) != nil {
		vWriteJSON(w, 200, map[string]any{"error": "短信内容格式无效"})
		return
	}
	phone := strings.NewReplacer(" ", "", "-", "", "(", "", ")", "").Replace(strings.TrimSpace(in.Phone))
	if !dialNumber.MatchString(phone) || strings.TrimSpace(in.Message) == "" {
		vWriteJSON(w, 400, map[string]any{"error": "号码或短信内容无效"})
		return
	}
	segments, err := sendSMS(phone, in.Message)
	if err != nil {
		debugAdd("sms", "error", "短信发送失败 "+maskPhone(phone), err.Error(), traceFields(r))
		// 必须用非 2xx：App 的 postDecoded 只在 HTTP 错误时读取 {"error":...}；
		// 若 200 返回 error，App 会去解码 SMSSendResult 失败，报成
		// “模块代理返回的数据无法识别：未能读取数据，因为数据丢失。”
		vWriteJSON(w, 502, map[string]any{"error": "发送失败: " + err.Error()})
		return
	}
	runes := len([]rune(in.Message))
	log.Printf("sms -> %s (%d 字)", phone, runes)
	fields := traceFields(r)
	if fields == nil {
		fields = map[string]string{}
	}
	fields["segments"] = strconv.Itoa(segments)
	fields["chars"] = strconv.Itoa(runes)
	debugAdd("sms", "result", "短信发送成功 "+maskPhone(phone), "", fields)
	vWriteJSON(w, 200, map[string]any{"sent": true, "segments": segments})
}

// runVoiceServer 在同一进程内提供 App 协议（原本独立进程的 mu300voice）。
func runVoiceServer(listen, phone string) {
	hc := &hideck{device: "DJ4G", phone: phone}
	initSessionBase()
	s := &server{hc: hc, book: &callBook{}, smsSet: loadSMSSettings()}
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
		vWriteJSON(w, 200, map[string]any{"ok": true, "version": 1, "transport": "vowlan", "phone_number": hc.number(), "agent_kind": "standalone", "device_name": "DJ-4G", "runtime_profile": "mu300-openwrt", "canonical_call_ids": true})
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
	mux.HandleFunc("/api/calls/early-media", func(w http.ResponseWriter, r *http.Request) {
		callID := r.URL.Query().Get("call_id")
		if live, _, ok := s.refreshCalls(); ok {
			s.book.update(live)
		}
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
	mux.HandleFunc("/api/calls/dtmf", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Digit string `json:"digit"`
		}
		_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 512)).Decode(&in)
		if in.Digit == "" {
			vWriteJSON(w, 200, map[string]any{"error": "缺少按键"})
			return
		}
		if _, err := s.hc.at("AT+VTS="+in.Digit, 4000); err != nil {
			vWriteJSON(w, 200, map[string]any{"error": err.Error()})
			return
		}
		vWriteJSON(w, 200, map[string]any{"ok": true})
	})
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
		callID, ok := lookupOperation(op)
		if !ok || callID == "" {
			// 未确认或拨号被拒：协议要求身份字段留空、状态 unknown。
			status := "unknown"
			if ok {
				status = "rejected"
			}
			vWriteJSON(w, 200, map[string]any{"version": 1, "operation_id": op, "status": status, "call_state": "unknown"})
			return
		}
		payload := s.callStatusPayload()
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
	mux.HandleFunc("/api/calls/audio/host/warmup", func(w http.ResponseWriter, r *http.Request) {
		vWriteJSON(w, 200, map[string]any{"ok": true, "audio_available": true, "warmed_up": true})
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
		vWriteJSON(w, 200, map[string]any{"ok": true, "audio_available": true, "registered": true})
	})
	mux.HandleFunc("/api/calls/audio/host/config", func(w http.ResponseWriter, r *http.Request) {
		// 字段按 iOS MaVoAudioHostConfig 的真实 CodingKeys 输出：缺 vendor_id/product_id/
		// location_id/route_ready 会让 App 端解码直接失败（进而反复重拉）。
		vWriteJSON(w, 200, map[string]any{
			"ok":                   true,
			"audio_available":      true,
			"vendor_id":            0x2c7c,
			"product_id":           0x0125,
			"location_id":          0x001d0000,
			"route_ready":          true,
			"route_session_ready":  true,
			"route_running":        true,
			"route_error":          "",
			"statistics_available": false,
			"pcm_host":             "airsim.example.com",
			"pcm_port":             9545,
			"channels":             1,
			"frame_ms":             20,
			"warmed_up":            true,
			"audio_tls":            true,
			"codec":                "pcm_s16le",
			"sample_rate":          8000,
			"frame_bytes":          320,
			"mode":                 "local",
		})
	})
	mux.HandleFunc("/api/system/power", func(w http.ResponseWriter, r *http.Request) {
		// 移植自作者 agent 的 /api/system/power：只读 sysfs 的温度/电源遥测。
		vWriteJSON(w, 200, cachedPower())
	})
	mux.HandleFunc("/api/status", func(w http.ResponseWriter, r *http.Request) {
		out := map[string]any{"ok": true, "version": 1, "phone_number": hc.number(), "device_name": "DJ-4G", "agent_kind": "standalone", "runtime_profile": "mu300-openwrt", "canonical_call_ids": true}
		// App 的 /api/status 会解码 signal_dbm / cellular_state 等字段用于显示信号强度。
		if raw, err := hc.at("AT+CSQ", 2000); err == nil {
			if dbm, ok := parseCSQSignal(raw); ok {
				out["signal_dbm"] = dbm
			}
		}
		if raw, err := hc.at("AT+CREG?", 2000); err == nil {
			if text, state, ok := parseCREGStatus(raw); ok {
				out["reg_status_text"] = text
				out["cellular_state"] = state
			}
		}
		if op := cachedOperator(hc); op != "" {
			out["operator"] = op
		}
		d := hc.deviceInfo()
		if d.imei != "" {
			out["imei"] = d.imei
		}
		if d.manufacturer != "" {
			out["manufacturer"] = d.manufacturer
		}
		if d.model != "" {
			out["model"] = d.model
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
		if st, _ := out["cellular_state"].(string); st != "" {
			if t := hc.lastRegistered(st); !t.IsZero() {
				out["last_registered_at"] = t.UTC().Format(time.RFC3339)
			}
		}
		vWriteJSON(w, 200, out)
	})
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
			payload := s.callStatusPayload()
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
			call := s.callStatusPayload()
			rev, _ := call["revision"].(uint64)
			// rev != after 立即返回（含 App 用无效游标 MAX 的情况，见 /api/calls/events）。
			if rev != after || !time.Now().Before(deadline) {
				vWriteJSON(w, 200, map[string]any{
					"revision": rev, "sms_revision": smsRev(), "sms_pending": smsPending(), "call": call,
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
		payload := s.callStatusPayload()
		activeID := payloadActiveID(payload)
		if activeID != "" && (in.CallID == "" || activeID == in.CallID) {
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
				log.Printf("resolve %s: agent %q not local -> 409", in.CallID, agentID)
				vWriteJSON(w, 409, map[string]any{"error": "call identity mismatch"})
				return
			}
			deadline := time.Now().Add(1500 * time.Millisecond)
			for {
				// 每次重查 CLCC：推送和 CLCC/URC 落账之间有几百毫秒窗口，
				// 只读缓存会把这个竞态又变成 409。
				payload = s.callStatusPayload()
				if _, ok := s.uniqueRingingIncomingID(); ok {
					log.Printf("resolve %s: bound to active ringing incoming call", in.CallID)
					vWriteJSON(w, 200, payload)
					return
				}
				if time.Now().After(deadline) {
					break
				}
				time.Sleep(150 * time.Millisecond)
			}
			log.Printf("resolve %s: no unique ringing incoming call -> 409", in.CallID)
			vWriteJSON(w, 409, map[string]any{"error": "call identity mismatch"})
			return
		}
		if activeID == "" {
			log.Printf("resolve %s: no active call -> 409", in.CallID)
			vWriteJSON(w, 409, map[string]any{"error": "call not found"})
			return
		}
		log.Printf("resolve %s: active=%s -> 409 identity mismatch", in.CallID, activeID)
		vWriteJSON(w, 409, map[string]any{"error": "call identity mismatch"})
	})

	mux.HandleFunc("/api/sms/delete", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Index int  `json:"index"`
			All   bool `json:"all"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		// 模组侧可能已经自动清理过（CPMS 显示 0 条），此时 AT+CMGD 必然失败；
		// 但列表里的这条仍然占着 App 的收件箱，删除要以内存记录为准。
		del := func(id int64) bool {
			return db.deleteByID(id, func(memory string, idx int) error {
				if err := deleteSMSAt(memory, idx); err != nil {
					log.Printf("sms delete: module copy already gone (%v)", err)
				}
				return nil
			})
		}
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
	mux.HandleFunc("/api/sms/ack", func(w http.ResponseWriter, r *http.Request) {
		// App 在本地保存成功后提交已送达的 id。开启「读取后自动清理模块短信」时，
		// 这里同步删除 Hideck 的历史，避免两端各留一份、删了又回来。
		var in struct {
			IDs []string `json:"ids"`
		}
		_ = json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&in)
		// 默认开启「读取后自动清理模块短信」；App 里关掉开关即停止删除。
		deleted, failed := 0, 0
		if s.smsSet.get() {
			for _, id := range in.IDs {
				rest := strings.TrimPrefix(strings.TrimSpace(id), "hideck-")
				num := rest
				if i := strings.IndexByte(rest, '-'); i > 0 {
					num = rest[:i]
				}
				if num == "" {
					continue
				}
				n, perr := strconv.ParseInt(num, 10, 64)
				if perr != nil {
					failed++
					continue
				}
				if db.dropModuleCopy(n, deleteSMSAt) {
					deleted++
				} else {
					failed++
				}
			}
			if deleted > 0 {
				if failed > 0 {
					log.Printf("sms ack: deleted %d, failed %d", deleted, failed)
				}
			}
		}
		vWriteJSON(w, 200, map[string]any{"ok": true, "deleted": deleted})
	})
	mux.HandleFunc("/api/sms/refresh", func(w http.ResponseWriter, r *http.Request) { vWriteJSON(w, 200, map[string]any{"ok": true}) })
	mux.HandleFunc("/api/sms/settings", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch || r.Method == http.MethodPost {
			var in struct {
				AutoCleanup *bool `json:"auto_cleanup_me"`
			}
			if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in) == nil && in.AutoCleanup != nil {
				s.smsSet.set(*in.AutoCleanup)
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
		resp, err := hc.at("AT+CSQ", 4000)
		if err != nil {
			vWriteJSON(w, 502, map[string]any{"error": err.Error()})
			return
		}
		rssi, ber := -1, -1
		if i := strings.Index(resp, "+CSQ:"); i >= 0 {
			fields := strings.FieldsFunc(resp[i+5:], func(c rune) bool { return c == ',' || c == '\n' || c == '\r' || c == ' ' })
			if len(fields) >= 2 {
				rssi, _ = strconv.Atoi(strings.TrimSpace(fields[0]))
				ber, _ = strconv.Atoi(strings.TrimSpace(fields[1]))
			}
		}
		if rssi < 0 || rssi > 31 {
			vWriteJSON(w, 502, map[string]any{"error": "csq unavailable", "raw": strings.TrimSpace(resp)})
			return
		}
		level := rssi * 5 / 31
		if level > 5 {
			level = 5
		}
		vWriteJSON(w, 200, map[string]any{
			"rssi": rssi, "ber": ber, "level": level,
			"dbm":            -113 + 2*rssi,
			"observed_at_ms": time.Now().UnixMilli(),
		})
	})
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, r *http.Request) { vWriteJSON(w, 200, map[string]string{"status": "ok"}) })
	srv := &http.Server{Addr: listen, Handler: mux, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 30 * time.Second, WriteTimeout: 90 * time.Second}
	log.Printf("voice server listening on %s (in-process AT)", listen)
	log.Fatal(srv.ListenAndServe())
}

var (
	answeredMu sync.Mutex
	answeredAt = map[string]time.Time{}

	opMu  sync.Mutex
	opLog = map[string]string{} // operation_id -> call_id（空串表示拨号被拒）
	opSeq []string
)

func rememberOperation(op, callID string) {
	if op == "" {
		return
	}
	opMu.Lock()
	opLog[op] = callID
	opSeq = append(opSeq, op)
	if len(opSeq) > 32 {
		delete(opLog, opSeq[0])
		opSeq = opSeq[1:]
	}
	opMu.Unlock()
}

func lookupOperation(op string) (string, bool) {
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

func markAnswered(callID string) {
	if callID == "" {
		return
	}
	answeredMu.Lock()
	answeredAt[callID] = time.Now()
	answeredMu.Unlock()
}

// recentlyAnswered 判断同一通电话是否已在 15 秒内应答成功过。
func recentlyAnswered(callID string) (time.Time, bool) {
	answeredMu.Lock()
	defer answeredMu.Unlock()
	t, ok := answeredAt[callID]
	if !ok || time.Since(t) > 15*time.Second {
		return time.Time{}, false
	}
	return t, true
}

var (
	smsMu       sync.Mutex
	smsLastSeen        = -1
	smsRevision uint64 = 1
)

// smsPending 返回 Agent 侧待同步的短信条数；App 靠它决定是否拉取 /api/sms。
func smsPending() int {
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get("http://127.0.0.1:7577/api/sms/status")
	if err != nil {
		return 0
	}
	defer resp.Body.Close()
	var out struct {
		Count int `json:"count"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&out) != nil {
		return 0
	}
	return out.Count
}

// smsRev 在待同步条数变化时递增，让 App 的事件轮询感知到“有新短信”。
func smsRev() uint64 {
	n := smsPending()
	smsMu.Lock()
	defer smsMu.Unlock()
	if n != smsLastSeen {
		smsLastSeen = n
		smsRevision++
	}
	return smsRevision
}

// smsDeliveryID 生成全局唯一且稳定的投递 ID。
// 不能用 agent 的数值 ID：agent 重启后 ID 会从头再来，App 会把它当成
// 以前删除过的旧消息而过滤掉（表现为“发出去的短信不显示”）。
func smsDeliveryID(agentID int64, sender, timestamp, content, direction string) string {
	sum := sha256.Sum256([]byte(sender + "\x00" + timestamp + "\x00" + content + "\x00" + direction))
	// 保留 agent 数字 ID：ack 时要用它去删模组存储里的短信。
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
		default:
			return "未注册", "unregistered", true
		}
	}
	return "", "", false
}

var operatorCache struct {
	mu   sync.Mutex
	at   time.Time
	name string
}

// cachedOperator 每 60 秒读一次 AT+COPS?，避免状态轮询频繁占用串口。
func cachedOperator(c *hideck) string {
	operatorCache.mu.Lock()
	defer operatorCache.mu.Unlock()
	if time.Since(operatorCache.at) < time.Minute {
		return operatorCache.name
	}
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
