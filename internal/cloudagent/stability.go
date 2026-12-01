package cloudagent

import (
	"context"
	"log"
	"net/http"
	"os"
	"runtime"
	runtimedebug "runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// 集成版单进程同时跑电话/音频/录音/Relay/云端 agent，实测 heap 4.4MB /
	// RSS 21.7MB。20MB 上限会把正常波动误判成内存压力并触发频繁 GC，
	// 默认放宽到 64MB，仍由 AIRSIM_MEMORY_LIMIT_MB 按设备内存覆盖。
	defaultAgentMemoryLimitBytes = 64 << 20
	agentGCPercent               = 50
	defaultNormalRequests        = 4
	defaultControlRequests       = 4
	defaultLongPolls             = 2
)

// agentMemoryLimitBytes 在包初始化时读取一次环境变量覆盖，启动后保持稳定，
// 便于 configureRuntimeStability、监控日志和调试接口使用同一个值。
var agentMemoryLimitBytes = agentMemoryLimitFromEnvironment(os.Getenv)

// agentMemoryLimitFromEnvironment 解析 AIRSIM_MEMORY_LIMIT_MB；缺省、非法或
// 超出 8..4096MB 的值回退默认上限，避免错误配置把 Runtime 逼进 GC 抖动。
func agentMemoryLimitFromEnvironment(getenv func(string) string) int64 {
	raw := strings.TrimSpace(getenv("AIRSIM_MEMORY_LIMIT_MB"))
	if raw == "" {
		return defaultAgentMemoryLimitBytes
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value < 8 || value > 4096 {
		return defaultAgentMemoryLimitBytes
	}
	return value << 20
}

type requestClass uint8

const (
	requestClassNormal requestClass = iota
	requestClassControl
	requestClassLongPoll
	requestClassAndroidPoll
)

type requestAdmission struct {
	normal      chan struct{}
	control     chan struct{}
	longPoll    chan struct{}
	androidPoll chan struct{}
}

func newRequestAdmission(normal, control, longPoll int) *requestAdmission {
	return &requestAdmission{
		normal: make(chan struct{}, normal), control: make(chan struct{}, control),
		longPoll:    make(chan struct{}, longPoll),
		androidPoll: make(chan struct{}, 1),
	}
}

func classifyRequest(path string) requestClass {
	switch path {
	case "/api/android/commands/next":
		return requestClassAndroidPoll
	case "/api/events", "/api/calls/events":
		return requestClassLongPoll
	case "/api/health", "/api/android/calls/event", "/api/android/commands/result":
		return requestClassControl
	}
	if strings.HasPrefix(path, "/api/calls/dial") ||
		strings.HasPrefix(path, "/api/calls/answer") ||
		strings.HasPrefix(path, "/api/calls/reject") ||
		strings.HasPrefix(path, "/api/calls/hangup") ||
		strings.HasPrefix(path, "/api/calls/dtmf") ||
		strings.HasPrefix(path, "/api/calls/audio/") {
		return requestClassControl
	}
	return requestClassNormal
}

func (a *requestAdmission) acquire(ctx context.Context, path string) (func(), bool) {
	var semaphore chan struct{}
	switch classifyRequest(path) {
	case requestClassControl:
		semaphore = a.control
	case requestClassLongPoll:
		semaphore = a.longPoll
	case requestClassAndroidPoll:
		semaphore = a.androidPoll
	default:
		semaphore = a.normal
	}
	select {
	case semaphore <- struct{}{}:
		return func() { <-semaphore }, true
	case <-ctx.Done():
		return func() {}, false
	default:
		return func() {}, false
	}
}

func rejectBusy(response http.ResponseWriter) {
	response.Header().Set("Retry-After", "1")
	writeError(response, http.StatusServiceUnavailable, "Agent 正在保护通话控制，请稍后重试")
}

// operationFlight 让同一控制操作的并发请求等待同一结果，避免重复发送 AT 命令。
type operationFlight struct {
	mu   sync.Mutex
	call *operationCall
}

type operationCall struct {
	done chan struct{}
	err  error
}

func (f *operationFlight) Do(operation func() error) error {
	f.mu.Lock()
	if call := f.call; call != nil {
		f.mu.Unlock()
		<-call.done
		return call.err
	}
	call := &operationCall{done: make(chan struct{})}
	f.call = call
	f.mu.Unlock()

	call.err = operation()
	f.mu.Lock()
	f.call = nil
	close(call.done)
	f.mu.Unlock()
	return call.err
}

func configureRuntimeStability() {
	runtimedebug.SetMemoryLimit(agentMemoryLimitBytes)
	runtimedebug.SetGCPercent(agentGCPercent)
}

func startRuntimeMonitor(logger *log.Logger) {
	ticker := time.NewTicker(10 * time.Second)
	defer ticker.Stop()
	for range ticker.C {
		var memory runtime.MemStats
		runtime.ReadMemStats(&memory)
		goroutines := runtime.NumGoroutine()
		// 告警阈值跟随内存上限（默认 64MB → 32MB），不再写死 16MB：
		// 上限调高后 16MB 会在正常负载下误报并触发多余 GC。
		pressureThreshold := agentMemoryLimitBytes / 2
		if memory.HeapAlloc >= uint64(pressureThreshold) || goroutines >= 256 {
			logger.Printf("运行压力告警 goroutines=%d heap=%d threshold=%d limit=%d，主动回收",
				goroutines, memory.HeapAlloc, pressureThreshold, agentMemoryLimitBytes)
			runtime.GC()
		}
	}
}
