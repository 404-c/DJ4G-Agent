package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"airsim.local/dj4g/internal/cloudagent"
	"airsim.local/dj4g/internal/deviceprofile"
	"github.com/gorilla/websocket"
)

const maxBody = 2 << 20

func runRelay() {
	fs := flag.NewFlagSet("integrated", flag.ContinueOnError)
	listen := fs.String("listen", "0.0.0.0:19446", "listen address")
	tlsCert := fs.String("tls-cert", envOr("AIRSIM_RELAY_TLS_CERT", certFile), "TLS certificate (fullchain to serve HTTPS")
	tlsKey := fs.String("tls-key", envOr("AIRSIM_RELAY_TLS_KEY", keyFile), "TLS private key")
	// 转发层固定回源到配置的上游 relay（relay-upstream/默认 ECS），不能跟随
	// App 回写的 relay_url；否则 App 选了我们自己的公网层时会自我代理成环。
	upstream := fs.String("upstream", relayBaseURL(), "relay base URL")
	logPath := fs.String("log", "/root/airsim-relay-shim.log", "request log")
	slot := fs.String("slot", "SIM 1", "sim_slot value to inject when missing")
	_ = fs.Parse(nil)

	if fi, e := os.Stat(*logPath); e == nil && fi.Size() > 1<<20 {
		_ = os.Rename(*logPath, *logPath+".1")
	}
	lf, err := os.OpenFile(*logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		log.Fatalf("open log: %v", err)
	}
	defer lf.Close()
	logger := log.New(lf, "", log.LstdFlags)

	tr := &http.Transport{
		Proxy:               nil,
		ForceAttemptHTTP2:   true,
		MaxIdleConns:        16,
		IdleConnTimeout:     90 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
		TLSClientConfig:     &tls.Config{MinVersion: tls.VersionTLS12},
	}
	client := &http.Client{CheckRedirect: noRelayRedirect, Transport: tr, Timeout: 20 * time.Second}
	base := strings.TrimRight(*upstream, "/")
	upURL, parseErr := url.Parse(base)
	if parseErr != nil || secureBase(base) == "" {
		logger.Print("relay disabled: invalid upstream")
		return
	}
	upHost := upURL.Host
	if upHost != "" && !strings.Contains(upHost, ":") {
		upHost += ":443"
	}

	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 云端 agent 的命令 WS 会吞掉 call_control（它不执行），导致应答/挂断
		// 要等 relay 重试（十几秒）才轮到本地轮询器。这里拒绝该通道，让 agent
		// 回落到 HTTP /v2/commands/pull，本地 1 秒轮询即可执行。
		if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") && strings.Contains(r.URL.Path, "/commands/connect") {
			logger.Print("websocket proxy rejected")
			http.Error(w, "command websocket disabled", http.StatusServiceUnavailable)
			return
		}
		// App 的云端媒体通道是 WebSocket，必须原样透传握手并双向转发。
		if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
			proxyWebSocket(w, r, upHost, logger)
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, maxBody))
		if err != nil {
			http.Error(w, "read body", http.StatusBadRequest)
			return
		}

		if !cloudagent.PrivateActive() {
			recordCloudMedia(r.URL.Path, body, logger)
		}
		injected := false
		if r.Method == http.MethodPost && r.URL.Path == "/v1/events/heartbeat" {
			if nb, ok := injectHeartbeat(body); ok {
				body = nb
				injected = true
			}
		}
		if r.Method == http.MethodPost && r.URL.Path == "/v1/events/sms" {
			if nb, ok := injectSimSlot(body, *slot); ok {
				body = nb
				injected = true
			}
		}

		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, r.Method, base+r.URL.RequestURI(), bytes.NewReader(body))
		if err != nil {
			http.Error(w, "build request", http.StatusBadGateway)
			return
		}
		for k, vs := range r.Header {
			if isHopByHop(k) || strings.EqualFold(k, "Host") {
				continue
			}
			for _, v := range vs {
				req.Header.Add(k, v)
			}
		}
		req.Host = ""

		resp, err := client.Do(req)
		if err != nil {
			logger.Printf("relay upstream unavailable injected=%v", injected)
			http.Error(w, "relay unreachable", http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, maxBody))
		for k, vs := range resp.Header {
			if isHopByHop(k) {
				continue
			}
			for _, v := range vs {
				w.Header().Add(k, v)
			}
		}
		w.WriteHeader(resp.StatusCode)
		w.Write(respBody)
		maybeExecuteLocal(r, respBody, logger)
		logger.Printf("relay %s status=%d injected=%v req_bytes=%d resp_bytes=%d",
			r.Method, resp.StatusCode, injected, len(body), len(respBody))
	})

	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatalf("listen: %v", err)
	}
	go fastCommandPoller(logger)
	// WebSocket 命令通道：relay 有新命令立刻推送，省掉最多 150ms 轮询延迟；
	// HTTP 轮询保留为断线兜底。
	go commandSocketLoop(logger)

	logger.Printf("relay-shim listening on %s", *listen)
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
	if *tlsCert != "" && *tlsKey != "" {
		logger.Printf("relay-shim serving HTTPS on %s", *listen)
		log.Fatal(srv.ServeTLS(ln, *tlsCert, *tlsKey))
	}
	log.Fatal(srv.Serve(ln))
}

// injectHeartbeat 给 Agent 心跳补上卡槽、信号和电量：
// relay 的 v2 鉴权只校验 device_id/device_secret，不签 body，所以可以安全注入。
func injectHeartbeat(body []byte) ([]byte, bool) {
	var hb map[string]any
	if json.Unmarshal(body, &hb) != nil {
		return nil, false
	}
	if ev, _ := hb["event"].(string); ev != "agent_heartbeat" {
		return nil, false
	}
	hb["device_name"] = deviceprofile.Name
	hb["manufacturer"] = deviceprofile.Manufacturer
	hb["model"] = deviceprofile.Model
	owner := currentOwner()
	line := lineSnapshot(owner)
	hb["phone_number"] = line.Number
	delete(hb, "signal_dbm")
	delete(hb, "signal_observed_at_ms")
	delete(hb, "signal_level")
	hb["sim_slots"] = []any{}
	if line.Account != "" {
		hb["sim_slots"] = []any{line.slot()}
		attachSignal(hb, owner, time.Now())
	}
	// 模组没有电池：不报 battery（App 显示「电量待刷新」），并剥离上游残留。
	delete(hb, "battery")
	// App 的设备卡片右侧标签只认 standalone/avf，其余都显示「Android Agent」。
	// 我们不是安卓手机，标记为 standalone，卡片显示「Standalone」。
	hb["agent_kind"] = "standalone"
	out, err := json.Marshal(hb)
	if err != nil {
		return nil, false
	}
	return out, true
}

func injectSimSlot(body []byte, slot string) ([]byte, bool) {
	var m map[string]any
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&m); err != nil {
		return body, false
	}
	if ev, _ := m["event"].(string); ev != "incoming_sms" || m["e2e"] != nil {
		return body, false
	}
	if cur, ok := m["sim_slot"].(string); ok && strings.TrimSpace(cur) != "" {
		return body, false
	}
	m["sim_slot"] = slot
	out, err := json.Marshal(m)
	if err != nil {
		return body, false
	}
	return out, true
}

// agent 拉到 call_control 命令后只做 complete、不落到本地桥，
// 导致锁屏/后台拒接对呼叫方无效。这里按命令补一次本地执行，幂等：没有在途通话就跳过。
func maybeExecuteLocal(r *http.Request, respBody []byte, logger *log.Logger) {
	if cloudagent.PrivateActive() {
		return
	}
	if r.Method != http.MethodPost || (r.URL.Path != "/v2/commands/pull" && r.URL.Path != "/v1/commands/pull") {
		return
	}
	var payload struct {
		Commands []map[string]any `json:"commands"`
	}
	if json.Unmarshal(respBody, &payload) != nil || len(payload.Commands) == 0 {
		return
	}
	for _, c := range payload.Commands {
		typ, _ := c["type"].(string)
		act, _ := c["action"].(string)
		if typ != "call_control" {
			continue
		}
		id, _ := c["call_id"].(string)
		uuid, _ := c["call_uuid"].(string)
		if rawExp, _ := c["expires_at"].(string); rawExp != "" {
			if t, err := time.Parse(time.RFC3339Nano, rawExp); err != nil || time.Now().After(t) {
				logger.Printf("local-exec %s skipped: command expired", act)
				continue
			}
		}
		go func(act, id, uuid string) {
			if _, err := execCallAction(act, id, uuid, logger); err != nil {
				logger.Print("local command failed")
			}
		}(act, id, uuid)
	}
}

// resolveCloudLocalID 用云端媒体凭据把 relay 的 call_uuid 解析成本地 call id。
// relay/App 用 "outgoing-<uuid>" 身份，本地桥用 mu300-at...-N；解析后本地控制
// 才能按真实来电校验，避免旧命令打到当前无关通话。
func resolveCloudLocalID(callUUID string) string {
	if callUUID == "" {
		return ""
	}
	raw, err := os.ReadFile("/run/airsim-cloud-media.json")
	if err != nil {
		return ""
	}
	var c struct {
		CallID   string `json:"call_id"`
		CallUUID string `json:"call_uuid"`
	}
	if json.Unmarshal(raw, &c) != nil || c.CallUUID != callUUID {
		return ""
	}
	return strings.TrimSpace(c.CallID)
}

func execCallAction(action, id, uuid string, logger *log.Logger) (map[string]any, error) {
	path, ok := map[string]string{
		"answer":        "/api/calls/answer",
		"reject":        "/api/calls/reject",
		"hangup":        "/api/calls/hangup",
		"end":           "/api/calls/hangup",
		"rescue_hangup": "/api/calls/hangup",
		"rescue_reject": "/api/calls/reject",
	}[action]
	if !ok {
		return nil, fmt.Errorf("unsupported action %s", action)
	}
	if local := resolveCloudLocalID(uuid); local != "" && local != id {
		logger.Print("local command matched")
		id = local
	}
	// 迟到的命令绝不能借用另一通电话的身份。
	if id == "" {
		return nil, fmt.Errorf("missing target call id")
	}
	body := fmt.Sprintf(`{"call_id":%q}`, id)
	req, err := http.NewRequest(http.MethodPost, "http://127.0.0.1:8575"+path, strings.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	// 标记来源：这条接听来自云端 relay 命令，云端媒体桥应接管音频管道。
	req.Header.Set("X-AirSIM-Command-Source", "cloud")
	client := &http.Client{Timeout: 12 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		logger.Print("local action failed")
		return nil, err
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
	logger.Printf("local action status=%d", resp.StatusCode)
	if resp.StatusCode >= 400 {
		return nil, fmt.Errorf("local %s HTTP %d", action, resp.StatusCode)
	}
	var result map[string]any
	if err := json.Unmarshal(out, &result); err != nil {
		return nil, fmt.Errorf("local %s: invalid response", action)
	}
	// 本地 API 用 HTTP 200 + {"error":...} 表达失败。曾把它当成功继续
	// postCallState(active/ended) 并 complete 命令，App 会显示已接通/已结束而
	// 基带实际失败；必须在这里转成错误。
	if e, _ := result["error"].(string); e != "" {
		return nil, fmt.Errorf("%s", e)
	}
	if action == "answer" {
		ok, _ := result["answered"].(bool)
		idem, _ := result["already_active"].(bool)
		if !ok && !idem {
			return nil, fmt.Errorf("answer not confirmed")
		}
	}
	if action == "hangup" || action == "end" || action == "reject" || strings.HasPrefix(action, "rescue_") {
		ok, _ := result["hung_up"].(bool)
		rej, _ := result["rejected"].(bool)
		gone, _ := result["already_ended"].(bool)
		if !ok && !rej && !gone {
			return nil, fmt.Errorf("%s not confirmed", action)
		}
	}
	return result, nil
}

func relayActiveCallID() string {
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get("http://127.0.0.1:8575/api/calls/status")
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	var st struct {
		Active *struct {
			ID string `json:"id"`
		} `json:"active"`
	}
	if json.NewDecoder(resp.Body).Decode(&st) != nil || st.Active == nil {
		return ""
	}
	return st.Active.ID
}

// fastCommandPoller 在来电窗口内每 2 秒主动拉一次命令：
// agent 自己的轮询是 30 秒一次，App 接听等不了那么久（会报「等待 agent 通道恢复」）。
var (
	executedMu sync.Mutex
	executed   = map[string]bool{}
)

func commandSeen(id string) bool {
	executedMu.Lock()
	defer executedMu.Unlock()
	if executed[id] {
		return true
	}
	executed[id] = true
	return false
}

// cloudRelayCommandsEnabled 读取 push.json：只有显式 cloud_enabled=false 才把
// 云端命令通道视为关闭（用户切到纯本地/VoWLAN）。缺省字段按启用处理，避免旧
// 配置把云端模式误关。
var privateOnlyCommands bool

func cloudRelayCommandsEnabled() bool {
	if privateOnlyCommands && !cloudagent.PrivateActive() {
		return false
	}
	raw, err := os.ReadFile("/opt/airsim/data/push.json")
	if err != nil {
		return true
	}
	var v struct {
		CloudEnabled *bool "json:\"cloud_enabled\""
	}
	if json.Unmarshal(raw, &v) != nil || v.CloudEnabled == nil {
		return true
	}
	return *v.CloudEnabled
}

func relayLocalModeBlocked() bool {
	return cloudagent.LocalModeBlocked(envOr("AIRSIM_DATA_DIR", "/opt/airsim/data"))
}

func fastCommandPoller(logger *log.Logger) {
	client := relayHTTPClient(8 * time.Second)
	clientBase := effectiveRelayBase()
	upgradeLogged := false
	localModeLogged := false
	for {
		// 本地模式配对后云端命令通道应完全静默：不拉命令、不把旧云端注册
		// 继续当成用户意图。状态变化只在切换时打印一次，避免刷日志。
		if relayLocalModeBlocked() {
			if !localModeLogged {
				logger.Printf("fast poll: local mode blocked, cloud polling disabled")
				localModeLogged = true
			}
			time.Sleep(5 * time.Second)
			continue
		}
		localModeLogged = false
		if !cloudRelayCommandsEnabled() {
			time.Sleep(5 * time.Second)
			continue
		}
		// WebSocket 命令通道为主（即时下发）；WS 连接期间 HTTP 轮询降到 5 秒
		// 兜底（覆盖断线重连期与历史命令），未连接时保持 500ms。
		pollDelay := 500 * time.Millisecond
		if relayWSConnected.Load() {
			pollDelay = 5 * time.Second
		}
		time.Sleep(pollDelay)

		// 始终轮询：呼出（dial）发生在通话建立之前，没有 creds 文件也得能拉到命令。
		var push struct {
			DeviceID     string `json:"device_id"`
			DeviceSecret string `json:"device_secret"`
			AgentID      string `json:"android_agent_id"`
		}
		raw, err := os.ReadFile("/opt/airsim/data/push.json")
		if err != nil || json.Unmarshal(raw, &push) != nil || push.DeviceSecret == "" {
			continue
		}
		agentID := push.AgentID
		if agentID == "" {
			agentID = localAgentID
		}
		body, _ := json.Marshal(map[string]string{
			"device_id": push.DeviceID, "device_secret": push.DeviceSecret, "agent_id": agentID,
		})
		base := boundRelay(push.DeviceID, push.DeviceSecret)
		if base == "" {
			continue
		}
		if base != clientBase {
			client = relayHTTPClient(8 * time.Second)
			clientBase = base
		}
		req, err := http.NewRequest(http.MethodPost, base+"/v2/commands/pull", bytes.NewReader(body))
		if err != nil {
			logger.Print("fast poll: invalid endpoint")
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			logger.Print("fast poll: request failed")
			time.Sleep(time.Second)
			continue
		}
		payload, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if resp.StatusCode != 200 {
			if isHTTPServerMismatch(resp.StatusCode, string(payload)) && upgradeRelaySchemeToHTTPS() {
				if !upgradeLogged {
					logger.Print("fast poll: HTTPS required")
					upgradeLogged = true
				}
				client = relayHTTPClient(8 * time.Second)
				clientBase = effectiveRelayBase()
				continue
			}
			logger.Printf("fast poll: pull rejected %d", resp.StatusCode)
			continue
		}
		var out struct {
			Commands []map[string]any `json:"commands"`
		}
		if json.Unmarshal(payload, &out) != nil {
			continue
		}
		for _, cmd := range out.Commands {
			handleRelayCommand(cmd, client, pushIdentity{DeviceID: push.DeviceID, DeviceSecret: push.DeviceSecret}, agentID, logger)
		}

	}
}

// pushIdentity 是 relay 命令执行所需的设备凭据。
type pushIdentity struct {
	DeviceID     string
	DeviceSecret string
}

// handleRelayCommand 执行一条 relay 命令（HTTP 轮询与 WebSocket 下发共用）。

var (
	cmdResultMu sync.Mutex
	cmdResults  = map[string]cmdOutcome{}
)

type cmdOutcome struct {
	status string
	result map[string]any
	errMsg string
}

// finishCommand 记录命令完成结果并回填 relay。
// WS 与 HTTP 兜底可能对同一条命令各完成一次：relay 只认第一次完成，
// 若兜底先到且不带 result，relay 会把结果判为失败（"Agent command failed"）。
// 因此重复完成时必须重放首次的完整结果。
func finishCommand(client *http.Client, push pushIdentity, agentID, commandID, status string, result map[string]any, errMsg string, logger *log.Logger) {
	direction := "result"
	if status != "completed" {
		direction = "error"
	}
	debugAdd("cloud-command", direction, "云端命令 "+status, errMsg, map[string]string{"command_id": commandID})
	if commandID != "" {
		cmdResultMu.Lock()
		if len(cmdResults) > 256 {
			cmdResults = map[string]cmdOutcome{}
		}
		cmdResults[commandID] = cmdOutcome{status: status, result: result, errMsg: errMsg}
		cmdResultMu.Unlock()
	}
	completeCommandResult(client, push.DeviceID, push.DeviceSecret, agentID, commandID, status, result, errMsg, logger)
}

func cachedCommandOutcome(commandID string) (cmdOutcome, bool) {
	cmdResultMu.Lock()
	defer cmdResultMu.Unlock()
	o, ok := cmdResults[commandID]
	return o, ok
}

// execDTMF 把行内按键发给本地网关（AT+VTS）。
func execDTMF(digit string, logger *log.Logger) (map[string]any, error) {
	if digit == "" {
		return nil, fmt.Errorf("empty dtmf digit")
	}
	body, _ := json.Marshal(map[string]any{"digit": digit, "call_id": relayActiveCallID()})
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Post("http://127.0.0.1:8575/api/calls/dtmf", "application/json", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	out, err := localReceipt(resp.StatusCode, raw, "ok")
	if err != nil {
		return nil, err
	}
	// App 校验云端 DTMF 结果时要求 result.sent == true（与短信一致），
	// 本地网关只回 {"ok":true}，这里补齐字段。
	out["sent"] = true
	out["ok"] = true
	logger.Print("local-exec dtmf ok")
	return out, nil
}

func handleRelayCommand(cmd map[string]any, client *http.Client, push pushIdentity, agentID string, logger *log.Logger) {
	if boundRelay(push.DeviceID, push.DeviceSecret) == "" {
		return
	}
	typ, _ := cmd["type"].(string)
	id, _ := cmd["command_id"].(string)
	debugAdd("cloud-command", "request", "云端命令 "+typ, "", map[string]string{"command_id": id})
	// 云端命令带 expires_at：relay 重投递或离线积压的命令可能在下一通电话才到达，
	// 过期命令绝不能再执行 ATA/ATH（会挂断/接起当前无关通话）。
	if raw, ok := cmd["expires_at"].(string); ok && raw != "" {
		if t, err := time.Parse(time.RFC3339Nano, raw); err != nil || time.Now().After(t) {
			if id != "" {
				finishCommand(client, push, agentID, id, "failed", nil, "云端命令已过期", logger)
			}
			return
		}
	}
	// relay 在没收到 complete 时会重复投递同一条命令；
	// 同一条只执行一次，否则重复 ATA 会把已接通的通话打断。
	if id != "" && commandSeen(id) {
		if o, ok := cachedCommandOutcome(id); ok {
			completeCommandResult(client, push.DeviceID, push.DeviceSecret, agentID, id, o.status, o.result, o.errMsg, logger)
		}
		return
	}
	switch typ {
	case "call_control":
		act, _ := cmd["action"].(string)
		cid, _ := cmd["call_id"].(string)
		uuid, _ := cmd["call_uuid"].(string)
		// relay 的 call 对象里带的是 App 侧通话身份（outgoing-<uuid>）；
		// 顶层 call_id 可能是模组本地的 mu300-at1-...，用它补报状态 App 匹配不上。
		if c, ok := cmd["call"].(map[string]any); ok {
			if v, _ := c["call_id"].(string); v != "" {
				cid = v
			}
			if v, _ := c["call_uuid"].(string); v != "" {
				uuid = v
			}
			logger.Print("call control received")
		}
		var gen uint64
		if v, ok := cmd["generation"].(float64); ok {
			gen = uint64(v)
		}
		res, err := execCallAction(act, cid, uuid, logger)
		if err != nil {
			finishCommand(client, push, agentID, id, "failed", nil, err.Error(), logger)
		} else {
			// 先补 call-state 再完成命令：App 对 end 的确认逻辑是
			// 「收到 Agent 的终态」才算成功。之前先 complete 再异步发
			// call-state，终态晚到 600ms，App 直接报「Agent 未确认」。
			if uuid == "" {
				// 命令里没带 call_uuid 时，用云端媒体凭据文件里的当前通话身份。
				if raw, e := os.ReadFile("/run/airsim-cloud-media.json"); e == nil {
					var c struct {
						CallID   string `json:"call_id"`
						CallUUID string `json:"call_uuid"`
					}
					if json.Unmarshal(raw, &c) == nil && c.CallUUID != "" && c.CallID == cid {
						uuid = c.CallUUID
						if cid == "" {
							cid = c.CallID
						}
					}
				}
			}
			if uuid != "" {
				phase := "ended"
				if act == "answer" {
					phase = "active"
				}
				postCallState(push, agentID, cid, uuid, gen, phase, logger)
			}
			if act == "end" || act == "reject" {
				if res == nil {
					res = map[string]any{}
				}
				for k, v := range endConfirmation(logger) {
					res[k] = v
				}
			}
			finishCommand(client, push, agentID, id, "completed", res, "", logger)
		}
	case "dial":
		number, _ := cmd["number"].(string)
		account, valid := relayLine(cmd, agentID)
		if !valid {
			finishCommand(client, push, agentID, id, "failed", nil, "拨号设备或线路不匹配", logger)
			return
		}
		res, err := dialLocal(number, id, account, logger)
		if err != nil {
			finishCommand(client, push, agentID, id, "failed", nil, err.Error(), logger)
		} else {
			finishCommand(client, push, agentID, id, "completed", res, "", logger)
			// 原版 agent 在 dial 命令里拿到云通话凭据后立即启动云端媒体；
			// 不写这份凭据，呼出电话就没有云端音频通路。
			if c, ok := cmd["call"].(map[string]any); ok {
				dir, _ := c["direction"].(string)
				uuid, _ := c["call_uuid"].(string)
				secret, _ := c["call_secret"].(string)
				cid, _ := c["call_id"].(string)
				if dir == "outgoing" && uuid != "" && secret != "" {
					// 云端桥要拿本地 call_id 去轮询通话状态：relay 侧是
					// outgoing-<uuid>，和模组本地的 mu300-at1-... 对不上，
					// 会导致桥永远等不到 active、App 卡在「等待确认接听」。
					if localID, _ := res["call_id"].(string); localID != "" {
						cid = localID
					}
					peer, _ := c["call_id"].(string)
					gen, _ := c["generation"].(float64)
					var generation uint64
					if gen > 0 && gen < 1<<53 && float64(uint64(gen)) == gen {
						generation = uint64(gen)
					}
					writeCloudMediaCreds(cid, uuid, secret, "outgoing", peer, generation, push, logger)
				}
			}
		}
	case "dtmf":
		// relay 的 dtmf 命令把按键放在 number 字段；通话中发送 AT+VTS。
		digit, _ := cmd["number"].(string)
		if digit == "" {
			digit, _ = cmd["digit"].(string)
		}
		res, err := execDTMF(digit, logger)
		if err != nil {
			finishCommand(client, push, agentID, id, "failed", nil, err.Error(), logger)
		} else {
			finishCommand(client, push, agentID, id, "completed", res, "", logger)
		}
	case "send_sms":
		number, _ := cmd["number"].(string)
		message, _ := cmd["message"].(string)
		account, valid := relayLine(cmd, agentID)
		target, _ := cmd["target_agent_id"].(string)
		if !valid {
			finishCommand(client, push, agentID, id, "failed", nil, "短信发送设备或线路不匹配", logger)
			return
		}
		res, err := sendSMSLocal(number, message, account, target, logger)
		if err != nil {
			finishCommand(client, push, agentID, id, "failed", nil, err.Error(), logger)
		} else {
			finishCommand(client, push, agentID, id, "completed", res, "", logger)
		}
	default:
		logger.Print("fast poll: unhandled command")
	}
}

func completeCommand(client *http.Client, deviceID, secret, agentID, commandID string, logger *log.Logger) {
	completeCommandResult(client, deviceID, secret, agentID, commandID, "completed", nil, "", logger)
}

// endConfirmation 挂断后立刻查一次 CLCC（约 50ms），把 App 需要的确认字段
// 回填到命令结果里：App 只有看到 ended + modem_confirmed/android_confirmed
// 才认为「Agent 已确认通话结束」，否则报「Agent 未确认蜂窝通话已经结束」。
func endConfirmation(logger *log.Logger) map[string]any {
	clcc := ""
	ok := false
	client := &http.Client{Timeout: 5 * time.Second}
	if resp, err := client.Post("http://127.0.0.1:7577/api/devices/DJ4G/actions/at",
		"application/json", strings.NewReader("{\"cmd\":\"AT+CLCC\"}")); err == nil {
		var out struct {
			Response string "json:\"response\""
		}
		if json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&out) == nil {
			clcc = out.Response
			ok = strings.Contains(clcc, "OK")
		}
		resp.Body.Close()
	} else {
		logger.Printf("end confirm CLCC failed: %v", err)
	}
	// 查询失败/没有明确 OK 时不能谎报"模块已确认"：否则 App 会以为 Agent 已
	// 确认结束，而基带其实还在通话。
	modemConfirmed := ok && !strings.Contains(clcc, "+CLCC:")
	return map[string]any{
		"ended":             true,
		"modem_confirmed":   modemConfirmed,
		"android_confirmed": true,
		"clcc_attempts":     1,
		"last_clcc":         strings.TrimSpace(clcc),
	}
}

func completeCommandResult(client *http.Client, deviceID, secret, agentID, commandID, status string, result map[string]any, errMsg string, logger *log.Logger) {
	if commandID == "" {
		return
	}
	payload := map[string]any{
		"device_id": deviceID, "device_secret": secret,
		"agent_id":   agentID,
		"command_id": commandID, "status": status,
	}
	if result != nil {
		payload["result"] = result
	}
	if errMsg != "" {
		payload["error"] = errMsg
	}
	body, _ := json.Marshal(payload)
	base := boundRelay(deviceID, secret)
	if base == "" {
		return
	}
	req, err := http.NewRequest(http.MethodPost, base+"/v2/commands/complete", bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if resp, err := client.Do(req); err == nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 2048))
		resp.Body.Close()
		logger.Printf("completion status=%d", resp.StatusCode)
	} else {
		logger.Print("command completion failed")
	}
}

// 统一校验本地桥回执。HTTP 200 也可能携带业务错误，不能据此上报 completed。
func localReceipt(status int, body []byte, field string) (map[string]any, error) {
	var result map[string]any
	if json.Unmarshal(body, &result) != nil || result == nil {
		return nil, fmt.Errorf("本地服务回执无效 (HTTP %d)", status)
	}
	if msg, ok := result["error"].(string); ok && msg != "" {
		return nil, fmt.Errorf("%s", msg)
	}
	if status < 200 || status >= 300 || result[field] != true || result["error"] != nil {
		return nil, fmt.Errorf("本地服务未确认操作 (HTTP %d)", status)
	}
	if field == "dialing" {
		if id, _ := result["call_id"].(string); strings.TrimSpace(id) == "" {
			return nil, fmt.Errorf("本地服务未返回通话 ID")
		}
	}
	return result, nil
}

func relayLine(cmd map[string]any, agentID string) (string, bool) {
	account, valid := cmd["sim_account"].(string)
	target, ok := cmd["target_agent_id"].(string)
	if (cmd["sim_account"] != nil && !valid) || (cmd["target_agent_id"] != nil && !ok) || (target != "" && (target != agentID || target != localAgentID)) {
		return "", false
	}
	return account, true
}

func dialLocal(number, commandID, account string, logger *log.Logger) (map[string]any, error) {
	params := map[string]string{"number": number, "sim_account": account}
	if commandID != "" {
		params["operation_id"] = "relay-" + commandID
	}
	body, _ := json.Marshal(params)
	req, _ := http.NewRequest(http.MethodPost, "http://127.0.0.1:8575/api/calls/dial", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	// 标明这是云端命令拨出的呼叫：媒体归属交给云端桥，而不是 VoWLAN。
	req.Header.Set("X-AirSIM-Command-Source", "cloud")
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		logger.Printf("local dial error: %v", err)
		return nil, err
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	logger.Printf("local dial -> %d", resp.StatusCode)
	return localReceipt(resp.StatusCode, out, "dialing")
}

func sendSMSLocal(number, message, account, target string, logger *log.Logger) (map[string]any, error) {
	body, _ := json.Marshal(map[string]string{"phone": number, "message": message, "sim_account": account, "target_agent_id": target})
	req, _ := http.NewRequest(http.MethodPost, "http://127.0.0.1:8575/api/sms/send", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 40 * time.Second}).Do(req)
	if err != nil {
		logger.Print("local sms submission unconfirmed")
		return nil, errSMSUnknown
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	logger.Printf("local sms send -> %d", resp.StatusCode)
	var receipt struct {
		Sent      bool
		Segments  int
		Uncertain *bool
		Error     string
	}
	if json.Unmarshal(out, &receipt) != nil || receipt.Uncertain != nil && *receipt.Uncertain {
		return nil, errSMSUnknown
	}
	if !receipt.Sent || receipt.Segments < 1 || receipt.Error != "" || resp.StatusCode != 200 {
		if receipt.Uncertain != nil && !*receipt.Uncertain && receipt.Segments == 0 && !receipt.Sent {
			return nil, fmt.Errorf("短信未提交")
		}
		return nil, errSMSUnknown
	}
	return localReceipt(resp.StatusCode, out, "sent")
}

func recordCloudMedia(path string, body []byte, logger *log.Logger) {
	if path != "/v2/events/call" || len(body) == 0 {
		return
	}
	var v struct {
		CallID     string `json:"call_id"`
		CallUUID   string `json:"call_uuid"`
		Secret     string `json:"call_secret"`
		ExpiresAt  string `json:"expires_at"`
		Event      string `json:"event"`
		Generation uint64 `json:"generation"`
	}
	if json.Unmarshal(body, &v) != nil || v.CallUUID == "" || v.Secret == "" {
		return
	}
	dir := ""
	ev := strings.ToLower(v.Event)
	switch {
	case strings.Contains(ev, "incoming"):
		dir = "incoming"
	case strings.Contains(ev, "outgoing"):
		dir = "outgoing"
	}
	rec := map[string]any{
		"origin":  relayWSBaseURL(),
		"call_id": v.CallID, "call_uuid": v.CallUUID, "call_secret": v.Secret,
		"direction": dir, "generation": v.Generation, "peer_call_id": v.CallID,
		"expires_at": v.ExpiresAt, "event": v.Event, "updated_at": time.Now().Unix(),
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return
	}
	mediaCredsMu.Lock()
	defer mediaCredsMu.Unlock()
	tmp := "/run/airsim-cloud-media.json.tmp"
	if os.WriteFile(tmp, b, 0600) != nil {
		return
	}
	if os.Rename(tmp, "/run/airsim-cloud-media.json") != nil {
		os.Remove(tmp)
		return
	}
	logger.Print("cloud media credentials updated")
}

func relayTruncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

func isHopByHop(k string) bool {
	switch strings.ToLower(k) {
	case "connection", "keep-alive", "proxy-authenticate", "proxy-authorization",
		"te", "trailer", "transfer-encoding", "upgrade", "content-length":
		return true
	}
	return false
}

// proxyWebSocket 把 WebSocket 握手与数据流原样转发到 relay。
func proxyWebSocket(w http.ResponseWriter, r *http.Request, upHost string, logger *log.Logger) {
	hj, ok := w.(http.Hijacker)
	if !ok {
		http.Error(w, "hijack unsupported", http.StatusInternalServerError)
		return
	}
	clientConn, _, err := hj.Hijack()
	if err != nil {
		logger.Printf("ws hijack: %v", err)
		return
	}
	defer clientConn.Close()
	serverConn, err := tls.Dial("tcp", upHost, &tls.Config{ServerName: strings.Split(upHost, ":")[0], MinVersion: tls.VersionTLS12})
	if err != nil {
		logger.Print("ws dial failed")
		return
	}
	defer serverConn.Close()

	var req bytes.Buffer
	req.WriteString(r.Method + " " + r.URL.RequestURI() + " HTTP/1.1\r\n")
	req.WriteString("Host: " + upHost + "\r\n")
	for k, vs := range r.Header {
		if strings.EqualFold(k, "Host") {
			continue
		}
		for _, v := range vs {
			req.WriteString(k + ": " + v + "\r\n")
		}
	}
	req.WriteString("\r\n")
	if _, err := serverConn.Write(req.Bytes()); err != nil {
		logger.Printf("ws handshake write: %v", err)
		return
	}
	logger.Print("ws proxy start")

	done := make(chan struct{}, 2)
	go func() { io.Copy(serverConn, clientConn); done <- struct{}{} }()
	go func() { io.Copy(clientConn, serverConn); done <- struct{}{} }()
	<-done
	logger.Print("ws proxy end")
}

// postCallState 用命令自带的身份向 relay 补报通话状态，消除界面与音频的延迟。
func postCallState(push pushIdentity, agentID, callID, callUUID string, generation uint64, phase string, logger *log.Logger) {
	body, _ := json.Marshal(map[string]any{
		"agent_id": agentID, "event": "call_state",
		"device_id": push.DeviceID, "device_secret": push.DeviceSecret,
		"call_id": callID, "call_uuid": callUUID, "generation": generation,
		"phase": phase, "source": "agent",
		"timestamp": time.Now().UTC().Format(time.RFC3339Nano),
		"trace_id":  "shim-" + callID + "-" + phase,
	})
	base := boundRelay(push.DeviceID, push.DeviceSecret)
	if base == "" {
		return
	}
	req, err := http.NewRequest(http.MethodPost, base+"/v2/events/call-state", bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 8 * time.Second, CheckRedirect: noRelayRedirect}).Do(req)
	if err != nil {
		logger.Print("call state submit failed")
		return
	}
	out, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
	resp.Body.Close()
	logger.Printf("call status=%d", resp.StatusCode)
	// relay 会用 lifecycle.generation 判定新鲜度；409 stale_generation 时
	// 用响应里的当前代重试一次，界面就能立刻拿到 active/ended。
	if resp.StatusCode == http.StatusConflict {
		var info struct {
			Lifecycle struct {
				Generation uint64 `json:"generation"`
				CallUUID   string `json:"call_uuid"`
				CallID     string `json:"call_id"`
			} `json:"lifecycle"`
		}
		if json.Unmarshal(out, &info) == nil && info.Lifecycle.Generation > generation {
			retryUUID := callUUID
			if info.Lifecycle.CallUUID != "" {
				retryUUID = info.Lifecycle.CallUUID
			}
			retryID := callID
			if info.Lifecycle.CallID != "" {
				retryID = info.Lifecycle.CallID
			}
			postCallStateOnce(push, agentID, retryID, retryUUID, info.Lifecycle.Generation, phase, logger)
		}
	}
}

// postCallStateOnce 发送一次 call-state；与 postCallState 共用身份拼装逻辑。
func postCallStateOnce(push pushIdentity, agentID, callID, callUUID string, generation uint64, phase string, logger *log.Logger) {
	body, _ := json.Marshal(map[string]any{
		"agent_id": agentID, "event": "call_state",
		"device_id": push.DeviceID, "device_secret": push.DeviceSecret,
		"call_id": callID, "call_uuid": callUUID, "generation": generation,
		"phase": phase, "source": "agent",
		"timestamp": time.Now().UTC().Format(time.RFC3339Nano),
		"trace_id":  "shim-retry-" + callID + "-" + phase,
	})
	base := boundRelay(push.DeviceID, push.DeviceSecret)
	if base == "" {
		return
	}
	req, err := http.NewRequest(http.MethodPost, base+"/v2/events/call-state", bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 8 * time.Second, CheckRedirect: noRelayRedirect}).Do(req)
	if err != nil {
		logger.Print("call state retry failed")
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 512))
	resp.Body.Close()
	logger.Printf("call retry status=%d", resp.StatusCode)
}

// writeCloudMediaCreds 模拟 relay 的 /v2/events/call 凭据落盘，让云端媒体桥
// 能处理呼出电话（原版 agent 在 dial 命令里直接拿到 call_uuid/call_secret）。
func writeCloudMediaCreds(callID, callUUID, secret, direction, peer string, generation uint64, push pushIdentity, logger *log.Logger) {
	base := boundRelay(push.DeviceID, push.DeviceSecret)
	if base == "" {
		return
	}
	rec := map[string]any{
		"origin":  "wss://" + strings.TrimPrefix(base, "https://"),
		"call_id": callID, "call_uuid": callUUID, "call_secret": secret,
		"direction": direction, "peer_call_id": peer, "generation": generation,
		"event": direction + "_call", "updated_at": time.Now().Unix(),
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return
	}
	mediaCredsMu.Lock()
	defer mediaCredsMu.Unlock()
	tmp := "/run/airsim-cloud-media.json.tmp"
	if os.WriteFile(tmp, b, 0600) != nil {
		return
	}
	if os.Rename(tmp, "/run/airsim-cloud-media.json") != nil {
		os.Remove(tmp)
		return
	}
	logger.Print("outgoing media credentials updated")
}

// commandSocketLoop 通过 relay 的 WebSocket 命令通道接收命令（即时下发）。
// 连接参数与 cloud-agent 相同：Authorization: Bearer <device_secret>，路径带 agent_id。
// relayBindLogOnce 只在首次建立命令通道时说明出口绑定，避免重连刷日志。
var relayBindLogOnce sync.Once

// relayWSConnected 表示命令 WebSocket 当前已连接；连接期间 HTTP 兜底轮询
// 降到 5 秒一次（WS 即时下发，500ms 轮询是纯冗余）。
var relayWSConnected atomic.Bool

func commandSocketLoop(logger *log.Logger) {
	backoff := 3 * time.Second
	localModeLogged := false
	for {
		// 本地模式配对后不再向云端拨 WebSocket；解除本地模式的配对准许
		// 在下一个循环周期恢复连接。
		if relayLocalModeBlocked() {
			if !localModeLogged {
				logger.Printf("command ws: local mode blocked, cloud connect disabled")
				localModeLogged = true
			}
			time.Sleep(5 * time.Second)
			continue
		}
		localModeLogged = false
		if !cloudRelayCommandsEnabled() {
			time.Sleep(5 * time.Second)
			continue
		}
		var push struct {
			DeviceID     string `json:"device_id"`
			DeviceSecret string `json:"device_secret"`
			AgentID      string `json:"android_agent_id"`
		}
		raw, err := os.ReadFile("/opt/airsim/data/push.json")
		if err != nil || json.Unmarshal(raw, &push) != nil || push.DeviceID == "" || push.DeviceSecret == "" {
			time.Sleep(5 * time.Second)
			continue
		}
		agentID := push.AgentID
		if agentID == "" {
			agentID = localAgentID
		}
		base := boundRelay(push.DeviceID, push.DeviceSecret)
		if base == "" {
			time.Sleep(3 * time.Second)
			continue
		}
		target := "wss://" + strings.TrimPrefix(base, "https://") + "/v2/devices/" + url.PathEscape(push.DeviceID) +
			"/commands/connect?agent_id=" + url.QueryEscape(agentID)
		h := http.Header{}
		h.Set("Authorization", "Bearer "+push.DeviceSecret)
		dialer := websocket.Dialer{HandshakeTimeout: 10 * time.Second, TLSClientConfig: relayTLSConfig()}
		// 双 WAN/Tailscale 场景下把命令 WS 的 TCP 出口固定到默认路由的 WAN
		// 接口，避免出口漂移；目标本身在私网/Tailscale/CGNAT 时不绑定。
		if relayBindAllowed(target) {
			netDialer := &net.Dialer{Timeout: 10 * time.Second}
			configureRelayDialer(netDialer)
			dialer.NetDialContext = netDialer.DialContext
			relayBindLogOnce.Do(func() {
				if iface := relayWANInterface(); iface != "" {
					logger.Printf("command ws: egress bound to %s", iface)
				} else {
					logger.Printf("command ws: bind skipped (no default WAN interface)")
				}
			})
		}
		conn, _, err := dialer.Dial(target, h)
		if err != nil {
			// ws:// 打到 HTTPS 监听会得到 non-101（bad handshake）；自愈成 wss://。
			if strings.Contains(err.Error(), "bad handshake") && strings.HasPrefix(target, "ws://") && upgradeRelaySchemeToHTTPS() {
				logger.Print("command ws: HTTPS required")
				time.Sleep(time.Second)
				continue
			}
			logger.Printf("command ws: dial failed (retry %s)", backoff)
			time.Sleep(backoff)
			if backoff < 60*time.Second {
				backoff *= 2
			}
			continue
		}
		backoff = 3 * time.Second
		relayWSConnected.Store(true)
		logger.Printf("command ws: connected")
		client := &http.Client{Timeout: 20 * time.Second, CheckRedirect: noRelayRedirect}
		stop := make(chan struct{})
		go func() {
			check := time.NewTicker(time.Second)
			defer check.Stop()
			ticker := time.NewTicker(20 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-stop:
					return
				case <-check.C:
					if boundRelay(push.DeviceID, push.DeviceSecret) != base {
						_ = conn.Close()
						return
					}
				case <-ticker.C:
					if err := conn.WriteControl(websocket.PingMessage, []byte("keepalive"), time.Now().Add(5*time.Second)); err != nil {
						_ = conn.Close()
						return
					}
				}
			}
		}()
		conn.SetReadDeadline(time.Now().Add(90 * time.Second))
		conn.SetPongHandler(func(string) error {
			conn.SetReadDeadline(time.Now().Add(90 * time.Second))
			return nil
		})
		for {
			_, payload, err := conn.ReadMessage()
			if err != nil {
				break
			}
			conn.SetReadDeadline(time.Now().Add(90 * time.Second))
			var cmd map[string]any
			if json.Unmarshal(payload, &cmd) != nil || cmd["type"] == nil {
				continue
			}
			go handleRelayCommand(cmd, client, pushIdentity{DeviceID: push.DeviceID, DeviceSecret: push.DeviceSecret}, agentID, logger)
		}
		close(stop)
		_ = conn.Close()
		relayWSConnected.Store(false)
		logger.Printf("command ws: disconnected, reconnect in %s", backoff)
		time.Sleep(backoff)
		if backoff < 60*time.Second {
			backoff *= 2
		}
	}
}
