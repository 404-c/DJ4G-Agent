package main

import (
	"log"
	"net"
	"os"
	"path/filepath"
	"strings"
)

// lanIP 是设备在局域网里的 IPv4，启动时按下面的顺序自动确定：
//  1. AIRSIM_LAN_IP（显式覆盖）
//  2. --interface 指定的接口（默认 br-lan）的 IPv4
//  3. 第一个非回环 IPv4
//
// 这样同一个二进制在不同网段（192.168.31.1 / 192.168.1.1 / 10.0.0.1）都能用，
// 不需要重新编译。
var lanIP = detectLANIP()

func detectLANIP() string {
	if v := strings.TrimSpace(os.Getenv("AIRSIM_LAN_IP")); v != "" {
		log.Printf("lan-ip: %s (AIRSIM_LAN_IP)", v)
		return v
	}
	iface := argValue("interface")
	if iface == "" {
		iface = "br-lan"
	}
	if ip := interfaceIPv4(iface); ip != "" {
		log.Printf("lan-ip: %s (%s)", ip, iface)
		return ip
	}
	if ip := firstNonLoopbackIPv4(); ip != "" {
		log.Printf("lan-ip: %s (fallback; set AIRSIM_LAN_IP or --interface to pin it)", ip)
		return ip
	}
	log.Printf("lan-ip: no IPv4 found, falling back to 127.0.0.1")
	return "127.0.0.1"
}

func argValue(name string) string {
	for i, a := range os.Args {
		if a == "--"+name || a == "-"+name {
			if i+1 < len(os.Args) {
				return os.Args[i+1]
			}
		}
		if strings.HasPrefix(a, "--"+name+"=") {
			return strings.TrimPrefix(a, "--"+name+"=")
		}
	}
	return ""
}

func interfaceIPv4(name string) string {
	ifc, err := net.InterfaceByName(name)
	if err != nil {
		return ""
	}
	addrs, err := ifc.Addrs()
	if err != nil {
		return ""
	}
	for _, a := range addrs {
		ipnet, ok := a.(*net.IPNet)
		if !ok {
			continue
		}
		if v4 := ipnet.IP.To4(); v4 != nil && !v4.IsLoopback() {
			return v4.String()
		}
	}
	return ""
}

func firstNonLoopbackIPv4() string {
	ifaces, err := net.Interfaces()
	if err != nil {
		return ""
	}
	for _, ifc := range ifaces {
		if ifc.Flags&net.FlagUp == 0 || ifc.Flags&net.FlagLoopback != 0 {
			continue
		}
		if ip := interfaceIPv4(ifc.Name); ip != "" {
			return ip
		}
	}
	return ""
}

// 证书自动发现：不同设备/证书工具的落盘位置不同，按常见路径依次找，
// 可用 AIRSIM_TLS_CERT / AIRSIM_TLS_KEY 显式指定。
var (
	certFile, keyFile = resolveCertificate()
)

func resolveCertificate() (string, string) {
	if c := strings.TrimSpace(os.Getenv("AIRSIM_TLS_CERT")); c != "" {
		return c, strings.TrimSpace(os.Getenv("AIRSIM_TLS_KEY"))
	}
	candidates := []string{
		"/etc/ssl/acme/dj4g.fullchain.crt",
		"/etc/ssl/acme/dj4g.crt",
	}
	for _, pat := range []string{
		"/etc/ssl/acme/*.fullchain.crt",
		"/etc/ssl/acme/*.crt",
		"/etc/acme/*/fullchain.cer",
	} {
		if m, _ := filepath.Glob(pat); len(m) > 0 {
			candidates = append(candidates, m...)
		}
	}
	for _, cert := range candidates {
		key := certificateKeyPath(cert)
		if key == "" {
			continue
		}
		if fileExists(cert) && fileExists(key) {
			log.Printf("tls: using certificate %s", cert)
			return cert, key
		}
	}
	log.Printf("tls: no certificate found (set AIRSIM_TLS_CERT/AIRSIM_TLS_KEY or AIRSIM_TLS_OPTIONAL=1 for LAN-only)")
	return "", ""
}

// certificateKeyPath 从证书路径推导私钥路径，覆盖 acme.sh 与常见命名：
//
//	/etc/ssl/acme/x.fullchain.crt → /etc/ssl/acme/x.key
//	/etc/ssl/acme/x.crt           → /etc/ssl/acme/x.key
//	/etc/acme/x_ecc/fullchain.cer → /etc/acme/x_ecc/x.key
func certificateKeyPath(cert string) string {
	base := filepath.Base(cert)
	dir := filepath.Dir(cert)
	switch {
	case strings.HasSuffix(base, ".fullchain.crt"):
		return filepath.Join(dir, strings.TrimSuffix(base, ".fullchain.crt")+".key")
	case strings.HasSuffix(base, ".crt"):
		return filepath.Join(dir, strings.TrimSuffix(base, ".crt")+".key")
	case base == "fullchain.cer" || strings.HasSuffix(base, ".cer"):
		parent := filepath.Base(dir)
		parent = strings.TrimSuffix(parent, "_ecc")
		parent = strings.TrimSuffix(parent, "_ecc")
		if parent != "" && parent != "." && parent != "/" {
			return filepath.Join(dir, parent+".key")
		}
		return filepath.Join(dir, "privkey.pem")
	}
	return ""
}

func fileExists(path string) bool {
	st, err := os.Stat(path)
	return err == nil && st.Mode().IsRegular()
}

// relayEnabled 自动决定是否启动云端 Relay：显式关闭优先；没有证书不启动；
// 只有存在推送注册/relay 配置（push.json、relay-upstream 或 AIRSIM_RELAY_UPSTREAM）才启动。
func relayEnabled() bool {
	if os.Getenv("AIRSIM_RELAY_DISABLE") == "1" || relayBaseURL() == "" {
		return false
	}
	if certFile == "" || keyFile == "" {
		return false
	}
	dataDir := envOr("AIRSIM_DATA_DIR", "/opt/airsim/data")
	if fileExists(filepath.Join(dataDir, "push.json")) || fileExists(filepath.Join(dataDir, "relay-upstream")) {
		return true
	}
	return strings.TrimSpace(os.Getenv("AIRSIM_RELAY_UPSTREAM")) != ""
}
