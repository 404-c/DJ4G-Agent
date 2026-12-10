package main

// 发送：文本模式（与 AirSIM module-agent 一致）；接收走 sms_pdu.go 的 PDU 模式。

import (
	"fmt"
	"log"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
)

var mmsLinkRe = regexp.MustCompile(`https?://[^\x00-\x20"'<>]+`)

// mmsNotifyContent 识别彩信通知（WAP Push / MMS m-notification-ind）。
//
// 运营商下发彩信时先发一条二进制 WAP Push，正文以
// application/vnd.wap.mms-message 开头、带一个 mms 下载链接。
// 本网关没有彩信栈，按文本解码会在 App 里显示成控制字符乱码；
// 这里换成可读提示并保留下载链接。
func mmsNotifyContent(text string) (string, bool) {
	if !strings.Contains(text, "application/vnd.wap.mms-message") {
		return "", false
	}
	cleaned := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, text)
	if link := mmsLinkRe.FindString(cleaned); link != "" {
		return "【彩信通知】收到一条彩信（MMS），本网关不支持下载。链接：" + link, true
	}
	return "【彩信通知】收到一条彩信（MMS），本网关不支持下载。", true
}

// sendSMS 文本模式发送（按 UCS2 70 字符切片），发完切回 PDU 模式给接收用。
func sendSMS(number, text string) error {
	phone := normalizeDialNumber(number)
	if phone == "" {
		return fmt.Errorf("invalid number")
	}
	if _, err := atOK("AT+CMGF=1", 3*time.Second); err != nil {
		return fmt.Errorf("CMGF: %w", err)
	}
	defer atOK("AT+CMGF=0", 3*time.Second)
	if _, err := atOK(`AT+CSCS="UCS2"`, 3*time.Second); err != nil {
		return fmt.Errorf("CSCS: %w", err)
	}
	if _, err := atOK("AT+CSMP=17,167,0,8", 3*time.Second); err != nil {
		return fmt.Errorf("CSMP: %w", err)
	}
	segments := splitUCS2(text, 70)
	for i, seg := range segments {
		payload := append([]byte(encodeUCS2Hex(seg)), 0x1a)
		if _, err := modem.promptCommand(`AT+CMGS="`+encodeUCS2Hex(phone)+`"`, payload, 45*time.Second); err != nil {
			return fmt.Errorf("segment %d/%d: %w", i+1, len(segments), err)
		}
	}
	return nil
}

func encodeUCS2Hex(value string) string {
	units := utf16.Encode([]rune(value))
	var b strings.Builder
	for _, u := range units {
		b.WriteString(fmt.Sprintf("%02X%02X", byte(u>>8), byte(u)))
	}
	return b.String()
}

func splitUCS2(value string, limit int) []string {
	var out []string
	var cur []rune
	units := 0
	for _, r := range value {
		w := len(utf16.Encode([]rune{r}))
		if units+w > limit && len(cur) > 0 {
			out = append(out, string(cur))
			cur = nil
			units = 0
		}
		cur = append(cur, r)
		units += w
	}
	if len(cur) > 0 {
		out = append(out, string(cur))
	}
	return out
}

func normalizeDialNumber(number string) string {
	return strings.NewReplacer(" ", "", "-", "", "(", "", ")", "").Replace(strings.TrimSpace(number))
}

// handleSMSURC 处理 +CMTI 新短信上报 → 立即读该条。
func handleSMSURC(line string) bool {
	if !strings.HasPrefix(line, "+CMTI:") {
		return false
	}
	fields := splitCSV(strings.TrimSpace(strings.TrimPrefix(line, "+CMTI:")))
	if len(fields) < 2 {
		return true
	}
	memory := strings.ToUpper(strings.TrimSpace(strings.Trim(fields[0], `"`)))
	index, err := strconv.Atoi(strings.TrimSpace(fields[1]))
	if err != nil || index < 0 {
		return true
	}
	// 一行日志用于核对快路径：有 cmti 却仍慢，说明卡在模组侧或 CMGR；
	// 没有 cmti 而短信仍入库，说明走的是 15 秒兜底扫描。
	log.Printf("cmti: %s/%d", memory, index)
	go readStoredSMS(memory, index)
	return true
}

// splitCSV 按逗号切分，忽略引号内的逗号。
func splitCSV(value string) []string {
	var out []string
	var cur strings.Builder
	quoted := false
	for _, r := range value {
		switch {
		case r == '"':
			quoted = !quoted
			cur.WriteRune(r)
		case r == ',' && !quoted:
			out = append(out, strings.TrimSpace(cur.String()))
			cur.Reset()
		default:
			cur.WriteRune(r)
		}
	}
	out = append(out, strings.TrimSpace(cur.String()))
	return out
}

// ingestSMS 入库（去重由 store.add 负责）。
func ingestSMS(m *smsMessage) {
	if text, ok := mmsNotifyContent(m.Content); ok {
		m.Content = text
	}
	if m.key == "" {
		m.key = fmt.Sprintf("sms|%s|%s|%d|%s", m.Sender, m.Timestamp, m.Type, m.Content)
	}
	if !db.add(m) {
		return
	}
	log.Printf("sms +%s %s %q", m.Peer, m.Timestamp, truncate(m.Content, 40))
	debugAdd("sms", "event", "收到短信 "+maskPhone(m.Peer), "", map[string]string{
		"direction": "incoming",
		"timestamp": m.Timestamp,
		"chars":     strconv.Itoa(len([]rune(m.Content))),
	})
	pushIncomingSMS(m)
}

// deleteSMSAt 删除模组存储里的单条短信（App ack 后调用）。
func deleteSMSAt(memory string, index int) error {
	if memory != "SM" && memory != "ME" {
		return fmt.Errorf("unknown memory %q", memory)
	}
	if _, err := atOK(fmt.Sprintf(`AT+CPMS="%s","%s","%s"`, memory, memory, memory), 5*time.Second); err != nil {
		return err
	}
	_, err := atOK(fmt.Sprintf("AT+CMGD=%d", index), 5*time.Second)
	return err
}
