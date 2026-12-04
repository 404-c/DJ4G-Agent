package gatewayd

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestTagFromReleaseLocation(t *testing.T) {
	ok := []string{
		"https://github.com/404-c/DJ4G-Agent/releases/tag/v0.1.2-r16",
		"https://github.com/404-c/DJ4G-Agent/releases/tag/v0.1.2-r16?foo=1",
		"/404-c/DJ4G-Agent/releases/tag/v0.1.2-r16",
	}
	for _, loc := range ok {
		if tag, good := tagFromReleaseLocation(loc); !good || tag != "v0.1.2-r16" {
			t.Fatalf("tagFromReleaseLocation(%q) = %q,%v", loc, tag, good)
		}
	}
	bad := []string{"", "https://github.com/404-c/DJ4G-Agent/releases", "https://github.com/404-c/DJ4G-Agent/releases/tag/latest", "https://github.com/x/y/releases/tag/v1.2.3-r4/extra"}
	for _, loc := range bad {
		if tag, good := tagFromReleaseLocation(loc); good {
			t.Fatalf("tagFromReleaseLocation(%q) accepted as %q", loc, tag)
		}
	}
}

func TestCheckUpdatesFallsBackToLatestRedirect(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(`{"message":"API rate limit exceeded"}`))
	}))
	defer api.Close()
	latest := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", "https://github.com/404-c/DJ4G-Agent/releases/tag/v9.9.9-r1")
		w.WriteHeader(http.StatusFound)
	}))
	defer latest.Close()
	oldAPI, oldLatest, oldVersion := releasesAPI, releaseLatestURL, version
	releasesAPI, releaseLatestURL, version = api.URL, latest.URL, "0.1.2-r15"
	defer func() { releasesAPI, releaseLatestURL, version = oldAPI, oldLatest, oldVersion }()
	r, err := checkUpdates(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if r["latest"] != "v9.9.9-r1" || r["status"] != "available" || r["channel"] != "latest-redirect" {
		t.Fatalf("unexpected fallback result: %v", r)
	}
}
