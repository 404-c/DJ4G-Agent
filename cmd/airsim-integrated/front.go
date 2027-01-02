// airsimtls terminates TLS for the AirSIM public-domain pairing flow.
//
// Ports: 9543 pairing HTTPS, 9544 control HTTPS, 9545 audio TLS stream.
// Every proxied request/dial originates from the LAN address, so the daemon's
// private-network pairing guard stays satisfied without being weakened.
package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var (
	// 监听地址跟随自动探测到的局域网 IPv4（见 lan.go）。
	pairAddr  = lanIP + ":8580"
	ctrlAddr  = lanIP + ":8581"
	audioAddr = lanIP + ":8582"
)

const (
	// 通话控制 POST 的请求体只有几十字节；先完整读出再转发，才能在 App
	// 连接断开后仍把命令交给上游（上游 auth 窗口 ±30s，30s 足够）。
	controlBodyLimit      = 64 << 10
	controlCommandTimeout = 30 * time.Second
)

var (
	certMu    sync.Mutex
	certCache *tls.Certificate
	certMod   time.Time
)

func loadCert() (*tls.Certificate, error) {
	certMu.Lock()
	defer certMu.Unlock()
	st, err := os.Stat(certFile)
	if err != nil {
		return nil, err
	}
	if certCache != nil && st.ModTime().Equal(certMod) {
		return certCache, nil
	}
	c, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return nil, err
	}
	certCache = &c
	certMod = st.ModTime()
	log.Printf("airsim-tls: certificate loaded (%s)", st.ModTime().Format(time.RFC3339))
	return certCache, nil
}

func lanDialer() *net.Dialer {
	return &net.Dialer{
		Timeout:   10 * time.Second,
		LocalAddr: &net.TCPAddr{IP: net.ParseIP(lanIP)},
		KeepAlive: 30 * time.Second,
	}
}

func makeProxy(target string) http.Handler {
	u, _ := url.Parse("http://" + target)
	p := httputil.NewSingleHostReverseProxy(u)
	p.Transport = &http.Transport{
		DialContext:           lanDialer().DialContext,
		MaxIdleConns:          32,
		IdleConnTimeout:       120 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
		ExpectContinueTimeout: 2 * time.Second,
	}
	p.FlushInterval = -1
	p.ErrorLog = log.New(os.Stderr, "proxy: ", log.LstdFlags)
	p.ErrorHandler = func(w http.ResponseWriter, r *http.Request, err error) {
		// A canceled upstream request alone is not evidence the client left.
		// Check both ends. Detached call commands retain their own lifetime.
		if rec, ok := w.(*statusRecorder); ok && rec.client != nil &&
			rec.client.Err() == context.Canceled && r.Context().Err() == context.Canceled &&
			errors.Is(err, context.Canceled) {
			rec.clientGone = true
			return
		}
		p.ErrorLog.Printf("http: proxy error: %v", err)
		w.WriteHeader(http.StatusBadGateway)
	}
	return p
}

type statusRecorder struct {
	http.ResponseWriter
	code       int
	client     context.Context
	clientGone bool
}

func (r *statusRecorder) WriteHeader(c int) { r.code = c; r.ResponseWriter.WriteHeader(c) }

// Let ResponseController flush streamed events and upgrade supported connections.
func (r *statusRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// handshakeQuietLog 过滤公网扫描器常见的 "TLS handshake error"，
// 避免日志被无关连接刷屏（真实客户端仍会记录非握手类错误）。
type handshakeQuietLog struct{}

func (handshakeQuietLog) Write(b []byte) (int, error) {
	if strings.Contains(string(b), "TLS handshake error") {
		return len(b), nil
	}
	return os.Stderr.Write(b)
}

// detachControlCommand 把通话控制 POST 从客户端连接上解绑。
//
// 背景：App 在 CallKit 里拒接/挂断后只有很短的执行时间，蜂窝下请求到达设备
// 时 App 往往已经被 iOS 挂起、连接在拿到响应前就断了。若沿用客户端请求的
// context 转发，反向代理会把这条已经到达的命令一起取消（日志表现为
// "-> 502 (xxxµs) + proxy error: context canceled"），模块继续振铃，用户
// 看到的就是"挂断没反应"。
//
// 请求体很小，先完整读出，再用 WithoutCancel（+30s 上限）转发：只要请求
// 到了设备，命令就一定执行完，与 App 是否还连着无关。
func detachControlCommand(w http.ResponseWriter, r *http.Request) (*http.Request, context.CancelFunc, error) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, controlBodyLimit))
	if err != nil {
		return nil, nil, err
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), controlCommandTimeout)
	detached := r.Clone(ctx)
	detached.Body = io.NopCloser(bytes.NewReader(body))
	detached.ContentLength = int64(len(body))
	detached.TransferEncoding = nil
	return detached, cancel, nil
}

// frontHandler 是公网 TLS 入口的 HTTP 处理器（单独拆出来便于测试）。
func frontHandler(addr, target string) http.Handler {
	return frontHandlerWithProxy(addr, makeProxy(target))
}

// frontHandlerWithProxy 允许测试注入自定义代理（生产用 makeProxy）。
func frontHandlerWithProxy(addr string, inner http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &statusRecorder{ResponseWriter: w, code: 200, client: r.Context()}
		start := time.Now()
		// 通话控制类 POST 记录"到达+完成"两条日志：App 侧偶发"拒绝超时"但
		// 完全没有入站日志时，用它区分是请求没到设备还是卡在网关/代理里。
		control := r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/calls/")
		clientCtx := r.Context()
		if control {
			log.Printf("control %s start", debugRoute(r.URL.Path))
			detached, cancel, err := detachControlCommand(w, r)
			if err != nil {
				log.Print("control rejected: invalid body")
				return
			}
			defer cancel()
			r = detached
		}
		inner.ServeHTTP(rec, r)
		if rec.clientGone {
			log.Printf("request %s canceled by client (%s)", debugRoute(r.URL.Path), time.Since(start))
			return
		}
		if control {
			// clientCtx 是原始请求的 context：非空说明 App 已在命令完成前断开
			// （多半是 iOS 挂起了进程），但命令仍按已到达处理并执行完。
			note := ""
			if clientCtx.Err() != nil {
				note = " client-gone"
			}
			log.Printf("control %s -> %d (%s)%s", debugRoute(r.URL.Path), rec.code, time.Since(start), note)
			return
		}
		// 只在出错或慢请求时打日志：App 会高频轮询，成功请求全记会刷爆 logread。
		if rec.code >= 400 || time.Since(start) > 2*time.Second {
			log.Printf("request %s -> %d (%s)", debugRoute(r.URL.Path), rec.code, time.Since(start))
		}
	})
}

func httpServer(addr, target string, tlsCfg *tls.Config) *http.Server {
	handler := frontHandler(addr, target)
	srv := &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      120 * time.Second,
		IdleTimeout:       60 * time.Second,
		TLSConfig:         tlsCfg,
		ErrorLog:          log.New(handshakeQuietLog{}, "", 0),
		// 蜂窝↔Wi-Fi 切换、NAT 超时后，HTTP/2 会把新的控制 POST 复用到已经
		// 失效的多路连接上：App 侧表现为"请求超时"，设备端连 start 日志都没有。
		// 禁用 h2 让每个请求各走独立连接（长轮询不再占住控制请求），
		// 与 App 的 URLSession 自动降级 HTTP/1.1 兼容。
		TLSNextProto: make(map[string]func(*http.Server, *tls.Conn, http.Handler)),
	}
	go func() {
		if err := srv.ListenAndServeTLS("", ""); err != nil && err != http.ErrServerClosed {
			log.Fatalf("%s: %v", addr, err)
		}
	}()
	log.Printf("airsim-tls: HTTPS %s -> %s", addr, target)
	return srv
}

func audioServer(addr string, tlsCfg *tls.Config) net.Listener {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		log.Fatalf("audio listen %s: %v", addr, err)
	}
	var n atomic.Int64
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			n.Add(1)
			log.Print("audio: incoming TCP")
			go func(c net.Conn) {
				defer c.Close()
				// 实时音频小帧不能被 Nagle 合并延迟。
				if tcp, ok := c.(*net.TCPConn); ok {
					_ = tcp.SetNoDelay(true)
				}
				tc := tls.Server(c, tlsCfg)
				tc.SetDeadline(time.Now().Add(15 * time.Second))
				if err := tc.Handshake(); err != nil {
					log.Print("audio: TLS handshake failed")
					return
				}
				log.Print("audio: TLS ok")
				tc.SetDeadline(time.Time{})
				up, err := lanDialer().Dial("tcp", audioAddr)
				if err != nil {
					log.Printf("audio dial: %v", err)
					return
				}
				defer up.Close()
				if tcp, ok := up.(*net.TCPConn); ok {
					_ = tcp.SetNoDelay(true)
				}
				var wg sync.WaitGroup
				wg.Add(2)
				go func() {
					defer wg.Done()
					io.Copy(up, tc)
					if u, ok := up.(*net.TCPConn); ok {
						u.CloseWrite()
					}
				}()
				go func() {
					defer wg.Done()
					io.Copy(tc, up)
					if u, ok := up.(*net.TCPConn); ok {
						u.CloseWrite()
					}
				}()
				wg.Wait()
				log.Print("audio: client closed")
			}(c)
		}
	}()
	log.Printf("airsim-tls: TLS audio %s -> %s", addr, audioAddr)
	return ln
}

func runFront() {
	if _, err := loadCert(); err != nil {
		// 软件包安装后可能还没有证书（只做局域网）。AIRSIM_TLS_OPTIONAL=1 时
		// 跳过 TLS 前端而不是崩溃，用户配好证书后重启即可启用公网直连。
		if envOr("AIRSIM_TLS_OPTIONAL", "") == "1" {
			log.Printf("airsim-tls: certificate unavailable (%v); TLS listeners disabled", err)
			return
		}
		log.Fatalf("certificate: %v", err)
	}
	httpCfg := &tls.Config{
		MinVersion: tls.VersionTLS12,
		NextProtos: []string{"h2", "http/1.1"},
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			return loadCert()
		},
	}
	audioCfg := &tls.Config{
		MinVersion: tls.VersionTLS12,
		GetCertificate: func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
			return loadCert()
		},
	}
	pairSrv := httpServer(":9543", pairAddr, httpCfg)
	ctrlSrv := httpServer(":9544", ctrlAddr, httpCfg)
	// 控制端口保持 keep-alive：App 在 CallKit 拒接/挂断后只有很短的执行时间，
	// 关闭 keep-alive 会让每条控制请求多一次 TLS 握手（蜂窝下约 200-300ms），
	// 请求常常在握手完成前就被 iOS 挂起，设备端连 start 日志都没有。
	// 网络切换后残留的失效连接由 frontHandler 兜底：只要请求到达设备，即使
	// App 随即断开（client-gone），拒接/挂断也会照常执行完。
	audioLn := audioServer(":9545", audioCfg)

	// 集成版不在这里阻塞/收信号：主进程负责生命周期，服务随进程退出。
	_ = pairSrv
	_ = ctrlSrv
	_ = audioLn
}
