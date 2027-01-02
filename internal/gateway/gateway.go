// Package gateway implements the existing AirSIM VoWLAN wire protocol.
// The Agent and unencrypted DSP socket remain bound to loopback.
package gateway

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"airsim.local/dj4g/internal/deviceprofile"
)

type Gateway struct {
	PrivateRelay      func(context.Context, string, []byte, []byte, func() bool, func() bool) ([]byte, error)
	RelayIdle         func(context.Context) bool
	AppPCMHello       string // Optional local backend greeting for authenticated App sessions.
	mu                sync.Mutex
	path, id          string
	keys              []string
	lastUsed          map[string]int64
	seen              map[string]int64
	pcm               bool
	watchBackend      WatchBackend
	watchLeases       map[string]*watchLease
	earlyBackend      EarlyMediaBackend
	earlyLeases       map[string]*earlyLease
	earlyStreamDone   chan struct{}
	earlyStreamOwner  string
	earlyStreamCancel context.CancelFunc
	pcmSessions       sync.WaitGroup
	closing           bool
	client            *http.Client
	events            map[string]uint64
	lastEvent         string
	lastEventAt       string
}

func New(path, id string) (*Gateway, error) {
	g := &Gateway{path: path, id: id, seen: make(map[string]int64), client: &http.Client{Timeout: 75 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return g, nil
	}
	if err != nil {
		return nil, err
	}
	if json.Unmarshal(b, &g.keys) != nil {
		return nil, errors.New("invalid gateway state")
	}
	for _, key := range g.keys {
		if _, err := decode(key); err != nil {
			return nil, err
		}
	}
	return g, nil
}
func decode(s string) ([]byte, error) {
	b, e := base64.RawURLEncoding.DecodeString(s)
	if e != nil || len(b) != 32 {
		return nil, errors.New("invalid gateway key")
	}
	return b, nil
}

// CheckAdd checks a candidate without authorizing it. Pairing uses this before
// Agent registration; a rejected registration must not authorize a local key.
// Pairings have no fixed count limit. Add still validates before durable storage.
func (g *Gateway) CheckAdd(encoded string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.checkAddLocked(encoded)
}
func (g *Gateway) checkAddLocked(encoded string) error {
	_, err := decode(encoded)
	return err
}
func (g *Gateway) Add(encoded string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if err := g.checkAddLocked(encoded); err != nil {
		return err
	}
	for _, key := range g.keys {
		if key == encoded {
			return nil
		}
	}
	keys := append(append([]string(nil), g.keys...), encoded)
	if err := g.persistKeys(keys); err != nil {
		return err
	}
	g.keys = keys
	return nil
}
func (g *Gateway) persistKeys(keys []string) error {
	b, _ := json.Marshal(keys)
	f, err := os.OpenFile(g.path+".tmp", os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(b)
	}
	if err == nil {
		err = f.Sync()
	}
	ce := f.Close()
	if err == nil {
		err = ce
	}
	if err != nil {
		return err
	}
	if err = os.Rename(g.path+".tmp", g.path); err != nil {
		return err
	}
	return nil
}

func Sign(key []byte, canonical string) string {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(canonical))
	return base64.RawURLEncoding.EncodeToString(m.Sum(nil))
}
func canonical(method, path string, body []byte, ts, nonce string) string {
	hash := sha256.Sum256(body)
	return fmt.Sprintf("%s\n%s\n%x\n%s\n%s", method, path, hash, ts, nonce)
}
func (g *Gateway) authenticate(method, path string, body []byte, ts, nonce, sig string) []byte {
	stamp, err := strconv.ParseInt(ts, 10, 64)
	now := time.Now().Unix()
	if err != nil || stamp < now-30 || stamp > now+30 || len(nonce) < 7 || len(nonce) > 128 || len(sig) != 43 {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	for n, expiry := range g.seen {
		if expiry < now {
			delete(g.seen, n)
		}
	}
	if _, ok := g.seen[nonce]; ok {
		return nil
	}
	if len(g.seen) >= 8192 {
		return nil
	}
	for _, encoded := range g.keys {
		key, _ := decode(encoded)
		if hmac.Equal([]byte(Sign(key, canonical(method, path, body, ts, nonce))), []byte(sig)) {
			g.seen[nonce] = now + 61
			g.touchClientLocked(watchOwner(key), now)
			return key
		}
	}
	return nil
}
func allowed(method, path string) bool {
	if method == "PATCH" && path == "/api/sms/settings" {
		return true
	}
	if method == "GET" {
		switch path {
		case "/api/calls/early-media", "/api/sms", "/api/sms/status", "/v1/health", "/api/health", "/api/status", "/api/sim/identity", "/api/events", "/api/calls/status", "/api/calls/events", "/api/calls/operation", "/api/calls/audio/host/config", "/api/push/status", "/api/debug":
			return true
		}
	}
	if method == "POST" {
		switch path {
		case "/api/push/private", "/api/calls/resolve", "/api/calls/history/ack", "/api/sms/send", "/api/sms/ack", "/api/sms/refresh", "/api/calls/dial", "/api/calls/answer", "/api/calls/reject", "/api/calls/hangup", "/api/calls/dtmf", "/api/calls/audio/mute", "/api/calls/audio/host/warmup", "/api/calls/audio/host/register", "/api/debug/clear":
			return true
		}
	}
	return false
}
func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g.event("control_request")
	w.Header().Set("Cache-Control", "no-store")
	if strings.HasPrefix(r.URL.Path, "/api/watch/") {
		g.serveWatch(w, r)
		return
	}
	if !allowed(r.Method, r.URL.Path) {
		http.Error(w, "not found", 404)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 32768))
	if err != nil {
		http.Error(w, "body too large", 413)
		return
	}
	h := r.Header
	if h.Get("X-AirSIM-VoWLAN-Version") != "1" {
		g.event("control_auth_rejected")
		http.Error(w, "authentication required", 401)
		return
	}
	nonce := h.Get("X-AirSIM-VoWLAN-Nonce")
	key := g.authenticate(r.Method, r.URL.RequestURI(), body, h.Get("X-AirSIM-VoWLAN-Timestamp"), nonce, h.Get("X-AirSIM-VoWLAN-Signature"))
	if h.Get("X-AirSIM-VoWLAN-Version") != "1" || key == nil {
		g.event("control_auth_rejected")
		http.Error(w, "authentication required", 401)
		return
	}
	defer clear(key)
	g.event("control_authenticated")
	if r.URL.Path == "/api/push/private" {
		if g.PrivateRelay == nil || g.RelayIdle == nil || r.URL.RequestURI() != r.URL.Path {
			http.NotFound(w, r)
			return
		}
		owner := watchOwner(key)
		idle := func() bool {
			g.mu.Lock()
			valid := !g.closing && !g.pcm && g.hasClientLocked(owner)
			g.mu.Unlock()
			return valid && g.RelayIdle(r.Context())
		}
		sole := func() bool {
			g.mu.Lock()
			defer g.mu.Unlock()
			return !g.closing && len(g.keys) == 1 && g.hasClientLocked(owner)
		}
		reply, err := g.PrivateRelay(r.Context(), g.id, key, body, idle, sole)
		if err != nil {
			http.Error(w, "configuration unavailable", 409)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write(reply)
		return
	}
	if r.URL.Path == "/api/calls/early-media" {
		g.earlyMediaControl(w, r, key, nonce)
		return
	}
	if r.Method == "POST" && r.URL.Path == "/api/calls/dial" {
		g.event("dial_request")
	}
	if r.URL.Path == "/v1/health" {
		w.Header().Set("Content-Type", "application/json")
		capable, number, slots := g.agentIdentity(r.Context())
		// 模组没有电池：不再上报 battery，App 那行会显示「电量待刷新」。
		health := map[string]any{"ok": true, "version": 1, "transport": "vowlan", "agent_id": g.id, "identity_proof": Sign(key, "AIRSIM-HEALTH1\n"+nonce+"\n"+g.id), "canonical_call_ids": capable, "phone_number": number, "agent_kind": "standalone", "device_name": deviceprofile.Name, "manufacturer": deviceprofile.Manufacturer, "model": deviceprofile.Model, "sim_slots": slots}
		if g.watchBackend != nil {
			health["watch_direct_version"] = 2
		}
		json.NewEncoder(w).Encode(health)
		return
	}
	req, err := http.NewRequestWithContext(r.Context(), r.Method, "http://127.0.0.1:8575"+r.URL.RequestURI(), bytes.NewReader(body))
	if err != nil {
		http.Error(w, "bad request", 400)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	// Verbose 链路 id 只用于调试事件对账，长度受限后原样转发给本机 8575。
	if trace := strings.TrimSpace(r.Header.Get("X-AirSIM-Trace-ID")); trace != "" {
		if len(trace) > 128 {
			trace = trace[:128]
		}
		req.Header.Set("X-AirSIM-Trace-ID", trace)
	}
	// Derive the trusted owner from the verified pairing key. Never copy a
	// caller-provided internal identity header into the loopback request.
	ownerDigest := sha256.Sum256(key)
	req.Header.Set("X-AirSIM-Internal-Call-Owner", fmt.Sprintf("wlan:%x", ownerDigest))
	resp, err := g.client.Do(req)
	if err != nil {
		http.Error(w, "agent unavailable", 502)
		return
	}
	defer resp.Body.Close()
	if r.URL.Path == "/api/calls/operation" && resp.StatusCode == http.StatusOK {
		output, readErr := io.ReadAll(io.LimitReader(resp.Body, 32769))
		if readErr != nil || len(output) > 32768 {
			http.Error(w, "invalid operation receipt", 502)
			return
		}
		output, err = signedOperationStatus(r.URL.Query(), output, nonce, key, g.id)
		if err != nil {
			http.Error(w, "unconfirmed operation receipt", 502)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write(output)
		return
	}
	if r.URL.Path == "/api/calls/dial" && resp.StatusCode == http.StatusOK {
		output, err := io.ReadAll(io.LimitReader(resp.Body, 32769))
		if err != nil || len(output) > 32768 {
			http.Error(w, "invalid dial receipt", 502)
			return
		}
		output, err = signedDialReceipt(body, output, nonce, key)
		if err != nil {
			http.Error(w, "unconfirmed dial identity; query call status before retrying", 502)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write(output)
		return
	}
	if r.URL.Path == "/api/sms" && resp.Header.Get("X-Next-ID") != "" {
		w.Header().Set("X-Next-ID", resp.Header.Get("X-Next-ID"))
	}
	if ct := resp.Header.Get("Content-Type"); ct != "" {
		w.Header().Set("Content-Type", ct)
	}
	w.WriteHeader(resp.StatusCode)
	// SSE events must reach clients immediately, not sit in net/http buffers.
	buf := make([]byte, 4096)
	for {
		n, e := resp.Body.Read(buf)
		if n > 0 {
			if _, err = w.Write(buf[:n]); err != nil {
				return
			}
			if f, ok := w.(http.Flusher); ok {
				f.Flush()
			}
		}
		if e != nil {
			return
		}
	}
}

// Only public line metadata belongs in the authenticated health response.
// Never forward the raw modem status or arbitrary extension fields.
type slotSignal struct {
	Level    int   `json:"level"`
	Observed int64 `json:"observed_at_ms"`
}
type identitySlot struct {
	Signal   *slotSignal `json:"signal,omitempty"`
	ID       string      `json:"id"`
	Label    string      `json:"label"`
	Number   string      `json:"number,omitempty"`
	Carrier  string      `json:"carrier_name,omitempty"`
	Index    int         `json:"slot_index"`
	SubID    int         `json:"sub_id,omitempty"`
	Default  bool        `json:"default"`
	Voice    bool        `json:"is_default_voice"`
	SMS      bool        `json:"is_default_sms"`
	Embedded bool        `json:"is_embedded"`
}

func (g *Gateway) agentIdentity(parent context.Context) (bool, string, []identitySlot) {
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", "http://127.0.0.1:8575/api/health", nil)
	resp, err := g.client.Do(req)
	if err != nil {
		return false, "", nil
	}
	defer resp.Body.Close()
	var health struct {
		Slots     []identitySlot `json:"sim_slots"`
		OK        bool           `json:"ok"`
		Canonical bool           `json:"canonical_call_ids"`
		Profile   string         `json:"runtime_profile"`
		Number    string         `json:"phone_number"`
	}
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 32768)).Decode(&health) != nil || health.Profile != "mu300-openwrt" {
		return false, "", nil
	}
	if !health.OK {
		return false, "", nil
	}
	if len(health.Slots) != 1 || health.Slots[0].ID == "" || health.Slots[0].Label == "" {
		health.Slots = []identitySlot{}
	}
	for i, slot := range health.Slots {
		if sig := slot.Signal; sig != nil {
			age := time.Now().UnixMilli() - sig.Observed
			if sig.Level < 0 || sig.Level > 4 || age < 0 || age > 60000 {
				health.Slots[i].Signal = nil
			}
		}
	}
	return health.Canonical, health.Number, health.Slots
}

func signedDialReceipt(request, response []byte, nonce string, key []byte) ([]byte, error) {
	var asked struct {
		Operation string `json:"operation_id"`
	}
	if err := json.Unmarshal(request, &asked); err != nil {
		return nil, err
	}
	if asked.Operation == "" {
		return response, nil
	}
	var receipt map[string]any
	if err := json.Unmarshal(response, &receipt); err != nil {
		return nil, err
	}
	if msg, _ := receipt["error"].(string); msg != "" {
		// 拨号被拒绝（无效短号/网络拒绝）：按 App 协议身份字段留空、状态 unknown，
		// App 会再查 /api/calls/operation 拿 rejected。错误响应不能当"身份不完整"
		// 返回 502，否则 App 看不到真实错误、还可能重复拨号。
		return response, nil
	}
	op, _ := receipt["operation_id"].(string)
	canonicalID, _ := receipt["android_id"].(string)
	backendID, _ := receipt["backend_id"].(string)
	if op != asked.Operation || canonicalID == "" || backendID == "" || strings.ContainsAny(op+canonicalID+backendID, "\r\n\x00") {
		return nil, errors.New("invalid dial identity")
	}
	receipt["operation_proof"] = Sign(key, "AIRSIM-DIAL1\n"+nonce+"\n"+op+"\n"+canonicalID+"\n"+backendID)
	return json.Marshal(receipt)
}
func (g *Gateway) ServePCM(ctx context.Context, c net.Conn) {
	g.mu.Lock()
	if g.closing {
		g.mu.Unlock()
		c.Close()
		return
	}
	g.pcmSessions.Add(1)
	g.mu.Unlock()
	defer g.pcmSessions.Done()
	g.event("pcm_connection")
	defer c.Close()
	if tcp, ok := c.(*net.TCPConn); ok {
		_ = tcp.SetNoDelay(true)
	}
	c.SetDeadline(time.Now().Add(5 * time.Second))
	reader := bufio.NewReaderSize(c, 4096)
	line, err := reader.ReadSlice('\n')
	if err != nil || len(line) > 4096 {
		g.event("pcm_header_rejected")
		return
	}
	parts := strings.Split(strings.TrimSuffix(string(line), "\n"), " ")
	if len(parts) > 0 && parts[0] == "AIRSIMWATCH2" {
		g.serveWatchPCM(ctx, c, reader, parts)
		return
	}
	if len(line) > 1024 {
		g.event("pcm_header_rejected")
		return
	}
	if len(parts) > 0 && parts[0] == "AIRSIMEM1" {
		g.serveEarlyPCM(ctx, c, reader, parts)
		return
	}
	if len(parts) != 4 || parts[0] != "AIRSIMVWL1" {
		g.event("pcm_header_rejected")
		return
	}
	key := g.authenticate("PCM", "/v1/pcm", nil, parts[1], parts[2], parts[3])
	if key == nil {
		g.event("pcm_auth_rejected")
		return
	}
	owner := watchOwner(key)
	clear(key)
	g.event("pcm_authenticated")
	// Wait for receive-only teardown before opening duplex on the shared DSP.
	g.mu.Lock()
	earlyDone := g.earlyStreamDone
	// Only an authenticated upgrade by the *same* paired client can
	// stop its receive-only stream. Cloud and other owners are unaffected.
	var stopEarly context.CancelFunc
	if g.earlyStreamOwner == owner && g.hasClientLocked(owner) && !g.closing {
		stopEarly = g.earlyStreamCancel
	}
	g.mu.Unlock()
	if stopEarly != nil {
		stopEarly()
	}
	if earlyDone != nil {
		started := time.Now()
		log.Printf("[pcm] duplex waiting for early media teardown")
		select {
		case <-earlyDone:
			log.Printf("[pcm] early media torn down after %s", time.Since(started).Round(10*time.Millisecond))
		case <-ctx.Done():
			return
		case <-time.After(18 * time.Second):
			log.Printf("[pcm] early media teardown still pending after %s; dropping duplex", time.Since(started).Round(10*time.Millisecond))
			return
		}
	}
	g.mu.Lock()
	if !g.reserveClientPCMLocked(owner) {
		g.mu.Unlock()
		g.event("pcm_busy")
		log.Printf("[pcm] duplex rejected: pcm owned by another client")
		return
	}
	g.mu.Unlock()
	defer func() { g.mu.Lock(); g.pcm = false; g.mu.Unlock() }()
	upstream, err := net.DialTimeout("tcp", "127.0.0.1:7580", 3*time.Second)
	if err != nil {
		g.event("pcm_backend_unavailable")
		return
	}
	defer upstream.Close()
	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-ctx.Done():
			c.Close()
			upstream.Close()
		case <-done:
		}
	}()
	upstream.SetDeadline(time.Now().Add(18 * time.Second))
	greeting := g.AppPCMHello
	if greeting == "" {
		greeting = "AIRSIMPCM1\n"
	}
	if _, err = io.WriteString(upstream, greeting); err != nil {
		g.event("pcm_backend_handshake_failed")
		return
	}
	ack := make([]byte, len("AIRSIMREADY"))
	if _, err = io.ReadFull(upstream, ack); err != nil || string(ack) != "AIRSIMREADY" {
		g.event("pcm_backend_not_ready")
		return
	}
	c.SetDeadline(time.Now().Add(3 * time.Second))
	if _, err = c.Write(ack); err != nil {
		g.event("pcm_client_disconnected_before_ready")
		return
	}
	c.SetDeadline(time.Time{})
	upstream.SetDeadline(time.Time{})
	g.event("pcm_ready")
	copied := make(chan struct{})
	go func() { io.Copy(upstream, reader); upstream.Close(); c.Close(); close(copied) }()
	io.Copy(c, upstream)
	upstream.Close()
	c.Close()
	<-copied
	g.event("pcm_closed")
}

// Shutdown follows cancellation of the server context. Stop admission under the
// same lock as Add, then wait for receive-only capture/DSP teardown as well as
// ordinary PCM sessions before the daemon may exit.
func (g *Gateway) Shutdown() {
	g.mu.Lock()
	g.closing = true
	g.mu.Unlock()
	g.pcmSessions.Wait()
}
