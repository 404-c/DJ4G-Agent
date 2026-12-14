package main

import (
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
