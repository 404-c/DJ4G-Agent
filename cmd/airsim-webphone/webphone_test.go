package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

type fixtureDevice struct {
	mu            sync.Mutex
	now           call
	busy          bool
	failures      bool
	starts, opens int
	peers         chan net.Conn
}

func fixture() *fixtureDevice       { return &fixtureDevice{peers: make(chan net.Conn, 6)} }
func (d *fixtureDevice) set(c call) { d.mu.Lock(); d.now = c; d.mu.Unlock() }
func (d *fixtureDevice) snapshot(context.Context) (call, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.failures {
		return call{}, unavailable
	}
	return d.now, nil
}
func (d *fixtureDevice) free(context.Context) bool { d.mu.Lock(); defer d.mu.Unlock(); return !d.busy }
func (d *fixtureDevice) start(ctx context.Context, c command) (string, string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.starts++
	if c.Action == "dial" {
		d.now = call{"mu300-sim-dial", "dialing", "outgoing"}
	} else {
		d.now = call{c.ID, "active", "incoming"}
	}
	return d.now.ID, ""
}
func (d *fixtureDevice) open(_ context.Context, id string) (net.Conn, error) {
	d.mu.Lock()
	d.opens++
	d.mu.Unlock()
	a, b := net.Pipe()
	d.peers <- b
	return a, nil
}
func (d *fixtureDevice) counts() (int, int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.starts, d.opens
}

func setupWS(t *testing.T, d device) (*phone, string) {
	t.Helper()
	p := &phone{device: d, auth: func(_ context.Context, s string) bool { return s == strings.Repeat("a", 32) }, slots: make(chan struct{}, 4)}
	srv := httptest.NewUnstartedServer(p)
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	p.origins = map[string]string{"https://" + srv.Listener.Addr().String(): port}
	srv.Start()
	t.Cleanup(srv.Close)
	return p, "ws://" + srv.Listener.Addr().String() + wsPath
}
func headers(p *phone) http.Header {
	for origin, port := range p.origins {
		return http.Header{"X-Forwarded-Port": {port}, "Cookie": {"sysauth_https=" + strings.Repeat("a", 32)}, "Origin": {origin}, "X-Forwarded-Proto": {"https"}, "Sec-Websocket-Protocol": {proto}}
	}
	panic("missing test origin")
}
func readEvent(t *testing.T, w *websocket.Conn, want string) event {
	t.Helper()
	w.SetReadDeadline(time.Now().Add(4 * time.Second))
	var e event
	if err := w.ReadJSON(&e); err != nil || e.State != want {
		t.Fatalf("wanted %s got %+v err=%v", want, e, err)
	}
	return e
}
func connectWS(t *testing.T, p *phone, u string) *websocket.Conn {
	t.Helper()
	w, _, err := websocket.DefaultDialer.Dial(u, headers(p))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { w.Close() })
	readEvent(t, w, "ready")
	return w
}
func TestAccessAndNoAutoStart(t *testing.T) {
	d := fixture()
	p, u := setupWS(t, d)
	for _, x := range []struct{ k, v string }{
		{"Cookie", ""}, {"Cookie", "sysauth_http=" + strings.Repeat("a", 32)}, {"Cookie", "sysauth_https=" + strings.Repeat("b", 32)},
		{"Origin", "https://wrong.invalid"}, {"Origin", ""}, {"X-Forwarded-Proto", "http"}, {"X-Forwarded-Port", ""}, {"X-Forwarded-Port", "0"}, {"Sec-WebSocket-Protocol", "other"},
	} {
		h := headers(p)
		h.Set(x.k, x.v)
		w, r, err := websocket.DefaultDialer.Dial(u, h)
		if w != nil {
			w.Close()
		}
		if err == nil || r == nil || r.StatusCode != 403 {
			t.Fatalf("allowed %s", x.k)
		}
	}
	w := connectWS(t, p, u)
	w.Close()
	if a, b := d.counts(); a+b != 0 {
		t.Fatal("opening the panel touched the module")
	}
}

func TestRejectBeforeHardware(t *testing.T) {
	d := fixture()
	p, u := setupWS(t, d)
	for _, bad := range []string{
		`{}`, `{"action":"answer","call_id":""}`, `{"action":"answer","call_id":"mu300-expired"}`,
		`{"action":"dial","number":"5550100"}`, `{"action":"dial","number":"123;","operation_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`,
		`{"action":"answer","call_id":"mu300-test","ubus_rpc_session":"x"}`, `{"action":"answer","call_id":"mu300-test"} {}`,
		`{"action":"hangup","call_id":"mu300-test"}`, `{"action":"listen","call_id":"mu300-test"}`,
	} {
		w := connectWS(t, p, u)
		w.WriteMessage(websocket.TextMessage, []byte(bad))
		readEvent(t, w, "error")
		w.Close()
	}
	for _, test := range []call{{"mu300-old", "incoming", "incoming"}, {"mu300-test", "active", "incoming"}, {"mu300-test", "ringing", "outgoing"}} {
		d.set(test)
		w := connectWS(t, p, u)
		w.WriteJSON(command{Action: "answer", ID: "mu300-test"})
		readEvent(t, w, "error")
		w.Close()
	}
	if a, b := d.counts(); a+b != 0 {
		t.Fatal("invalid request touched hardware")
	}
}

func TestDuplexAndSingleOwner(t *testing.T) {
	for _, action := range []string{"answer", "dial"} {
		t.Run(action, func(t *testing.T) {
			d := fixture()
			p, u := setupWS(t, d)
			w := connectWS(t, p, u)
			c := command{Action: action, ID: "mu300-selected"}
			if action == "answer" {
				d.set(call{c.ID, "incoming", "incoming"})
			} else {
				c.ID = ""
				c.Number = "5550100"
				c.Operation = strings.Repeat("c", 32)
			}
			w.WriteJSON(c)
			readEvent(t, w, "submitting")
			id := readEvent(t, w, "accepted").ID
			if action == "dial" {
				readEvent(t, w, "dialing")
				d.set(call{id, "active", "outgoing"})
			}
			readEvent(t, w, "active")
			peer := <-d.peers
			defer peer.Close()
			peer.SetDeadline(time.Now().Add(3 * time.Second))
			second := connectWS(t, p, u)
			second.WriteJSON(c)
			if readEvent(t, second, "error").Code != "busy" {
				t.Fatal("second owner")
			}
			down := bytes.Repeat([]byte{0x11, 0xef}, 160)
			for _, part := range [][]byte{down[:17], down[17:]} {
				if _, e := peer.Write(part); e != nil {
					t.Fatal(e)
				}
			}
			k, got, e := w.ReadMessage()
			if e != nil || k != websocket.BinaryMessage || !bytes.Equal(got, down) {
				t.Fatal("fragmented playback lost")
			}
			up := bytes.Repeat([]byte{0x22, 0x7e}, 160)
			w.WriteMessage(websocket.BinaryMessage, up)
			for {
				if _, e := io.ReadFull(peer, got); e != nil {
					t.Fatal(e)
				}
				if bytes.Equal(got, up) {
					break
				}
				if !bytes.Equal(got, make([]byte, 320)) {
					t.Fatal("corrupt mic frame")
				}
			}
			d.set(call{"mu300-next", "active", "incoming"})
			if readEvent(t, w, "error").Code != "changed" {
				t.Fatal("different call received audio")
			}
			if _, e := peer.Read(got); e == nil {
				t.Fatal("PCM still open")
			}
			if a, b := d.counts(); a != 1 || b != 1 {
				t.Fatalf("start=%d open=%d", a, b)
			}
		})
	}
}
func TestHangupAndDisconnectReleasePCM(t *testing.T) {
	for _, how := range []string{"ended", "lost", "bad-frame", "status-failed"} {
		t.Run(how, func(t *testing.T) {
			d := fixture()
			d.set(call{"mu300-unit", "incoming", "incoming"})
			p, u := setupWS(t, d)
			w := connectWS(t, p, u)
			w.WriteJSON(command{Action: "answer", ID: "mu300-unit"})
			for _, state := range []string{"submitting", "accepted", "active"} {
				readEvent(t, w, state)
			}
			peer := <-d.peers
			defer peer.Close()
			switch how {
			case "ended":
				d.set(call{})
				readEvent(t, w, "ended")
			case "lost":
				w.Close()
			case "bad-frame":
				w.WriteMessage(websocket.BinaryMessage, make([]byte, 319))
			case "status-failed":
				d.mu.Lock()
				d.failures = true
				d.mu.Unlock()
				readEvent(t, w, "error")
			}
			peer.SetReadDeadline(time.Now().Add(2 * time.Second))
			if _, err := peer.Read(make([]byte, 320)); err != io.EOF {
				t.Fatalf("not released: %v", err)
			}
		})
	}
}
func TestAgentScopedReceipts(t *testing.T) {
	var posts atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" {
			t.Error("unexpected method")
		}
		var req map[string]string
		json.NewDecoder(r.Body).Decode(&req)
		if r.URL.Path == "/answer" && len(req) == 1 && req["call_id"] == "mu300-test" {
			fmt.Fprint(w, `{"answered":true,"already_active":true,"backend_id":"mu300-test","call_id":"mu300-test"}`)
		} else if r.URL.Path == "/dial" && len(req) == 2 && req["number"] == "5550100" && req["operation_id"] == "luci-web-"+strings.Repeat("b", 32) {
			fmt.Fprint(w, `{"dialing":true,"backend_id":"mu300-test","call_id":"mu300-test","operation_id":"wrong"}`)
		} else {
			t.Error("unexpected payload")
		}
		posts.Add(1)
	}))
	defer server.Close()
	a := newAgent()
	a.api = server.URL + "/"
	if _, e := a.start(t.Context(), command{Action: "answer", ID: "mu300-test"}); e != "taken" {
		t.Fatal("stole an existing call")
	}
	if _, e := a.start(t.Context(), command{Action: "dial", Number: "5550100", Operation: strings.Repeat("b", 32)}); e != "uncertain" {
		t.Fatal("wrong receipt accepted")
	}
	if posts.Load() != 2 {
		t.Fatal("unexpected retries")
	}
}

func TestR50AgentToBrowser(t *testing.T) {
	var state atomic.Int32
	var accepted atomic.Int32
	const id = "mu300-at3-test-1"
	httpAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/status":
			fmt.Fprint(w, `{"running":true,"audio_available":true,"audio":{"active":false},"gateway":{"pcm_active":false},"agent":{"reachable":true},"calls":{"available":true}}`)
		case "/api/calls/status":
			if state.Load() == 2 {
				fmt.Fprint(w, `{"active":null,"calls":[{"id":"mu300-at3-test-1","state":"ended"}],"last_poll_error":"","dial_preparing":false}`)
				return
			}
			c := map[string]string{"id": id, "state": "incoming", "direction": "incoming", "number": "5550100"}
			if state.Load() == 1 {
				c["state"] = "active"
			}
			json.NewEncoder(w).Encode(map[string]any{"active": c, "calls": []any{c, map[string]string{"id": "mu300-at1-old", "state": "ended"}}, "last_poll_error": "", "dial_preparing": false})
		case "/api/calls/answer":
			var q map[string]string
			if r.Method != "POST" || json.NewDecoder(r.Body).Decode(&q) != nil || len(q) != 1 || q["call_id"] != id {
				t.Error("wrong target")
				http.Error(w, "invalid", 400)
				return
			}
			accepted.Add(1)
			state.Store(1)
			fmt.Fprint(w, `{"answered":true,"backend_id":"mu300-at3-test-1","call_id":"mu300-at3-test-1"}`)
		default:
			t.Error("unexpected route")
			http.NotFound(w, r)
		}
	}))
	defer httpAPI.Close()
	l, e := net.Listen("tcp", "127.0.0.1:0")
	if e != nil {
		t.Fatal(e)
	}
	defer l.Close()
	ag := newAgent()
	ag.api = httpAPI.URL + "/api/calls/"
	ag.admin = httpAPI.URL + "/status"
	ag.pcm = l.Addr().String()
	p, u := setupWS(t, ag)
	ws := connectWS(t, p, u)
	ws.WriteJSON(command{Action: "answer", ID: id})
	readEvent(t, ws, "submitting")
	readEvent(t, ws, "accepted")
	l.(*net.TCPListener).SetDeadline(time.Now().Add(3 * time.Second))
	c, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(4 * time.Second))
	expected := "AIRSIMWEB1\n" + id + "\n"
	b := make([]byte, len(expected))
	if _, e := io.ReadFull(c, b); e != nil || string(b) != expected {
		t.Fatal("wrong PCM hello")
	}
	io.WriteString(c, "AIRSIM")
	io.WriteString(c, "READY")
	readEvent(t, ws, "active")
	packet := bytes.Repeat([]byte{0x99, 0x05}, 160)
	ws.WriteMessage(websocket.BinaryMessage, packet)
	pcm := make([]byte, 320)
	if _, e := io.ReadFull(c, pcm); e != nil || !bytes.Equal(pcm, packet) {
		t.Fatal("incorrect upstream audio")
	}
	c.Write(packet[:37])
	c.Write(packet[37:])
	mt, data, e := ws.ReadMessage()
	if e != nil || mt != websocket.BinaryMessage || !bytes.Equal(packet, data) {
		t.Fatal("incorrect downlink audio")
	}
	state.Store(2)
	readEvent(t, ws, "ended")
	if accepted.Load() != 1 {
		t.Fatal("command repeated")
	}
}

func TestHTTPSOriginsAndListener(t *testing.T) {
	file := filepath.Join(t.TempDir(), "origins")
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(s), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const primary = "https://admin.invalid:8443"
	const old = "https://voice.invalid"
	write(primary + "\n" + old + "\n")
	origins, err := loadOrigins(file)
	if err != nil || len(origins) != 2 || origins[primary] != "8443" || origins[old] != "443" {
		t.Fatal("dual origins", err)
	}
	p := phone{origins: origins}
	for _, tc := range []struct {
		host, origin, port string
		valid              bool
	}{
		{"admin.invalid:8443", primary, "8443", true},
		{"voice.invalid", old, "443", true},
		{"admin.invalid:8443", old, "8443", false},
		{"voice.invalid", primary, "443", false},
		{"admin.invalid:8443", primary, "443", false},
		{"admin.invalid", "https://admin.invalid", "443", false},
		{"admin.invalid:8443", primary + ".invalid", "8443", false},
	} {
		req := httptest.NewRequest("GET", "https://"+tc.host+wsPath, nil)
		req.Header.Set("Origin", tc.origin)
		req.Header.Set("X-Forwarded-Port", tc.port)
		req.Header.Set("X-Forwarded-Proto", "https")
		if p.acceptsOrigin(req) != tc.valid {
			t.Fatalf("origin check for %+v", tc)
		}
		req.Header.Add("Origin", tc.origin)
		if p.acceptsOrigin(req) {
			t.Fatal("duplicate Origin accepted")
		}
	}
	write(old + "\n")
	if m, e := loadOrigins(file); e != nil || len(m) != 1 || m[old] != "443" {
		t.Fatal("legacy origin no longer usable")
	}
	for _, bad := range []string{"", "*", "http://example.invalid", "https://*.invalid", "https://-bad.invalid", "https://bad..invalid", old + "/", old + "?x", old + "#x", old + "@admin.invalid", old + ":443", old + ":", old + ":0", old + ":065", old + ":65536", old + ":-5", old + "\n" + old, primary + "\n*"} {
		write(bad + "\n")
		if _, e := loadOrigins(file); e == nil {
			t.Fatalf("invalid config accepted %q", bad)
		}
	}
}

// A browser/network callback may deliver 100-120 ms together. Keep the
// modem write blocked until the WebSocket reader has drained the burst.
func TestMicBurstWhilePCMWriterBusy(t *testing.T) {
	d := fixture()
	p, u := setupWS(t, d)
	w := connectWS(t, p, u)
	d.set(call{"mu300-selected", "incoming", "incoming"})
	if err := w.WriteJSON(command{Action: "answer", ID: "mu300-selected"}); err != nil {
		t.Fatal(err)
	}
	readEvent(t, w, "submitting")
	readEvent(t, w, "accepted")
	readEvent(t, w, "active")
	peer := <-d.peers
	defer peer.Close()
	if err := peer.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	pong := make(chan struct{}, 1)
	w.SetPongHandler(func(s string) error {
		if s == "burst" {
			pong <- struct{}{}
		}
		return nil
	})
	go func() { _, _, _ = w.ReadMessage() }()
	for i := 1; i <= 6; i++ {
		if err := w.WriteMessage(websocket.BinaryMessage, bytes.Repeat([]byte{byte(i)}, frameBytes)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.WriteControl(websocket.PingMessage, []byte("burst"), time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-pong:
	case <-time.After(2 * time.Second):
		t.Fatal("reader did not process burst")
	}
	got := make([]byte, frameBytes)
	for i := 1; i <= 6; i++ {
		if _, err := io.ReadFull(peer, got); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, bytes.Repeat([]byte{byte(i)}, frameBytes)) {
			t.Fatalf("frame %d missing or reordered, received %d", i, got[0])
		}
	}
}
