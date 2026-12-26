package gatewayd

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestSameVersionLocalOnly(t *testing.T) {
	old, src, url := version, buildSource, serviceStatusURL
	defer func() { version, buildSource, serviceStatusURL = old, src, url }()
	version = "0.1.2-r55"
	tag := "v" + version
	for _, from := range []string{"local", "unknown", "github"} {
		buildSource = from
		allow := from == "local"
		var rel githubRelease
		if err := json.Unmarshal([]byte(`{"tag_name":"v0.1.2-r55","assets":[{"name":"`+releaseAssetName(tag)+`"}]}`), &rel); err != nil {
			t.Fatal(err)
		}
		if canOffer(tag, version) != allow || (selectRelease([]githubRelease{rel}, version, false)["status"] == "available") != allow || (releaseResultForLatest(tag)["status"] == "available") != allow || canOffer("v0.1.2-r54", version) || !canOffer("v0.1.2-r56", version) {
			t.Fatal(from)
		}
	}
	buildSource = "local"
	for _, from := range []string{"local", "github"} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			json.NewEncoder(w).Encode(map[string]string{"version": version, "build_source": from})
		}))
		serviceStatusURL = srv.URL
		err := waitServiceVersion(context.Background(), version, 100*time.Millisecond)
		srv.Close()
		if (err == nil) != (from == "github") {
			t.Fatal("source verification", from)
		}
	}
}

func TestUpdateChecksActivityAfterDownload(t *testing.T) {
	for _, tc := range []struct {
		body         string
		status, idle int
		allow        bool
	}{
		{`{"call_active":false,"audio":{"active":false}}`, 200, 204, true},
		{`{"call_active":true,"audio":{"active":false}}`, 200, 204, false},
		{`{"call_active":false,"audio":{"active":true}}`, 200, 204, false},
		{`{"call_active":false,"audio":{"active":false}}`, 200, 409, false},
		{`{"call_active":false,"audio":{"active":false}}`, 500, 204, false},
		{`{}`, 200, 204, false},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/idle" {
				w.WriteHeader(tc.idle)
				return
			}
			w.WriteHeader(tc.status)
			w.Write([]byte(tc.body))
		}))
		e := requireIdleForUpdate(context.Background(), srv.URL, srv.URL+"/idle")
		srv.Close()
		if (e == nil) != tc.allow {
			t.Fatal(tc, e)
		}
	}
}
