package main

import (
	"strings"
	"testing"
)

func TestLocalVendorGuard(t *testing.T) {
	base := "VOICE_WEB_UPSTREAM=" + upstream + "\x00VOICE_WEB_CONFIG_FILE=" + vendorConfig + "\x00VOICE_WEB_DEVICE_ID=eth1\x00"
	if selectedDevice([]byte(base)) != "eth1" || selectedDevice([]byte(strings.Replace(base, upstream, "https://example.invalid", 1))) != "" {
		t.Fatal("destination")
	}
	for _, bad := range []string{"", "ERROR", "AT+CLCC", "+CLCC: 1,0,0,0,0\nOK", "+CLCC: 2,1,4,0,0\nOK", "RING\nOK", "+CLCC: truncated\nOK"} {
		if idleCLCC(bad) {
			t.Fatal("unsafe idle")
		}
	}
	for _, ok := range []string{"OK", "+CLCC: 3,0,0,1,0\r\nOK", "+CLCC: 1,0,0,1,0"} {
		if !idleCLCC(ok) {
			t.Fatal("expected data or idle")
		}
	}
	if !selectedDevicePresent(strings.NewReader(`{"devices":[{"id":"eth1"}]}`), "eth1") || selectedDevicePresent(strings.NewReader(`{"devices":[{"id":"eth2"}]}`), "eth1") {
		t.Fatal("device scope")
	}
}
