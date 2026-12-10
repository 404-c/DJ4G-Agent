package main

// 接收端 PDU 解码：采用 hideck 同款 warthog618/sms 库，配合按声明长度裁剪和
// GSM7 填充位归一化，长短信分片信息（UDH concat）由库给出。

import (
	"bytes"
	"fmt"
	"strings"
	"time"

	smspdu "github.com/warthog618/sms"
	"github.com/warthog618/sms/encoding/tpdu"
)

type concatInfo struct {
	IsConcat bool
	Ref      int
	Total    int
	Seq      int
}

func deliverTPDULayout(tpduBytes []byte) (dcs byte, udl int, udOffset int, udOctets int, alphabet tpdu.Alphabet, ok bool) {
	if len(tpduBytes) < 1 || tpduBytes[0]&0x03 != 0 {
		return 0, 0, 0, 0, 0, false
	}
	i := 1
	if i+2 > len(tpduBytes) {
		return 0, 0, 0, 0, 0, false
	}
	oaLen := int(tpduBytes[i])
	i += 2
	oaOctets := (oaLen + 1) / 2
	if i+oaOctets > len(tpduBytes) {
		return 0, 0, 0, 0, 0, false
	}
	i += oaOctets
	if i+10 > len(tpduBytes) {
		return 0, 0, 0, 0, 0, false
	}
	dcs = tpduBytes[i+1]
	i += 2 + 7
	udl = int(tpduBytes[i])
	i++
	var err error
	alphabet, err = tpdu.DCS(dcs).Alphabet()
	if err != nil {
		return 0, 0, 0, 0, 0, false
	}
	udOctets = udl
	if alphabet == tpdu.Alpha7Bit {
		udOctets = (udl*7 + 7) / 8
	}
	if i+udOctets > len(tpduBytes) {
		return 0, 0, 0, 0, 0, false
	}
	return dcs, udl, i, udOctets, alphabet, true
}

func trimDeliverTPDU(tpduBytes []byte) []byte {
	_, _, udOffset, udOctets, _, ok := deliverTPDULayout(tpduBytes)
	if !ok {
		return tpduBytes
	}
	want := udOffset + udOctets
	if want >= len(tpduBytes) {
		return tpduBytes
	}
	return tpduBytes[:want]
}

func normalizeGSM7SpareBits(tpduBytes []byte) []byte {
	_, udl, udOffset, udOctets, alphabet, ok := deliverTPDULayout(tpduBytes)
	if !ok || alphabet != tpdu.Alpha7Bit || udl == 0 || udOctets == 0 {
		return tpduBytes
	}
	want := udOffset + udOctets
	if want > len(tpduBytes) {
		return tpduBytes
	}
	usedBits := (udl * 7) % 8
	if usedBits == 0 {
		return tpduBytes
	}
	mask := byte((1 << usedBits) - 1)
	last := want - 1
	if tpduBytes[last]&^mask == 0 {
		return tpduBytes
	}
	out := append([]byte(nil), tpduBytes...)
	out[last] &= mask
	return out
}

// decodeATDeliver 解码来自 AT 存储的完整 PDU（含 SMSC 前缀）。
func decodeATDeliver(fullPDU []byte) (sender, text string, ts time.Time, concat concatInfo, err error) {
	if len(fullPDU) < 2 || 1+int(fullPDU[0]) >= len(fullPDU) {
		return "", "", time.Time{}, concatInfo{}, fmt.Errorf("invalid SMSC length")
	}
	tpduBytes := trimDeliverTPDU(fullPDU[1+int(fullPDU[0]):])
	tpduBytes = normalizeGSM7SpareBits(tpduBytes)
	t, uerr := smspdu.Unmarshal(tpduBytes)
	if uerr != nil {
		return "", "", time.Time{}, concatInfo{}, uerr
	}
	msg, derr := smspdu.Decode([]*tpdu.TPDU{t})
	if derr != nil {
		return "", "", time.Time{}, concatInfo{}, derr
	}
	if t.UDH != nil {
		if seg, seq, ref, ok := t.UDH.ConcatInfo8(); ok && seg > 1 {
			concat = concatInfo{IsConcat: true, Ref: ref, Total: seg, Seq: seq}
		} else if seg, seq, ref, ok := t.UDH.ConcatInfo16(); ok && seg > 1 {
			concat = concatInfo{IsConcat: true, Ref: ref, Total: seg, Seq: seq}
		}
	}
	text = strings.ToValidUTF8(string(msg), "")
	// WAP Push 彩信通知（application/vnd.wap.mms-message + mms 下载 URL）：
	// 网关不实现 MMS 下载，原样上报会把 MIME/URL 当短信内容显示。这里统一
	// 换成可读提示，避免 iPhone 上出现乱码般的通知文本。
	if isMMSNotification(msg) {
		text = "[彩信通知] 网关不支持下载彩信，此条仅为通知"
	}
	return t.OA.Number(), text, t.SCTS.Time, concat, nil
}

// isMMSNotification 判断原始短信负载是否是 MMS 通知（WAP Push）。
// MMS 通知的 WSP 内容以 application/vnd.wap.mms-message 开头，后面通常跟
// http://...mms?... 下载地址；普通短信不会同时包含这两个特征。
func isMMSNotification(raw []byte) bool {
	if bytes.Contains(raw, []byte("application/vnd.wap.mms-message")) {
		return true
	}
	return bytes.Contains(raw, []byte("http")) && bytes.Contains(raw, []byte(".mms?"))
}
