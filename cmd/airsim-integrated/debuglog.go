package main

// 设备侧 Verbose 调试环形缓冲。
//
// App 的「Verbose 日志调试 → 手动读取安卓日志」实际请求 GET /api/debug，
// 读取调试事件（debug/events）、AT 健康度和通话/短信摘要。这里的事件格式
// 与 internal/cloudagent 的 debugLog 保持一致，避免客户端两套解码。
//
// 只保留有界内存：最多 2000 条、2 MiB；超出后从最旧事件开始淘汰。

import (
	"bufio"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	debugMaxEvents      = 2000
	debugMaxPayload     = 32 * 1024
	debugMaxStoredBytes = 2 * 1024 * 1024
	debugMaxFields      = 24
	debugMaxFieldBytes  = 4 * 1024
)

type debugEvent struct {
	Sequence  uint64            `json:"sequence"`
	Timestamp time.Time         `json:"timestamp"`
	Category  string            `json:"category"`
	Direction string            `json:"direction,omitempty"`
	Summary   string            `json:"summary"`
	Payload   string            `json:"payload,omitempty"`
	Fields    map[string]string `json:"fields,omitempty"`
}

type debugLog struct {
	mu          sync.Mutex
	next        uint64
	storedBytes int
	events      []debugEvent
}

var agentDebug = &debugLog{}

var debugSafeID = regexp.MustCompile(`^(?:trace-[a-zA-Z]{1,16}|[0-9a-fA-F]{8}-(?:[0-9a-fA-F]{4}-){3}[0-9a-fA-F]{12})$`)
var debugMetric = regexp.MustCompile(`^[0-9]{1,9}$`)
var debugPrivate = regexp.MustCompile(`(?i)(?:[0-9][ ()+-]*){7,}|(?:[a-z0-9-]+\.)+[a-z]{2,}|\S*://\S*|[a-z0-9_-]{24,}`)

// Debug snapshots are shareable. Only pass through known scalar fields,
// never arbitrary RPC bodies, paths, response text or AT arguments.
func debugAdd(category, direction, summary, _ string, fields map[string]string) {
	clean := make(map[string]string)
	for key, value := range fields {
		switch key {
		case "duration_ms", "status", "response_bytes", "chars", "segments", "count":
			if debugMetric.MatchString(value) {
				clean[key] = value
			}
		case "trace_id":
			if debugSafeID.MatchString(value) {
				clean[key] = value
			}
		case "version":
			if value == debugAgentVersion {
				clean[key] = value
			}
		}
	}
	switch category {
	case "at":
		summary = "AT"
		if cmd := fields["cmd"]; strings.HasPrefix(cmd, "AT") {
			verb, _, _ := strings.Cut(cmd, "=")
			if len(verb) <= 20 && !debugPrivate.MatchString(verb) && !strings.ContainsAny(verb, " \r\n\";") {
				summary = verb
			}
		}
	case "sms":
		switch direction {
		case "error":
			summary = "短信提交未确认"
		case "event":
			summary = "收到短信"
		case "result":
			summary = "短信提交成功"
		default:
			summary = "短信状态"
		}
	case "cloud-command":
		summary = "云端命令"
	default:
		summary = debugPrivate.ReplaceAllString(summary, "[hidden]")
	}
	agentDebug.add(category, direction, summary, "", clean)
}

func debugRoute(path string) string {
	switch path {
	case "/api/calls/dial", "/api/calls/answer", "/api/calls/reject", "/api/calls/hangup", "/api/calls/status", "/api/calls/resolve", "/api/calls/dtmf",
		"/api/status", "/api/sms", "/api/sms/send", "/api/sms/ack", "/api/sms/delete", "/api/sms/status", "/api/sms/settings", "/api/push/register", "/api/push/status":
		return path
	}
	return "/other"
}

// debugAddThrottled 用于可能高频重复的失败路径（AT 超时、云端轮询失败等）：
// 同一 key 在 every 内只记录一次，避免把环形缓冲刷空。
func debugAddThrottled(key string, every time.Duration, category, direction, summary, payload string, fields map[string]string) {
	if !debugThrottle.allow(key, every) {
		return
	}
	debugAdd(category, direction, summary, payload, fields)
}

func (d *debugLog) add(category, direction, summary, payload string, fields map[string]string) {
	category = debugTruncate(strings.TrimSpace(category), 64)
	direction = debugTruncate(strings.TrimSpace(direction), 64)
	summary = debugTruncate(strings.TrimSpace(summary), 512)
	payload = debugTruncate(payload, debugMaxPayload)
	copied := make(map[string]string, len(fields))
	for key, value := range fields {
		if len(copied) >= debugMaxFields {
			break
		}
		key = debugTruncate(strings.TrimSpace(key), 64)
		if key == "" {
			continue
		}
		copied[key] = debugTruncate(value, debugMaxFieldBytes)
	}
	if len(copied) == 0 {
		copied = nil
	}

	d.mu.Lock()
	d.next++
	event := debugEvent{
		Sequence: d.next, Timestamp: time.Now().UTC(), Category: category,
		Direction: direction, Summary: summary, Payload: payload, Fields: copied,
	}
	d.events = append(d.events, event)
	d.storedBytes += debugEventSize(event)
	for len(d.events) > debugMaxEvents || d.storedBytes > debugMaxStoredBytes {
		removed := d.events[0]
		d.storedBytes -= debugEventSize(removed)
		d.events = d.events[1:]
	}
	d.mu.Unlock()
}

func (d *debugLog) snapshot(after uint64, limit int) ([]debugEvent, uint64, int) {
	if limit <= 0 || limit > debugMaxEvents {
		limit = debugMaxEvents
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	start := 0
	for start < len(d.events) && d.events[start].Sequence <= after {
		start++
	}
	if remaining := len(d.events) - start; remaining > limit {
		start = len(d.events) - limit
	}
	// 必须是空数组而不是 nil：App 端按 [ModuleDebugEvent] 解码，null 会直接
	// 让整次读取失败（显示 Agent 不可达）。
	result := make([]debugEvent, len(d.events)-start)
	copy(result, d.events[start:])
	return result, d.next, d.storedBytes
}

func (d *debugLog) clear() {
	d.mu.Lock()
	d.events = nil
	d.storedBytes = 0
	d.mu.Unlock()
}

func debugEventSize(event debugEvent) int {
	size := len(event.Category) + len(event.Direction) + len(event.Summary) + len(event.Payload)
	for key, value := range event.Fields {
		size += len(key) + len(value)
	}
	return size
}

// debugTruncate 按字节上限截断，并回退到 UTF-8 字符边界；截断时追加提示。
func debugTruncate(value string, limit int) string {
	if limit <= 0 || len(value) <= limit {
		return value
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(value[cut]) {
		cut--
	}
	return value[:cut] + "\n...[truncated]"
}

type debugThrottleStore struct {
	mu   sync.Mutex
	last map[string]time.Time
}

var debugThrottle = &debugThrottleStore{}

func (t *debugThrottleStore) allow(key string, every time.Duration) bool {
	if every <= 0 {
		return true
	}
	now := time.Now()
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.last == nil {
		t.last = map[string]time.Time{}
	}
	if seen, ok := t.last[key]; ok && now.Sub(seen) < every {
		return false
	}
	if len(t.last) > 512 {
		for k, seen := range t.last {
			if now.Sub(seen) > time.Hour {
				delete(t.last, k)
			}
		}
	}
	t.last[key] = now
	return true
}

// debugHTTPMiddleware 在兼容层入口记录 App 的控制请求。成功的 GET 轮询
// （/api/events、/api/status、/api/sms 等）由 App 自己的本机链路记录，
// 服务端不再重复灌入，避免把环形缓冲刷满；POST/PATCH 与任何 4xx/5xx 都保留。
func debugHTTPMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// /api/debug 本身与 WebSocket 升级不记录：
		// 前者避免读取动作污染日志，后者请求生命周期不适合按 HTTP 事件统计。
		if r.URL.Path == "/api/debug" || r.URL.Path == "/api/debug/clear" ||
			strings.HasPrefix(r.URL.Path, "/api/watch") {
			next.ServeHTTP(w, r)
			return
		}
		started := time.Now()
		recorder := &debugResponseWriter{ResponseWriter: w}
		next.ServeHTTP(recorder, r)
		status := recorder.status
		if status == 0 {
			status = http.StatusOK
		}
		if r.Method == http.MethodGet && status < http.StatusBadRequest {
			return
		}
		fields := map[string]string{
			"status":      strconv.Itoa(status),
			"duration_ms": strconv.FormatInt(time.Since(started).Milliseconds(), 10),
		}
		if recorder.bytes > 0 {
			fields["response_bytes"] = strconv.Itoa(recorder.bytes)
		}
		if trace := strings.TrimSpace(r.Header.Get("X-AirSIM-Trace-ID")); trace != "" {
			fields["trace_id"] = trace
		}
		if r.RemoteAddr != "" {
			fields["remote"] = r.RemoteAddr
		}
		debugAdd("vowlan", "request/response", r.Method+" "+debugRoute(r.URL.Path), "", fields)
	})
}

type debugResponseWriter struct {
	http.ResponseWriter
	status int
	bytes  int
}

func (w *debugResponseWriter) WriteHeader(status int) {
	if w.status != 0 {
		return
	}
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *debugResponseWriter) Write(payload []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	written, err := w.ResponseWriter.Write(payload)
	w.bytes += written
	return written, err
}

// Unwrap 让 http.ResponseController 能找到底层连接（Flush/SetWriteDeadline），
// ReverseProxy 的长轮询与 WebSocket 升级都依赖它。
func (w *debugResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *debugResponseWriter) Flush() {
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *debugResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, http.ErrNotSupported
	}
	return hijacker.Hijack()
}
