// Privileged, local-only readiness check for the paired native services.
// The source of the service client is documented in README.md.
package main

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"time"
)

const upstream = "http://127.0.0.1:7575"
const vendorConfig = "/root/hideck/config/config.yaml"

var device string
var client = &http.Client{Timeout: 4 * time.Second, Transport: &http.Transport{Proxy: nil}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func envOrDefault(_, _ string) string { return vendorConfig }
func configuredDevice() string        { return device }

var idPattern = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,80}$`)

func selectedDevice(environ []byte) string {
	vars := map[string]string{}
	for _, kv := range strings.Split(string(environ), "\x00") {
		key, value, ok := strings.Cut(kv, "=")
		if !ok {
			continue
		}
		switch key {
		case "VOICE_WEB_DEVICE_ID", "VOICE_WEB_UPSTREAM", "VOICE_WEB_CONFIG_FILE":
			vars[key] = value
		}
	}
	id := vars["VOICE_WEB_DEVICE_ID"]
	if strings.TrimRight(vars["VOICE_WEB_UPSTREAM"], "/") != upstream || vars["VOICE_WEB_CONFIG_FILE"] != vendorConfig || !idPattern.MatchString(id) || id == "." || id == ".." {
		return ""
	}
	return id
}

func selectedDevicePresent(reader io.Reader, id string) bool {
	var reply struct {
		Devices []struct {
			ID string `json:"id"`
		} `json:"devices"`
	}
	if json.NewDecoder(io.LimitReader(reader, 1<<20)).Decode(&reply) != nil {
		return false
	}
	count := 0
	for _, d := range reply.Devices {
		if d.ID == id {
			count++
		}
	}
	return id != "" && count == 1
}
func authorizedDevice() bool {
	token, err := backendToken()
	if err != nil {
		return false
	}
	req, err := http.NewRequest(http.MethodGet, upstream+"/api/devices", nil)
	if err != nil {
		return false
	}
	req.Header.Set("Authorization", token)
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	return resp.StatusCode == 200 && selectedDevicePresent(resp.Body, configuredDevice())
}

// HiDeck may keep data calls in CLCC even when the voice channel is idle.
// Require a positive result, reject voice, unexplained lines and empty replies.
var dataLine = regexp.MustCompile(`^\+CLCC:\s*[0-9]+,[01],[0-6],[12],[01](?:,.*)?$`)

func idleCLCC(raw string) bool {
	got := false
	for _, row := range strings.Split(strings.TrimSpace(raw), "\n") {
		x := strings.TrimSpace(row)
		switch {
		case x == "", x == "AT+CLCC":
		case x == "OK", dataLine.MatchString(x):
			got = true
		default:
			return false
		}
	}
	return got
}

// /proc resolves symlinks to the actual SSD path. Compare the running
// inode to the configured executable, never a basename or a path prefix.
func sameProgram(procExe, expected string) bool {
	running, err := os.Stat(procExe)
	if err != nil || !running.Mode().IsRegular() {
		return false
	}
	configured, err := os.Stat(expected)
	return err == nil && os.SameFile(running, configured)
}
func check(args []string) bool {
	if len(args) != 2 || (args[0] != "ready" && args[0] != "idle") || !regexp.MustCompile(`^[1-9][0-9]{0,7}$`).MatchString(args[1]) {
		return false
	}
	base := "/proc/" + args[1] + "/"
	if !sameProgram(base+"exe", "/root/suixinghao/native/bin/voice-web") {
		return false
	}
	env, e := os.ReadFile(base + "environ")
	if e != nil {
		return false
	}
	device = selectedDevice(env)
	if device == "" || !authorizedDevice() {
		return false
	}
	if args[0] == "ready" {
		return true
	}
	for i := 0; i < 2; i++ {
		if i != 0 {
			time.Sleep(350 * time.Millisecond)
		}
		s, e := phoneAT("", "AT+CLCC")
		if e != nil || !idleCLCC(s) {
			return false
		}
	}
	return true
}
func main() {
	if !check(os.Args[1:]) {
		os.Exit(1)
	}
}
