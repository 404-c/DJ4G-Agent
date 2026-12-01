package gatewayd

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestWaitServiceVersion(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"version":"0.1.2-r9","running":true}`))
	}))
	defer srv.Close()
	old := serviceStatusURL
	serviceStatusURL = srv.URL
	defer func() { serviceStatusURL = old }()
	if err := waitServiceVersion(context.Background(), "0.1.2-r9", 2*time.Second); err != nil {
		t.Fatal(err)
	}
	if err := waitServiceVersion(context.Background(), "0.1.2-r99", 800*time.Millisecond); err == nil {
		t.Fatal("wrong version accepted")
	}
}
