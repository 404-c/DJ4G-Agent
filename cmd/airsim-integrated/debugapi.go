package main

// /api/debug：App「Verbose 日志调试」的「手动读取安卓日志」入口。
//
// 请求形状与 internal/cloudagent 的 debugStatus 相同：
//   GET /api/debug?after=<sequence>&limit=<n>
// 响应必须包含 App ModuleDebugSnapshot 的 debug/agent/at/traffic/modem/
// calls/sms/voice/events 全部字段；缺字段或 events 为 null 时整次解码失败。
//
// 这个 handler 只读内存快照，不做任何 AT 查询：App 的请求超时是 6 秒，
// 不能排在 CLCC/短信轮询后面。

import (
	"net/http"
	"runtime"
	"strings"
	"time"

	"airsim.local/dj4g/internal/gatewayd"
)

// 统一使用构建时注入的网关版本，保留客户端识别的 QDC507 集成版标记。
var debugAgentVersion = gatewayd.BuildVersion() + "-qdc507+integrated"

var processStartedAt = time.Now()

func (s *server) handleDebug(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		vWriteJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	after := queryUint(r, "after")
	limit := int(queryUint(r, "limit"))
	events, latest, stored := agentDebug.snapshot(after, limit)

	history, _, _ := s.book.snapshot()
	var active any
	for i := range history {
		switch history[i].State {
		case "active", "dialing", "ringing", "incoming", "held", "waiting":
			active = history[i]
		}
		if active != nil {
			break
		}
	}

	info := s.hc.cachedInfo()
	lastSuccess, failures, reopens := modemHealth()
	var memory runtime.MemStats
	runtime.ReadMemStats(&memory)

	vWriteJSON(w, http.StatusOK, map[string]any{
		"debug": map[string]any{
			"latest_sequence": latest, "returned_events": len(events),
			"stored_bytes": stored, "max_events": debugMaxEvents,
			"max_stored_bytes": debugMaxStoredBytes,
		},
		"agent": map[string]any{
			"version":        debugAgentVersion,
			"uptime_seconds": int(time.Since(processStartedAt).Seconds()),
			"goroutines":     runtime.NumGoroutine(),
			"heap_bytes":     memory.HeapAlloc,
		},
		"at": map[string]any{
			"device":               atDevicePath(),
			"last_success_at":      atLastSuccessValue(lastSuccess),
			"consecutive_failures": failures,
			"reopen_count":         reopens,
		},
		// 模组没有独立的流量计数接口；保持 null 让 App 显示「不可用」而不是 0。
		"traffic": map[string]any{"interface": nil, "rx_bytes": nil, "tx_bytes": nil, "error": nil},
		"modem":   modemDebugPayload(info),
		"calls": map[string]any{
			"active": active, "history_count": len(history),
			"event_driven": true, "last_error": "",
		},
		"sms": map[string]any{"count": len(db.list()), "last_error": lastPollError()},
		"voice": map[string]any{
			"ready": true, "runtime_installed": true, "runtime_source": nil,
			"runtime_detail": nil, "last_error": nil,
		},
		"events": events,
	})
}

func (s *server) handleDebugClear(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		vWriteJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
		return
	}
	agentDebug.clear()
	// 清空后留一条标记，方便确认清除动作确实到达设备。
	debugAdd("system", "", "debug log cleared", "", nil)
	vWriteJSON(w, http.StatusOK, map[string]any{"cleared": true})
}

func atDevicePath() string {
	if modem != nil && modem.device != "" {
		return modem.device
	}
	return "/dev/ttyUSB2"
}

func atLastSuccessValue(value time.Time) any {
	if value.IsZero() {
		return nil
	}
	return value.UTC().Format(time.RFC3339Nano)
}

// modemDebugPayload 只使用已缓存/已配置的数据，不在调试读取路径里发起 AT。
func modemDebugPayload(info devInfo) map[string]any {
	payload := map[string]any{}
	if info.imei != "" {
		payload["imei"] = info.imei
		payload["sim_inserted"] = info.simInserted
	}
	if info.firmware != "" {
		payload["firmware"] = info.firmware
	}
	if info.iccid != "" {
		payload["iccid"] = info.iccid
	}
	if info.imsi != "" {
		payload["imsi"] = info.imsi
	}
	if info.networkMode != "" {
		payload["network_mode"] = info.networkMode
	}
	if info.radioBand != "" {
		payload["radio_band"] = info.radioBand
	}
	if operator := cachedOperatorName(); operator != "" {
		payload["operator"] = operator
	}
	return payload
}

func (c *hideck) cachedInfo() devInfo {
	c.infoMu.Lock()
	defer c.infoMu.Unlock()
	return c.info
}

// cachedOperatorName 只返回 1 分钟内的运营商缓存，未命中时由调用方显示空，
// 避免在调试读取路径里排一条 AT+COPS 查询。
func cachedOperatorName() string {
	operatorCache.mu.Lock()
	defer operatorCache.mu.Unlock()
	if time.Since(operatorCache.at) < time.Minute {
		return operatorCache.name
	}
	return ""
}

// requestTraceID 读取 App 在 Verbose 模式下带的链路 id（网关会原样转发到
// 本机 8575 端口），用于把 APP 与 AGENT 两侧的事件对应起来。
func requestTraceID(r *http.Request) string {
	trace := strings.TrimSpace(r.Header.Get("X-AirSIM-Trace-ID"))
	if len(trace) > 128 {
		trace = trace[:128]
	}
	return trace
}

func traceFields(r *http.Request) map[string]string {
	if trace := requestTraceID(r); trace != "" {
		return map[string]string{"trace_id": trace}
	}
	return nil
}

func debugCallFields(r *http.Request, callID string) map[string]string {
	fields := traceFields(r)
	if fields == nil {
		fields = map[string]string{}
	}
	if callID != "" {
		fields["call_id"] = callID
	}
	return fields
}

// maskPhone 只保留国家码/号段与后 4 位；调试日志会被分享，避免完整号码。
func maskPhone(number string) string {
	number = strings.TrimSpace(number)
	digits := number
	if len(digits) <= 7 {
		if len(digits) <= 2 {
			return "***"
		}
		return "****" + digits[len(digits)-2:]
	}
	prefix := digits[:3]
	suffix := digits[len(digits)-4:]
	return prefix + "****" + suffix
}

func controlActionLabel(action string) string {
	switch action {
	case "answer":
		return "接听"
	case "hangup":
		return "挂断"
	case "reject":
		return "拒接"
	}
	return action
}

// 通话生命周期事件：由 callBook.update 在状态迁移时调用（调用方持有 b.mu，
// 这里只写独立的调试缓冲，不再获取通话簿锁）。
func debugCallStarted(call *liveCall) {
	label := "新通话"
	switch call.Direction {
	case "incoming":
		label = "来电"
	case "outgoing":
		label = "去电"
	}
	fields := map[string]string{
		"call_id":   call.id(),
		"number":    maskPhone(call.Number),
		"direction": call.Direction,
		"state":     call.State,
	}
	debugAdd("voice", "event", label+" "+maskPhone(call.Number), "", fields)
}

func debugCallChanged(call *liveCall, previousState, previousNumber string) {
	fields := map[string]string{
		"call_id": call.id(), "number": maskPhone(call.Number),
		"from": previousState, "to": call.State,
	}
	summary := "通话状态 " + previousState + " → " + call.State
	if call.Number != previousNumber {
		fields["previous_number"] = maskPhone(previousNumber)
		summary = "通话号码更新 " + maskPhone(call.Number)
	}
	debugAdd("voice", "event", summary, "", fields)
}

func debugCallEnded(call *liveCall) {
	fields := map[string]string{
		"call_id": call.id(), "number": maskPhone(call.Number), "direction": call.Direction,
		"state": "ended",
	}
	if call.State == "incoming" {
		fields["missed"] = "true"
	}
	debugAdd("voice", "event", "通话结束 "+maskPhone(call.Number), "", fields)
}
