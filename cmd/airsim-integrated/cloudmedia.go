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
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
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

	"airsim.local/dj4g/internal/audio"
	"github.com/gorilla/websocket"
)

// errCloudSession 标记云端媒体会话的终态错误（身份不匹配、来电前已挂断、
// 凭据过期等）：外层 loop 不应为这类错误重建会话。
var errCloudSession = errors.New("cloud session terminal")

var mediaCredsMu sync.Mutex

type creds struct {
	Origin     string `json:"origin,omitempty"`
	PeerID     string `json:"peer_call_id"`
	Generation uint64 `json:"generation"`
	CallUUID   string `json:"call_uuid"`
	CallID     string `json:"call_id"`
	Secret     string `json:"call_secret"`
	Direction  string `json:"direction,omitempty"`
	ExpiresAt  string `json:"expires_at"`
	UpdatedAt  int64  `json:"updated_at"`
}

func runCloudMedia() {
	fs := flag.NewFlagSet("integrated", flag.ContinueOnError)
	credPath := fs.String("creds", "/run/airsim-cloud-media.json", "credentials file written by relay shim")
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
		base := deviceRelayWSBaseURL()
		if !strings.HasPrefix(base, "wss://") || c.Origin != base || relayLocalModeBlocked() {
			continue
		}
		running = c.CallUUID
		logger.Print("media session start")
		// 一次 relay 抖动/PCM 繁忙/WS 断开不应让本通永久无声：通话仍在且凭据
		// 未变时重建会话（最多 3 次，500ms→1s→2s 退避）；终态错误才标记 ended。
		var hints atomic.Int32
		backoff := 500 * time.Millisecond
		for attempt := 0; ; attempt++ {
			if base != deviceRelayWSBaseURL() {
				break
			}
			serr := runSession(c, *credPath, base, *pcmAddr, *pcmSign, *keyPath, logger, &hints)
			if serr == nil {
				logger.Print("media session end")
				ended[c.CallUUID] = true
				break
			}
			logger.Printf("media session error attempt=%d", attempt+1)
			terminal := errors.Is(serr, errCloudSession) || !callStillActive(c.CallID) || attempt >= 3
			cc, cerr := readCreds(*credPath)
			credsChanged := cerr != nil || !c.sameMedia(cc)
			if terminal || credsChanged {
				logger.Print("media session ended")
				ended[c.CallUUID] = true
				break
			}
			logger.Printf("session transient error, reconnect in %s", backoff)
			time.Sleep(backoff)
			if backoff < 2*time.Second {
				backoff *= 2
			}
		}
		// Retire only this call, never a newer handoff.
		mediaCredsMu.Lock()
		if current, e := readCreds(*credPath); e == nil && current == c {
			_ = os.Remove(*credPath)
		}
		mediaCredsMu.Unlock()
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

func runSession(c creds, credPath, base, pcmAddr string, pcmSign bool, keyPath string, logger *log.Logger, hints *atomic.Int32) error {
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
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ws.SetReadLimit(64 << 10)
	logger.Print("media ws connected")
	// 媒体 WS 旧实现没有心跳/读写超时：NAT 超时或半开连接时看起来仍在通话，
	// 实际双向无声且不会恢复。这里加 ping + 读超时，写侧也带 deadline。
	ws.SetReadDeadline(time.Now().Add(60 * time.Second))
	ws.SetPongHandler(func(string) error {
		return ws.SetReadDeadline(time.Now().Add(60 * time.Second))
	})
	go func() {
		t := time.NewTicker(20 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			if err := ws.WriteControl(websocket.PingMessage, nil, time.Now().Add(5*time.Second)); err != nil {
				return
			}
		}
	}()
	// 媒体 WS 一旦连上就开始读：来电接听/拒接/挂断可能发生在 PCM 建立之前，
	// 旧实现要等到 waitAnswered 之后才开始读，这期间的控制消息和远端挂断事件
	// 全部丢失。未接通时收到的二进制上行帧直接丢弃。
	errCh := make(chan error, 6)
	up, down := newCloudFrames(), newCloudFrames()
	var mediaLive atomic.Bool
	var network audio.CloudProgress
	network.Hints.Store(hints.Load())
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
				handleMediaControl(ws, data, c, logger)
				continue
			}
			if mt != websocket.BinaryMessage || len(data) == 0 || !mediaLive.Load() {
				continue
			}
			network.Add(up.pushAt(data, time.Now()))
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
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
			cc, err := readCreds(credPath)
			if err != nil || !c.sameMedia(cc) {
				logger.Print("credentials changed, close session")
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
		select {
		case err := <-errCh:
			return err
		default:
		}
		if attempt > 0 && !callStillActive(c.CallID) {
			return errCloudSession
		}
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
	network.Start()
	defer network.Stop()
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

	// Keep same-call credentials until the reconnect loop has finished.
	rec := newCloudRecorder(c.CallID)
	defer rec.finish(logger)

	var recovery sync.WaitGroup
	var delivered atomic.Int64
	defer func() {
		cancel()
		recovery.Wait()
		if a := recordingArchive.Load(); a != nil && (delivered.Load() > 0 || up.dropped.Load()+down.dropped.Load() > 0) {
			a.saveQuality(c.CallID, audio.QualityReport{RecoveryHints: delivered.Load(), CloudDrops: int64(up.dropped.Load() + down.dropped.Load())})
		}
	}()
	recovery.Go(func() {
		ticks := 0
		stall := cloudStall{budget: hints}
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
			keep, active := cloudCallState(ctx, c.CallID)
			frames := network.Frames.Load()
			if stall.due(time.Now(), frames, active && c.ownsMedia(ctx, credPath)) {
				if sendRecovery(ctx, ws, c, credPath, &network, frames) {
					delivered.Add(1)
				} else {
					// A resumed stream or lost ownership between checks is not an
					// iOS recovery attempt. Keep its budget for a later real stall.
					hints.Add(-1)
				}
				network.Hints.Store(hints.Load())
			}
			if !keep {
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
	})

	var workers sync.WaitGroup
	defer func() {
		cancel()
		_ = pcm.Close()
		_ = ws.Close()
		workers.Wait()
		logger.Printf("media queue drops up=%d down=%d", up.dropped.Load(), down.dropped.Load())
	}()
	workers.Go(func() {
		errCh <- audio.RelayPCM(ctx, up.frames, true, func(frame []byte) error {
			_ = pcm.SetWriteDeadline(time.Now().Add(2 * time.Second))
			n, e := pcm.Write(frame)
			if e != nil {
				return e
			}
			if n != len(frame) {
				return io.ErrShortWrite
			}
			rec.write("uplink", frame)
			return nil
		})
	})
	workers.Go(func() {
		buf := make([]byte, audio.FrameBytes)
		for {
			if _, e := io.ReadFull(pcm, buf); e != nil {
				errCh <- e
				return
			}
			down.push(buf)
		}
	})
	workers.Go(func() {
		errCh <- audio.RelayPCM(ctx, down.frames, false, func(frame []byte) error {
			if downlinkStarted.CompareAndSwap(false, true) {
				wsText(ws, "pcm_first_frame")
			}
			if e := wsBinary(ws, frame); e != nil {
				return e
			}
			rec.write("downlink", frame)
			return nil
		})
	})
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
	queue   webRecording
	managed bool
	callID  string
	base    string
	up      *os.File
	down    *os.File
}

func newCloudRecorder(id string) *cloudRecorder {
	dir := "/opt/airsim/recordings"
	if !spaceForRecording(dir) {
		return nil
	}
	dayDir := filepath.Join(dir, time.Now().Format("2006-01-02"))
	_ = os.MkdirAll(dayDir, 0700)
	name := "cloud-call-" + time.Now().Format("150405")
	if l, current := callIdentity(); current == id && l != "" {
		name += "-" + l
	}
	base := filepath.Join(dayDir, name)
	up, err1 := os.OpenFile(base+".uplink.raw", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	down, err2 := os.OpenFile(base+".downlink.raw", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err1 != nil || err2 != nil {
		if up != nil {
			up.Close()
			_ = os.Remove(up.Name())
		}
		if down != nil {
			down.Close()
			_ = os.Remove(down.Name())
		}
		return nil
	}
	r := &cloudRecorder{callID: id, base: base, up: up, down: down, managed: true}
	recordersInUse.Add(1)
	r.queue.start(&session{up: up, down: down, callID: id})
	return r
}

func (r *cloudRecorder) write(direction string, p []byte) {
	if r == nil {
		return
	}
	r.queue.enqueue("", direction == "uplink", p)
}

// finish 保持原始双声道主文件，分轨沿用局域网录音的增益策略。
func (r *cloudRecorder) finish(logger *log.Logger) {
	if r == nil {
		return
	}
	if r.managed {
		defer recordersInUse.Add(-1)
	}
	writeErr := r.queue.stop()
	upErr, downErr := r.up.Close(), r.down.Close()
	if writeErr != nil || upErr != nil || downErr != nil {
		logger.Print("recording write or close failed, raw tracks preserved")
		return
	}
	path, err := exportRecording(r.base, true)
	if err != nil {
		logger.Print("recording export failed, raw tracks preserved")
		return
	}
	_ = os.Remove(r.base + ".uplink.raw")
	_ = os.Remove(r.base + ".downlink.raw")
	if path != "" {
		markRecording(path)
		recordingArchive.Load().attach(r.callID, path)
		logger.Print("recording saved")
	}
}

// handleMediaControl 执行 App 经媒体通道下发的控制动作，并回状态给 App。
func handleMediaControl(ws *websocket.Conn, data []byte, session creds, logger *log.Logger) {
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
	callID := sessionControlID(session, ctl.CallID, ctl.CallUUID)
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
				logger.Printf("media control %s -> %d", ctl.Action, resp.StatusCode)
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

// 旧 WS 的控制消息只属于建立该 WS 的通话，即使消息省略了 ID。
func sessionControlID(session creds, id, uuid string) string {
	if session.CallID == "" || session.CallUUID == "" || (uuid != "" && uuid != session.CallUUID) {
		return ""
	}
	if id != "" && id != session.CallID && id != session.PeerID && id != "outgoing-"+session.CallUUID {
		return ""
	}
	return session.CallID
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
