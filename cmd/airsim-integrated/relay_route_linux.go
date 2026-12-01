//go:build linux

package main

import (
	"net"
	"syscall"
)

// configureRelayDialer 让 relay 的 TCP 连接绑定到默认路由的 WAN 接口。
// 移植自 kai-wu-cortex/AirSIM 的 module/module-agent/push_route_linux.go
// （configurePushDialer），保持同样的 SO_BINDTODEVICE 行为：读不到 WAN 接口时
// 不绑定；Setsockopt 失败时把错误返回给 Dialer，避免连接从错误出口发出。
func configureRelayDialer(dialer *net.Dialer) {
	dialer.Control = func(_, _ string, raw syscall.RawConn) error {
		interfaceName := detectWANInterface()
		if interfaceName == "" {
			return nil
		}
		var socketError error
		if err := raw.Control(func(fileDescriptor uintptr) {
			socketError = syscall.SetsockoptString(
				int(fileDescriptor), syscall.SOL_SOCKET, syscall.SO_BINDTODEVICE, interfaceName,
			)
		}); err != nil {
			return err
		}
		return socketError
	}
}

// relayWANInterface 返回当前默认路由的 WAN 接口（空表示未找到，调用方应不绑定）。
func relayWANInterface() string {
	return detectWANInterface()
}
