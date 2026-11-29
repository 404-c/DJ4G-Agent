// airsim-recorder taps the existing AirSIM PCM proxy without changing the modem route.
// Uplink and downlink are captured independently and mixed into a stereo WAV on stop.
package main

import (
	"bufio"
	"encoding/binary"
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

const (
	// uplinkGain 补偿 App 上行音量偏低（实测约 -29dB），让录音里自己的声音可听。
	uplinkGain = 6

	pcmListen  = "192.168.31.1:8582"
	pcmTarget  = "192.168.31.1:8682"
	ctrlListen = "127.0.0.1:8593"
	recordDir  = "/opt/airsim/recordings"
	hello      = "AIRSIMPCM1\n"
	ready      = "AIRSIMREADY"
)

type session struct {
	base   string
	connID uint64
	up     *os.File
	down   *os.File
}

type recorder struct {
	mu       sync.Mutex
	active   *session
	nextID   uint64
	pcmID    uint64
	lastPath string
}

// callLabel 从本机电话状态取“呼入/呼出 + 号码”，用于录音文件命名。
func callLabel() string {
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get("http://127.0.0.1:8575/api/calls/status")
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	var st struct {
		Active *struct {
			Direction string `json:"direction"`
			Number    string `json:"number"`
		} `json:"active"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 8192)).Decode(&st) != nil || st.Active == nil {
		return ""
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
		return dir
	}
	return dir + "-" + num.String()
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
	day := time.Now().Format("2006-01-02")
	dayDir := filepath.Join(recordDir, day)
	if err := os.MkdirAll(dayDir, 0700); err != nil {
		return err
	}
	label := callLabel()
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
	r.active = &session{base: base, connID: r.pcmID, up: up, down: down}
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
	_ = s.up.Close()
	_ = s.down.Close()
	r.mu.Unlock()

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
	r.mu.Lock()
	r.lastPath = path
	r.mu.Unlock()
	log.Printf("recording stopped path=%s", path)
	return path, nil
}

func (r *recorder) write(direction string, p []byte) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.active == nil || len(p) == 0 {
		return
	}
	if direction == "uplink" {
		_, _ = r.active.up.Write(p)
	} else {
		_, _ = r.active.down.Write(p)
	}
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

// uplinkAutoGain 按上行峰值归一化到约 -4dBFS，最多放大约 40 倍（+32dB）。
func uplinkAutoGain(rawPath string) int {
	raw, err := os.ReadFile(rawPath)
	if err != nil || len(raw) < 2 {
		return 1
	}
	peak := 0
	for i := 0; i+1 < len(raw); i += 2 {
		v := int(int16(uint16(raw[i]) | uint16(raw[i+1])<<8))
		if v < 0 {
			v = -v
		}
		if v > peak {
			peak = v
		}
	}
	if peak < 200 {
		return 1
	}
	gain := 20000 / peak
	if gain < 1 {
		gain = 1
	}
	if gain > 40 {
		gain = 40
	}
	return gain
}

func mixWAV(base string) (string, error) {
	upGain := uplinkAutoGain(base + ".uplink.raw")
	up, err := os.Open(base + ".uplink.raw")
	if err != nil {
		return "", err
	}
	defer up.Close()
	down, err := os.Open(base + ".downlink.raw")
	if err != nil {
		return "", err
	}
	defer down.Close()
	upInfo, err := up.Stat()
	if err != nil {
		return "", err
	}
	downInfo, err := down.Stat()
	if err != nil {
		return "", err
	}
	if upInfo.Size() == 0 && downInfo.Size() == 0 {
		// 整段没有任何音频（未接通/空会话）：不生成 44 字节的空 WAV。
		_ = os.Remove(base + ".uplink.raw")
		_ = os.Remove(base + ".downlink.raw")
		return "", nil
	}
	frames := max(upInfo.Size(), downInfo.Size()) / 2
	if frames > int64(^uint32(0)-36)/4 {
		return "", errors.New("recording exceeds WAV size limit")
	}
	path := base + ".wav"
	tmp := path + ".tmp"
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return "", err
	}
	ok := false
	defer func() {
		_ = out.Close()
		if !ok {
			_ = os.Remove(tmp)
		}
	}()
	dataSize := uint32(frames * 2)
	header := make([]byte, 44)
	copy(header[0:4], "RIFF")
	binary.LittleEndian.PutUint32(header[4:8], 36+dataSize)
	copy(header[8:12], "WAVE")
	copy(header[12:16], "fmt ")
	binary.LittleEndian.PutUint32(header[16:20], 16)
	binary.LittleEndian.PutUint16(header[20:22], 1)
	binary.LittleEndian.PutUint16(header[22:24], 1)
	binary.LittleEndian.PutUint32(header[24:28], 8000)
	binary.LittleEndian.PutUint32(header[28:32], 16000)
	binary.LittleEndian.PutUint16(header[32:34], 2)
	binary.LittleEndian.PutUint16(header[34:36], 16)
	copy(header[36:40], "data")
	binary.LittleEndian.PutUint32(header[40:44], dataSize)
	if _, err = out.Write(header); err != nil {
		return "", err
	}
	writer := bufio.NewWriterSize(out, 64*1024)
	upReader := bufio.NewReaderSize(up, 64*1024)
	downReader := bufio.NewReaderSize(down, 64*1024)
	upSample := make([]byte, 2)
	downSample := make([]byte, 2)
	frame := make([]byte, 2)
	for i := int64(0); i < frames; i++ {
		_, upErr := io.ReadFull(upReader, upSample)
		_, downErr := io.ReadFull(downReader, downSample)
		if upErr != nil {
			upSample[0], upSample[1] = 0, 0
		}
		if downErr != nil {
			downSample[0], downSample[1] = 0, 0
		}
		// 单声道混音：两方向相加并限幅，只有一方说话时音量不衰减。
		upVal := int(int16(uint16(upSample[0])|uint16(upSample[1])<<8)) * uplinkGain
		downVal := int(int16(uint16(downSample[0]) | uint16(downSample[1])<<8))
		sum := upVal + downVal
		if sum > 32767 {
			sum = 32767
		} else if sum < -32768 {
			sum = -32768
		}
		mixed := int16(sum)
		frame[0] = byte(uint16(mixed) & 0xff)
		frame[1] = byte(uint16(mixed) >> 8)
		if _, err = writer.Write(frame); err != nil {
			return "", err
		}
	}
	if err = writer.Flush(); err != nil {
		return "", err
	}
	if err = out.Sync(); err != nil {
		return "", err
	}
	if err = out.Close(); err != nil {
		return "", err
	}
	if err = os.Rename(tmp, path); err != nil {
		return "", err
	}
	ok = true
	// 同一通电话额外保存两段单声道：对方（下行）和自己的声音（上行）。
	writeMonoFromRaw(strings.TrimSuffix(path, ".wav")+"-remote.wav", base+".downlink.raw")
	writeMonoFromRawGain(strings.TrimSuffix(path, ".wav")+"-local.wav", base+".uplink.raw", upGain)
	return path, nil
}

// writeMonoFromRaw 把原始 16-bit/8kHz 单声道数据包成 WAV。
func writeMonoFromRaw(path, rawPath string) {
	writeMonoFromRawGain(path, rawPath, 1)
}

// writeMonoFromRawGain 按增益放大 16-bit 单声道原始数据后包成 WAV。
func writeMonoFromRawGain(path, rawPath string, gain int) {
	raw, err := os.ReadFile(rawPath)
	if err != nil {
		return
	}
	// 没有音频数据（未接通/无会话）时不生成 44 字节的空 WAV，
	// 避免录音目录堆满无效文件。
	if len(raw) == 0 {
		_ = os.Remove(rawPath)
		return
	}
	if gain > 1 {
		for i := 0; i+1 < len(raw); i += 2 {
			v := int(int16(uint16(raw[i]) | uint16(raw[i+1])<<8))
			v *= gain
			if v > 32767 {
				v = 32767
			} else if v < -32768 {
				v = -32768
			}
			raw[i] = byte(uint16(v) & 0xff)
			raw[i+1] = byte(uint16(v) >> 8)
		}
	}
	wav := make([]byte, 44, 44+len(raw))
	copy(wav[0:4], "RIFF")
	binary.LittleEndian.PutUint32(wav[4:8], uint32(36+len(raw)))
	copy(wav[8:12], "WAVE")
	copy(wav[12:16], "fmt ")
	binary.LittleEndian.PutUint32(wav[16:20], 16)
	binary.LittleEndian.PutUint16(wav[20:22], 1)
	binary.LittleEndian.PutUint16(wav[22:24], 1)
	binary.LittleEndian.PutUint32(wav[24:28], 8000)
	binary.LittleEndian.PutUint32(wav[28:32], 16000)
	binary.LittleEndian.PutUint16(wav[32:34], 2)
	binary.LittleEndian.PutUint16(wav[34:36], 16)
	copy(wav[36:40], "data")
	binary.LittleEndian.PutUint32(wav[40:44], uint32(len(raw)))
	wav = append(wav, raw...)
	_ = os.WriteFile(path, wav, 0600)
}

func runRecorder() {
	// 集成版共用全局 logger，不再设置进程级前缀（否则会污染其它组件日志）。
	if err := os.MkdirAll(recordDir, 0700); err != nil {
		log.Fatal(err)
	}
	r := &recorder{}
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
