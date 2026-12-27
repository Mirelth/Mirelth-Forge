package browser

import (
	"fmt"
	"net"
	"net/url"
	"strings"
)

var (
	metadataIPv4 = net.ParseIP("169.254.169.254")
	metadataIPv6 = net.ParseIP("fd00:ec2::254")
)

// IsLoopbackHost reports whether host is localhost, a *.localhost name, or a
// loopback IP literal (127.0.0.0/8, ::1, ::ffff:127.0.0.0/8).
func IsLoopbackHost(host string) bool {
	h := strings.ToLower(strings.Trim(strings.TrimSpace(host), "[]"))
	if h == "" {
		return false
	}
	if h == "localhost" || strings.HasSuffix(h, ".localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// IsMetadataIP reports whether ip is a well-known cloud metadata endpoint
// (AWS/GCP/Azure 169.254.169.254, AWS IPv6 fd00:ec2::254).
func IsMetadataIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	return ip.Equal(metadataIPv4) || ip.Equal(metadataIPv6)
}

// PermanentlyBlockedIP reports addresses that stay blocked even when loopback
// has been explicitly authorized: cloud metadata, link-local (169.254.0.0/16,
// fe80::/10), private RFC1918/ULA, CGNAT, reserved and multicast ranges.
func PermanentlyBlockedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip.IsLoopback() {
		return false
	}
	return !isPublicIP(ip)
}

// CheckOpenURL validates a top-level browser navigation URL against the same
// policy the browser Session enforces. It lets the tool layer reject forbidden
// destinations before touching a driver and makes the policy directly testable.
// Loopback is allowed only when allowLoopback is true; cloud metadata,
// link-local, private and reserved ranges are rejected unconditionally.
func CheckOpenURL(raw string, allowLoopback bool) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u == nil {
		return fmt.Errorf("拒绝访问：无效的 URL %q", raw)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		if scheme == "" && strings.TrimSpace(u.Hostname()) == "" {
			return fmt.Errorf("拒绝访问：无效的 URL %q", raw)
		}
		return fmt.Errorf("拒绝访问：仅支持 http/https 地址（收到协议 %q）", u.Scheme)
	}
	if strings.TrimSpace(u.Hostname()) == "" {
		return fmt.Errorf("拒绝访问：无效的 URL %q", raw)
	}
	host := strings.Trim(strings.TrimSpace(u.Hostname()), "[]")
	if IsLoopbackHost(host) {
		if allowLoopback {
			return nil
		}
		return fmt.Errorf("拒绝访问：回环/本机地址 %s 默认被拦截；本地 Web 开发自验需显式启用 --browser-allow-loopback（或 FORGE_BROWSER_ALLOW_LOOPBACK=1）", host)
	}
	if ip := net.ParseIP(host); ip != nil {
		if IsMetadataIP(ip) {
			return fmt.Errorf("拒绝访问：云元数据地址 %s 永久拦截（不可通过任何开关授权）", host)
		}
		if PermanentlyBlockedIP(ip) {
			return fmt.Errorf("拒绝访问：内网/链路本地/保留地址 %s 永久拦截（私有网段、链路本地与云元数据不可授权访问）", host)
		}
	}
	return nil
}
