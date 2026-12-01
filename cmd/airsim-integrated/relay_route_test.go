package main

import (
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"
)

const routeHeader = "Iface\tDestination\tGateway\tFlags\tRefCnt\tUse\tMetric\tMask\t\tMTU\tWindow\tIRTT\n"

// routeLine 按 /proc/net/route 的列顺序拼一行路由表记录。
func routeLine(iface, destination, gateway, flags, metric string) string {
	return fmt.Sprintf("%s\t%s\t%s\t%s\t0\t0\t%s\t00000000\t0\t0\t0\n", iface, destination, gateway, flags, metric)
}

func TestSelectWANInterface(t *testing.T) {
	tests := []struct {
		name   string
		routes string
		want   string
	}{
		{"空输入", "", ""},
		{"只有表头", routeHeader, ""},
		{
			"只有 ecm0 默认路由",
			routeHeader + routeLine("ecm0", "00000000", "0168A8C0", "0003", "0"),
			"",
		},
		{
			"只有 lo 默认路由",
			routeHeader + routeLine("lo", "00000000", "00000000", "0001", "0"),
			"",
		},
		{
			"蜂窝默认路由被选中",
			routeHeader +
				routeLine("ecm0", "00000000", "0168A8C0", "0003", "0") +
				routeLine("wwan0", "00000000", "00000000", "0003", "100"),
			"wwan0",
		},
		{
			"ecm0 与 wwan0 默认路由并存时排除 ecm0",
			routeHeader +
				routeLine("lo", "00000000", "00000000", "0001", "0") +
				routeLine("ecm0", "00000000", "0168A8C0", "0003", "0") +
				routeLine("usb0", "00000000", "00000000", "0003", "50"),
			"usb0",
		},
		{
			"metric 更小的接口胜出",
			routeHeader +
				routeLine("wwan0", "00000000", "00000000", "0003", "200") +
				routeLine("rmnet_data0", "00000000", "00000000", "0003", "10"),
			"rmnet_data0",
		},
		{
			"metric 相同保留先出现的接口",
			routeHeader +
				routeLine("eth0", "00000000", "00000000", "0003", "10") +
				routeLine("wwan0", "00000000", "00000000", "0003", "10"),
			"eth0",
		},
		{
			"非默认路由被忽略",
			routeHeader + routeLine("wwan0", "0001A8C0", "00000000", "0003", "0"),
			"",
		},
		{
			"未 up 的接口被忽略",
			routeHeader + routeLine("wwan0", "00000000", "00000000", "0002", "10"),
			"",
		},
		{
			"坏 flags 被忽略",
			routeHeader + routeLine("wwan0", "00000000", "00000000", "ZZZZ", "10"),
			"",
		},
		{
			"坏 metric 视为最差、后续接口胜出",
			routeHeader +
				routeLine("wwan0", "00000000", "00000000", "0003", "not-a-number") +
				routeLine("usb0", "00000000", "00000000", "0003", "10"),
			"usb0",
		},
		{
			"只有坏 metric 的接口时仍按上游行为选中",
			routeHeader + routeLine("wwan0", "00000000", "00000000", "0003", "not-a-number"),
			"wwan0",
		},
		{
			"字段不足的坏行被忽略",
			routeHeader + "wwan0\t00000000\n" +
				routeLine("usb0", "00000000", "00000000", "0003", "10"),
			"usb0",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := selectWANInterface(strings.NewReader(test.routes)); got != test.want {
				t.Fatalf("selectWANInterface=%q，期望 %q", got, test.want)
			}
		})
	}
}

func TestRelayBindAllowedPublicTargets(t *testing.T) {
	t.Setenv(relayBindEnvironment, "")
	targets := []string{
		"wss://118.178.109.247/v2/devices/fixture/commands/connect?agent_id=fixture",
		"https://8.8.8.8:443/v1/devices/register",
		"wss://[2606:4700:4700::1111]:443/v2/devices/fixture/commands/connect",
		"118.178.109.247:443",
		"118.178.109.247/v2/devices/fixture/commands/connect",
		"8.8.8.8",
		// RFC 6598 100.64.0.0/10 之外的两侧边界仍是公网地址。
		"https://100.63.255.255:443/v2/devices/fixture/commands/connect",
		"https://100.128.0.1:443/v2/devices/fixture/commands/connect",
	}
	for _, target := range targets {
		if !relayBindAllowed(target) {
			t.Fatalf("公网目标 %q 应允许绑定 WAN 出口", target)
		}
	}
}

func TestRelayBindAllowedPrivateAndTunnelTargets(t *testing.T) {
	t.Setenv(relayBindEnvironment, "")
	targets := []string{
		"https://192.168.31.1:8581/health",
		"192.168.31.1:8581",
		"192.168.31.1/v2/devices/fixture/commands/connect",
		"https://10.1.2.3:443/v1/devices/register",
		"https://172.16.0.1:443/v1/devices/register",
		// RFC 6598 CGNAT / Tailscale 100.64.0.0/10 两端边界。
		"https://100.64.0.1:443/v2/devices/fixture/commands/connect",
		"https://100.127.255.254:443/v2/devices/fixture/commands/connect",
		"https://127.0.0.1:8575/health",
		"https://[::1]:443/health",
		"https://169.254.10.1/health",
		"https://[fe80::1]:443/health",
		// Tailscale IPv6 是 ULA（fc00::/7）。
		"https://[fd7a:115c:a1e0::1]:443/health",
		// Tailscale MagicDNS 域名即使解析不出来也必须排除。
		"wss://mu300.tail1234.ts.net:443/v2/devices/fixture/commands/connect",
		"https://LOCALHOST:19446/health",
		"http://localhost",
		"https://[::]:443/health",
		"",
	}
	for _, target := range targets {
		if relayBindAllowed(target) {
			t.Fatalf("私网/Tailscale 目标 %q 不应绑定 WAN 出口", target)
		}
	}
}

func TestRelayBindAllowedEnvironmentOverride(t *testing.T) {
	t.Setenv(relayBindEnvironment, "0")
	for _, target := range []string{
		"wss://118.178.109.247/v2/devices/fixture/commands/connect",
		"https://8.8.8.8:443",
	} {
		if relayBindAllowed(target) {
			t.Fatalf("AIRSIM_RELAY_BIND=0 时必须强制关闭绑定: %q", target)
		}
	}

	t.Setenv(relayBindEnvironment, "1")
	for _, target := range []string{
		"https://192.168.31.1:8581/health",
		"wss://mu300.tail1234.ts.net:443/v2/devices/fixture/commands/connect",
	} {
		if !relayBindAllowed(target) {
			t.Fatalf("AIRSIM_RELAY_BIND=1 时必须强制开启绑定: %q", target)
		}
	}

	t.Setenv(relayBindEnvironment, " auto ")
	if relayBindAllowed("https://192.168.31.1:8581/health") {
		t.Fatal("非 0/1 的值应按 auto 处理，私网目标不绑定")
	}
	if !relayBindAllowed("https://8.8.8.8:443") {
		t.Fatal("非 0/1 的值应按 auto 处理，公网目标绑定")
	}
}

func TestRelayBindAllowedResolvedHosts(t *testing.T) {
	t.Setenv(relayBindEnvironment, "")
	lookup := func(addresses ...string) func(string) ([]net.IP, error) {
		return func(string) ([]net.IP, error) {
			ips := make([]net.IP, 0, len(addresses))
			for _, address := range addresses {
				ips = append(ips, net.ParseIP(address))
			}
			return ips, nil
		}
	}
	failure := func(string) ([]net.IP, error) { return nil, errors.New("dns failure") }
	tests := []struct {
		name   string
		lookup func(string) ([]net.IP, error)
		want   bool
	}{
		{"解析到公网", lookup("118.178.109.247"), true},
		{"解析到私网", lookup("192.168.31.7"), false},
		{"解析到 CGNAT", lookup("100.100.100.100"), false},
		{"公私混合", lookup("118.178.109.247", "10.0.0.1"), false},
		{"解析失败保持原路由", failure, false},
		{"解析结果为空保持原路由", lookup(), false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := relayBindAllowedWith("wss://relay.example.test/v2/devices/fixture/commands/connect", test.lookup)
			if got != test.want {
				t.Fatalf("relayBindAllowedWith=%v，期望 %v", got, test.want)
			}
		})
	}
}

func TestRelayBindPublicAddressBoundaries(t *testing.T) {
	tests := []struct {
		address string
		want    bool
	}{
		{"118.178.109.247", true},
		{"100.63.255.255", true},
		{"100.64.0.0", false},
		{"100.127.255.255", false},
		{"100.128.0.0", true},
		{"192.168.0.1", false},
		{"10.0.0.1", false},
		{"172.31.255.255", false},
		{"172.32.0.1", true},
		{"127.0.0.1", false},
		{"169.254.0.1", false},
		{"0.0.0.0", false},
		{"::1", false},
		{"fe80::1", false},
		{"fd7a:115c:a1e0::1", false},
		{"2606:4700:4700::1111", true},
	}
	for _, test := range tests {
		if got := relayBindPublicAddress(net.ParseIP(test.address)); got != test.want {
			t.Fatalf("relayBindPublicAddress(%s)=%v，期望 %v", test.address, got, test.want)
		}
	}
}
