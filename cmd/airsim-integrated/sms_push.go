// sms_push.go：新短信到达时向 relay 发送 APNs 推送事件。
//
// 原独立 cloud-agent 的短信推送依赖它的 AT/URC 通道；集成后 AT 归本进程，
// 推送改在短信入库处直接触发（POST <relay_url>/v1/events/sms）。
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"regexp"
	"time"
)

const pushRegistrationPath = "/opt/airsim/data/push.json"

type smsPushRegistration struct {
	CloudEnabled bool   `json:"cloud_enabled"`
	DeviceID     string `json:"device_id"`
	DeviceSecret string `json:"device_secret"`
	AgentID      string `json:"android_agent_id"`
	RelayURL     string `json:"relay_url"`
	AlertToken   string `json:"alert_token"`
}

var smsCodePattern = regexp.MustCompile(`\b\d{4,8}\b`)

// pushIncomingSMS 异步发送短信推送；失败只记日志，不影响短信入库。
func pushIncomingSMS(m *smsMessage) {
	if m == nil || m.Type != 1 {
		return
	}
	go func() {
		raw, err := os.ReadFile(pushRegistrationPath)
		if err != nil {
			return
		}
		var reg smsPushRegistration
		if json.Unmarshal(raw, &reg) != nil || !reg.CloudEnabled || reg.RelayURL == "" || reg.AlertToken == "" {
			return
		}
		deliveryID := smsDeliveryID(m.ID, m.Sender, m.Timestamp, m.Content, "incoming")
		ts := m.Timestamp
		if t, err := time.Parse(time.RFC3339, m.Timestamp); err == nil {
			ts = t.UTC().Format(time.RFC3339Nano)
		}
		code := ""
		if c := smsCodePattern.FindString(m.Content); c != "" {
			code = c
		}
		payload := map[string]any{
			"agent_id":      reg.AgentID,
			"event":         "incoming_sms",
			"device_id":     reg.DeviceID,
			"device_secret": reg.DeviceSecret,
			"delivery_id":   deliveryID,
			"sender":        m.Sender,
			"content":       m.Content,
			"timestamp":     ts,
			"sim_slot":      "SIM 1",
		}
		if code != "" {
			payload["code"] = code
		}
		body, _ := json.Marshal(payload)
		client := &http.Client{Timeout: 12 * time.Second}
		url := pushRelayBase(reg.RelayURL) + "/v1/events/sms"
		for attempt := 0; attempt < 3; attempt++ {
			if attempt > 0 {
				time.Sleep(time.Duration(1<<attempt) * time.Second)
			}
			resp, err := client.Post(url, "application/json", bytes.NewReader(body))
			if err != nil {
				log.Printf("sms push attempt %d failed: %v", attempt+1, err)
				continue
			}
			if resp.StatusCode >= 300 {
				b, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
				// logd 单条有长度上限；诊断细节另写文件便于取证（限制 64KB 防止写爆 /tmp）。
				if fi, ferr := os.Stat("/tmp/sms-push-debug.log"); ferr == nil && fi.Size() > 64*1024 {
					_ = os.Truncate("/tmp/sms-push-debug.log", 0)
				}
				if f, ferr := os.OpenFile("/tmp/sms-push-debug.log", os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600); ferr == nil {
					fmt.Fprintf(f, "%s status=%d delivery=%s url=%s body=%q payload=%q\n",
						time.Now().Format(time.RFC3339), resp.StatusCode, deliveryID, url, string(b), string(body))
					f.Close()
				}
				log.Printf("sms push %d body=%s", resp.StatusCode, truncate(string(b), 120))
			}
			resp.Body.Close()
			log.Printf("sms push -> %d (%s)", resp.StatusCode, fmt.Sprintf("%s", truncate(m.Content, 24)))
			return
		}
	}()
}
