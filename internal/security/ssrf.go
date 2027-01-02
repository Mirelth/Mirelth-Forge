package security

import "net"

var (
	// IPv4 special-purpose / non-public CIDRs beyond net.IP predicates.
	cidrIPv4ThisNetwork   = mustParseCIDR("0.0.0.0/8")       // RFC 1122
	cidrIPv4CGNAT         = mustParseCIDR("100.64.0.0/10")   // RFC 6598
	cidrIPv4IETFProtocol  = mustParseCIDR("192.0.0.0/24")    // RFC 6890
	cidrIPv4Benchmarking  = mustParseCIDR("198.18.0.0/15")   // RFC 2544
	cidrIPv4Reserved      = mustParseCIDR("240.0.0.0/4")     // RFC 1112 / includes 255.255.255.255/32

	// IPv6 special-purpose / transition / documentation CIDRs.
	cidrIPv6NAT64WellKnown = mustParseCIDR("64:ff9b::/96")    // RFC 6052
	cidrIPv6NAT64Local     = mustParseCIDR("64:ff9b:1::/48")  // RFC 8215
	cidrIPv6Teredo         = mustParseCIDR("2001::/32")       // RFC 4380
	cidrIPv6Doc            = mustParseCIDR("2001:db8::/32")   // RFC 3849
	cidrIPv66to4           = mustParseCIDR("2002::/16")       // RFC 3056
	cidrIPv6V4Compatible   = mustParseCIDR("::/96")           // RFC 4291 (deprecated IPv4-compatible)
)

func mustParseCIDR(s string) *net.IPNet {
	_, n, err := net.ParseCIDR(s)
	if err != nil {
		panic("security: invalid CIDR " + s + ": " + err.Error())
	}
	return n
}

// IsBlockedSSRFIP reports whether ip is nil or falls into any non-public,
// special-purpose, transition, or internal address range that must be blocked
// for SSRF protection.
func IsBlockedSSRFIP(ip net.IP) bool {
	if ip == nil {
		return true
	}

	// Unwrap IPv4 and IPv4-mapped IPv6 (::ffff:0:0/96) first.
	if v4 := ip.To4(); v4 != nil {
		return isBlockedSSRFIPv4(v4)
	}

	v6 := ip.To16()
	if v6 == nil {
		return true
	}

	if v6.IsUnspecified() ||
		v6.IsLoopback() ||
		v6.IsPrivate() ||
		v6.IsLinkLocalUnicast() ||
		v6.IsLinkLocalMulticast() ||
		v6.IsMulticast() {
		return true
	}

	if cidrIPv6NAT64WellKnown.Contains(v6) ||
		cidrIPv6NAT64Local.Contains(v6) ||
		cidrIPv6Teredo.Contains(v6) ||
		cidrIPv6Doc.Contains(v6) ||
		cidrIPv66to4.Contains(v6) ||
		cidrIPv6V4Compatible.Contains(v6) {
		return true
	}

	return false
}

func isBlockedSSRFIPv4(v4 net.IP) bool {
	if v4.IsUnspecified() ||
		v4.IsLoopback() ||
		v4.IsPrivate() ||
		v4.IsLinkLocalUnicast() ||
		v4.IsLinkLocalMulticast() ||
		v4.IsMulticast() {
		return true
	}

	if cidrIPv4ThisNetwork.Contains(v4) ||
		cidrIPv4CGNAT.Contains(v4) ||
		cidrIPv4IETFProtocol.Contains(v4) ||
		cidrIPv4Benchmarking.Contains(v4) ||
		cidrIPv4Reserved.Contains(v4) {
		return true
	}

	return false
}

// IsPublicSSRFIP reports whether ip is non-nil and not blocked by IsBlockedSSRFIP.
func IsPublicSSRFIP(ip net.IP) bool {
	return ip != nil && !IsBlockedSSRFIP(ip)
}
