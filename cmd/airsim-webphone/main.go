// The web phone has no TCP listener. Approved HTTPS LuCI virtual hosts
// forward one exact path to a private Unix socket, never to a raw PCM port.
package main

import (
	"context"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/gorilla/websocket"
)

const (
	socketPath = "/var/run/airsim-webphone/phone.sock"
	originFile = "/etc/airsim/webphone-origin"
	wsPath     = "/cgi-bin/luci/airsim-webphone"
	proto      = "airsim-pcm-v1"
)

var sessionID = regexp.MustCompile(`^[0-9a-f]{32}$`)

// Pass the session on stdin only. This uses the same access check as LuCI.
// Never enumerate sessions or copy cookies into command arguments or logs.
const aclCode = `import { stdin } from "fs";
import { connect } from "ubus";
let sid=stdin.read(64), bus=connect();
function allowed(method) {
 return bus.call("session","access",{ubus_rpc_session:sid,scope:"ubus",object:"airsim",function:method})?.access == true;
}
if (allowed("status") && allowed("call_action")) print("yes");`

func luciACL(ctx context.Context, sid string) bool {
	if !sessionID.MatchString(sid) || sid == strings.Repeat("0", 32) {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "/usr/bin/ucode", "-e", aclCode)
	cmd.Stdin = strings.NewReader(sid)
	out, err := cmd.Output()
	return err == nil && string(out) == "yes"
}

type phone struct {
	origins map[string]string // canonical HTTPS origin -> expected local TLS port
	auth    func(context.Context, string) bool
	device  device
	busy    atomic.Bool
	resume  resumeGrant // accessed only under busy
	slots   chan struct{}
}

// Reject cross-origin requests, even between two authorized LuCI origins.
// The reverse proxy overwrites the port with its actual listener port.
func (p *phone) acceptsOrigin(r *http.Request) bool {
	origin := r.Header.Get("Origin")
	port, ok := p.origins[origin]
	return ok && len(r.Header.Values("Origin")) == 1 && origin == "https://"+r.Host &&
		r.Header.Get("X-Forwarded-Proto") == "https" && r.Header.Get("X-Forwarded-Port") == port
}

func (p *phone) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	forbidden := func() { http.Error(w, "Forbidden", http.StatusForbidden) }
	if r.Method != "GET" || r.URL.Path != wsPath || r.URL.RawQuery != "" ||
		!p.acceptsOrigin(r) || !websocket.IsWebSocketUpgrade(r) ||
		r.Header.Get("Sec-WebSocket-Protocol") != proto {
		forbidden()
		return
	}
	c, e := r.Cookie("sysauth_https")
	if e != nil || !sessionID.MatchString(c.Value) || c.Value == strings.Repeat("0", 32) {
		forbidden()
		return
	}
	select {
	case p.slots <- struct{}{}:
		defer func() { <-p.slots }()
	default:
		http.Error(w, "Busy", 429)
		return
	}
	if !p.auth(r.Context(), c.Value) {
		forbidden()
		return
	}
	up := websocket.Upgrader{HandshakeTimeout: 3 * time.Second, Subprotocols: []string{proto}, CheckOrigin: p.acceptsOrigin}
	ws, err := up.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer ws.Close()
	p.session(r.Context(), ws, c.Value, r.Header.Get("Origin"))
}

var dnsLabel = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)

func loadOrigins(filename string) (map[string]string, error) {
	b, err := os.ReadFile(filename)
	if err != nil {
		return nil, err
	}
	origins := make(map[string]string)
	invalid := errors.New("invalid HTTPS origin")
	for _, v := range strings.Split(strings.TrimSuffix(string(b), "\n"), "\n") {
		u, err := url.Parse(v)
		if err != nil || u.Scheme != "https" || u.User != nil || len(u.Hostname()) > 253 ||
			v != "https://"+u.Host || strings.HasSuffix(u.Host, ":") || origins[v] != "" {
			return nil, invalid
		}
		for _, label := range strings.Split(u.Hostname(), ".") {
			if !dnsLabel.MatchString(label) {
				return nil, invalid
			}
		}
		port := u.Port()
		if port == "" {
			port = "443"
		} else if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 || n == 443 || strconv.FormatUint(n, 10) != port {
			return nil, invalid
		}
		origins[v] = port
	}
	return origins, nil
}

// Apply permissions on every respawn, before accepting any connections.
func socketPermissions(path, group string) error {
	if group == "" {
		return os.Chmod(path, 0600)
	}
	if group != "www-data" {
		return errors.New("invalid proxy group")
	}
	g, err := user.LookupGroup(group)
	if err != nil {
		return err
	}
	gid, err := strconv.Atoi(g.Gid)
	if err != nil || gid <= 0 {
		return errors.New("invalid proxy gid")
	}
	dir := filepath.Dir(path)
	if err = os.Chown(dir, -1, gid); err != nil {
		return err
	}
	if err = os.Chmod(dir, 0710); err != nil {
		return err
	}
	if err = os.Chown(path, -1, gid); err != nil {
		return err
	}
	return os.Chmod(path, 0660)
}
func run() error {
	origins, err := loadOrigins(originFile)
	if err != nil {
		return err
	}
	if st, e := os.Lstat(socketPath); e == nil {
		if st.Mode()&os.ModeSocket == 0 {
			return errors.New("unsafe socket path")
		}
		if c, e := net.DialTimeout("unix", socketPath, time.Second); e == nil {
			c.Close()
			return errors.New("already running")
		}
		if e = os.Remove(socketPath); e != nil {
			return e
		}
	}
	ln, err := net.Listen("unix", socketPath)
	if err != nil {
		return err
	}
	defer ln.Close()
	if err = socketPermissions(socketPath, os.Getenv("AIRSIM_PROXY_GROUP")); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	h := &phone{origins: origins, auth: luciACL, device: newAgent(), slots: make(chan struct{}, 4)}
	s := http.Server{Handler: h, ReadHeaderTimeout: 4 * time.Second, IdleTimeout: 10 * time.Second, MaxHeaderBytes: 8192,
		BaseContext: func(net.Listener) context.Context { return ctx }, ErrorLog: log.New(io.Discard, "", 0)}
	go func() { <-ctx.Done(); s.Close() }()
	return s.Serve(ln)
}

func main() {
	syscall.Umask(0077)
	if err := run(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Print("web phone unavailable: check configuration and socket")
		os.Exit(1)
	}
}
