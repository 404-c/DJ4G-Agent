package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"testing"
	"time"
)

// testFront 用普通反向代理替换生产里的 makeProxy：生产代理会把上游拨号源
// 地址固定成 192.168.31.1（仅路由器上有该地址），测试环境无法绑定。
func testFront(t *testing.T, upstreamURL string) *httptest.Server {
	t.Helper()
	u, err := url.Parse(upstreamURL)
	if err != nil {
		t.Fatal(err)
	}
	return httptest.NewServer(frontHandlerWithProxy(":test", httputil.NewSingleHostReverseProxy(u)))
}

// 回归：App 在 CallKit 拒接/挂断后会被 iOS 立刻挂起，蜂窝下请求已经到达
// 设备，但连接在拿到响应前就断了。此时命令必须照常执行完，不能被反向代理
// 跟着客户端一起取消（现场日志：-> 502 (846µs) + proxy error: context canceled，
// 模块继续振铃 70 秒）。
func TestFrontCompletesControlCommandAfterClientAbort(t *testing.T) {
	type result struct {
		body string
		err  error
	}
	got := make(chan result, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		select {
		case <-time.After(400 * time.Millisecond):
		case <-r.Context().Done():
			got <- result{string(body), r.Context().Err()}
			return
		}
		got <- result{string(body), nil}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"rejected":true}`)
	}))
	defer upstream.Close()

	front := testFront(t, upstream.URL)
	defer front.Close()

	ctx, cancel := context.WithCancel(context.Background())
	body := `{"call_id":"mu300-at3-test-1"}`
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, front.URL+"/api/calls/reject", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	go func() {
		time.Sleep(100 * time.Millisecond)
		cancel() // 模拟 iOS 挂起 App：客户端连接被掐断
	}()
	if _, err := http.DefaultClient.Do(req); err == nil {
		t.Fatal("client request should have been aborted")
	} else if !strings.Contains(err.Error(), "context canceled") {
		t.Fatalf("unexpected client error: %v", err)
	}

	select {
	case r := <-got:
		if r.err != nil {
			t.Fatalf("upstream command was canceled with the client: %v", r.err)
		}
		if r.body != body {
			t.Fatalf("upstream body = %q, want %q", r.body, body)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("upstream never finished")
	}
}

// 普通请求（非通话控制）仍应随客户端取消，不能被无差别解绑。
func TestFrontKeepsClientCancellationForNonControlRequests(t *testing.T) {
	got := make(chan error, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(400 * time.Millisecond):
			got <- nil
		case <-r.Context().Done():
			got <- r.Context().Err()
		}
	}))
	defer upstream.Close()

	front := testFront(t, upstream.URL)
	defer front.Close()

	ctx, cancel := context.WithCancel(context.Background())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, front.URL+"/api/sms", nil)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(100 * time.Millisecond)
		cancel()
	}()
	_, _ = http.DefaultClient.Do(req)

	select {
	case err := <-got:
		if err == nil {
			t.Fatal("non-control request should have been canceled with the client")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("upstream never finished")
	}
}
