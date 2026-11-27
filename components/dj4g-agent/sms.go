package main

// 短信层：完全照搬 AirSIM module-agent 的做法——文本模式（AT+CMGF=1 +
// AT+CSCS="UCS2"），不碰 PDU 编解码。文本模式由模组完成编解码，长短信、
// GSM7 填充、UCS2、SMSC 等坑都不存在；短信保存在模组存储里直到 App ack
// 才删除，不会出现“拉取/清理竞态导致丢消息”。

import (
	"crypto/sha256"
	"fmt"
	"log"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
)

var smsTimestampPattern = regexp.MustCompile(`(\d{2})/(\d{2})/(\d{2}),(\d{2}):(\d{2}):(\d{2})([+-]\d{2})`)

// smsInit 切到文本模式 + UCS2 字符集。
func smsInit() error {
	if _, err := atOK("AT+CMGF=1", 3*time.Second); err != nil {
		return fmt.Errorf("CMGF: %w", err)
	}
	if _, err := atOK(`AT+CSCS="UCS2"`, 3*time.Second); err != nil {
		return fmt.Errorf("CSCS: %w", err)
	}
	return nil
}

// refreshSMS 读取 SM 和 ME 两个存储区的全部短信并入库。
func refreshSMS() {
	for _, memory := range []string{"SM", "ME"} {
		if _, err := atOK(fmt.Sprintf(`AT+CPMS="%s","%s","%s"`, memory, memory, memory), 5*time.Second); err != nil {
			lastPollErr = err.Error()
			continue
		}
		out, err := at(`AT+CMGL="ALL"`, 10*time.Second)
		if err != nil {
			lastPollErr = err.Error()
			continue
		}
		items := parseTextModeSMS(out, memory)
		for _, m := range items {
			ingestSMS(m)
		}
		lastPollErr = ""
	}
	db.merge()
	db.save()
}

// refreshStoredSMS 收到 +CMTI 后只读这一条。
func refreshStoredSMS(memory string, index int) {
	if memory != "SM" && memory != "ME" {
		return
	}
	if _, err := atOK(fmt.Sprintf(`AT+CPMS="%s","%s","%s"`, memory, memory, memory), 5*time.Second); err != nil {
		log.Printf("cmgr cpms %s: %v", memory, err)
		return
	}
	out, err := at(fmt.Sprintf("AT+CMGR=%d", index), 8*time.Second)
	if err != nil || !strings.Contains(out, "+CMGR:") {
		log.Printf("cmgr %s/%d failed: %v (%q)", memory, index, err, truncate(out, 80))
		return
	}
	// CMGR 与 CMGL 字段布局只差记录索引，复用同一个解析器。
	out = strings.Replace(out, "+CMGR:", fmt.Sprintf("+CMGL: %d,", index), 1)
	for _, m := range parseTextModeSMS(out, memory) {
		ingestSMS(m)
	}
	db.merge()
	db.save()
}

func ingestSMS(m *smsMessage) {
	if !db.add(m) {
		return
	}
	log.Printf("sms +%s %s %q", m.Peer, m.Timestamp, truncate(m.Content, 40))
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

// sendSMS 文本模式发送；内容按 UCS2 70 字符切分。
func sendSMS(number, text string) error {
	phone := normalizeDialNumber(number)
	if phone == "" {
		return fmt.Errorf("invalid number")
	}
	if err := smsInit(); err != nil {
		return err
	}
	if _, err := atOK("AT+CSMP=17,167,0,8", 3*time.Second); err != nil {
		return fmt.Errorf("CSMP: %w", err)
	}
	for i, seg := range splitUCS2(text, 70) {
		payload := append([]byte(encodeUCS2Hex(seg)), 0x1a)
		if _, err := modem.promptCommand(`AT+CMGS="`+encodeUCS2Hex(phone)+`"`, payload, 45*time.Second); err != nil {
			return fmt.Errorf("segment %d/%d: %w", i+1, len(splitUCS2(text, 70)), err)
		}
	}
	return nil
}

// parseTextModeSMS 解析 CMGL/CMGR 的文本模式响应。
func parseTextModeSMS(response, memory string) []*smsMessage {
	lines := strings.Split(strings.ReplaceAll(response, "\r", ""), "\n")
	items := make([]*smsMessage, 0)
	for i := 0; i < len(lines); i++ {
		header := strings.TrimSpace(lines[i])
		if !strings.HasPrefix(header, "+CMGL:") {
			continue
		}
		fields := splitCSV(strings.TrimSpace(strings.TrimPrefix(header, "+CMGL:")))
		if len(fields) < 3 {
			continue
		}
		index, err := strconv.Atoi(strings.TrimSpace(fields[0]))
		if err != nil || index < 0 {
			continue
		}
		sender := decodeMaybeUCS2(fields[2])
		ts := time.Now()
		for fi := len(fields) - 1; fi >= 3; fi-- {
			if parsed, ok := parseSMSTimestamp(decodeMaybeUCS2(fields[fi])); ok {
				ts = parsed
				break
			}
		}
		body := ""
		if i+1 < len(lines) {
			candidate := strings.TrimSpace(lines[i+1])
			if candidate != "OK" && !strings.HasPrefix(candidate, "+CMGL:") {
				body = decodeMaybeUCS2(candidate)
				i++
			}
		}
		if sender == "" && body == "" {
			continue
		}
		digest := sha256.Sum256([]byte(sender + "\x00" + body))
		delivery := fmt.Sprintf("%s-%d-%x", memory, index, digest[:8])
		m := &smsMessage{
			Peer: normPeer(sender), Sender: sender, Type: 1,
			Timestamp: ts.Format(time.RFC3339), Content: body,
			memory: memory, simIndex: index,
			key: "cmt|" + delivery,
		}
		items = append(items, m)
	}
	sort.Slice(items, func(a, b int) bool { return items[a].Timestamp < items[b].Timestamp })
	return items
}

func splitCSVLine(line string) []string { return splitCSV(line) }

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

func decodeMaybeUCS2(value string) string {
	value = strings.Trim(strings.TrimSpace(value), `"`)
	if value == "" || len(value)%4 != 0 {
		return value
	}
	raw := make([]byte, 0, len(value)/2)
	for i := 0; i < len(value); i += 2 {
		b, err := strconv.ParseUint(value[i:i+2], 16, 8)
		if err != nil {
			return value
		}
		raw = append(raw, byte(b))
	}
	units := make([]uint16, 0, len(raw)/2)
	for i := 0; i+1 < len(raw); i += 2 {
		units = append(units, uint16(raw[i])<<8|uint16(raw[i+1]))
	}
	return string(utf16.Decode(units))
}

func parseSMSTimestamp(value string) (time.Time, bool) {
	m := smsTimestampPattern.FindStringSubmatch(value)
	if len(m) != 8 {
		return time.Time{}, false
	}
	atoi := func(s string) int { v, _ := strconv.Atoi(s); return v }
	offset := atoi(m[7][1:]) * 15 // SCTS 时区字段以 15 分钟为单位
	if strings.HasPrefix(m[7], "-") {
		offset = -offset
	}
	loc := time.FixedZone("", offset*60)
	ts := time.Date(2000+atoi(m[1]), time.Month(atoi(m[2])), atoi(m[3]),
		atoi(m[4]), atoi(m[5]), atoi(m[6]), 0, loc)
	return ts, true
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

// normalizeDialNumber 去掉空格、连字符，保留 + 前缀。
func normalizeDialNumber(number string) string {
	n := strings.NewReplacer(" ", "", "-", "", "(", "", ")", "").Replace(strings.TrimSpace(number))
	if n == "" {
		return ""
	}
	return n
}

// handleSMSURC 处理新短信上报。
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
	go refreshStoredSMS(memory, index)
	return true
}
