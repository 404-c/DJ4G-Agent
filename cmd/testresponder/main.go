// testresponder 是单机通话质量测试用的“自动应答器”：
//
//  1. 轮询本地语音 API，等一通来电（不用 AirSIM App 接听）；
//  2. 自动接听；
//  3. 用设备上已配对的 VOWLAN 密钥做 AIRSIMVWL1 签名，连 8582 PCM 代理；
//  4. 把 8 kHz/mono/s16le 的 WAV 当作“AirSIM 上行麦克风音频”播给来电方；
//  5. 同时把来电方的下行音频录成 WAV；
//  6. 播完挂断。
//
// 这样只有一部手机也能测：用手机拨模块号码，听自己听到的测试音，事后用下行录音 + 原始
// 测试音做 PESQ 对比。
//
// 用法（设备上）：
//
//	testresponder -wav /tmp/test-8k.wav -out /tmp/downlink.wav
package main

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"flag"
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

type callInfo struct {
	ID        string `json:"id"`
	Number    string `json:"number"`
	State     string `json:"state"`
	Direction string `json:"direction"`
}

type statusPayload struct {
	Active  *callInfo  `json:"active"`
	History []callInfo `json:"history"`
	Calls   []callInfo `json:"calls"`
}

func main() {
	wavPath := flag.String("wav", "", "上行测试音频（8 kHz / mono / 16-bit WAV）")
	outPath := flag.String("out", "/tmp/testresponder-downlink.wav", "下行录音输出")
	dial := flag.String("dial", "", "去电号码（不填则等来电，仅测试单机时用）")
	api := flag.String("api", "http://127.0.0.1:8575", "本地语音 API")
	agentAPI := flag.String("agent-api", "http://127.0.0.1:8576", "本地 Android 侧 agent API（audio/host/*）")
	mimicApp := flag.Bool("mimic-app", true, "像 App 一样先注册音频宿主/预热（唤醒模组侧语音路由）")
	pcmAddr := flag.String("pcm", "192.168.31.1:8582", "PCM 代理地址（8582）")
	dataDir := flag.String("data", "/opt/airsim/data", "数据目录（读 vowlan-clients.json）")
	autoAnswer := flag.Bool("answer", true, "自动接听")
	autoHangup := flag.Bool("hangup", true, "播完自动挂断")
	tail := flag.Duration("tail", 2*time.Second, "播完后保持时长")
	answerDelay := flag.Duration("delay", 1500*time.Millisecond, "接听后等媒体建立的时间")
	flag.Parse()

	if *wavPath == "" {
		log.Fatal("需要 -wav 指定 8k mono s16le 测试音频")
	}
	up, rate, err := readWAV(*wavPath)
	if err != nil {
		log.Fatalf("读测试音频失败: %v", err)
	}
	if rate != 8000 {
		log.Fatalf("测试音频必须是 8000 Hz，当前 %d Hz（可用 afconvert/ffmpeg 转换）", rate)
	}
	log.Printf("测试音频 %s：%d 字节（%.1f 秒）", *wavPath, len(up), float64(len(up)/2)/8000)

	keys := loadKeys(*dataDir)
	if len(keys) == 0 {
		log.Fatalf("在 %s 下没找到 vowlan-clients.json 配对密钥", *dataDir)
	}

	var c callInfo
	if *dial != "" {
		log.Printf("去电 %s，等待对方接听…", *dial)
		if err := postJSON(*api+"/api/calls/dial", map[string]string{"number": *dial}); err != nil {
			log.Fatalf("拨号失败: %v", err)
		}
		c = waitActive(*api)
	} else {
		c = waitIncoming(*api)
		log.Printf("来电：id=%s number=%s state=%s", c.ID, c.Number, c.State)
		if *autoAnswer {
			if err := postJSON(*api+"/api/calls/answer", map[string]string{"call_id": c.ID}); err != nil {
				log.Fatalf("接听失败: %v", err)
			}
			log.Printf("已接听，等待媒体建立…")
		}
	}
	log.Printf("通话已接通：id=%s number=%s state=%s", c.ID, c.Number, c.State)
	if *mimicApp {
		// App 接通后会先注册音频宿主并等 Android 侧语音路由就绪，再开 PCM。
		// 不注册/路由没就绪就注入，模组上行可能是半配置状态（听感是杂音）。
		_ = postJSON(*api+"/api/calls/audio/host/register", map[string]any{"enabled": true})
		deadline := time.Now().Add(20 * time.Second)
		for {
			err := postJSON(*agentAPI+"/api/calls/audio/host/register", map[string]any{"enabled": true})
			if err == nil {
				log.Printf("Android 侧语音路由已启用")
				break
			}
			if time.Now().After(deadline) {
				log.Printf("等 Android 侧 host/register 超时（继续）: %v", err)
				break
			}
			time.Sleep(time.Second)
		}
		for {
			ready, err := waitRouteReady(*agentAPI)
			if err == nil && ready {
				log.Printf("语音路由已就绪")
				break
			}
			if time.Now().After(deadline) {
				log.Printf("等语音路由就绪超时（继续）: %v", err)
				break
			}
			time.Sleep(time.Second)
		}
		time.Sleep(800 * time.Millisecond)
	}
	time.Sleep(*answerDelay)

	conn, err := dialPCM(*pcmAddr, keys)
	if err != nil {
		log.Fatalf("PCM 连接失败: %v", err)
	}
	defer conn.Close()
	log.Printf("PCM 已建立（%s），开始播测试音频", *pcmAddr)

	down := make([]byte, 0, 8000*2*60)
	var mu sync.Mutex
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		buf := make([]byte, 4096)
		for {
			n, err := conn.Read(buf)
			if n > 0 {
				mu.Lock()
				down = append(down, buf[:n]...)
				mu.Unlock()
			}
			if err != nil {
				return
			}
		}
	}()

	// 20ms 一帧 = 160 samples = 320 字节，按实时节奏写。
	frame := 320
	start := time.Now()
	for off := 0; off < len(up); off += frame {
		end := off + frame
		if end > len(up) {
			end = len(up)
		}
		if _, err := conn.Write(up[off:end]); err != nil {
			log.Printf("上行写入结束: %v", err)
			break
		}
		expected := time.Duration((end/2)/8) * time.Millisecond // samples/8 = ms
		if d := expected - time.Since(start); d > 0 {
			time.Sleep(d)
		}
	}
	log.Printf("测试音频播放完毕，保持 %s", *tail)
	time.Sleep(*tail)

	if *autoHangup {
		_ = postJSON(*api+"/api/calls/hangup", map[string]string{"call_id": c.ID})
		log.Printf("已挂断")
	}
	conn.Close()
	select {
	case <-readDone:
	case <-time.After(2 * time.Second):
	}

	mu.Lock()
	data := append([]byte(nil), down...)
	mu.Unlock()
	if err := writeWAV(*outPath, data); err != nil {
		log.Fatalf("写下行录音失败: %v", err)
	}
	log.Printf("下行录音已保存：%s（%d 字节）", *outPath, len(data))
}

// waitRouteReady 读 agent 的 audio/host/config，看 route_ready 是否就绪。
func waitRouteReady(agentAPI string) (bool, error) {
	resp, err := (&http.Client{Timeout: 3 * time.Second}).Get(agentAPI + "/api/calls/audio/host/config")
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	var cfg struct {
		RouteReady bool `json:"route_ready"`
	}
	_ = json.NewDecoder(resp.Body).Decode(&cfg)
	return cfg.RouteReady, nil
}

// waitActive 轮询到通话进入 active（对方接听）。
func waitActive(api string) callInfo {
	client := &http.Client{Timeout: 3 * time.Second}
	deadline := time.Now().Add(90 * time.Second)
	for time.Now().Before(deadline) {
		var st statusPayload
		resp, err := client.Get(api + "/api/calls/status")
		if err == nil {
			_ = json.NewDecoder(resp.Body).Decode(&st)
			resp.Body.Close()
		}
		if st.Active == nil {
			if len(st.History) > 0 && st.History[0].State == "ended" {
				log.Fatalf("对方未接听/已挂断")
			}
		} else if st.Active.State == "active" {
			return *st.Active
		}
		time.Sleep(400 * time.Millisecond)
	}
	log.Fatalf("等待接听超时")
	return callInfo{}
}

func waitIncoming(api string) callInfo {
	client := &http.Client{Timeout: 3 * time.Second}
	for {
		var st statusPayload
		resp, err := client.Get(api + "/api/calls/status")
		if err == nil {
			_ = json.NewDecoder(resp.Body).Decode(&st)
			resp.Body.Close()
		}
		if st.Active != nil {
			switch st.Active.State {
			case "incoming", "ringing", "waiting":
				return *st.Active
			}
		}
		time.Sleep(400 * time.Millisecond)
	}
}

func postJSON(url string, v any) error {
	body, _ := json.Marshal(v)
	resp, err := (&http.Client{Timeout: 15 * time.Second}).Post(url, "application/json", bytes.NewReader(body))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
	if resp.StatusCode != 200 {
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, string(b))
	}
	return nil
}

// dialPCM 走 recorder 代理（8582 → gateway 8682）：VWL1 签名 → AIRSIMREADY 握手。
func dialPCM(addr string, keys [][]byte) (net.Conn, error) {
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		return nil, err
	}
	ts := fmt.Sprintf("%d", time.Now().Unix())
	nonce := randomNonce()
	emptyHash := sha256.Sum256(nil)
	canonical := fmt.Sprintf("PCM\n/v1/pcm\n%x\n%s\n%s", emptyHash, ts, nonce)
	var sig string
	for _, k := range keys {
		m := hmac.New(sha256.New, k)
		m.Write([]byte(canonical))
		sig = base64.RawURLEncoding.EncodeToString(m.Sum(nil))
	}
	if _, err := fmt.Fprintf(conn, "AIRSIMVWL1 %s %s %s\n", ts, nonce, sig); err != nil {
		conn.Close()
		return nil, err
	}
	conn.SetReadDeadline(time.Now().Add(20 * time.Second))
	ack := make([]byte, len("AIRSIMREADY"))
	if _, err := io.ReadFull(conn, ack); err != nil {
		conn.Close()
		return nil, fmt.Errorf("等待 AIRSIMREADY 失败: %w", err)
	}
	if string(ack) != "AIRSIMREADY" {
		conn.Close()
		return nil, fmt.Errorf("后端未就绪: %q", string(ack))
	}
	if _, err := conn.Write(ack); err != nil {
		conn.Close()
		return nil, err
	}
	conn.SetReadDeadline(time.Time{})
	return conn, nil
}

func randomNonce() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

func loadKeys(dir string) [][]byte {
	raw, err := os.ReadFile(filepath.Join(dir, "vowlan-clients.json"))
	if err != nil {
		return nil
	}
	var encoded []string
	if json.Unmarshal(raw, &encoded) != nil {
		return nil
	}
	var keys [][]byte
	for _, e := range encoded {
		if k, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(e)); err == nil && len(k) == 32 {
			keys = append(keys, k)
		}
	}
	return keys
}

// readWAV 支持 PCM16 mono 的 RIFF WAV。
func readWAV(path string) ([]byte, int, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, 0, err
	}
	if len(raw) < 44 || string(raw[0:4]) != "RIFF" || string(raw[8:12]) != "WAVE" {
		return nil, 0, fmt.Errorf("不是 WAV 文件")
	}
	pos := 12
	rate := 0
	channels := 0
	bits := 0
	for pos+8 <= len(raw) {
		id := string(raw[pos : pos+4])
		size := int(binary.LittleEndian.Uint32(raw[pos+4 : pos+8]))
		body := raw[pos+8:]
		if size > len(body) {
			size = len(body)
		}
		switch id {
		case "fmt ":
			format := int(binary.LittleEndian.Uint16(body[0:2]))
			channels = int(binary.LittleEndian.Uint16(body[2:4]))
			rate = int(binary.LittleEndian.Uint32(body[4:8]))
			bits = int(binary.LittleEndian.Uint16(body[14:16]))
			if format != 1 || channels != 1 || bits != 16 {
				return nil, 0, fmt.Errorf("只支持 PCM16 单声道（当前 format=%d ch=%d bits=%d）", format, channels, bits)
			}
		case "data":
			return body[:size], rate, nil
		}
		pos += 8 + size
		if size%2 == 1 {
			pos++
		}
	}
	return nil, 0, fmt.Errorf("WAV 里没有 data 块")
}

func writeWAV(path string, pcm []byte) error {
	var b bytes.Buffer
	b.WriteString("RIFF")
	binary.Write(&b, binary.LittleEndian, uint32(36+len(pcm)))
	b.WriteString("WAVEfmt ")
	binary.Write(&b, binary.LittleEndian, uint32(16))
	binary.Write(&b, binary.LittleEndian, uint16(1))
	binary.Write(&b, binary.LittleEndian, uint16(1))
	binary.Write(&b, binary.LittleEndian, uint32(8000))
	binary.Write(&b, binary.LittleEndian, uint32(16000))
	binary.Write(&b, binary.LittleEndian, uint16(2))
	binary.Write(&b, binary.LittleEndian, uint16(16))
	b.WriteString("data")
	binary.Write(&b, binary.LittleEndian, uint32(len(pcm)))
	b.Write(pcm)
	return os.WriteFile(path, b.Bytes(), 0644)
}
