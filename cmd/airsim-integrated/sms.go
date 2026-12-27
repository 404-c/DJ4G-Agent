package main

// 发送：PDU 模式（GSM7/UCS2 自动选择，长短信带 UDH concat）；接收走 sms_pdu.go。

import (
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	smspdu "github.com/warthog618/sms"
	"github.com/warthog618/sms/encoding/tpdu"
)

var errSMSUnknown = errors.New("短信提交未确认，请勿重复发送")
var smsTarget = regexp.MustCompile(`^\+?[0-9]{3,20}$`)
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

// smsPDUAddress 把用户输入的号码转成 PDU 的 TP-DA（地址 + TOA）。
// warthog618 的 smspdu.To 一律按国际格式（TON=0x91）且不补国家码：
// 本地手机号会被误编成没有国家码的国际号码，
// 网络能受理（CMGS OK）但投递不到；必须转成 +86 国际格式。
// 短号码/服务号（95516、10086 等）用 TON=0x81（unknown）。
func smsPDUAddress(number string) (addr string, toa byte) {
	n := normalizeDialNumber(number)
	if n == "+8610086" {
		return "10086", 0x81
	}
	if strings.HasPrefix(n, "+") {
		return strings.TrimPrefix(n, "+"), 0x91
	}
	digits := strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, n)
	if strings.HasPrefix(digits, "86") && len(digits) >= 12 {
		return digits, 0x91
	}
	if len(digits) == 11 && digits[0] == '1' {
		return "86" + digits, 0x91
	}
	if strings.HasPrefix(digits, "0") && len(digits) >= 10 {
		return "86" + digits[1:], 0x91
	}
	return digits, 0x81
}

// encodeSMSSubmit 把文本切成一组 SMS-SUBMIT PDU（自动选 GSM7/UCS2，
// 超过单条时在每片加 UDH concat 头）。单条不分片；长短信接收方会按 UDH
// 合并成一条显示，而不是收到多条独立短信。
func encodeSMSSubmit(number, text string) ([]tpdu.TPDU, error) {
	phone := normalizeDialNumber(number)
	if !smsTarget.MatchString(phone) {
		return nil, fmt.Errorf("invalid number")
	}
	if strings.TrimSpace(text) == "" {
		return nil, fmt.Errorf("empty message")
	}
	if len([]rune(text)) > 2000 {
		return nil, fmt.Errorf("message too long")
	}
	addr, toa := smsPDUAddress(phone)
	if addr == "" {
		return nil, fmt.Errorf("invalid number")
	}
	pdus, err := smspdu.Encode([]byte(text), smspdu.To("+"+addr))
	if err != nil {
		return nil, err
	}
	if len(pdus) == 0 {
		return nil, fmt.Errorf("no pdu encoded")
	}
	for i := range pdus {
		pdus[i].DA = tpdu.Address{TOA: toa, Addr: addr}
	}
	return pdus, nil
}

var cscaNumberRe = regexp.MustCompile(`(?m)^\+CSCA:\s*"(\+?[0-9]{1,20})"(?:\s*,\s*([0-9]{1,3}))?\s*$`)

func parseSMSC(out string) string {
	m := cscaNumberRe.FindStringSubmatch(out)
	if m == nil {
		return ""
	}
	if m[2] == "145" && !strings.HasPrefix(m[1], "+") {
		return "+" + m[1]
	}
	return m[1]
}

// SIM 卡可能更换。只重试只读的地址查询，绝不猜测旧卡的短信中心或重发 CMGS。
func smscForSend() string {
	for i := 0; i < 2; i++ {
		if out, err := atOK("AT+CSCA?", 3*time.Second); err == nil {
			if n := parseSMSC(out); n != "" {
				return n
			}
		}
	}
	return ""
}

// buildSubmitPDU 把 TPDU 二进制与 SMSC 地址合成 CMGS 要发送的十六进制
// PDU 字符串（含 SMSC 字段），并返回 TPDU 字节数（即 CMGS <length>）。
// SMSC 编码：长度字节(TOA+BCD 字节数) + TOA + 半字节反序 BCD（奇数补 F）。
func buildSubmitPDU(tpduBytes []byte, smsc string) (string, int, error) {
	s := strings.TrimSpace(smsc)
	toa := byte(0x81)
	if strings.HasPrefix(s, "+") {
		toa = 0x91
		s = s[1:]
	}
	s = strings.Map(func(r rune) rune {
		if r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, s)
	if s == "" {
		return "", 0, fmt.Errorf("empty smsc")
	}
	n := (len(s) + 1) / 2
	full := make([]byte, 0, 2+n+len(tpduBytes))
	full = append(full, byte(1+n), toa)
	for i := 0; i < len(s); i += 2 {
		lo := s[i] - '0'
		hi := byte(0x0f)
		if i+1 < len(s) {
			hi = s[i+1] - '0'
		}
		full = append(full, hi<<4|lo)
	}
	full = append(full, tpduBytes...)
	return strings.ToUpper(hex.EncodeToString(full)), len(tpduBytes), nil
}

var smsSubmitMu sync.Mutex

// sendSMS 通过 PDU 模式发送（GSM7/UCS2 自动选择，长短信带 UDH concat）。
// 返回发送的短信条数（分片数）。
func smsFailure(confirmed int, err error) map[string]any {
	msg := "短信未提交，请检查号码、短信中心和模块状态"
	unknown := confirmed > 0 || errors.Is(err, errSMSUnknown)
	switch {
	case confirmed > 0:
		msg = fmt.Sprintf("已有 %d 段提交成功，其余分段未确认，请勿整条重发", confirmed)
	case unknown:
		msg = "短信提交结果未知，请先核对记录，勿重复发送"
	case errors.Is(err, errSMSLine):
		msg = "原短信或发送线路已变化，未提交。请核对 SIM 卡和收件人"
	case errors.Is(err, errSMSBusy):
		msg = "设备忙，未提交本次短信"
	}
	return map[string]any{"sent": false, "segments": confirmed, "uncertain": unknown, "error": msg, "line_changed": errors.Is(err, errSMSLine), "busy": errors.Is(err, errSMSBusy)}
}

var errSMSBusy = errors.New("SMS busy")

func sendSMS(number, text string) (int, error) { return sendSMSOnLine(number, text, smsTargetLine{}) }
func sendSMSOnLine(number, text string, target smsTargetLine) (int, error) {
	// 防止长短信分片交叉发出，也让维护探测识别正在提交的短信。
	if !smsSubmitMu.TryLock() {
		return 0, errSMSBusy
	}
	defer smsSubmitMu.Unlock()
	if modeChanging() {
		return 0, errSMSBusy
	}
	account, err := db.expectedLine(normalizeDialNumber(number), target)
	if err != nil {
		return 0, err
	}
	if err = verifySMSLine(account, at); err != nil {
		return 0, err
	}
	pdus, err := encodeSMSSubmit(number, text)
	if err != nil {
		return 0, err
	}
	// 接收本来就是 PDU 模式，发送也保持 CMGF=0，不再切到文本模式。
	if _, err := atOK("AT+CMGF=0", 3*time.Second); err != nil {
		return 0, fmt.Errorf("CMGF: %w", err)
	}
	smsc := smscForSend()
	if smsc == "" {
		return 0, fmt.Errorf("无法读取当前 SIM 的短信中心，未提交短信")
	}
	for i, p := range pdus {
		b, err := p.MarshalBinary()
		if err != nil {
			return i, fmt.Errorf("segment %d/%d: marshal: %w", i+1, len(pdus), err)
		}
		// CMGS 的 PDU 必须是十六进制 ASCII，且包含 SMSC 字段；sendCMGS
		// 会按 3GPP 27.005 用“TPDU 字节数（不含 SMSC）”作为 <length>。
		pdu, _, err := buildSubmitPDU(b, smsc)
		if err != nil {
			return i, fmt.Errorf("segment %d/%d: build pdu: %w", i+1, len(pdus), err)
		}
		if _, err := modem.sendCMGS(pdu, 60*time.Second, account); err != nil {
			return i, fmt.Errorf("segment %d/%d: %w", i+1, len(pdus), err)
		}
	}
	return len(pdus), nil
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

// Only notify once the full message has been committed.
func notifySMS(m *smsMessage) {
	if m == nil {
		return
	}
	log.Printf("sms received chars=%d", len([]rune(m.Content)))
	debugAdd("sms", "event", "收到短信", "", map[string]string{
		"direction": "incoming",
		"timestamp": m.Timestamp,
		"chars":     strconv.Itoa(len([]rune(m.Content))),
	})
	pushIncomingSMS(m)
}
