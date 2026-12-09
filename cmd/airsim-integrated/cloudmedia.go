package main

// 设备侧云端媒体桥：
// App 在云端模式下会连 relay 的 /v1/calls/<uuid>/connect?role=iphone&token=...；
// 设备端必须以 role=agent 连同一个会话，relay 才会把 PCM 帧互转。
// 这里从转发层写出的凭据文件里拿到 uuid/secret，连上 relay，
// 再把二进制帧与本地 airsimd 的 PCM 端口（8582）对接。

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
)

// errCloudSession 标记云端媒体会话的终态错误（身份不匹配、来电前已挂断、
// 凭据过期等）：外层 loop 不应为这类错误重建会话。
var errCloudSession = errors.New("cloud session terminal")

type creds struct {
	CallUUID  string `json:"call_uuid"`
	CallID    string `json:"call_id"`
	Secret    string `json:"call_secret"`
	Direction string `json:"direction,omitempty"`
	ExpiresAt string `json:"expires_at"`
	UpdatedAt int64  `json:"updated_at"`
}

func runCloudMedia() {
	fs := flag.NewFlagSet("integrated", flag.ContinueOnError)
	credPath := fs.String("creds", "/run/airsim-cloud-media.json", "credentials file written by relay shim")
	base := fs.String("relay", deviceRelayWSBaseURL(), "relay base")
	pcmAddr := fs.String("pcm", lanIP+":8582", "local airsimd PCM endpoint")
	pcmSign := fs.Bool("pcm-sign", true, "use AIRSIMVWL1 signed handshake (gateway 8582")
	keyPath := fs.String("pcm-keys", "/opt/airsim/data/vowlan-clients.json", "pairing key store")
	logPath := fs.String("log", "/root/airsim-cloud-media.log", "log file")
	_ = fs.Parse(nil)

	lf, err := os.OpenFile(*logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		log.Fatalf("open log: %v", err)
	}
	defer lf.Close()
	logger := log.New(lf, "", log.LstdFlags)

	running := ""
	ended := map[string]bool{}
	for {
		// 100ms 轮询：凭据落盘后桥要尽快连 relay，原来 500ms 会让云端接通
		// 白等最多半秒。显式 sleep 不能省：无凭据/同一 uuid 已处理的 continue
		// 分支都不阻塞，缺了它主循环会 100% 占满一个核（路由器实测负载升高）。
		time.Sleep(100 * time.Millisecond)
		c, err := readCreds(*credPath)
		if err != nil || c.CallUUID == "" || c.Secret == "" {
			continue
		}
		if c.CallUUID == running || ended[c.CallUUID] {
			continue
		}
		if c.UpdatedAt > 0 && time.Now().Unix()-c.UpdatedAt > 180 {
			continue
		}
		running = c.CallUUID
		logger.Printf("session start call=%s uuid=%s", c.CallID, c.CallUUID)
		// 一次 relay 抖动/PCM 繁忙/WS 断开不应让本通永久无声：通话仍在且凭据
		// 未变时重建会话（最多 3 次，500ms→1s→2s 退避）；终态错误才标记 ended。
		backoff := 500 * time.Millisecond
		for attempt := 0; ; attempt++ {
			serr := runSession(c, *credPath, *base, *pcmAddr, *pcmSign, *keyPath, logger)
			if serr == nil {
				logger.Printf("session end call=%s", c.CallID)
				ended[c.CallUUID] = true
				break
			}
			logger.Printf("session error call=%s (attempt %d): %v", c.CallID, attempt+1, serr)
			terminal := errors.Is(serr, errCloudSession) || !callStillActive(c.CallID) || attempt >= 3
			cc, cerr := readCreds(*credPath)
			credsChanged := cerr != nil || cc.CallUUID != c.CallUUID
			if terminal || credsChanged {
				logger.Printf("session end call=%s err=%v", c.CallID, serr)
				ended[c.CallUUID] = true
				break
			}
			logger.Printf("session transient error, reconnect in %s: %v", backoff, serr)
			time.Sleep(backoff)
			if backoff < 2*time.Second {
				backoff *= 2
			}
		}
	}
}

// waitAnswered 轮询本地桥，直到这通 call_id 进入非响铃状态（已接听/已建立）。
func waitAnswered(callID string, logger *log.Logger) bool {
	if callID == "" {
		return true
	}
	deadline := time.Now().Add(90 * time.Second)
	missing := 0
	client := &http.Client{Timeout: 2 * time.Second}
	for time.Now().Before(deadline) {
		resp, err := client.Get("http://127.0.0.1:8575/api/calls/status")
		if err == nil {
			var st struct {
				Active *struct {
					ID    string `json:"id"`
					State string `json:"state"`
				} `json:"active"`
			}
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			resp.Body.Close()
			if json.Unmarshal(raw, &st) == nil && st.Active != nil && st.Active.ID == callID {
				missing = 0
				switch st.Active.State {
				case "incoming", "ringing", "dialing":
					// 还没接通
				default:
					logger.Printf("call answered state=%s", st.Active.State)
					return true
				}
			} else {
				missing++
				if missing > 20 {
					logger.Printf("call %s disappeared before answer", callID)
					return false
				}
			}
		}
		time.Sleep(120 * time.Millisecond)
	}
	logger.Printf("waitAnswered timeout call=%s", callID)
	return false
}

func readCreds(path string) (creds, error) {
	var c creds
	b, err := os.ReadFile(path)
	if err != nil {
		return c, err
	}
	err = json.Unmarshal(b, &c)
	return c, err
}

func runSession(c creds, credPath, base, pcmAddr string, pcmSign bool, keyPath string, logger *log.Logger) error {
	// 每通会话独立的首帧状态：downlinkStarted 是进程级变量，不复位的话第二通
	// 永远不会再发 pcm_first_frame。
	downlinkStarted.Store(false)
	if c.ExpiresAt != "" {
		if t, err := time.Parse(time.RFC3339Nano, c.ExpiresAt); err == nil && time.Now().After(t.Add(5*time.Second)) {
			return fmt.Errorf("%w: cloud media credentials expired", errCloudSession)
		}
	}
	u, err := url.Parse(strings.TrimRight(base, "/") + "/v1/calls/" + c.CallUUID + "/connect")
	if err != nil {
		return err
	}
	q := u.Query()
	q.Set("role", "agent")
	q.Set("token", c.Secret)
	u.RawQuery = q.Encode()

	dialer := websocket.Dialer{HandshakeTimeout: 10 * time.Second}
	ws, resp, err := dialer.Dial(u.String(), nil)
	if err != nil {
		code := 0
		if resp != nil {
			code = resp.StatusCode
		}
		return fmt.Errorf("ws dial %d: %w", code, err)
	}
	defer ws.Close()
	logger.Printf("ws connected %s", u.Redacted())
	// 媒体 WS 旧实现没有心跳/读写超时：NAT 超时或半开连接时看起来仍在通话，
	// 实际双向无声且不会恢复。这里加 ping + 读超时，写侧也带 deadline。
	ws.SetReadDeadline(time.Now().Add(60 * time.Second))
	ws.SetPongHandler(func(string) error {
		return ws.SetReadDeadline(time.Now().Add(60 * time.Second))
	})
	go func() {
		t := time.NewTicker(20 * time.Second)
		defer t.Stop()
		for range t.C {
			if err := ws.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second)); err != nil {
				return
			}
		}
	}()
	// 媒体 WS 一旦连上就开始读：来电接听/拒接/挂断可能发生在 PCM 建立之前，
	// 旧实现要等到 waitAnswered 之后才开始读，这期间的控制消息和远端挂断事件
	// 全部丢失。未接通时收到的二进制上行帧直接丢弃。
	errCh := make(chan error, 2)
	upCh := make(chan []byte, 4)
	var mediaLive atomic.Bool
	go func() {
		for {
			mt, data, e := ws.ReadMessage()
			if e != nil {
				errCh <- fmt.Errorf("ws read: %w", e)
				return
			}
			_ = ws.SetReadDeadline(time.Now().Add(60 * time.Second))
			if mt == websocket.TextMessage {
				// App 的接听/拒接/挂断是 WSS 文本控制消息，必须本地执行并回状态，
				// 否则 App 会一直停在「等待 Android」并超时。
				handleMediaControl(ws, data, logger)
				continue
			}
			if mt != websocket.BinaryMessage || len(data) == 0 || !mediaLive.Load() {
				continue
			}
			cp := make([]byte, len(data))
			copy(cp, data)
			for {
				select {
				case upCh <- cp:
					cp = nil
				default:
				}
				if cp == nil {
					break
				}
				// 队列满：丢最旧的一帧再塞新帧（实时优先）。
				select {
				case <-upCh:
				default:
				}
			}
		}
	}()

	// 严格身份绑定：云端会话只能桥接凭据里那条本地通话（凭据由 dial 命令
	// 的本地 call_id 或来电推送的本地 call_id 写入）。旧实现用"当前唯一 active
	// 通话"兜底猜映射，连续通话/快速重拨时会桥错 PCM（串音/隐私问题）。
	if id, dir := localActiveCall(); id != "" && id != c.CallID {
		if c.Direction != "" && dir != "" && c.Direction != dir {
			return fmt.Errorf("%w: direction mismatch relay=%s local=%s", errCloudSession, c.Direction, dir)
		}
		return fmt.Errorf("%w: relay call %s != local active %s (%s)", errCloudSession, c.CallID, id, dir)
	}

	// 通话切换后必须放弃旧会话：否则上一通的 uuid 会把桥卡住，新来电没人处理。
	go func() {
		for {
			time.Sleep(1 * time.Second)
			cc, err := readCreds(credPath)
			if err != nil || cc.CallUUID != c.CallUUID {
				logger.Printf("creds changed (%s -> %s), close session", c.CallUUID, cc.CallUUID)
				ws.Close()
				return
			}
		}
	}()

	if !bridgeShouldTakePCM(c.CallID, logger) {
		return nil
	}
	// 呼出：不等接听就开始送媒体——运营商提示音（关机/空号/通话中）在
	// 振铃阶段就存在，App 的云端会话支持接收并播放。里程碑等真正接通再发。
	outgoing := localCallOutgoing(c.CallID)
	if outgoing {
		logger.Printf("outgoing call: streaming early media before answer")
		go sendMilestonesWhenAnswered(c.CallID, ws, logger)
	} else {
		// 来电：必须等接听后才送媒体（否则会把主叫声音提前播给对方）。
		if !waitAnswered(c.CallID, logger) {
			// 接听前本通已结束（对方挂断/本地拒接）：主动发 remote_ended，
			// 否则 relay/App 只能等超时才收尾。
			wsText(ws, "remote_ended")
			return errors.New("call ended before answer")
		}
		logger.Printf("answer detected at %s", time.Now().Format("15:04:05.000"))
		// pcm_ready 要等 PCM 握手成功后再发（见下面 PCM 就绪处），否则 App
		// 会在媒体 peer 尚未建立时错过 milestone。
		for _, status := range []string{"answer_ok", "pcm_listening", "active"} {
			wsText(ws, status)
			logger.Printf("sent %s", status)
			time.Sleep(5 * time.Millisecond)
		}
		time.Sleep(100 * time.Millisecond)
	}
	// App 可能在这段时间里才完成 host/register，连 PCM 前再确认一次归属。
	if !bridgeShouldTakePCM(c.CallID, logger) {
		return nil
	}
	// 连 PCM 前再核对本地通话身份，防止等待期间本地切到别通电话后仍桥错音频。
	if id, _ := localActiveCall(); id != "" && id != c.CallID {
		return fmt.Errorf("%w: identity changed during setup: %s != %s", errCloudSession, c.CallID, id)
	}

	var pcm net.Conn
	var lastErr error
	for attempt := 0; attempt < 60; attempt++ {
		if pcmSign {
			pcm, lastErr = dialSignedPCM(pcmAddr, keyPath)
		} else {
			pcm, lastErr = dialPCM(pcmAddr)
		}
		if lastErr == nil {
			break
		}
		if attempt%10 == 0 {
			logger.Printf("pcm attempt %d: %v", attempt, lastErr)
		}
		time.Sleep(250 * time.Millisecond)
	}
	if pcm == nil {
		return fmt.Errorf("pcm unavailable: %v", lastErr)
	}
	defer pcm.Close()
	logger.Printf("pcm ready at %s", time.Now().Format("15:04:05.000"))
	// PCM 握手成功后才允许上行帧进队列，并补发 pcm_ready（旧代码在 PCM 建立
	// 之前就发 pcm_ready，App 可能在新 peer 上错过里程碑）。
	mediaLive.Store(true)
	wsText(ws, "pcm_ready")
	// 里程碑帧可能被 relay 丢掉，或 App 的 media peer 在帧发出后才建立
	// （来电接听时 PEER_CONNECTED/OWNER_CLAIMED 晚于首轮帧）。PCM 就绪后
	// 连续 3 秒每 250ms 重发整组里程碑（幂等），确保新 peer 一定拿到完整序列。
	if !outgoing {
		go func() {
			deadline := time.Now().Add(3 * time.Second)
			for time.Now().Before(deadline) {
				time.Sleep(250 * time.Millisecond)
				for _, m := range []string{"answer_ok", "pcm_listening", "active", "pcm_ready"} {
					wsText(ws, m)
					time.Sleep(20 * time.Millisecond)
				}
				if downlinkStarted.Load() {
					wsText(ws, "pcm_first_frame")
				}
			}
		}()
	}

	// 会话结束清掉自己的媒体凭据：否则旧 uuid 的文件可能在下一通电话被重新
	// 读入，把新通话映射到旧身份（P0 串音风险）。
	defer func() {
		cc, err := readCreds(credPath)
		if err == nil && cc.CallUUID == c.CallUUID {
			_ = os.Remove(credPath)
		}
	}()
	rec := newCloudRecorder()
	defer rec.finish(logger)

	go func() {
		ticks := 0
		for {
			time.Sleep(1 * time.Second)
			if !callStillActive(c.CallID) {
				logger.Printf("call ended locally, closing media session")
				// 旧实现直接断 WS，App 只能等超时；先发 remote_ended 让 App 立即收尾。
				wsText(ws, "remote_ended")
				ws.Close()
				pcm.Close()
				return
			}
			// 媒体归属只在会话开始判一次会让云端桥一直占着唯一 PCM 端点：
			// App 切到 VoWLAN/自动模式接管音频后这里必须让出端点。
			ticks++
			if ticks%5 == 0 && !bridgeShouldTakePCM(c.CallID, logger) {
				logger.Printf("media owner changed to app; yielding PCM and closing cloud media session")
				wsText(ws, "remote_ended")
				ws.Close()
				pcm.Close()
				return
			}
		}
	}()

	// 固定 20ms 节拍写上行：模组的语音 DSP 需要主机持续送帧才会打开下行。
	go func() {
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		silence := make([]byte, 320)
		// 云端模式下 App 在收到下行前不会发送上行帧，模组 DSP 会一直不打开。
		// 通话头 3 秒注入低电平正弦音，把语音通路唤醒。
		toneFrames := 0
		const toneLimit = 100 // 100 * 20ms = 2s
		for {
			select {
			case <-ticker.C:
				var frame []byte
				// 清空队列，只保留最新帧：队列为空才补静音。
			drain:
				for {
					select {
					case f := <-upCh:
						frame = f
					default:
						break drain
					}
				}
				if frame == nil {
					frame = silence
				}
				if toneFrames < toneLimit {
					if f, ok := <-upCh; ok {
						frame = f
					} else {
						frame = makeToneFrame(toneFrames, 2)
					}
					toneFrames++
				}
				rec.write("uplink", frame)
				if _, e := pcm.Write(frame); e != nil {
					errCh <- fmt.Errorf("pcm write: %w", e)
					return
				}
			}
		}
	}()

	// 本地下行 → relay：先攒 3 帧（60ms）再按 20ms 匀速发，吸收 USB/网关抖动。
	// 直接转发原始到达节奏时，个别窗口没帧会让 App 的抖动缓冲抽空（underruns）。
	downCh := make(chan []byte, 32)
	go func() {
		buf := make([]byte, 320)
		for {
			if _, e := ioReadFull(pcm, buf); e != nil {
				errCh <- fmt.Errorf("pcm read: %w", e)
				return
			}
			cp := make([]byte, len(buf))
			copy(cp, buf)
			rec.write("downlink", cp)
			for {
				select {
				case downCh <- cp:
					cp = nil
				default:
				}
				if cp == nil {
					break
				}
				// 队列满：丢最旧帧，保持实时性。
				select {
				case <-downCh:
				default:
				}
			}
		}
	}()
	go func() {
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		var last []byte
		started := false
		// 预缓冲 160ms（原 60ms）：云端路径上 App 的抖动缓冲靠这里喂帧，
		// 60ms 太浅，网络一抖就抽空，听感是周期性卡顿。语音多点延迟几乎无感，
		// 但能吃掉抖动。
		const prebuffer = 8
		// target 是稳态积压帧数。USB 音频时钟和系统 20ms ticker 不同源，
		// 不校正的话每隔几十秒必然欠载一次；这里用丢帧/重复帧做慢速纠偏。
		const target = 6
		for range ticker.C {
			if !started {
				if len(downCh) < prebuffer {
					continue
				}
				started = true
			}
			// 积压过多就丢最旧一帧追平，避免延迟越滚越大。
			if len(downCh) > target+3 {
				select {
				case <-downCh:
				default:
				}
			}
			var frame []byte
			select {
			case f := <-downCh:
				last = f
				frame = f
			default:
				// 缺帧：重复上一帧隐藏（比静音自然，避免咔哒声）。
				frame = last
			}
			if frame == nil {
				continue
			}
			if downlinkStarted.CompareAndSwap(false, true) {
				wsText(ws, "pcm_first_frame")
				logger.Printf("sent pcm_first_frame at %s", time.Now().Format("15:04:05.000"))
			}
			if e := wsBinary(ws, frame); e != nil {
				errCh <- fmt.Errorf("ws write: %w", e)
				return
			}
		}
	}()

	return <-errCh
}

// dialSignedPCM 走网关的 AIRSIMVWL1 鉴权：canonical 与签名算法与 airsimd 源码一致。
func dialSignedPCM(addr, keyPath string) (net.Conn, error) {
	raw, err := os.ReadFile(keyPath)
	if err != nil {
		return nil, err
	}
	var encoded []string
	if json.Unmarshal(raw, &encoded) != nil || len(encoded) == 0 {
		return nil, errors.New("no pairing keys")
	}
	emptyHash := sha256.Sum256(nil)
	var lastErr error
	for _, enc := range encoded {
		key, err := base64.RawURLEncoding.DecodeString(enc)
		if err != nil || len(key) != 32 {
			continue
		}
		nonce := fmt.Sprintf("%d%08x", time.Now().UnixNano(), os.Getpid())
		ts := strconv.FormatInt(time.Now().Unix(), 10)
		canonical := fmt.Sprintf("PCM\n/v1/pcm\n%x\n%s\n%s", emptyHash, ts, nonce)
		mac := hmac.New(sha256.New, key)
		mac.Write([]byte(canonical))
		sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))

		conn, err := net.DialTimeout("tcp", addr, 3*time.Second)
		if err != nil {
			return nil, err
		}
		_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
		// 网关按 (ts, nonce, sig) 解析：首行必须是 AIRSIMVWL1 <ts> <nonce> <sig>。
		if _, err := fmt.Fprintf(conn, "AIRSIMVWL1 %s %s %s\n", ts, nonce, sig); err != nil {
			conn.Close()
			lastErr = err
			continue
		}
		ack := make([]byte, len("AIRSIMREADY"))
		if _, err := ioReadFull(conn, ack); err != nil || string(ack) != "AIRSIMREADY" {
			conn.Close()
			lastErr = fmt.Errorf("signed handshake failed: %v", err)
			continue
		}
		_ = conn.SetDeadline(time.Time{})
		return conn, nil
	}
	if lastErr == nil {
		lastErr = errors.New("no usable pairing key")
	}
	return nil, lastErr
}

// dialPCM 连本地 PCM 口并完成握手；通话没进入音频阶段时会失败，由调用方重试。
func dialPCM(addr string) (net.Conn, error) {
	conn, err := net.DialTimeout("tcp", addr, 3*time.Second)
	if err != nil {
		return nil, err
	}
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second))
	if _, err := conn.Write([]byte("AIRSIMPCM1\n")); err != nil {
		conn.Close()
		return nil, err
	}
	ready := make([]byte, len("AIRSIMREADY"))
	if _, err := ioReadFull(conn, ready); err != nil || !bytes.HasPrefix(ready, []byte("AIRSIMREADY")) {
		conn.Close()
		return nil, fmt.Errorf("handshake failed: %v", err)
	}
	_ = conn.SetDeadline(time.Time{})
	return conn, nil
}

// callStillActive 判断这通电话是否还在进行。
func callStillActive(callID string) bool {
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get("http://127.0.0.1:8575/api/calls/status")
	if err != nil {
		return true // 查不到就先不动，避免误挂
	}
	defer resp.Body.Close()
	var st struct {
		Active *struct {
			ID string `json:"id"`
		} `json:"active"`
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if json.Unmarshal(raw, &st) != nil {
		return true
	}
	if st.Active == nil {
		return false
	}
	return st.Active.ID == callID
}

type cloudRecorder struct {
	base string
	up   *os.File
	down *os.File
}

func newCloudRecorder() *cloudRecorder {
	dir := "/opt/airsim/recordings"
	dayDir := filepath.Join(dir, time.Now().Format("2006-01-02"))
	_ = os.MkdirAll(dayDir, 0700)
	name := "cloud-call-" + time.Now().Format("150405")
	if l := callLabel(); l != "" {
		name += "-" + l
	}
	base := filepath.Join(dayDir, name)
	up, err1 := os.OpenFile(base+".uplink.raw", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	down, err2 := os.OpenFile(base+".downlink.raw", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err1 != nil || err2 != nil {
		if up != nil {
			up.Close()
		}
		if down != nil {
			down.Close()
		}
		return nil
	}
	return &cloudRecorder{base: base, up: up, down: down}
}

func (r *cloudRecorder) write(direction string, p []byte) {
	if r == nil {
		return
	}
	if direction == "uplink" {
		_, _ = r.up.Write(p)
	} else {
		_, _ = r.down.Write(p)
	}
}

// finish 把两路 raw 交错成 8kHz 立体声 WAV（左上行、右下行）。
func (r *cloudRecorder) finish(logger *log.Logger) {
	if r == nil {
		return
	}
	_ = r.up.Close()
	_ = r.down.Close()
	up, e1 := os.Open(r.base + ".uplink.raw")
	down, e2 := os.Open(r.base + ".downlink.raw")
	if e1 != nil || e2 != nil {
		return
	}
	defer up.Close()
	defer down.Close()
	upInfo, _ := up.Stat()
	downInfo, _ := down.Stat()
	frames := upInfo.Size() / 2
	if downInfo.Size()/2 > frames {
		frames = downInfo.Size() / 2
	}
	out, err := os.OpenFile(r.base+".wav", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return
	}
	defer out.Close()
	dataSize := uint32(frames * 4)
	header := make([]byte, 44)
	copy(header[0:4], "RIFF")
	binary.LittleEndian.PutUint32(header[4:8], 36+dataSize)
	copy(header[8:12], "WAVE")
	copy(header[12:16], "fmt ")
	binary.LittleEndian.PutUint32(header[16:20], 16)
	binary.LittleEndian.PutUint16(header[20:22], 1)
	binary.LittleEndian.PutUint16(header[22:24], 2)
	binary.LittleEndian.PutUint32(header[24:28], 8000)
	binary.LittleEndian.PutUint32(header[28:32], 32000)
	binary.LittleEndian.PutUint16(header[32:34], 4)
	binary.LittleEndian.PutUint16(header[34:36], 16)
	copy(header[36:40], "data")
	binary.LittleEndian.PutUint32(header[40:44], dataSize)
	if _, err := out.Write(header); err != nil {
		return
	}
	bufU := make([]byte, 2)
	bufD := make([]byte, 2)
	frame := make([]byte, 4)
	for i := int64(0); i < frames; i++ {
		if _, err := io.ReadFull(up, bufU); err != nil {
			bufU[0], bufU[1] = 0, 0
		}
		if _, err := io.ReadFull(down, bufD); err != nil {
			bufD[0], bufD[1] = 0, 0
		}
		frame[0], frame[1], frame[2], frame[3] = bufU[0], bufU[1], bufD[0], bufD[1]
		if _, err := out.Write(frame); err != nil {
			return
		}
	}
	// 与本地代理录音保持一致：同一通电话再导出本机/远端两个分轨。
	writeMonoFromRaw(r.base+"-remote.wav", r.base+".downlink.raw")
	writeMonoFromRawGain(r.base+"-local.wav", r.base+".uplink.raw", uplinkGain)
	_ = os.Remove(r.base + ".uplink.raw")
	_ = os.Remove(r.base + ".downlink.raw")
	logger.Printf("recording saved %s.wav (%d frames)", r.base, frames)
}

// handleMediaControl 执行 App 经媒体通道下发的控制动作，并回状态给 App。
func handleMediaControl(ws *websocket.Conn, data []byte, logger *log.Logger) {
	var ctl struct {
		Action   string `json:"action"`
		CallID   string `json:"call_id"`
		CallUUID string `json:"call_uuid"`
	}
	if json.Unmarshal(data, &ctl) != nil || ctl.Action == "" {
		return
	}
	path, okStatus := "", ""
	switch ctl.Action {
	case "answer":
		path, okStatus = "/api/calls/answer", "answer_ok"
	case "reject":
		path, okStatus = "/api/calls/reject", "rejected"
	case "end", "hangup":
		path, okStatus = "/api/calls/hangup", "ended"
	default:
		return
	}
	callID := ctl.CallID
	if callID == "" {
		callID = cmActiveCallID()
	}
	failed := false
	if callID == "" {
		// relay 会重复投递未 complete 的旧控制命令；没有目标通话时发 ATA/ATH
		// 可能作用到下一通电话，必须直接失败。
		logger.Printf("media control %s skipped: no active call", ctl.Action)
		failed = true
	} else {
		body := fmt.Sprintf(`{"call_id":%q}`, callID)
		req, err := http.NewRequest(http.MethodPost, "http://127.0.0.1:8575"+path, strings.NewReader(body))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
			// 标记来源：媒体通道的接听同样属于云端，避免 voice 把媒体归属记成 VoWLAN。
			req.Header.Set("X-AirSIM-Command-Source", "cloud")
			resp, e := (&http.Client{Timeout: 12 * time.Second}).Do(req)
			if e != nil {
				logger.Printf("media control %s error: %v", ctl.Action, e)
				failed = true
			} else {
				out, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
				resp.Body.Close()
				logger.Printf("media control %s -> %d %s", ctl.Action, resp.StatusCode, cmTruncate(string(out), 160))
				var result map[string]any
				_ = json.Unmarshal(out, &result)
				if resp.StatusCode >= 400 || result == nil {
					failed = true
				} else if e, _ := result["error"].(string); e != "" {
					// 本地 API 用 200+error 表示失败，不能当成功回 answer_ok/ended。
					failed = true
				}
				if ctl.Action == "answer" && !failed {
					if ok, _ := result["answered"].(bool); !ok {
						if idem, _ := result["already_active"].(bool); !idem {
							failed = true
						}
					}
				}
			}
		} else {
			logger.Printf("media control %s build: %v", ctl.Action, err)
			failed = true
		}
	}
	status := okStatus
	if failed {
		status = "action_error"
	}
	if status != "" {
		wsText(ws, status)
	}
	// App 每次重建媒体 peer（OWNER_CLAIMED）后，之前发过的里程碑帧对它都丢了。
	// 只有接听真正成功时才补发整组里程碑，失败时让 App 看到 action_error。
	if ctl.Action == "answer" && !failed {
		for _, s := range []string{"pcm_listening", "active", "pcm_ready"} {
			wsText(ws, s)
			time.Sleep(20 * time.Millisecond)
		}
		if downlinkStarted.Load() {
			wsText(ws, "pcm_first_frame")
		}
	}
}

func ioReadFull(conn net.Conn, buf []byte) (int, error) {
	n := 0
	for n < len(buf) {
		m, err := conn.Read(buf[n:])
		if err != nil {
			return n, err
		}
		n += m
	}
	return n, nil
}

// makeToneFrame 生成 20ms、8kHz 的 440Hz 低电平正弦帧。
func makeToneFrame(index, amplitude int) []byte {
	frame := make([]byte, 320)
	const rate = 8000
	for i := 0; i < 160; i++ {
		n := index*160 + i
		v := int(math.Sin(2*math.Pi*440*float64(n)/rate) * float64(amplitude))
		frame[i*2] = byte(v & 0xff)
		frame[i*2+1] = byte((v >> 8) & 0xff)
	}
	return frame
}

func cmActiveCallID() string {
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get("http://127.0.0.1:8575/api/calls/status")
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	var st struct {
		Active *struct {
			ID string `json:"id"`
		} `json:"active"`
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if json.Unmarshal(raw, &st) != nil || st.Active == nil {
		return ""
	}
	return st.Active.ID
}

func cmTruncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// bridgeShouldTakePCM 依据原版媒体归属协议判断云端桥该不该接管 PCM：
// 1) iPhone 通过 /api/calls/audio/host/register enabled=true 声明自己接管（VoWLAN）；
// 2) 接听来自局域网网关而不是 relay 命令。
// 任一成立就让路，避免和 App 抢唯一的 PCM 端点。
func bridgeShouldTakePCM(callID string, logger *log.Logger) bool {
	// 首选：直接问 mu300voice 这通电话的媒体归属（唯一裁决者，按 call_id）。
	if owner, reason, ok := queryMediaOwner(callID); ok {
		if owner == "app" {
			logger.Printf("media owner=app (%s); bridge yields PCM", reason)
			return false
		}
		logger.Printf("media owner=cloud (%s); bridge takes PCM", reason)
		return true
	}
	// 回退：mu300voice 未提供接口时按旧的文件信号判断。
	// host 标志带时效：App 异常退出可能留下旧标志，超过 2 分钟视为失效。
	if fi, err := os.Stat("/run/airsim-audio-host"); err == nil && time.Since(fi.ModTime()) < 2*time.Minute {
		logger.Printf("iPhone registered as audio host; bridge yields PCM")
		return false
	}
	// 接听来源同样带时效：否则上一通 VoWLAN 留下的信号会让后面的云端通话
	// 一直让出音频管道（表现为云端“模块未确认接听”、没有声音）。
	if fi, err := os.Stat("/run/airsim-answer-source"); err == nil && time.Since(fi.ModTime()) < 5*time.Minute {
		if src, err := os.ReadFile("/run/airsim-answer-source"); err == nil && strings.TrimSpace(string(src)) == "vowlan" {
			logger.Printf("answered via VoWLAN; bridge yields PCM")
			return false
		}
	}
	return true
}

// gorilla/websocket 不允许并发写；answer_ok / pcm_first_frame / PCM 帧 / 状态
// 来自不同协程，必须串行化，否则会 panic: concurrent write to websocket connection。
var wsWriteMu sync.Mutex

// downlinkStarted 标记是否已经送出过首个下行帧（重发里程碑时用）。
var downlinkStarted atomic.Bool

func wsText(ws *websocket.Conn, status string) {
	wsWriteMu.Lock()
	defer wsWriteMu.Unlock()
	_ = ws.SetWriteDeadline(time.Now().Add(5 * time.Second))
	_ = ws.WriteMessage(websocket.TextMessage, []byte(`{"status":"`+status+`"}`))
}

func wsBinary(ws *websocket.Conn, buf []byte) error {
	wsWriteMu.Lock()
	defer wsWriteMu.Unlock()
	_ = ws.SetWriteDeadline(time.Now().Add(5 * time.Second))
	return ws.WriteMessage(websocket.BinaryMessage, buf)
}

// queryMediaOwner 询问本地 mu300voice：这通电话的 PCM 归谁。
func queryMediaOwner(callID string) (string, string, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		"http://127.0.0.1:8575/api/calls/media-owner?call_id="+url.QueryEscape(callID), nil)
	if err != nil {
		return "", "", false
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", "", false
	}
	defer resp.Body.Close()
	var out struct {
		Owner  string `json:"owner"`
		Reason string `json:"reason"`
	}
	if json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&out) != nil || out.Owner == "" {
		return "", "", false
	}
	return out.Owner, out.Reason, true
}

// localCallOutgoing 查询本地通话方向（呼出=true）。
func localCallOutgoing(callID string) bool {
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get("http://127.0.0.1:8575/api/calls/status")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var st struct {
		Active *struct {
			ID        string `json:"id"`
			Direction string `json:"direction"`
		} `json:"active"`
	}
	if json.Unmarshal(raw, &st) != nil || st.Active == nil || st.Active.ID != callID {
		return false
	}
	return st.Active.Direction == "outgoing"
}

// sendMilestonesWhenAnswered 呼出：等接通后再下发里程碑（媒体从拨号就开始送）。
func sendMilestonesWhenAnswered(callID string, ws *websocket.Conn, logger *log.Logger) {
	if !waitAnswered(callID, logger) {
		return
	}
	for _, m := range []string{"answer_ok", "pcm_listening", "active", "pcm_ready"} {
		wsText(ws, m)
		logger.Printf("sent %s", m)
		time.Sleep(20 * time.Millisecond)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(250 * time.Millisecond)
		for _, m := range []string{"answer_ok", "pcm_listening", "active", "pcm_ready"} {
			wsText(ws, m)
			time.Sleep(20 * time.Millisecond)
		}
		if downlinkStarted.Load() {
			wsText(ws, "pcm_first_frame")
		}
	}
}

// localActiveCall 返回当前本地通话的 id 与方向。
func localActiveCall() (string, string) {
	client := &http.Client{Timeout: 2 * time.Second}
	resp, err := client.Get("http://127.0.0.1:8575/api/calls/status")
	if err != nil {
		return "", ""
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var st struct {
		Active *struct {
			ID        string `json:"id"`
			Direction string `json:"direction"`
			State     string `json:"state"`
		} `json:"active"`
	}
	if json.Unmarshal(raw, &st) != nil || st.Active == nil {
		return "", ""
	}
	return st.Active.ID, st.Active.Direction
}
