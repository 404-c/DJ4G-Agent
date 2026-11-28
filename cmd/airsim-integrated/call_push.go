// call_push.go：来电时向 relay 发送 incoming_call 事件，触发 CallKit VoIP 推送。
//
// 原独立 cloud-agent 依赖自己的 AT 轮询检测来电；集成后 AT 归本进程，
// 推送改在通话簿发现新来电时直接触发（POST <relay_url>/v2/events/call）。
package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

var (
	callPushMu   sync.Mutex
	callPushedTo = map[string]time.Time{}
)

// uuid4 生成 RFC4122 v4 UUID（relay 校验 call_uuid 必须是 UUID）。
func uuid4() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%s-%s-%s-%s-%s",
		hex.EncodeToString(b[0:4]), hex.EncodeToString(b[4:6]),
		hex.EncodeToString(b[6:8]), hex.EncodeToString(b[8:10]), hex.EncodeToString(b[10:16]))
}

// pushIncomingCall 异步发送来电推送；同一 call_id 只推一次。
func pushIncomingCall(callID, number string) {
	if callID == "" {
		return
	}
	callPushMu.Lock()
	if _, ok := callPushedTo[callID]; ok {
		callPushMu.Unlock()
		return
	}
	callPushedTo[callID] = time.Now()
	if len(callPushedTo) > 64 {
		for k, t := range callPushedTo {
			if time.Since(t) > 10*time.Minute {
				delete(callPushedTo, k)
			}
		}
	}
	callPushMu.Unlock()

	go func() {
		raw, err := os.ReadFile(pushRegistrationPath)
		if err != nil {
			return
		}
		var reg smsPushRegistration
		if json.Unmarshal(raw, &reg) != nil || !reg.CloudEnabled || reg.RelayURL == "" {
			return
		}
		now := time.Now()
		payload := map[string]any{
			"agent_id":        reg.AgentID,
			"event":           "incoming_call",
			"device_id":       reg.DeviceID,
			"device_secret":   reg.DeviceSecret,
			"call_id":         callID,
			"call_uuid":       uuid4(),
			"generation":      1,
			"call_secret":     uuid4(),
			"number":          number,
			"issued_at":       now.UTC().Format(time.RFC3339Nano),
			"expires_at":      now.Add(45 * time.Second).UTC().Format(time.RFC3339Nano),
			"media_transport": "legacy_pcm",
		}
		body, _ := json.Marshal(payload)
		client := &http.Client{Timeout: 12 * time.Second}
		url := strings.TrimRight(reg.RelayURL, "/") + "/v2/events/call"
		for attempt := 0; attempt < 3; attempt++ {
			if attempt > 0 {
				time.Sleep(time.Duration(1<<attempt) * time.Second)
			}
			resp, err := client.Post(url, "application/json", bytes.NewReader(body))
			if err != nil {
				log.Printf("call push attempt %d failed: %v", attempt+1, err)
				continue
			}
			resp.Body.Close()
			log.Printf("incoming call push -> %d (%s)", resp.StatusCode, number)
			return
		}
	}()
}
