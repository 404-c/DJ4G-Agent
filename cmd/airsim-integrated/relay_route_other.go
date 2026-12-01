//go:build !linux

package main

import "net"

// configureRelayDialer 在非 Linux 平台没有 SO_BINDTODEVICE，保持默认路由。
func configureRelayDialer(_ *net.Dialer) {}

// relayWANInterface 在非 Linux 平台没有 SO_BINDTODEVICE，返回空表示不绑定。
func relayWANInterface() string { return "" }
