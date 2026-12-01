package main

import "testing"

// 配置的串口不存在且没有可用候选口时，必须原样返回配置值，避免静默改到
// 其他设备的串口。
func TestResolveATSerialFallsBackToConfigured(t *testing.T) {
	if got := resolveATSerial("/dev/does-not-exist-dj4g"); got != "/dev/does-not-exist-dj4g" {
		t.Fatalf("resolveATSerial = %q, want configured path", got)
	}
}
