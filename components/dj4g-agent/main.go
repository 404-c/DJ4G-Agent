package main

// dj4g-agent：直接驱动 QDC507 模组（AT + 短信 PDU），提供 hideck 兼容接口，
// 让 mu300voice/airsim 在不改协议的情况下逐步脱离 hideck。
//
// 阶段 1（本文件）：认证、AT 透传、短信读取（CMGL PDU 解码 + 长短信重组）。

import (
	"bytes"
	"crypto/sha1"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

var (
	listen = flag.String("listen", "0.0.0.0:7576", "listen address")
	serial = flag.String("serial", "/dev/ttyUSB3", "AT serial device")
	atBin  = flag.String("at-bin", "/root/atcmd", "AT helper binary")
	device = flag.String("device", "DJ4G", "device id exposed to the voice bridge")
	token  = "dj4g-local"
)

// ---------- AT（常驻串口 + URC 驱动） ----------

// serialModem 常驻占用 AT 串口：一条读循环同时处理命令响应和 +CMTI 等 URC。
// 之前每条命令 fork 一个 /root/atcmd 的写法无法接收 URC，新短信只能靠轮询，
// 既慢又会因为“扫完就清空”误删消息；这里改成和 hideck 一样的常驻会话。
type serialModem struct {
	f       *os.File
	mu      sync.Mutex // 命令互斥
	rmu     sync.Mutex // 响应状态
	lines   []string
	done    chan struct{}
	active  bool
	echoing string
}

var modem *serialModem

func isFinalLine(line string) bool {
	switch line {
	case "OK", "ERROR", "NO CARRIER":
		return true
	}
	return strings.HasPrefix(line, "+CME ERROR") || strings.HasPrefix(line, "+CMS ERROR")
}

func isURCLine(line string) bool {
	return strings.HasPrefix(line, "+CMTI:") || strings.HasPrefix(line, "+CMT:")
}

func openModem(dev string) error {
	// raw 模式：否则 tty 行规程会缓冲 URC 并回显命令。
	exec.Command("stty", "-F", dev, "raw", "-echo").Run()
	f, err := os.OpenFile(dev, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	modem = &serialModem{f: f}
	go modem.readLoop()
	return nil
}

func (m *serialModem) readLoop() {
	// 按字节解析：CMGS 的 ">" 提示不带换行，必须单独识别。
	buf := make([]byte, 512)
	var acc []byte
	for {
		n, err := m.f.Read(buf)
		if n > 0 {
			acc = append(acc, buf[:n]...)
			for {
				if len(acc) > 0 && acc[0] == '>' {
					m.deliver(">")
					acc = acc[1:]
					for len(acc) > 0 && (acc[0] == ' ' || acc[0] == '\r') {
						acc = acc[1:]
					}
					continue
				}
				i := bytes.IndexByte(acc, '\n')
				if i < 0 {
					break
				}
				line := strings.TrimRight(string(acc[:i]), "\r")
				acc = acc[i+1:]
				if line == "" {
					continue
				}
				m.deliver(line)
			}
		}
		if err != nil {
			time.Sleep(200 * time.Millisecond)
			if n == 0 {
				continue
			}
		}
	}
}

func (m *serialModem) deliver(line string) {
	if m.echoing != "" && line == m.echoing {
		return
	}
	if isURCLine(line) {
		handleURC(line)
		return
	}
	m.rmu.Lock()
	if m.active {
		m.lines = append(m.lines, line)
		if isFinalLine(line) {
			if m.done != nil {
				select {
				case <-m.done:
				default:
					close(m.done)
				}
			}
			m.active = false
		}
	}
	m.rmu.Unlock()
}

func (m *serialModem) cmd(text string, timeout time.Duration) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.cmdLocked(text, timeout)
}

func (m *serialModem) cmdLocked(text string, timeout time.Duration) (string, error) {
	m.rmu.Lock()
	m.lines = nil
	m.done = make(chan struct{})
	m.active = true
	m.echoing = text
	m.rmu.Unlock()
	if _, err := m.f.WriteString(text + "\r"); err != nil {
		m.rmu.Lock()
		m.active = false
		m.rmu.Unlock()
		return "", err
	}
	select {
	case <-m.done:
	case <-time.After(timeout):
		m.rmu.Lock()
		m.active = false
		m.rmu.Unlock()
		return "", fmt.Errorf("AT timeout: %s", text)
	}
	m.rmu.Lock()
	out := strings.Join(m.lines, "\n")
	m.rmu.Unlock()
	if strings.HasPrefix(out, "ERROR") || strings.Contains(out, "+CME ERROR") || strings.Contains(out, "+CMS ERROR") {
		return out, fmt.Errorf("AT error: %s", firstLineOf(out))
	}
	return out, nil
}

func firstLineOf(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// sendCMGS：AT+CMGS=<len> → 等 > 提示 → 发 PDU+CtrlZ → 等 OK。
func (m *serialModem) sendCMGS(pdu string, timeout time.Duration) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rmu.Lock()
	m.lines = nil
	m.done = make(chan struct{})
	m.active = true
	m.echoing = ""
	m.rmu.Unlock()
	// 3GPP 27.005：CMGS 的 <length> 是 TPDU 长度，不含 SMSC 部分
	// （1 字节 SMSC 长度 + SMSC 内容），否则模组回 +CMS ERROR: 304。
	total := len(pdu) / 2
	smscLen := 0
	if len(pdu) >= 2 {
		if v, perr := strconv.ParseUint(pdu[:2], 16, 8); perr == nil {
			smscLen = int(v)
		}
	}
	cmgsLen := total - 1 - smscLen
	if cmgsLen <= 0 {
		return "", fmt.Errorf("bad pdu length")
	}
	if _, err := m.f.WriteString(fmt.Sprintf("AT+CMGS=%d\r", cmgsLen)); err != nil {
		return "", err
	}
	deadline := time.Now().Add(timeout)
	prompted := false
	for time.Now().Before(deadline) && !prompted {
		time.Sleep(20 * time.Millisecond)
		m.rmu.Lock()
		for _, ln := range m.lines {
			if ln == ">" {
				prompted = true
			}
		}
		m.rmu.Unlock()
	}
	if !prompted {
		m.rmu.Lock()
		m.active = false
		m.rmu.Unlock()
		return "", fmt.Errorf("no CMGS prompt")
	}
	m.rmu.Lock()
	m.lines = nil
	m.done = make(chan struct{})
	m.rmu.Unlock()
	if _, err := m.f.Write(append([]byte(pdu), 0x1a)); err != nil {
		return "", err
	}
	select {
	case <-m.done:
	case <-time.After(timeout):
		m.rmu.Lock()
		m.active = false
		m.rmu.Unlock()
		return "", fmt.Errorf("CMGS timeout")
	}
	m.rmu.Lock()
	out := strings.Join(m.lines, "\n")
	m.rmu.Unlock()
	if !strings.Contains(out, "OK") {
		return out, fmt.Errorf("send failed: %s", firstLineOf(out))
	}
	return out, nil
}

// at / atOK 保持原签名，供 HTTP 透传和其余逻辑复用。
func at(cmd string, timeout time.Duration) (string, error) {
	if modem == nil {
		return "", fmt.Errorf("modem not open")
	}
	return modem.cmd(cmd, timeout)
}

func atOK(cmd string, timeout time.Duration) (string, error) {
	out, err := at(cmd, timeout)
	if err != nil {
		return out, err
	}
	if !strings.Contains(out, "OK") && !strings.Contains(out, ">") {
		return out, fmt.Errorf("AT error: %q", truncate(out, 120))
	}
	return out, nil
}

// handleURC 处理模组主动上报：+CMTI 新短信立即读取入库。
func handleURC(line string) {
	switch {
	case strings.HasPrefix(line, "+CMTI:"):
		if i := strings.LastIndexByte(line, ','); i >= 0 {
			if idx, err := strconv.Atoi(strings.TrimSpace(line[i+1:])); err == nil {
				go ingestSMSAt(idx)
				return
			}
		}
	case strings.HasPrefix(line, "+CMT:"):
		// CNMI 2,2 模式会直接带 PDU
		parts := strings.SplitN(line, ":", 2)
		if len(parts) == 2 {
			fields := strings.Split(parts[1], ",")
			if len(fields) >= 2 {
				go ingestPDU(strings.TrimSpace(strings.Join(fields[1:], ",")))
				return
			}
		}
	}
	log.Printf("urc: %s", truncate(line, 120))
}

func ingestSMSAt(idx int) {
	out, err := at(fmt.Sprintf("AT+CMGR=%d", idx), 3*time.Second)
	if err != nil || !strings.Contains(out, "+CMGR:") {
		log.Printf("cmgr %d failed: %v (%q)", idx, err, truncate(out, 80))
		return
	}
	pdu := ""
	for _, ln := range strings.Split(out, "\n") {
		if isHexPDU(strings.TrimSpace(ln)) {
			pdu = strings.TrimSpace(ln)
			break
		}
	}
	if pdu == "" {
		at(fmt.Sprintf("AT+CMGD=%d", idx), 2*time.Second)
		return
	}
	ingestPDU(pdu)
	at(fmt.Sprintf("AT+CMGD=%d", idx), 2*time.Second)
}

func ingestPDU(pdu string) {
	m, derr := decodePDU(pdu)
	if derr != nil {
		log.Printf("pdu decode failed: %v raw=%q", derr, truncate(pdu, 80))
		return
	}
	m.simIndex = -1
	log.Printf("smtrace pdu=%s content=%q", truncate(pdu, 160), truncate(m.Content, 40))
	if db.add(m) {
		log.Printf("sms +%s %s %q", m.Peer, m.Timestamp, truncate(m.Content, 40))
	}
	db.merge()
	db.save()
}

// ---------- SMS 存储 ----------

type smsMessage struct {
	ID        int64  `json:"id"`
	Peer      string `json:"peer"`
	Sender    string `json:"sender"`
	Recipient string `json:"recipient"`
	Content   string `json:"content"`
	Type      int    `json:"type"` // 1=收件 2=发件
	Timestamp string `json:"timestamp"`
	seq       int    // 长短信序号（内部用）
	ref       int    // 长短信引用号（内部用）
	total     int    // 长短信总片数（内部用）
	key       string
	simIndex  int // 模组 SM 存储索引，删除时用
}

type store struct {
	mu   sync.Mutex
	msgs map[string]*smsMessage
	seen map[string]bool
	next int64
}

var db = &store{msgs: map[string]*smsMessage{}, seen: map[string]bool{}, next: 1}

const storePath = "/root/dj4g/sms.json"

func (s *store) save() {
	s.mu.Lock()
	if len(s.msgs) == 0 {
		// 空库绝不覆盖已有文件：载入失败或数据丢失时保留现场。
		if fi, err := os.Stat(storePath); err == nil && fi.Size() > 8 {
			s.mu.Unlock()
			return
		}
	}
	raw, _ := json.MarshalIndent(s.msgs, "", " ")
	s.mu.Unlock()
	_ = os.MkdirAll("/root/dj4g", 0o700)
	tmp := storePath + ".tmp"
	if os.WriteFile(tmp, raw, 0o600) == nil {
		_ = os.Rename(tmp, storePath)
	}
}

// saveForce 跳过空库保护：App 明确删除后必须落盘，否则重启会复活旧消息。
func (s *store) saveForce() {
	s.mu.Lock()
	raw, _ := json.MarshalIndent(s.msgs, "", " ")
	s.mu.Unlock()
	_ = os.MkdirAll("/root/dj4g", 0o700)
	tmp := storePath + ".tmp"
	if os.WriteFile(tmp, raw, 0o600) == nil {
		_ = os.Rename(tmp, storePath)
	}
}

func (s *store) load() {
	raw, err := os.ReadFile(storePath)
	if err != nil {
		return
	}
	var msgs map[string]*smsMessage
	if json.Unmarshal(raw, &msgs) != nil {
		_ = os.Rename(storePath, fmt.Sprintf("%s.bad-%d", storePath, time.Now().Unix()))
		return
	}
	seen := map[int64]bool{}
	for _, m := range msgs {
		if m.ID >= s.next {
			s.next = m.ID + 1
		}
		if m.key == "" {
			// key 是内部字段不会被序列化；加载后按内容重建，否则删除会失效。
			m.key = fmt.Sprintf("load|%d|%s|%s", m.ID, m.Peer, hash(m.Content))
		}
		s.msgs[m.key] = m
	}
	// 修复历史重复 ID：保证每个消息的 ID 唯一，否则按 ID 删除会删错/删不掉。
	for _, m := range s.msgs {
		if seen[m.ID] {
			m.ID = s.next
			s.next++
		}
		seen[m.ID] = true
	}
}

func (s *store) add(m *smsMessage) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.msgs[m.key]; ok {
		return false
	}
	if s.seen[m.key] {
		return false
	}
	m.ID = s.next
	s.next++
	s.msgs[m.key] = m
	return true
}

func (s *store) list() []*smsMessage {
	s.mu.Lock()
	msgs := make([]*smsMessage, 0, len(s.msgs))
	for _, m := range s.msgs {
		msgs = append(msgs, m)
	}
	s.mu.Unlock()
	sort.Slice(msgs, func(i, j int) bool {
		if msgs[i].Timestamp == msgs[j].Timestamp {
			return msgs[i].ID < msgs[j].ID
		}
		return msgs[i].Timestamp < msgs[j].Timestamp
	})
	return msgs
}

// merge 把长短信分片按 (peer, ref, total) 合并；分片未齐时保留原文。
func (s *store) merge() {
	s.mu.Lock()
	defer s.mu.Unlock()
	groups := map[string][]*smsMessage{}
	for _, m := range s.msgs {
		if m.total > 1 {
			groups[fmt.Sprintf("%s|%d|%d", m.Peer, m.ref, m.total)] = append(groups[fmt.Sprintf("%s|%d|%d", m.Peer, m.ref, m.total)], m)
		}
	}
	for _, parts := range groups {
		if len(parts) != parts[0].total {
			continue
		}
		sort.Slice(parts, func(i, j int) bool { return parts[i].seq < parts[j].seq })
		var b strings.Builder
		for _, p := range parts {
			b.WriteString(p.Content)
		}
		first := parts[0]
		s.next++
		merged := &smsMessage{
			ID: s.next - 1, Peer: first.Peer, Sender: first.Sender, Recipient: first.Recipient,
			Content: b.String(), Type: first.Type, Timestamp: first.Timestamp, key: first.key + "|merged",
		}
		for _, p := range parts {
			s.seen[p.key] = true
			delete(s.msgs, p.key)
		}
		merged.key = fmt.Sprintf("merged|%s|%d|%s", first.Peer, first.ref, hash(first.Content))
		s.msgs[merged.key] = merged
	}
}

func normPeer(number string) string {
	n := strings.TrimSpace(number)
	if !strings.HasPrefix(n, "+") && len(n) > 5 && !strings.HasPrefix(n, "10") && !strings.HasPrefix(n, "95") && !strings.HasPrefix(n, "1") {
		n = "+" + n
	}
	return n
}

func (s *store) deleteByID(id int64, del func(int) error) bool {
	s.mu.Lock()
	var target *smsMessage
	for _, m := range s.msgs {
		if m.ID == id {
			target = m
			break
		}
	}
	s.mu.Unlock()
	if target == nil {
		return false
	}
	if target.simIndex >= 0 && del != nil {
		if err := del(target.simIndex); err != nil {
			return false
		}
	}
	s.mu.Lock()
	delete(s.msgs, target.key)
	s.mu.Unlock()
	s.saveForce()
	return true
}

// ---------- PDU 解码 ----------

var gsm7 = []rune("@£$¥èéùìòÇ\nØø\rÅåΔ_ΦΓΛΩΠΨΣΘΞ\x1bÆæßÉ !\"#¤%&'()*+,-./0123456789:;<=>?¡ABCDEFGHIJKLMNOPQRSTUVWXYZÄÖÑÜ§¿abcdefghijklmnopqrstuvwxyzäöñüà")

func decodeSCTS(b []byte) string {
	if len(b) < 7 {
		return time.Now().UTC().Format(time.RFC3339)
	}
	dec := func(x byte) int { return int(x&0x0f)*10 + int(x>>4) }
	year := 2000 + dec(b[0])
	month, day := dec(b[1]), dec(b[2])
	hour, min, sec := dec(b[3]), dec(b[4]), dec(b[5])
	// GSM 03.40：时区是“低半字节为十位”的两位 BCD，符号位在十位数字的 bit3。
	raw := b[6]
	tens := int(raw & 0x0f)
	ones := int(raw >> 4)
	neg := tens&0x08 != 0
	tens &= 0x07
	tz := tens*10 + ones
	if neg {
		tz = -tz
	}
	loc := time.FixedZone("SCTS", tz*15*60)
	t := time.Date(year, time.Month(month), day, hour, min, sec, 0, loc)
	return t.Format(time.RFC3339)
}

func decodeUCS2(b []byte) string {
	var sb strings.Builder
	for i := 0; i+1 < len(b); i += 2 {
		sb.WriteRune(rune(binary.BigEndian.Uint16(b[i : i+2])))
	}
	return sb.String()
}

func unpack7(data []byte, length int) string {
	var out []rune
	var buffer uint32
	bits := 0
	for _, by := range data {
		buffer |= uint32(by) << bits
		bits += 8
		for bits >= 7 && len(out) < length {
			out = append(out, gsm7[buffer&0x7f])
			buffer >>= 7
			bits -= 7
		}
	}
	if bits > 0 && len(out) < length {
		out = append(out, gsm7[buffer&0x7f])
	}
	return string(out)
}

func decodeAddress(b []byte, pos int) (string, int, error) {
	if pos >= len(b) {
		return "", pos, fmt.Errorf("addr overrun")
	}
	n := int(b[pos])
	pos++
	if pos >= len(b) {
		return "", pos, fmt.Errorf("toa overrun")
	}
	toa := b[pos]
	pos++
	// 只有 type-of-number == 5 才是字母数字；0xA1 等国内号码也带 bit7。
	if (toa & 0x70) == 0x50 {
		// alphanumeric: n is number of semi-octets, bytes = (n+1)/2
		bytes := (n + 1) / 2
		if pos+bytes > len(b) {
			return "", pos, fmt.Errorf("alnum overrun")
		}
		s := unpack7(b[pos:pos+bytes], n*4/7)
		return s, pos + bytes, nil
	}
	digits := (n + 1) / 2
	if pos+digits > len(b) {
		return "", pos, fmt.Errorf("digits overrun")
	}
	var sb strings.Builder
	for i := 0; i < digits; i++ {
		v := b[pos+i]
		sb.WriteByte('0' + v&0x0f)
		if i*2+1 < n {
			sb.WriteByte('0' + v>>4)
		}
	}
	num := sb.String()
	num = strings.TrimRight(num, "F")
	kind := (toa >> 4) & 0x07
	if kind == 1 { // international
		return "+" + num, pos + digits, nil
	}
	return num, pos + digits, nil
}

func decodePDU(hexStr string) (*smsMessage, error) {
	hexStr = strings.TrimSpace(hexStr)
	raw, err := hex.DecodeString(hexStr)
	if err != nil || len(raw) < 2 {
		return nil, fmt.Errorf("bad pdu hex")
	}
	pos := 0
	smscLen := int(raw[pos])
	pos += 1 + smscLen
	if pos >= len(raw) {
		return nil, fmt.Errorf("short pdu")
	}
	first := raw[pos]
	pos++
	mti := first & 0x03
	if mti != 0 {
		return nil, fmt.Errorf("not a deliver pdu (mti %d)", mti)
	}
	sender, pos, err := decodeAddress(raw, pos)
	if err != nil {
		return nil, err
	}
	if pos+2 > len(raw) {
		return nil, fmt.Errorf("short pid/dcs")
	}
	pos++ // PID
	dcs := raw[pos]
	pos++
	if pos+7 > len(raw) {
		return nil, fmt.Errorf("short scts")
	}
	ts := decodeSCTS(raw[pos : pos+7])
	pos += 7
	if pos >= len(raw) {
		return nil, fmt.Errorf("short udl")
	}
	udl := int(raw[pos])
	pos++
	ud := raw[pos:]
	m := &smsMessage{Peer: sender, Sender: sender, Type: 1, Timestamp: ts}
	udhLen := 0
	if first&0x40 != 0 && len(ud) > 0 {
		udhLen = int(ud[0]) + 1
		if udhLen <= len(ud) {
			ies := ud[1:udhLen]
			for i := 0; i+1 < len(ies); {
				id, l := ies[i], int(ies[i+1])
				if i+2+l > len(ies) {
					break
				}
				if id == 0x00 && l == 3 {
					m.ref = int(ies[i+2])
					m.total = int(ies[i+3])
					m.seq = int(ies[i+4])
				}
				i += 2 + l
			}
		}
	}
	payload := ud
	if udhLen > 0 && udhLen <= len(ud) {
		payload = ud[udhLen:]
	}
	switch {
	case dcs&0x0c == 0x08:
		m.Content = decodeUCS2(payload)
	case dcs&0x0c == 0x00:
		m.Content = unpack7(payload, udl*7/8)
	default:
		m.Content = decodeUCS2(payload)
	}
	m.key = fmt.Sprintf("%s|%s|%d|%s", m.Sender, m.Timestamp, m.seq, hash(m.Content))
	return m, nil
}

func hash(s string) string {
	h := sha1.Sum([]byte(s))
	return hex.EncodeToString(h[:6])
}

// encodeSubmit 生成 SMS-SUBMIT PDU（UCS2；超过 67 字自动分片）。
func encodeSubmit(number, text string) []string {
	digits := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, number)
	runes := []rune(text)
	const chunk = 67
	parts := (len(runes) + chunk - 1) / chunk
	if parts == 0 {
		parts = 1
	}
	ref := int(time.Now().UnixNano() & 0xff)
	out := make([]string, 0, parts)
	for i := 0; i < parts; i++ {
		start := i * chunk
		end := start + chunk
		if end > len(runes) {
			end = len(runes)
		}
		body := string(runes[start:end])
		ud := make([]byte, 0, 2*len(body)+7)
		first := byte(0x01)
		if parts > 1 {
			first = 0x41
			ud = append(ud, 5, 0x00, 0x03, byte(ref), byte(parts), byte(i+1))
		}
		for _, r := range body {
			ud = append(ud, byte(r>>8), byte(r))
		}
		pdu := make([]byte, 0, 64)
		// SMSC 显式写入：模块对 00（用默认）可能回 CMS ERROR 304。
		smsc := "8613800431500"
		pdu = append(pdu, byte(1+(len(smsc)+1)/2), 0x91)
		for j := 0; j < len(smsc); j += 2 {
			lo := smsc[j] - '0'
			var hi byte = 0x0f
			if j+1 < len(smsc) {
				hi = smsc[j+1] - '0'
			}
			pdu = append(pdu, hi<<4|lo)
		}
		pdu = append(pdu, first, 0x00) // 首字节 + MR
		toa := byte(0x81)
		if strings.HasPrefix(number, "+") || len(digits) >= 11 {
			toa = 0x91
		}
		pdu = append(pdu, byte(len(digits)), toa)
		for j := 0; j < len(digits); j += 2 {
			lo := digits[j] - '0'
			var hi byte = 0x0f
			if j+1 < len(digits) {
				hi = digits[j+1] - '0'
			}
			pdu = append(pdu, hi<<4|lo) // BCD：首位在低半字节
		}
		pdu = append(pdu, 0x00, 0x08)    // PID + DCS(UCS2)
		pdu = append(pdu, byte(len(ud))) // UDL
		pdu = append(pdu, ud...)
		out = append(out, hex.EncodeToString(pdu))
	}
	return out
}

func sendSMS(number, text string) error {
	for _, pdu := range encodeSubmit(number, text) {
		if _, err := modem.sendCMGS(pdu, 30*time.Second); err != nil {
			return fmt.Errorf("cms: %v", err)
		}
	}
	return nil
}

// ---------- 轮询 ----------

var lastPollErr string

func pollSMS() {
	// 先查存储占用：空闲时只发一条 CPMS，避免每轮空扫 60 个槽位占用 AT。
	used := smsStorageUsed()
	if used == 0 {
		db.merge()
		return
	}
	// 扫到“找齐 used 条”为止（最多 60 个槽位）：既不会漏掉稀疏槽位，
	// 常见情况（消息在 1-3 号槽）又只需几条命令。
	found := scanSMSUntil(0, 60, used)
	_ = found
	// 扫完就清空 SIM 存储（1,4 = 删除全部）。即使一条都没解析出来也要清：
	// 模组偶尔残留“计数为 1 但 CMGR 返回空”的幽灵槽位，不清掉会让每轮都
	// 空扫 60 个槽位，白白占着 AT。
	at("AT+CMGD=1,4", 2*time.Second)
	db.merge()
	db.save()
}

// scanSMSUntil 从 from 扫到 to，入库成功后计数；找到 target 条即提前结束。
func scanSMSUntil(from, to, target int) int {
	found := 0
	for i := from; i <= to; i++ {
		if target > 0 && found >= target {
			break
		}
		out, err := at(fmt.Sprintf("AT+CMGR=%d", i), 1*time.Second)
		if err != nil || !strings.Contains(out, "+CMGR:") {
			continue
		}
		lines := strings.Split(strings.ReplaceAll(out, "\r", ""), "\n")
		pdu := ""
		for _, ln := range lines {
			ln = strings.TrimSpace(ln)
			if ln != "" && !strings.HasPrefix(ln, "+CMGR:") && ln != "OK" {
				pdu = ln
				break
			}
		}
		if pdu == "" {
			continue
		}
		m, derr := decodePDU(pdu)
		if derr != nil {
			log.Printf("pdu decode failed at %d: %v", i, derr)
			continue
		}
		m.simIndex = -1
		if db.add(m) {
			log.Printf("sms +%s %s %q", m.Peer, m.Timestamp, truncate(m.Content, 40))
		}
		found++
	}
	return found
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "..."
}

// ---------- HTTP ----------

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

type contact struct {
	Peer        string `json:"peer"`
	LastSMSID   int64  `json:"last_sms_id"`
	LastContent string `json:"last_content"`
	Unread      int    `json:"unread_count"`
}

func contacts() []contact {
	byPeer := map[string][]*smsMessage{}
	for _, m := range db.list() {
		byPeer[m.Peer] = append(byPeer[m.Peer], m)
	}
	out := make([]contact, 0, len(byPeer))
	for peer, msgs := range byPeer {
		last := msgs[len(msgs)-1]
		out = append(out, contact{Peer: peer, LastSMSID: last.ID, LastContent: last.Content})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].LastSMSID > out[j].LastSMSID })
	return out
}

func thread(peer string, limit int) []*smsMessage {
	out := []*smsMessage{}
	for _, m := range db.list() {
		if m.Peer == peer {
			out = append(out, m)
		}
	}
	if limit > 0 && len(out) > limit {
		out = out[len(out)-limit:]
	}
	return out
}

func main() {
	flag.Parse()
	db.load()
	log.Printf("dj4g-agent starting: serial=%s at=%s listen=%s device=%s", *serial, *atBin, *listen, *device)

	if err := openModem(*serial); err != nil {
		log.Fatalf("open modem %s: %v", *serial, err)
	}
	time.Sleep(300 * time.Millisecond)
	// 关闭回显：否则 AT+CMGR 的响应里会带命令回显，解析器会把回显当成 PDU。
	if out, err := atOK("ATE0", 3*time.Second); err != nil {
		log.Printf("ATE0 failed: %v (%q)", err, strings.TrimSpace(out))
	}
	// 明确使用 SIM 存储：模组默认存储可能漂移到 ME（空），导致读不到新短信。
	if out, err := atOK(`AT+CPMS="SM","SM","SM"`, 5*time.Second); err != nil {
		log.Printf("CPMS set failed: %v (%q)", err, strings.TrimSpace(out))
	}
	// 新短信上报：2=存储到 SIM 后上报 +CMTI；1=不直接送 +CMT。
	if out, err := atOK("AT+CNMI=2,1,0,0,0", 5*time.Second); err != nil {
		log.Printf("CNMI set failed: %v (%q)", err, strings.TrimSpace(out))
	}
	if out, err := atOK("AT", 3*time.Second); err != nil {
		log.Printf("AT self-test failed: %v (%q)", err, strings.TrimSpace(out))
	} else {
		log.Printf("AT ready (persistent session, URC-driven)")
	}
	// 启动时补扫一次（处理重启期间可能漏掉的短信），之后只做低频兜底。
	pollSMS()
	go func() {
		for {
			time.Sleep(60 * time.Second)
			pollSMS()
		}
	}()

	mux := http.NewServeMux()
	mux.HandleFunc("/api/auth/login", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"token": token})
	})
	mux.HandleFunc("/api/devices/", func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/actions/at") {
			http.NotFound(w, r)
			return
		}
		var in struct {
			Cmd       string `json:"cmd"`
			TimeoutMs int    `json:"timeout_ms"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		if in.TimeoutMs <= 0 {
			in.TimeoutMs = 10000
		}
		out, err := at(in.Cmd, time.Duration(in.TimeoutMs)*time.Millisecond)
		if err != nil {
			writeJSON(w, 200, map[string]any{"status": "error", "message": err.Error(), "response": out})
			return
		}
		writeJSON(w, 200, map[string]any{"status": "ok", "response": out})
	})
	mux.HandleFunc("/api/sms/contacts", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, contacts())
	})
	mux.HandleFunc("/api/sms/thread", func(w http.ResponseWriter, r *http.Request) {
		peer := r.URL.Query().Get("peer")
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		writeJSON(w, 200, thread(peer, limit))
	})
	mux.HandleFunc("/api/sms/send", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Phone   string `json:"phone"`
			Message string `json:"message"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		if in.Phone == "" || in.Message == "" {
			writeJSON(w, 400, map[string]any{"error": "phone/message required"})
			return
		}
		if err := sendSMS(in.Phone, in.Message); err != nil {
			writeJSON(w, 502, map[string]any{"error": err.Error()})
			return
		}
		now := time.Now().Format(time.RFC3339)
		db.add(&smsMessage{Peer: normPeer(in.Phone), Sender: "", Recipient: in.Phone, Content: in.Message,
			Type: 2, Timestamp: now, key: fmt.Sprintf("out|%s|%s|%s", in.Phone, now, hash(in.Message))})
		db.save()
		writeJSON(w, 200, map[string]any{"ok": true, "sent": true, "segments": len(encodeSubmit(in.Phone, in.Message))})
	})
	mux.HandleFunc("/api/sms/messages/", func(w http.ResponseWriter, r *http.Request) {
		id, _ := strconv.ParseInt(strings.TrimPrefix(r.URL.Path, "/api/sms/messages/"), 10, 64)
		ok := db.deleteByID(id, func(idx int) error {
			_, err := atOK(fmt.Sprintf("AT+CMGD=%d", idx), 10*time.Second)
			return err
		})
		writeJSON(w, 200, map[string]any{"ok": ok})
	})
	mux.HandleFunc("/api/sms/status", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"count": len(db.list()), "last_poll_error": lastPollErr})
	})
	mux.HandleFunc("/api/health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"ok": true, "count": len(db.list())})
	})
	log.Fatal(http.ListenAndServe(*listen, mux))
}

// smsStorageUsed 返回模块 SM 存储里已用的条数；解析失败时按“有消息”处理，
// 宁可多扫一轮也不要漏掉新短信。
func smsStorageUsed() int {
	out, err := at("AT+CPMS?", 1500)
	if err != nil {
		return 1
	}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "+CPMS:") {
			continue
		}
		parts := strings.Split(line, ",")
		if len(parts) < 2 {
			break
		}
		n, err := strconv.Atoi(strings.TrimSpace(parts[1]))
		if err != nil {
			return 1
		}
		return n
	}
	return 1
}

// isHexPDU 判断一行是否是合法的十六进制 PDU（跳过 AT 命令回显、+CMGR/OK 等）。
func isHexPDU(line string) bool {
	if len(line) < 2 || len(line)%2 != 0 {
		return false
	}
	for i := 0; i < len(line); i++ {
		c := line[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}
