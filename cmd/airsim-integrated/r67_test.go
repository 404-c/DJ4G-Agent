package main

import (
	"context"
	"errors"
	"net"
	"net/http"
	"testing"
	"time"
)

func TestR67VoiceReadyOnlyAfterBind(t *testing.T) {
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()
	srv := &http.Server{Addr: occupied.Addr().String(), Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })}
	if err := serveVoice(srv, func() { t.Fatal("heartbeat started on failed bind") }); err == nil {
		t.Fatal("port already reserved")
	}
	occupied.Close()
	done := make(chan error, 1)
	first := make(chan error, 1)
	go func() {
		done <- serveVoice(srv, func() {
			// Dial synchronously at the callback, before Serve begins accepting.
			conn, e := net.DialTimeout("tcp", srv.Addr, time.Second)
			if e != nil {
				first <- e
				return
			}
			conn.Close()
			go func() {
				client := &http.Client{Timeout: time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
				resp, e := client.Get("http://" + srv.Addr + "/api/status")
				if e == nil {
					resp.Body.Close()
					if resp.StatusCode != 204 {
						e = errors.New("unexpected server")
					}
				}
				first <- e
			}()
		})
	}()
	defer srv.Close()
	select {
	case err := <-first:
		if err != nil {
			t.Fatal(err)
		}
	case err := <-done:
		t.Fatal(err)
	case <-time.After(3 * time.Second):
		t.Fatal("heartbeat never started")
	}
	srv.Close()
	if err := <-done; !errors.Is(err, http.ErrServerClosed) {
		t.Fatal(err)
	}
}
func TestR67FailedProbeReleasesWaiters(t *testing.T) {
	var p statusProbe[int]
	if _, ok := p.read(context.Background(), time.Second, func() int { panic("simulated") }); ok {
		t.Fatal("panic treated as success")
	}
	if result, ok := p.read(context.Background(), time.Second, func() int { return 1 }); !ok || result != 1 {
		t.Fatal("probe stuck")
	}
}
