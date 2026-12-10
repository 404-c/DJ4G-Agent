package main

import (
	"strings"
	"testing"
)

// 真机上抓到的彩信通知（WAP Push）原文。
func TestMMSNotifyContent(t *testing.T) {
	raw := "\x00\x06\"application/vnd.wap.mms-message\x00J\x00http://szdx.wo.cn/d61SiKsdKOa08.mms?1SiNV5NS60P\x00\x05\x03\x03\x121068865523101414\x00\x03\tT\x0b"
	out, ok := mmsNotifyContent(raw)
	if !ok {
		t.Fatal("未识别为彩信通知")
	}
	if !strings.Contains(out, "彩信") {
		t.Fatalf("提示缺少彩信字样: %q", out)
	}
	if !strings.Contains(out, "http://szdx.wo.cn/d61SiKsdKOa08.mms") {
		t.Fatalf("下载链接丢失: %q", out)
	}
	if strings.ContainsAny(out, "\x00\x01\x02\x03") {
		t.Fatalf("残留控制字符: %q", out)
	}
}

func TestNormalSMSNotTouched(t *testing.T) {
	if out, ok := mmsNotifyContent("【中国移动】您当前余额为16.85元"); ok || out != "" {
		t.Fatalf("普通短信被误判为彩信: ok=%v out=%q", ok, out)
	}
}
