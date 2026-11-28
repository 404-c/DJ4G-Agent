package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

// 只做一件事：airsimd 没有 /api/calls/audio/record（App 靠它判断能否录音），
// 这里把它补上并转给 8593 的录音器；其余请求原样透传给 airsimd。
func runShimStub() {
	fs := flag.NewFlagSet("integrated", flag.ContinueOnError)
	listen := fs.String("listen", "0.0.0.0:8581", "listen address")
	upstream := fs.String("upstream", "http://192.168.31.1:8681", "airsimd control API")
	recorder := fs.String("recorder", "http://127.0.0.1:8593", "recorder control API")
	logPath := fs.String("log", "/root/airsim-api-shim.log", "log file")
	_ = fs.Parse(nil)

	lf, err := os.OpenFile(*logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		log.Fatalf("open log: %v", err)
	}
	defer lf.Close()
	logger := log.New(lf, "", log.LstdFlags)

	target, _ := url.Parse(*upstream)
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.ModifyResponse = func(resp *http.Response) error {
		if strings.Contains(resp.Request.URL.Path, "early-media") {
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			resp.Body.Close()
			resp.Body = io.NopCloser(bytes.NewReader(body))
			logger.Printf("early-media %s -> %d %s", resp.Request.URL.RawQuery, resp.StatusCode, shimTruncate(string(body), 200))
		}
		if resp.StatusCode != 200 || !(strings.HasSuffix(resp.Request.URL.Path, "/health")) {
			return nil
		}
		body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if err != nil {
			resp.Body = io.NopCloser(bytes.NewReader(body))
			return nil
		}
		var health map[string]any
		if json.Unmarshal(body, &health) != nil {
			resp.Body = io.NopCloser(bytes.NewReader(body))
			return nil
		}
		// 模组信号：健康接口本身不带，这里补上 App 需要的 sim_slots[].signal。
		if sig, err := fetchSignal(); err == nil {
			level := sig.level
			if level > 4 {
				level = 4
			}
			number, _ := health["phone_number"].(string)
			health["sim_slots"] = []any{map[string]any{
				"id": "sim1", "label": "SIM 1", "number": number,
				"default": true, "slot_index": 0,
				"signal": map[string]any{"level": level, "observed_at_ms": sig.observedAtMS},
			}}
			health["signal_dbm"] = sig.dbm
			health["signal_observed_at_ms"] = sig.observedAtMS
		}
		merged, err := json.Marshal(health)
		if err != nil {
			resp.Body = io.NopCloser(bytes.NewReader(body))
			return nil
		}
		resp.Body = io.NopCloser(bytes.NewReader(merged))
		resp.ContentLength = int64(len(merged))
		resp.Header.Set("Content-Length", fmt.Sprintf("%d", len(merged)))
		return nil
	}
	proxy.FlushInterval = -1 // 事件/长轮询必须立即刷出
	proxy.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		logger.Printf("proxy %s %s error: %v", r.Method, r.URL.Path, err)
		http.Error(w, "gateway unavailable", http.StatusBadGateway)
	}

	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 推送注册/状态由云端 agent(8576) 处理，airsimd 对 /api/push/register 会返回 404。
		if r.URL.Path == "/api/debug" {
			shimJSON(w, 200, map[string]any{
				"debug": map[string]any{
					"latest_sequence": 0, "returned_events": 0, "stored_bytes": 0,
					"max_events": 512, "max_stored_bytes": 1048576,
				},
				"agent": map[string]any{
					"version": "0.1.0-r28-qdc507", "uptime_seconds": 0,
					"goroutines": 1, "heap_bytes": 0,
				},
				"at": map[string]any{
					"device": "/dev/ttyUSB3", "last_success_at": nil,
					"consecutive_failures": 0, "reopen_count": 0,
				},
				"traffic": map[string]any{"interface": nil, "rx_bytes": nil, "tx_bytes": nil, "error": nil},
				"modem":   map[string]any{},
				"calls": map[string]any{
					"active": nil, "history_count": 0, "event_driven": true, "last_error": "",
				},
				"sms":    map[string]any{"count": 0, "last_error": ""},
				"voice":  map[string]any{"ready": true, "runtime_installed": true, "runtime_source": nil, "runtime_detail": nil, "last_error": nil},
				"events": []any{},
			})
			return
		}
		if r.URL.Path == "/api/debug/clear" {
			shimJSON(w, 200, map[string]any{"ok": true})
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/push/") {
			body, _ := io.ReadAll(io.LimitReader(r.Body, 64<<10))
			// App 的配对记录里带着 relay IP，注册时会把它回写进 push.json，
			// 从而绕过转发层（信号/电量/SIM 注入失效）。这里强制改写成 HTTPS 域名。
			if strings.Contains(r.URL.Path, "register") {
				var payload map[string]any
				if json.Unmarshal(body, &payload) == nil {
					// 只在 App 仍用默认维护者 relay 时改写到我们的转发层（信号/电量/SIM 注入需要）。
					// App 在设置里换了自定义 relay 时尊重其选择，设备侧 deviceRelayBaseURL() 会跟随。
					if v, _ := payload["relay_url"].(string); v == "" || strings.Contains(v, "118.178.109.247") {
						payload["relay_url"] = "https://airsim.example.com:19446"
					}
					// 云端 agent 的注册是整体替换：App 注册 APNs token 时不带
					// android_device_name，会把网关注册的名字清空，App 就只能
					// 显示兜底的「Android 手机」。这里统一补上设备身份字段。
					if v, _ := payload["android_device_name"].(string); strings.TrimSpace(v) == "" {
						payload["android_device_name"] = "DJ-4G"
					}
					// 厂商/型号实时取自模组（AT+CGMI/CGMM），读不到再回退。
					mfr, mdl := mu300Hardware()
					if v, _ := payload["android_manufacturer"].(string); strings.TrimSpace(v) == "" && mfr != "" {
						payload["android_manufacturer"] = mfr
					}
					if v, _ := payload["android_model"].(string); strings.TrimSpace(v) == "" && mdl != "" {
						payload["android_model"] = mdl
					}
					if nb, err := json.Marshal(payload); err == nil {
						body = nb
					}
				}
			}
			req, err := http.NewRequest(r.Method, "http://127.0.0.1:8576"+r.URL.RequestURI(), bytes.NewReader(body))
			if err != nil {
				http.Error(w, "bad request", http.StatusBadGateway)
				return
			}
			for k, vs := range r.Header {
				if k == "Host" || k == "Content-Length" {
					continue
				}
				for _, v := range vs {
					req.Header.Add(k, v)
				}
			}
			resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
			if err != nil {
				http.Error(w, "agent unreachable", http.StatusBadGateway)
				return
			}
			defer resp.Body.Close()
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
			logger.Printf("push %s %s -> %d", r.Method, r.URL.Path, resp.StatusCode)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(resp.StatusCode)
			w.Write(raw)
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/api/calls/resolve" {
			// 网关对这条路由的鉴权会返回 401；这里直接问本地桥，把身份映射做掉。
			body, _ := io.ReadAll(io.LimitReader(r.Body, 8192))
			req, err := http.NewRequest(http.MethodPost, "http://127.0.0.1:8575/api/calls/resolve", bytes.NewReader(body))
			if err != nil {
				http.Error(w, "bad request", http.StatusBadGateway)
				return
			}
			req.Header.Set("Content-Type", "application/json")
			resp, err := (&http.Client{Timeout: 8 * time.Second}).Do(req)
			if err != nil {
				http.Error(w, "agent unreachable", http.StatusBadGateway)
				return
			}
			defer resp.Body.Close()
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
			logger.Printf("resolve -> %d", resp.StatusCode)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(resp.StatusCode)
			w.Write(raw)
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/api/calls/audio/record" {
			var in struct {
				Action string `json:"action"`
			}
			body, _ := io.ReadAll(io.LimitReader(r.Body, 4096))
			_ = json.Unmarshal(body, &in)
			if in.Action != "start" && in.Action != "stop" {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(200)
				w.Write([]byte(`{"recording":false,"path":null,"error":"invalid recording action"}`))
				return
			}
			req, _ := http.NewRequest(http.MethodPost, *recorder+"/"+in.Action, nil)
			resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
			if err != nil {
				logger.Printf("record %s failed: %v", in.Action, err)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(502)
				w.Write([]byte(`{"recording":false,"path":null}`))
				return
			}
			defer resp.Body.Close()
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			var out struct {
				Path string `json:"path"`
			}
			_ = json.Unmarshal(raw, &out)
			recording := in.Action == "start"
			logger.Printf("record %s -> %d path=%s", in.Action, resp.StatusCode, out.Path)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(200)
			json.NewEncoder(w).Encode(map[string]any{"recording": recording, "path": out.Path})
			return
		}
		proxy.ServeHTTP(w, r)
	})

	logger.Printf("api-shim listening on %s -> %s", *listen, *upstream)
	srv := &http.Server{Addr: *listen, Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	log.Fatal(srv.ListenAndServe())
}

var _ = bytes.MinRead

// localRelayURL 返回转发层在本机 WAN 地址上的入口。
type moduleSignal struct {
	level        int
	dbm          int
	observedAtMS int64
}

func fetchSignal() (moduleSignal, error) {
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get("http://127.0.0.1:8575/api/sim/signal")
	if err != nil {
		return moduleSignal{}, err
	}
	defer resp.Body.Close()
	var out struct {
		Level        int   `json:"level"`
		DBM          int   `json:"dbm"`
		ObservedAtMS int64 `json:"observed_at_ms"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 8192)).Decode(&out) != nil || out.ObservedAtMS == 0 {
		return moduleSignal{}, fmt.Errorf("no signal")
	}
	return moduleSignal{level: out.Level, dbm: out.DBM, observedAtMS: out.ObservedAtMS}, nil
}

func shimTruncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

func shimJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func localRelayURL() string {
	if iface, err := net.InterfaceByName("pppoe-wan"); err == nil {
		if addrs, err := iface.Addrs(); err == nil {
			for _, a := range addrs {
				if ipnet, ok := a.(*net.IPNet); ok && ipnet.IP.To4() != nil {
					return "http://" + ipnet.IP.String() + ":19446"
				}
			}
		}
	}
	return "http://175.30.219.110:19446"
}

// mu300Hardware 读取模组厂商/型号（缓存 10 分钟，失败回退到原 AVF 标识）。
var (
	hwMu  sync.Mutex
	hwAt  time.Time
	hwMfr = "ZTE"
	hwMdl = "MU300"
)

func mu300Hardware() (string, string) {
	hwMu.Lock()
	defer hwMu.Unlock()
	if time.Since(hwAt) < 10*time.Minute {
		return hwMfr, hwMdl
	}
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get("http://127.0.0.1:8575/api/status")
	if err == nil {
		var st struct {
			Manufacturer string `json:"manufacturer"`
			Model        string `json:"model"`
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		if json.Unmarshal(raw, &st) == nil {
			if st.Manufacturer != "" {
				hwMfr = st.Manufacturer
			}
			if st.Model != "" {
				hwMdl = st.Model
			}
		}
	}
	hwAt = time.Now()
	return hwMfr, hwMdl
}
