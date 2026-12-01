package main

// AT 串口自动探测：模组重新枚举后 ttyUSB 编号可能变化，固定路径会让服务
// 在启动时 log.Fatalf 并反复重启。这里只在配置的串口不存在时探测候选口，
// 用一次 "AT" 握手确认真能通信再使用。参考 mccding/CellBridge 的候选探测
// 与 hei85/vohive-qdc507-nas-docker 的热插拔恢复思路。

import (
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

func serialCandidates() []string {
	var out []string
	for _, pattern := range []string{"/dev/ttyUSB*", "/dev/ttyACM*"} {
		matches, _ := filepath.Glob(pattern)
		sort.Strings(matches)
		out = append(out, matches...)
	}
	return out
}

// probeAT 用一次 AT 握手判断该 tty 是否是可用 AT 口（400ms 超时）。
func probeAT(dev string, timeout time.Duration) bool {
	_ = exec.Command("stty", "-F", dev, "raw", "-echo").Run()
	f, err := os.OpenFile(dev, os.O_RDWR, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	if _, err = f.WriteString("AT\r"); err != nil {
		return false
	}
	done := make(chan bool, 1)
	go func() {
		buf := make([]byte, 256)
		var acc []byte
		deadline := time.Now().Add(timeout)
		for time.Now().Before(deadline) {
			f.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
			n, err := f.Read(buf)
			if n > 0 {
				acc = append(acc, buf[:n]...)
				if strings.Contains(strings.ToUpper(string(acc)), "OK") {
					done <- true
					return
				}
			}
			if err != nil && n == 0 {
				time.Sleep(20 * time.Millisecond)
			}
		}
		done <- false
	}()
	select {
	case ok := <-done:
		return ok
	case <-time.After(timeout + 200*time.Millisecond):
		return false
	}
}

// resolveATSerial 在配置路径不存在时按候选口探测；找不到则返回配置值，
// 让调用方按原逻辑报错（保留现场，不静默改到错误端口）。
func resolveATSerial(configured string) string {
	if _, err := os.Stat(configured); err == nil {
		return configured
	}
	for _, dev := range serialCandidates() {
		if dev == configured {
			continue
		}
		if probeAT(dev, 400*time.Millisecond) {
			return dev
		}
	}
	return configured
}
