package main

import (
	"bytes"
	"encoding/hex"
	"strings"
	"testing"

	smspdu "github.com/warthog618/sms"
	"github.com/warthog618/sms/encoding/tpdu"
)

func decodeSubmit(t *testing.T, p tpdu.TPDU) (segments, seqno, mref int, du string, alpha tpdu.Alphabet) {
	t.Helper()
	b, err := p.MarshalBinary()
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	q := tpdu.TPDU{Direction: tpdu.MO}
	if err := q.UnmarshalBinary(b); err != nil {
		t.Fatalf("unmarshal: %v b=%x", err, b)
	}
	if seg, seq, ref, ok := q.ConcatInfo(); ok {
		segments, seqno, mref = seg, seq, ref
	}
	a, _ := q.Alphabet()
	msg, err := smspdu.Decode([]*tpdu.TPDU{&q})
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	return segments, seqno, mref, string(msg), a
}

func TestEncodeSMSSingle(t *testing.T) {
	pdus, err := encodeSMSSubmit("+8610000000003", "你好，世界")
	if err != nil || len(pdus) != 1 {
		t.Fatalf("pdus=%d err=%v", len(pdus), err)
	}
	seg, _, _, text, alpha := decodeSubmit(t, pdus[0])
	if seg != 0 || text != "你好，世界" || alpha != tpdu.AlphaUCS2 {
		t.Fatalf("seg=%d text=%q alpha=%v", seg, text, alpha)
	}
}

func TestEncodeSMSLongUCS2(t *testing.T) {
	text := strings.Repeat("长短信测试", 30) // 150 Chinese chars → 67+67+16
	pdus, err := encodeSMSSubmit("+8610000000003", text)
	if err != nil {
		t.Fatal(err)
	}
	if len(pdus) != 3 {
		t.Fatalf("want 3 segments, got %d", len(pdus))
	}
	var got strings.Builder
	for i, p := range pdus {
		seg, seq, ref, part, alpha := decodeSubmit(t, p)
		if seg != 3 || seq != i+1 || alpha != tpdu.AlphaUCS2 {
			t.Fatalf("seg=%d seq=%d ref=%d alpha=%v", seg, seq, ref, alpha)
		}
		got.WriteString(part)
	}
	if got.String() != text {
		t.Fatalf("concat text mismatch: %d vs %d", len(got.String()), len(text))
	}
}

func TestEncodeSMSLongGSM7(t *testing.T) {
	text := strings.Repeat("A", 200) // 153+47, GSM7
	pdus, err := encodeSMSSubmit("+8610000000003", text)
	if err != nil {
		t.Fatal(err)
	}
	if len(pdus) != 2 {
		t.Fatalf("want 2 segments, got %d", len(pdus))
	}
	for i, p := range pdus {
		seg, seq, _, _, alpha := decodeSubmit(t, p)
		if seg != 2 || seq != i+1 {
			t.Fatalf("seg=%d seq=%d", seg, seq)
		}
		if alpha != tpdu.Alpha7Bit {
			t.Fatalf("alpha=%v want GSM7", alpha)
		}
	}
}

func TestBuildSubmitPDUIncludesSMSC(t *testing.T) {
	pdus, err := encodeSMSSubmit("+8610000000003", "测试")
	if err != nil || len(pdus) != 1 {
		t.Fatalf("pdus=%d err=%v", len(pdus), err)
	}
	b, err := pdus[0].MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	hexStr, tpduLen, err := buildSubmitPDU(b, "+8600000000001")
	if err != nil {
		t.Fatal(err)
	}
	if tpduLen != len(b) {
		t.Fatalf("tpduLen=%d want %d", tpduLen, len(b))
	}
	raw, err := hex.DecodeString(hexStr)
	if err != nil {
		t.Fatalf("not hex: %v", err)
	}
	// 1 字节 SMSC 长度 + 8 字节 SMSC（TOA+7 字节 BCD）+ TPDU。
	wantPrefix := []byte{0x08, 0x91, 0x68, 0x00, 0x00, 0x00, 0x00, 0x00, 0xf1}
	if len(raw) != len(wantPrefix)+len(b) || !bytes.Equal(raw[:len(wantPrefix)], wantPrefix) {
		t.Fatalf("bad SMSC prefix: %x", raw[:min(len(raw), 10)])
	}
	// sendCMGS 的 <length> = 总字节 - 1 - SMSC 字节数，必须正好是 TPDU 长度。
	if got := len(raw) - 1 - int(raw[0]); got != len(b) {
		t.Fatalf("CMGS length=%d want %d", got, len(b))
	}
	if !bytes.Equal(raw[len(wantPrefix):], b) {
		t.Fatalf("TPDU payload mismatch")
	}
	q := tpdu.TPDU{Direction: tpdu.MO}
	if err := q.UnmarshalBinary(raw[len(wantPrefix):]); err != nil {
		t.Fatalf("submitted TPDU unreadable: %v", err)
	}
}

func TestBuildSubmitPDUNormalizesSMSC(t *testing.T) {
	b := []byte{0x01, 0x00}
	got, _, err := buildSubmitPDU(b, "8600000000001")
	if err != nil {
		t.Fatal(err)
	}
	// 不带 + 时按国内号码处理（TOA=0x81），BCD 与带 + 时一致。
	if !strings.HasPrefix(got, "0881680000000000F1") {
		t.Fatalf("bad national SMSC prefix: %s", got)
	}
	if _, _, err := buildSubmitPDU(b, "abc"); err == nil {
		t.Fatal("empty sanitized SMSC should error")
	}
}

func TestSMSPDUAddressNormalization(t *testing.T) {
	cases := []struct {
		in   string
		addr string
		toa  byte
	}{
		{"10000000001", "8610000000001", 0x91},
		{"+8610000000001", "8610000000001", 0x91},
		{"8610000000001", "8610000000001", 0x91},
		{"10000000002", "8610000000002", 0x91},
		{"0571-88887777", "8657188887777", 0x91},
		{"95516", "95516", 0x81},
		{"10086", "10086", 0x81},
	}
	for _, c := range cases {
		addr, toa := smsPDUAddress(c.in)
		if addr != c.addr || toa != c.toa {
			t.Errorf("%s -> (%q,%#x), want (%q,%#x)", c.in, addr, toa, c.addr, c.toa)
		}
	}
}

func TestEncodeSMSNationalMobileDA(t *testing.T) {
	pdus, err := encodeSMSSubmit("10000000001", "测试")
	if err != nil || len(pdus) != 1 {
		t.Fatalf("pdus=%d err=%v", len(pdus), err)
	}
	b, err := pdus[0].MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	q := tpdu.TPDU{Direction: tpdu.MO}
	if err := q.UnmarshalBinary(b); err != nil {
		t.Fatal(err)
	}
	if q.DA.TOA != 0x91 || q.DA.Addr != "8610000000001" || q.DA.Number() != "+8610000000001" {
		t.Fatalf("DA=%+v number=%q", q.DA, q.DA.Number())
	}
}

func TestEncodeSMSShortCodeDA(t *testing.T) {
	pdus, err := encodeSMSSubmit("95516", "测试")
	if err != nil || len(pdus) != 1 {
		t.Fatalf("pdus=%d err=%v", len(pdus), err)
	}
	b, _ := pdus[0].MarshalBinary()
	q := tpdu.TPDU{Direction: tpdu.MO}
	if err := q.UnmarshalBinary(b); err != nil {
		t.Fatal(err)
	}
	if q.DA.TOA != 0x81 || q.DA.Addr != "95516" {
		t.Fatalf("DA=%+v", q.DA)
	}
}
