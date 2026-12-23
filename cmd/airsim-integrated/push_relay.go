package main

import (
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// Push events carry credentials. Never infer a recipient from a failed request.
func secureBase(raw string) string {
	raw = strings.TrimRight(strings.TrimSpace(raw), "/")
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.Opaque != "" ||
		u.RawQuery != "" || u.ForceQuery || strings.Contains(raw, "#") || strings.HasSuffix(u.Host, ":") {
		return ""
	}
	if port := u.Port(); port != "" {
		n, e := strconv.Atoi(port)
		if e != nil || n <= 0 || n > 65535 {
			return ""
		}
	}
	return raw
}

// Older clients save a WAN IP on the local shim port after a WAN reconnect.
// Repair only that known form, and only with the owner's explicit endpoint.
func legacyShim(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Port() != "19446" ||
		net.ParseIP(u.Hostname()) == nil || strings.Trim(u.Path, "/") != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return ""
	}
	for _, h := range strings.Split(os.Getenv("AIRSIM_RELAY_OUR_HOSTS"), ",") {
		h = strings.TrimSpace(h)
		if h != "" && !strings.ContainsAny(h, "/?#@:") {
			return secureBase("https://" + h + ":19446")
		}
	}
	if p := secureBase(os.Getenv("AIRSIM_RELAY_PUBLIC_URL")); p != "" {
		if dst, _ := url.Parse(p); dst.Port() == "19446" {
			return p
		}
	}
	return ""
}

func pushRelayBase(raw string) string {
	if dest := legacyShim(raw); dest != "" {
		return dest
	}
	return secureBase(raw)
}
func noRelayRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
func eventClient() *http.Client {
	return &http.Client{Timeout: 12 * time.Second, CheckRedirect: noRelayRedirect}
}
