package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"strings"
	"testing"
	"time"
)

type cancelTestTransport func(*http.Request) (*http.Response, error)

func (f cancelTestTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type cancelTestWriter struct {
	*httptest.ResponseRecorder
	explicit int
}

func (w *cancelTestWriter) WriteHeader(c int) { w.explicit = c; w.ResponseRecorder.WriteHeader(c) }

func TestProxyCancellationClassification(t *testing.T) {
	for _, tc := range []struct {
		name               string
		incoming, upstream bool
		err                error
		want               int
	}{
		{"client", true, true, fmt.Errorf("read: %w", context.Canceled), 0},
		{"upstream only", false, true, context.Canceled, 502},
		{"uncanceled client", false, false, context.Canceled, 502},
		{"detached", true, false, context.Canceled, 502},
		{"timeout", true, true, context.DeadlineExceeded, 502},
		{"real upstream failure", false, false, errors.New("upstream unavailable"), 502},
	} {
		t.Run(tc.name, func(t *testing.T) {
			down, c1 := context.WithCancel(context.Background())
			defer c1()
			up, c2 := context.WithCancel(context.Background())
			defer c2()
			if tc.incoming {
				c1()
			}
			if tc.upstream {
				c2()
			}
			w := &cancelTestWriter{ResponseRecorder: httptest.NewRecorder()}
			rec := &statusRecorder{ResponseWriter: w, code: 200, client: down}
			p := makeProxy("127.0.0.1:1").(*httputil.ReverseProxy)
			p.ErrorHandler(rec, httptest.NewRequestWithContext(up, "GET", "/unknown", nil), tc.err)
			if w.explicit != tc.want || rec.clientGone != (tc.want == 0) {
				t.Fatalf("written=%d gone=%t", w.explicit, rec.clientGone)
			}
		})
	}
}

func TestFrontCanceledPollNo502(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	proxy := makeProxy("127.0.0.1:1").(*httputil.ReverseProxy)
	proxy.Transport = cancelTestTransport(func(r *http.Request) (*http.Response, error) {
		cancel()
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	w := &cancelTestWriter{ResponseRecorder: httptest.NewRecorder()}
	frontHandlerWithProxy(":test", proxy).ServeHTTP(w, httptest.NewRequestWithContext(ctx, "GET", "/private-test", nil))
	if w.explicit != 0 || w.Body.Len() != 0 {
		t.Fatalf("wrote %d on canceled client", w.explicit)
	}
}

func TestFrontRealFailureStill502(t *testing.T) {
	proxy := makeProxy("127.0.0.1:1").(*httputil.ReverseProxy)
	proxy.Transport = cancelTestTransport(func(r *http.Request) (*http.Response, error) { return nil, errors.New("upstream test refusal") })
	w := httptest.NewRecorder()
	frontHandlerWithProxy(":test", proxy).ServeHTTP(w, httptest.NewRequest("GET", "/unknown", nil))
	if w.Code != 502 {
		t.Fatalf("upstream failure = %d", w.Code)
	}
}

func TestFrontFlushBeforeEnd(t *testing.T) {
	done := make(chan struct{})
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "event1")
		w.(http.Flusher).Flush()
		select {
		case <-done:
		case <-r.Context().Done():
		case <-time.After(4 * time.Second):
		}
	}))
	defer up.Close()
	proxy := makeProxy(strings.TrimPrefix(up.URL, "http://")).(*httputil.ReverseProxy)
	proxy.Transport = &http.Transport{Proxy: nil, DisableKeepAlives: true}
	srv := httptest.NewServer(frontHandlerWithProxy(":test", proxy))
	defer srv.Close()
	defer close(done)
	c := &http.Client{Timeout: 1500 * time.Millisecond, Transport: &http.Transport{Proxy: nil}}
	resp, e := c.Get(srv.URL + "/test")
	if e != nil {
		t.Fatal(e)
	}
	defer resp.Body.Close()
	b := make([]byte, 6)
	if _, e = io.ReadFull(resp.Body, b); e != nil || string(b) != "event1" {
		t.Fatalf("missing event %q %v", b, e)
	}
}
