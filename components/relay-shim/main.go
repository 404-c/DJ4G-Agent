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
	"time"
)

const maxBody = 2 << 20

func main() {
	listen := flag.String("listen", "0.0.0.0:19446", "listen address")
	tlsCert := flag.String("tls-cert", "", "TLS certificate (fullchain) to serve HTTPS")
	tlsKey := flag.String("tls-key", "", "TLS private key")
	upstream := flag.String("upstream", "https://118.178.109.247", "relay base URL")
	logPath := flag.String("log", "/root/airsim-relay-shim.log", "request log")
	slot := flag.String("slot", "SIM 1", "sim_slot value to inject when missing")
	flag.Parse()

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
	client := &http.Client{Transport: tr, Timeout: 20 * time.Second}
	base := strings.TrimRight(*upstream, "/")
	upURL, _ := url.Parse(base)
	upHost := upURL.Host
	if upHost != "" && !strings.Contains(upHost, ":") {
		upHost += ":443"
	}

	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 云端 agent 的命令 WS 会吞掉 call_control（它不执行），导致应答/挂断
		// 要等 relay 重试（十几秒）才轮到本地轮询器。这里拒绝该通道，让 agent
		// 回落到 HTTP /v2/commands/pull，本地 1 秒轮询即可执行。
		if strings.EqualFold(r.Header.Get("Upgrade"), "websocket") && strings.Contains(r.URL.Path, "/commands/connect") {
			logger.Printf("ws proxy rejected (force http pull) %s", r.URL.Path)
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

		recordCloudMedia(r.URL.Path, body, logger)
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
			logger.Printf("%s %s injected=%v upstream_error=%v", r.Method, r.URL.Path, injected, err)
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
		detail := ""
		if r.URL.Path == "/v2/commands/pull" || r.URL.Path == "/v1/commands/pull" || resp.StatusCode >= 400 {
			detail = " resp=" + truncate(string(respBody), 400)
		}
		logger.Printf("%s %s -> %d injected=%v req=%d resp=%d%s",
			r.Method, r.URL.Path, resp.StatusCode, injected, len(body), len(respBody), detail)
	})

	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		log.Fatalf("listen: %v", err)
	}
	go fastCommandPoller(logger)

	logger.Printf("relay-shim listening on %s -> %s", *listen, base)
	srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second}
	if *tlsCert != "" && *tlsKey != "" {
		logger.Printf("relay-shim serving HTTPS on %s -> %s", *listen, base)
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
	now := time.Now().UnixMilli()
	phone, _ := hb["phone_number"].(string)
	if phone == "" {
		phone = mu300Phone()
	}
	slot := map[string]any{
		"id": "sim1", "label": "SIM 1", "number": phone,
		"default": true, "slot_index": 0,
		"is_default_voice": true, "is_default_sms": true,
	}
	if sig, ok := moduleSignalForHeartbeat(); ok {
		level := sig.level
		if level > 4 {
			level = 4 // relay 的合法区间是 0..4
		}
		slot["signal"] = map[string]any{"level": level, "observed_at_ms": sig.observedAtMS}
		hb["signal_dbm"] = sig.dbm
		hb["signal_observed_at_ms"] = sig.observedAtMS
		// 能读到有效 CSQ 说明模组已在网；Agent 自己拿不到 AT，会误报 unregistered。
		hb["cellular_state"] = "registered"
		hb["cellular_registration"] = "已注册"
	}
	hb["sim_slots"] = []any{slot}
	// 模组没有电池，恒定的 100%·正在充电没有意义。把蜂窝信号映射成
	// 「电量」显示（App 这一行在旧构建里写死叫电量），charging 置 false。
	batteryPercent := 100
	if sig, ok := moduleSignalForHeartbeat(); ok {
		switch {
		case sig.dbm >= -79:
			batteryPercent = 100
		case sig.dbm >= -89:
			batteryPercent = 75
		case sig.dbm >= -99:
			batteryPercent = 50
		case sig.dbm >= -109:
			batteryPercent = 25
		default:
			batteryPercent = 5
		}
	}
	hb["battery"] = map[string]any{"percent": batteryPercent, "charging": false, "observed_at_ms": now}
	// App 的设备卡片右侧标签只认 standalone/avf，其余都显示「Android Agent」。
	// 我们不是安卓手机，标记为 standalone，卡片显示「Standalone」。
	hb["agent_kind"] = "standalone"
	out, err := json.Marshal(hb)
	if err != nil {
		return nil, false
	}
	return out, true
}

type heartbeatSignal struct {
	level        int
	dbm          int
	observedAtMS int64
}

func moduleSignalForHeartbeat() (heartbeatSignal, bool) {
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get("http://127.0.0.1:8575/api/sim/signal")
	if err != nil {
		return heartbeatSignal{}, false
	}
	defer resp.Body.Close()
	var out struct {
		Level        int   `json:"level"`
		DBM          int   `json:"dbm"`
		ObservedAtMS int64 `json:"observed_at_ms"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 8192)).Decode(&out) != nil || out.ObservedAtMS == 0 {
		return heartbeatSignal{}, false
	}
	return heartbeatSignal{level: out.Level, dbm: out.DBM, observedAtMS: out.ObservedAtMS}, true
}

func mu300Phone() string {
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get("http://127.0.0.1:8575/api/status")
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	var st struct {
		PhoneNumber string `json:"phone_number"`
	}
	json.NewDecoder(io.LimitReader(resp.Body, 8192)).Decode(&st)
	return st.PhoneNumber
}

func injectSimSlot(body []byte, slot string) ([]byte, bool) {
	var m map[string]any
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if err := dec.Decode(&m); err != nil {
		return body, false
	}
	if ev, _ := m["event"].(string); ev != "incoming_sms" {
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
		go execCallAction(act, id, logger)
	}
}

func execCallAction(action, id string, logger *log.Logger) (map[string]any, error) {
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
	if id == "" {
		id = activeCallID()
	}
	if id == "" && action != "answer" {
		logger.Printf("local-exec %s skipped: no call id", action)
		return nil, fmt.Errorf("no call id")
	}
	if id == "" && action == "answer" {
		// 没有在途通话时不要盲发 ATA：relay 会重复投递未 complete 的命令。
		logger.Printf("local-exec answer skipped: no active call")
		return nil, fmt.Errorf("no active call")
	}
	// 即使桥已经把这通判成结束，也要把 ATH/CHUP 发出去：
	// 本地状态结束不等于网络侧拆线，呼叫方会一直听到振铃。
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
		logger.Printf("local-exec %s call=%s error=%v", action, id, err)
		return nil, err
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
	logger.Printf("local-exec %s call=%s -> %d %s", action, id, resp.StatusCode, truncate(string(out), 200))
	var result map[string]any
	_ = json.Unmarshal(out, &result)
	return result, nil
}

func activeCallID() string {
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

func fastCommandPoller(logger *log.Logger) {
	client := &http.Client{Timeout: 8 * time.Second}
	for {
		// 250ms 轮询：拨号/接听/挂断命令的下发延迟从最长 1 秒降到 0.25 秒。
		time.Sleep(250 * time.Millisecond)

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
			agentID = "mu300-kHoOhtmKQ3kifVRLt_WC3A"
		}
		body, _ := json.Marshal(map[string]string{
			"device_id": push.DeviceID, "device_secret": push.DeviceSecret, "agent_id": agentID,
		})
		req, err := http.NewRequest(http.MethodPost, "https://118.178.109.247/v2/commands/pull", bytes.NewReader(body))
		if err != nil {
			logger.Printf("fast poll: build request: %v", err)
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := client.Do(req)
		if err != nil {
			logger.Printf("fast poll: request failed: %v", err)
			time.Sleep(time.Second)
			continue
		}
		payload, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if resp.StatusCode != 200 {
			logger.Printf("fast poll: pull rejected %d %s", resp.StatusCode, truncate(string(payload), 120))
			continue
		}
		var out struct {
			Commands []map[string]any `json:"commands"`
		}
		if json.Unmarshal(payload, &out) != nil {
			continue
		}
		for _, cmd := range out.Commands {
			typ, _ := cmd["type"].(string)
			id, _ := cmd["command_id"].(string)
			// relay 在没收到 complete 时会重复投递同一条命令；
			// 同一条只执行一次，否则重复 ATA 会把已接通的通话打断。
			if id != "" && commandSeen(id) {
				completeCommand(client, push.DeviceID, push.DeviceSecret, agentID, id, logger)
				continue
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
					logger.Printf("call_control %s: relay call_id=%v uuid=%v gen=%v", act, c["call_id"], c["call_uuid"], c["generation"])
				}
				var gen uint64
				if v, ok := cmd["generation"].(float64); ok {
					gen = uint64(v)
				}
				res, err := execCallAction(act, cid, logger)
				if err != nil {
					completeCommandResult(client, push.DeviceID, push.DeviceSecret, agentID, id, "failed", nil, err.Error(), logger)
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
							if json.Unmarshal(raw, &c) == nil && c.CallUUID != "" {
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
					completeCommandResult(client, push.DeviceID, push.DeviceSecret, agentID, id, "completed", res, "", logger)
				}
			case "dial":
				number, _ := cmd["number"].(string)
				res, err := dialLocal(number, logger)
				if err != nil {
					completeCommandResult(client, push.DeviceID, push.DeviceSecret, agentID, id, "failed", nil, err.Error(), logger)
				} else {
					completeCommandResult(client, push.DeviceID, push.DeviceSecret, agentID, id, "completed", res, "", logger)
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
							writeCloudMediaCreds(cid, uuid, secret, logger)
						}
					}
				}
			case "send_sms":
				number, _ := cmd["number"].(string)
				message, _ := cmd["message"].(string)
				res, err := sendSMSLocal(number, message, logger)
				if err != nil {
					completeCommandResult(client, push.DeviceID, push.DeviceSecret, agentID, id, "failed", nil, err.Error(), logger)
				} else {
					completeCommandResult(client, push.DeviceID, push.DeviceSecret, agentID, id, "completed", res, "", logger)
				}
			default:
				logger.Printf("fast poll: unhandled command type=%s id=%s", typ, id)
			}
		}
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
	if resp, err := http.Post("http://127.0.0.1:7577/api/devices/DJ4G/actions/at",
		"application/json", strings.NewReader(`{"cmd":"AT+CLCC"}`)); err == nil {
		var out struct {
			Response string `json:"response"`
		}
		if json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&out) == nil {
			clcc = out.Response
		}
		resp.Body.Close()
	} else {
		logger.Printf("end confirm CLCC failed: %v", err)
	}
	modemConfirmed := !strings.Contains(clcc, "+CLCC:")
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
	req, _ := http.NewRequest(http.MethodPost, "https://118.178.109.247/v2/commands/complete", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if resp, err := client.Do(req); err == nil {
		out, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
		resp.Body.Close()
		logger.Printf("complete %s status=%s -> %d %s", commandID, status, resp.StatusCode, truncate(string(out), 160))
	} else {
		logger.Printf("complete %s failed: %v", commandID, err)
	}
}

func dialLocal(number string, logger *log.Logger) (map[string]any, error) {
	body, _ := json.Marshal(map[string]string{"number": number})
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
	logger.Printf("local dial %s -> %d %s", number, resp.StatusCode, truncate(string(out), 160))
	var result map[string]any
	_ = json.Unmarshal(out, &result)
	return result, nil
}

func sendSMSLocal(number, message string, logger *log.Logger) (map[string]any, error) {
	body, _ := json.Marshal(map[string]string{"phone": number, "message": message})
	req, _ := http.NewRequest(http.MethodPost, "http://127.0.0.1:8575/api/sms/send", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 40 * time.Second}).Do(req)
	if err != nil {
		logger.Printf("local sms send error: %v", err)
		return nil, err
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	logger.Printf("local sms send -> %d %s", resp.StatusCode, truncate(string(out), 160))
	var result map[string]any
	_ = json.Unmarshal(out, &result)
	return result, nil
}

func readJSONFile(path string) (map[string]any, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var out map[string]any
	err = json.Unmarshal(raw, &out)
	return out, err
}

// 把 /v2/events/call 里的 call_uuid / call_secret 落盘，供设备侧云端媒体桥使用。
func recordCloudMedia(path string, body []byte, logger *log.Logger) {
	if path != "/v2/events/call" || len(body) == 0 {
		return
	}
	var v struct {
		CallID    string `json:"call_id"`
		CallUUID  string `json:"call_uuid"`
		Secret    string `json:"call_secret"`
		ExpiresAt string `json:"expires_at"`
		Event     string `json:"event"`
	}
	if json.Unmarshal(body, &v) != nil || v.CallUUID == "" || v.Secret == "" {
		return
	}
	rec := map[string]any{
		"call_id": v.CallID, "call_uuid": v.CallUUID, "call_secret": v.Secret,
		"expires_at": v.ExpiresAt, "event": v.Event, "updated_at": time.Now().Unix(),
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return
	}
	tmp := "/run/airsim-cloud-media.json.tmp"
	if os.WriteFile(tmp, b, 0600) != nil {
		return
	}
	if os.Rename(tmp, "/run/airsim-cloud-media.json") != nil {
		os.Remove(tmp)
		return
	}
	logger.Printf("cloud media creds: call=%s uuid=%s", v.CallID, v.CallUUID)
}

func truncate(s string, n int) string {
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
		logger.Printf("ws dial %s: %v", upHost, err)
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
	logger.Printf("ws proxy start %s", r.URL.Path)

	done := make(chan struct{}, 2)
	go func() { io.Copy(serverConn, clientConn); done <- struct{}{} }()
	go func() { io.Copy(clientConn, serverConn); done <- struct{}{} }()
	<-done
	logger.Printf("ws proxy end %s", r.URL.Path)
}

// postCallState 用命令自带的身份向 relay 补报通话状态，消除界面与音频的延迟。
func postCallState(push struct {
	DeviceID     string `json:"device_id"`
	DeviceSecret string `json:"device_secret"`
	AgentID      string `json:"android_agent_id"`
}, agentID, callID, callUUID string, generation uint64, phase string, logger *log.Logger) {
	body, _ := json.Marshal(map[string]any{
		"agent_id": agentID, "event": "call_state",
		"device_id": push.DeviceID, "device_secret": push.DeviceSecret,
		"call_id": callID, "call_uuid": callUUID, "generation": generation,
		"phase": phase, "source": "agent",
		"timestamp": time.Now().UTC().Format(time.RFC3339Nano),
		"trace_id":  "shim-" + callID + "-" + phase,
	})
	req, err := http.NewRequest(http.MethodPost, "https://118.178.109.247/v2/events/call-state", bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 8 * time.Second}).Do(req)
	if err != nil {
		logger.Printf("call-state %s failed: %v", phase, err)
		return
	}
	out, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
	resp.Body.Close()
	logger.Printf("call-state %s call=%s gen=%d -> %d %s", phase, callID, generation, resp.StatusCode, truncate(string(out), 240))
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
func postCallStateOnce(push struct {
	DeviceID     string `json:"device_id"`
	DeviceSecret string `json:"device_secret"`
	AgentID      string `json:"android_agent_id"`
}, agentID, callID, callUUID string, generation uint64, phase string, logger *log.Logger) {
	body, _ := json.Marshal(map[string]any{
		"agent_id": agentID, "event": "call_state",
		"device_id": push.DeviceID, "device_secret": push.DeviceSecret,
		"call_id": callID, "call_uuid": callUUID, "generation": generation,
		"phase": phase, "source": "agent",
		"timestamp": time.Now().UTC().Format(time.RFC3339Nano),
		"trace_id":  "shim-retry-" + callID + "-" + phase,
	})
	req, err := http.NewRequest(http.MethodPost, "https://118.178.109.247/v2/events/call-state", bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := (&http.Client{Timeout: 8 * time.Second}).Do(req)
	if err != nil {
		logger.Printf("call-state retry %s failed: %v", phase, err)
		return
	}
	out, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
	resp.Body.Close()
	logger.Printf("call-state retry %s call=%s gen=%d -> %d %s", phase, callID, generation, resp.StatusCode, truncate(string(out), 160))
}

// writeCloudMediaCreds 模拟 relay 的 /v2/events/call 凭据落盘，让云端媒体桥
// 能处理呼出电话（原版 agent 在 dial 命令里直接拿到 call_uuid/call_secret）。
func writeCloudMediaCreds(callID, callUUID, secret string, logger *log.Logger) {
	rec := map[string]any{
		"call_id": callID, "call_uuid": callUUID, "call_secret": secret,
		"event": "outgoing_call", "updated_at": time.Now().Unix(),
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return
	}
	tmp := "/run/airsim-cloud-media.json.tmp"
	if os.WriteFile(tmp, b, 0600) != nil {
		return
	}
	if os.Rename(tmp, "/run/airsim-cloud-media.json") != nil {
		os.Remove(tmp)
		return
	}
	logger.Printf("cloud media creds (outgoing): call=%s uuid=%s", callID, callUUID)
}
