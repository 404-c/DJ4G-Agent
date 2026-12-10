package main

import "testing"

func TestIsMMSNotification(t *testing.T) {
	// 来自真机的 MMS 通知（WSP PDU 的可见部分）。
	raw := []byte("\x00\x06\"application/vnd.wap.mms-message\x00J\x00http://szdx.wo.cn/d61SiKsdKOa08.mms?1SiNV5NS60F")
	if !isMMSNotification(raw) {
		t.Fatal("MMS notification not detected")
	}
	if isMMSNotification([]byte("您好！您当前余额为16.85元。")) {
		t.Fatal("plain SMS misdetected as MMS")
	}
	if isMMSNotification([]byte("http://example.com/hello")) {
		t.Fatal("plain URL misdetected as MMS")
	}
}
