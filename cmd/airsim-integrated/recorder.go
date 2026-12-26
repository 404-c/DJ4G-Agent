// airsim-recorder taps the existing AirSIM PCM proxy without changing the modem route.
// Uplink and downlink are captured independently and exported as a mono mix and two separate tracks on stop.
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

var (
	pcmListen = lanIP + ":8582"
	pcmTarget = lanIP + ":8682"
)

const (
	ctrlListen = "127.0.0.1:8593"
	recordDir  = "/opt/airsim/recordings"
	hello      = "AIRSIMPCM1\n"
	ready      = "AIRSIMREADY"
)

type session struct {
	managed bool
	callID  string
	base    string
	connID  uint64
	up      *os.File
	down    *os.File
}

type recorder struct {
	web      webRecording
	mu       sync.Mutex
	active   *session
	nextID   uint64
	pcmID    uint64
	lastPath string
}

// Link only a single live call. Never infer an identity from a phone number.
func callIdentity() (string, string) {
	client := &http.Client{Timeout: 2 * time.Second}
	req, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1:8575/api/calls/status", nil)
	req.Header.Set("X-AirSIM-UI", "live")
	resp, err := client.Do(req)
	if err != nil {
		return "", ""
	}
	defer resp.Body.Close()
	var st struct {
		Active    *callRecord  `json:"active"`
		Calls     []callRecord `json:"calls"`
		LastError string       `json:"last_poll_error"`
	}
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 256*1024)).Decode(&st) != nil || st.Active == nil || st.LastError != "" || len(st.Calls) != 1 || st.Calls[0].ID != st.Active.ID {
		return "", ""
	}
	dir := "out"
	if strings.EqualFold(st.Active.Direction, "incoming") || strings.EqualFold(st.Active.Direction, "in") {
		dir = "in"
	}
	var num strings.Builder
	for _, c := range st.Active.Number {
		if c >= '0' && c <= '9' {
			num.WriteRune(c)
		}
	}
	if num.Len() == 0 {
		return dir, st.Active.ID
	}
	return dir + "-" + num.String(), st.Active.ID
}

func (r *recorder) start() error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.active != nil {
		return nil
	}
	if err := os.MkdirAll(recordDir, 0700); err != nil {
		return err
	}
	if !spaceForRecording(recordDir) {
		return errors.New("recording reserve reached")
	}
	day := time.Now().Format("2006-01-02")
	dayDir := filepath.Join(recordDir, day)
	if err := os.MkdirAll(dayDir, 0700); err != nil {
		return err
	}
	label, id := callIdentity()
	name := "call-" + time.Now().Format("150405")
	if label != "" {
		name += "-" + label
	}
	base := filepath.Join(dayDir, name)
	up, err := os.OpenFile(base+".uplink.raw", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	down, err := os.OpenFile(base+".downlink.raw", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		up.Close()
		os.Remove(base + ".uplink.raw")
		return err
	}
	recordersInUse.Add(1)
	r.active = &session{managed: true, callID: id, base: base, connID: r.pcmID, up: up, down: down}
	r.web.start(r.active)
	log.Printf("recording started conn=%d", r.pcmID)
	return nil
}

func (r *recorder) stop() (string, error) {
	r.mu.Lock()
	s := r.active
	if s == nil {
		path := r.lastPath
		r.mu.Unlock()
		return path, nil
	}
	r.active = nil
	if s.managed {
		defer recordersInUse.Add(-1)
	}
	webErr := r.web.stop()
	upErr, downErr := s.up.Close(), s.down.Close()
	r.mu.Unlock()
	if webErr != nil || upErr != nil || downErr != nil {
		return "", errors.New("recording write or close failed, raw tracks preserved")
	}

	path, err := mixWAV(s.base)
	if err != nil {
		return "", err
	}
	_ = os.Remove(s.base + ".uplink.raw")
	_ = os.Remove(s.base + ".downlink.raw")
	if path == "" {
		log.Printf("recording skipped (no audio)")
		return "", nil
	}
	markRecording(path)
	recordingArchive.Load().attach(s.callID, path)
	r.mu.Lock()
	r.lastPath = path
	r.mu.Unlock()
	log.Print("recording stopped")
	return path, nil
}

func (r *recorder) write(direction string, p []byte) {
	r.web.enqueue("", direction == "uplink", p)
}

func (r *recorder) openPCM() uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.nextID++
	r.pcmID = r.nextID
	return r.nextID
}

func (r *recorder) closePCM(id uint64) {
	// PCM 客户端断开不等于通话结束：预热探针、媒体重建都会短暂断开。
	// 录音只由守护按通话状态 /start、/stop 控制，这里仅清理连接计数，
	// 否则 21 秒的通话会被截成几秒。
	r.mu.Lock()
	if r.pcmID == id {
		r.pcmID = 0
	}
	r.mu.Unlock()
}

func (r *recorder) status() (bool, bool, string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.active != nil, r.pcmID != 0, r.lastPath
}

type recordingWriter struct {
	dst       net.Conn
	direction string
	recorder  *recorder
}

func (w recordingWriter) Write(p []byte) (int, error) {
	n, err := w.dst.Write(p)
	if n > 0 {
		w.recorder.write(w.direction, p[:n])
	}
	return n, err
}

func proxyStream(dst net.Conn, src io.Reader, r *recorder, direction string, skipReady bool) {
	if skipReady {
		prefix := make([]byte, len(ready))
		if _, err := io.ReadFull(src, prefix); err != nil {
			return
		}
		if _, err := dst.Write(prefix); err != nil {
			return
		}
	}
	_, _ = io.Copy(recordingWriter{dst: dst, direction: direction, recorder: r}, src)
	_ = dst.Close()
}

// proxyPacedDownlink 把网关下行按 20ms 匀速转发给 App：
// 先攒 3 帧（60ms）吸收 USB/网关抖动，窗口缺帧时重复上一帧隐藏。
// VoWLAN / 自建 TLS 直连都走这条代理，效果和云端媒体桥一致。
func proxyPacedDownlink(dst net.Conn, src io.Reader, r *recorder) {
	// 直接透传下行帧：网关的音频流本身就是 20ms 实时节奏，
	// 再叠加一层 ticker 会「队列空时重复上一帧、队列满时丢帧」，
	// 听感就是杂音/卡顿。App 端有自己的抖动缓冲。
	prefix := make([]byte, len(ready))
	if _, err := io.ReadFull(src, prefix); err != nil {
		return
	}
	if _, err := dst.Write(prefix); err != nil {
		return
	}
	buf := make([]byte, 320)
	for {
		if _, err := io.ReadFull(src, buf); err != nil {
			return
		}
		frame := make([]byte, len(buf))
		copy(frame, buf)
		r.write("downlink", frame)
		if _, err := dst.Write(frame); err != nil {
			return
		}
	}
}

func handlePCM(client net.Conn, r *recorder) {
	id := r.openPCM()
	defer r.closePCM(id)
	defer client.Close()
	backend, err := net.DialTimeout("tcp", pcmTarget, 5*time.Second)
	if err != nil {
		log.Printf("PCM backend dial failed: %v", err)
		return
	}
	defer backend.Close()
	// 实时音频帧必须立即发出，关掉 Nagle。
	if tcp, ok := client.(*net.TCPConn); ok {
		_ = tcp.SetNoDelay(true)
	}
	if tcp, ok := backend.(*net.TCPConn); ok {
		_ = tcp.SetNoDelay(true)
	}
	_ = client.SetReadDeadline(time.Now().Add(12 * time.Second))
	// 兼容两种握手：局域网旧协议 AIRSIMPCM1，以及带签名的 AIRSIMVWL1 <ts> <nonce> <sig>。
	// 只按行读取并原样转发，由后端（airsimd）负责验证签名。
	br := bufio.NewReader(client)
	line, err := br.ReadString('\n')
	if err != nil {
		return
	}
	if _, err = backend.Write([]byte(line)); err != nil {
		return
	}
	_ = client.SetReadDeadline(time.Time{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		proxyStream(backend, br, r, "uplink", false)
	}()
	go func() {
		defer wg.Done()
		proxyPacedDownlink(client, backend, r)
	}()
	wg.Wait()
}

func recJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}

func serveControl(r *recorder) error {
	mux := http.NewServeMux()
	mux.HandleFunc("/start", func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost {
			recJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
			return
		}
		if err := r.start(); err != nil {
			recJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
			return
		}
		recJSON(w, http.StatusOK, map[string]any{"recording": true, "path": nil})
	})
	mux.HandleFunc("/stop", func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost {
			recJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "POST required"})
			return
		}
		path, err := r.stop()
		if err != nil {
			recJSON(w, http.StatusInternalServerError, map[string]any{"recording": false, "error": err.Error()})
			return
		}
		if path == "" {
			recJSON(w, http.StatusOK, map[string]any{"recording": false, "path": nil})
			return
		}
		recJSON(w, http.StatusOK, map[string]any{"recording": false, "path": path})
	})
	mux.HandleFunc("/status", func(w http.ResponseWriter, req *http.Request) {
		active, pcm, path := r.status()
		recJSON(w, http.StatusOK, map[string]any{"recording": active, "pcm_active": pcm, "path": path})
	})
	server := &http.Server{Addr: ctrlListen, Handler: mux, ReadHeaderTimeout: 5 * time.Second}
	return server.ListenAndServe()
}

func runRecorder(r *recorder) {
	// 集成版共用全局 logger，不再设置进程级前缀（否则会污染其它组件日志）。
	if err := os.MkdirAll(recordDir, 0700); err != nil {
		log.Fatal(err)
	}
	go func() {
		if err := serveControl(r); err != nil {
			log.Fatal(err)
		}
	}()
	listener, err := net.Listen("tcp", pcmListen)
	if err != nil {
		log.Fatal(err)
	}
	log.Printf("PCM proxy %s -> %s; recordings in %s", pcmListen, pcmTarget, recordDir)
	for {
		conn, err := listener.Accept()
		if err != nil {
			log.Fatal(fmt.Errorf("PCM accept: %w", err))
		}
		go handlePCM(conn, r)
	}
}
