package main

import (
	"bufio"
	"io"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
)

// selectWANInterface 从 /proc/net/route 的文本里选择默认路由使用的 WAN 接口，
// 刻意排除 iPhone 直连的 ECM 网卡和 lo。返回空字符串表示调用方应保持系统
// 默认路由，不要把连接绑定到可能错误的接口上。
//
// 移植自 kai-wu-cortex/AirSIM 的 module/module-agent/push_route.go
// （selectPushWANInterface），行为保持一致：只认默认路由（Destination 全 0）、
// 接口处于 up 状态（Flags 最低位为 1），按 metric 最小选择。
func selectWANInterface(reader io.Reader) string {
	scanner := bufio.NewScanner(reader)
	selected := ""
	bestMetric := int(^uint(0) >> 1)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 8 || fields[1] != "00000000" {
			continue
		}
		interfaceName := fields[0]
		if interfaceName == "ecm0" || interfaceName == "lo" {
			continue
		}
		flags, err := strconv.ParseUint(fields[3], 16, 32)
		if err != nil || flags&0x1 == 0 {
			continue
		}
		metric, err := strconv.Atoi(fields[6])
		if err != nil {
			metric = bestMetric
		}
		if selected == "" || metric < bestMetric {
			selected = interfaceName
			bestMetric = metric
		}
	}
	return selected
}

// detectWANInterface 读取实机路由表；读取失败时返回空，保持系统默认路由。
func detectWANInterface() string {
	file, err := os.Open("/proc/net/route")
	if err != nil {
		return ""
	}
	defer file.Close()
	return selectWANInterface(file)
}

// relayBindEnvironment 控制 relay 出口绑定策略：0 强制关闭、1 强制开启，
// 留空或其他值按 auto 处理（只对公网目标绑定）。
const relayBindEnvironment = "AIRSIM_RELAY_BIND"

// relayBindAllowed 判断发往 target 的连接是否应绑定到默认路由的 WAN 接口。
// 双 WAN/Tailscale 场景下，公网 relay 绑定 WAN 可以避免出口 DRIFT；但目标本身
// 位于 Tailscale/CGNAT、私网、回环或 link-local 时必须保持系统路由，否则会把
// 本机/隧道链路劫持到蜂窝出口。
func relayBindAllowed(target string) bool {
	return relayBindAllowedWith(target, net.LookupIP)
}

// relayBindAllowedWith 与 relayBindAllowed 相同，但 DNS 解析可注入，便于测试。
func relayBindAllowedWith(target string, lookup func(string) ([]net.IP, error)) bool {
	switch strings.TrimSpace(os.Getenv(relayBindEnvironment)) {
	case "0":
		return false
	case "1":
		return true
	}
	host := relayTargetHost(target)
	if host == "" {
		return false
	}
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	// Tailscale MagicDNS 的 *.ts.net 一定走隧道，不能绑定到物理 WAN 出口。
	if host == "localhost" || strings.HasSuffix(host, ".ts.net") {
		return false
	}
	if ip := net.ParseIP(host); ip != nil {
		return relayBindPublicAddress(ip)
	}
	// 解析失败或解析结果里出现任一非公网地址时不绑定：宁可保持原路由，
	// 也不要把发往私网/隧道的连接锁到错误接口。
	addresses, err := lookup(host)
	if err != nil || len(addresses) == 0 {
		return false
	}
	for _, ip := range addresses {
		if !relayBindPublicAddress(ip) {
			return false
		}
	}
	return true
}

// relayTargetHost 从完整 URL 或 host[:port] 中取出主机名；无法解析时返回空。
func relayTargetHost(target string) string {
	target = strings.TrimSpace(target)
	if target == "" {
		return ""
	}
	if strings.Contains(target, "://") {
		parsed, err := url.Parse(target)
		if err != nil {
			return ""
		}
		return parsed.Hostname()
	}
	if index := strings.IndexAny(target, "/?#"); index >= 0 {
		target = target[:index]
	}
	if host, _, err := net.SplitHostPort(target); err == nil {
		return host
	}
	return strings.TrimSuffix(strings.TrimPrefix(target, "["), "]")
}

// relayBindPublicAddress 判断地址是否为可直接走默认路由的公网地址。
func relayBindPublicAddress(ip net.IP) bool {
	if ip == nil || ip.IsUnspecified() || ip.IsLoopback() || ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() {
		return false
	}
	// RFC 6598 100.64.0.0/10 是运营商级 NAT / Tailscale 常用地址段，
	// Go 的 IsPrivate 不覆盖，必须显式排除。
	if v4 := ip.To4(); v4 != nil && v4[0] == 100 && v4[1]&0xc0 == 0x40 {
		return false
	}
	return true
}
