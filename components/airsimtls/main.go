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
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	// 通话控制 POST 的请求体只有几十字节；先完整读出再转发，才能在 App
	// 连接断开后仍把命令交给上游（上游 auth 窗口 ±30s，30s 足够）。
	controlBodyLimit      = 64 << 10
	controlCommandTimeout = 30 * time.Second

	lanIP     = "192.168.31.1"
	certFile  = "/etc/ssl/acme/airsim.example.com.fullchain.crt"
	keyFile   = "/etc/ssl/acme/airsim.example.com.key"
	pairAddr  = "192.168.31.1:8580"
	ctrlAddr  = "192.168.31.1:8581"
	audioAddr = "192.168.31.1:8582"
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
	return p
}

type statusRecorder struct {
	http.ResponseWriter
	code int
}

func (r *statusRecorder) WriteHeader(c int) { r.code = c; r.ResponseWriter.WriteHeader(c) }

// detachControlCommand 把通话控制 POST 从客户端连接上解绑：App 在 CallKit
// 拒接/挂断后往往还没收到响应就被 iOS 挂起，沿用客户端 context 会让反向代理
// 把已经到达设备的命令一起取消，模块继续振铃。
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

func httpServer(addr, target string, tlsCfg *tls.Config) *http.Server {
	inner := makeProxy(target)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := &statusRecorder{ResponseWriter: w, code: 200}
		control := r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/calls/")
		clientCtx := r.Context()
		if control {
			log.Printf("%s %s %s start remote=%s", addr, r.Method, r.URL.Path, r.RemoteAddr)
			detached, cancel, err := detachControlCommand(w, r)
			if err != nil {
				log.Printf("%s %s %s -> 400 (read body: %v) remote=%s", addr, r.Method, r.URL.Path, err, r.RemoteAddr)
				return
			}
			defer cancel()
			r = detached
		}
		inner.ServeHTTP(rec, r)
		if control && clientCtx.Err() != nil {
			log.Printf("%s %s %s -> %d (client-gone) remote=%s", addr, r.Method, r.URL.Path, rec.code, r.RemoteAddr)
			return
		}
		log.Printf("%s %s %s -> %d", addr, r.Method, r.URL.Path, rec.code)
	})
	srv := &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      120 * time.Second,
		IdleTimeout:       120 * time.Second,
		TLSConfig:         tlsCfg,
	}
	go func() {
		if err := srv.ListenAndServeTLS("", ""); err != nil && err != http.ErrServerClosed {
			log.Fatalf("%s: %v", addr, err)
		}
	}()
	time.Sleep(2 * time.Second)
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
			log.Printf("audio: tcp from %s", c.RemoteAddr())
			go func(c net.Conn) {
				defer c.Close()
				// 实时音频小帧不能被 Nagle 合并延迟。
				if tcp, ok := c.(*net.TCPConn); ok {
					_ = tcp.SetNoDelay(true)
				}
				tc := tls.Server(c, tlsCfg)
				tc.SetDeadline(time.Now().Add(15 * time.Second))
				if err := tc.Handshake(); err != nil {
					log.Printf("audio: TLS handshake failed from %s: %v", c.RemoteAddr(), err)
					return
				}
				log.Printf("audio: TLS ok from %s", c.RemoteAddr())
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
				log.Printf("audio: client %s closed", c.RemoteAddr())
			}(c)
		}
	}()
	log.Printf("airsim-tls: TLS audio %s -> %s", addr, audioAddr)
	return ln
}

func main() {
	if _, err := loadCert(); err != nil {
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
	audioLn := audioServer(":9545", audioCfg)

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	<-sig
	pairSrv.Close()
	ctrlSrv.Close()
	audioLn.Close()
}
