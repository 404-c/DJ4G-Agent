package main

import (
	"bytes"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

func TestPushRelayBase(t *testing.T) {
	t.Setenv("AIRSIM_RELAY_PUBLIC_URL", "https://118.178.109.247")
	t.Setenv("AIRSIM_RELAY_OUR_HOSTS", "relay.example.test")
	cases := map[string]string{
		"https://118.178.109.247":           "https://118.178.109.247",
		"http://203.0.113.182:19446":        "https://relay.example.test:19446",
		"http://203.0.113.5:19446/":         "https://relay.example.test:19446",
		"http://relay.example.com":          "",
		"https://relay.example.test:19446/": "https://relay.example.test:19446",
	}
	for in, want := range cases {
		if got := pushRelayBase(in); got != want {
			t.Fatalf("pushRelayBase(%q) = %q, want %q", in, got, want)
		}
	}
	t.Setenv("AIRSIM_RELAY_PUBLIC_URL", "")
	if got := pushRelayBase("http://1.2.3.4:8080"); got != "" {
		t.Fatalf("empty public fallback = %q", got)
	}
}

func TestPushPrivateAndPinned(t *testing.T) {
	t.Setenv("AIRSIM_RELAY_OUR_HOSTS", "")
	t.Setenv("AIRSIM_RELAY_PUBLIC_URL", "")
	t.Setenv("AIRSIM_RELAY_UPSTREAM", "")
	for _, v := range []string{"", "http://example.test", "http://203.0.113.1:19446", "https://", "https://a:0", "https://a:80000", "https://a:pw@b", "https://a?k=x", "https://a#x", "file://localhost/foo"} {
		if got := pushRelayBase(v); got != "" {
			t.Fatalf("unexpected fallback to %s", got)
		}
	}
	t.Setenv("AIRSIM_RELAY_OUR_HOSTS", "shim.example.test")
	if relayIsOurPublicURL("https://shim.example.test.attacker.test:19446") ||
		relayIsOurPublicURL("https://a.example.test/shim.example.test") {
		t.Fatal("non-matching endpoint")
	}
	if shouldRewriteRelay("https://custom.example.test:19446") {
		t.Fatal("custom relay changed")
	}
	var seen, redirected atomic.Int32
	dst := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		redirected.Add(1)
	}))
	defer dst.Close()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if seen.Add(1) == 1 {
			http.Redirect(w, r, dst.URL, 307)
			return
		}
		http.Error(w, "FAKE_REMOTE_SENSITIVE", 503)
	}))
	defer srv.Close()
	cli := eventClient()
	cli.Transport = srv.Client().Transport
	var logs bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(old)
	for _, addr := range []string{srv.URL, srv.URL, "http://reject.invalid"} {
		submitSMSPush(cli, addr, []byte("FAKE_BODY_AND_SECRET"))
	}
	if seen.Load() != 2 || redirected.Load() != 0 {
		t.Fatal("sent to unexpected destination")
	}
	if s := logs.String(); strings.Contains(s, "FAKE_") || strings.Contains(s, srv.URL) || !strings.Contains(s, "503") {
		t.Fatal("push diagnostic leak or missing status")
	}
}

func TestPushTimeoutAndDiagnosticPrivacy(t *testing.T) {
	t.Setenv("AIRSIM_RELAY_OUR_HOSTS", "")
	t.Setenv("AIRSIM_RELAY_PUBLIC_URL", "")
	resetAgentDebug()
	dir := t.TempDir()
	t.Chdir(dir)
	seen := atomic.Int32{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := seen.Add(1)
		if n == 1 {
			w.WriteHeader(201)
			return
		}
		time.Sleep(80 * time.Millisecond)
		http.Error(w, "TEST_REMOTE_TEXT", 503)
	}))
	defer srv.Close()
	cli := eventClient()
	cli.Transport = srv.Client().Transport
	fixture := "FAKE_BODY_SECRET fake-private.invalid 5550001234"
	var logs bytes.Buffer
	old := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(old)
	submitSMSPush(cli, srv.URL, []byte(fixture))
	cli.Timeout = 35 * time.Millisecond
	submitSMSPush(cli, srv.URL, []byte(fixture))
	if seen.Load() != 4 || !strings.Contains(logs.String(), "201") || !strings.Contains(logs.String(), "attempt 3 failed") {
		t.Fatal("missing receipt/timeout")
	}
	if files, e := os.ReadDir(dir); e != nil || len(files) != 0 {
		t.Fatal("unexpected diagnostic file")
	}
	debugAdd("sms", "event", fixture, fixture, map[string]string{"phone": fixture, "secret": fixture, "device_secret": fixture, "content": fixture, "chars": "22"})
	debugAdd("at", "error", "AT+CMGS="+fixture, fixture, map[string]string{"cmd": "AT+CMGS=" + fixture})
	debugAdd("cloud-command", "request", fixture, fixture, map[string]string{"command_id": fixture})
	events, _, _ := agentDebug.snapshot(0, 10)
	status := modemDebugPayload(devInfo{imei: fixture, iccid: fixture, imsi: fixture, simState: "ready"})
	b, _ := json.Marshal([]any{events, status})
	result := logs.String() + string(b)
	for _, bad := range []string{"TEST_REMOTE_TEXT", "FAKE_BODY_SECRET", "5550001234", "fake-private.invalid", srv.URL, "device_secret"} {
		if strings.Contains(result, bad) {
			t.Error("private data leaked")
		}
	}
}

func TestModeHandoffFileExcludesNewJobs(t *testing.T) {
	path := filepath.Join(t.TempDir(), "handoff")
	if modeLockHeld(path) {
		t.Fatal("missing file considered locked")
	}
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if e := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); e != nil {
		t.Fatal(e)
	}
	if !modeLockHeld(path) {
		t.Fatal("handoff not visible")
	}
	if e := syscall.Flock(int(f.Fd()), syscall.LOCK_UN); e != nil {
		t.Fatal(e)
	}
	if modeLockHeld(path) {
		t.Fatal("stale lock")
	}
}
