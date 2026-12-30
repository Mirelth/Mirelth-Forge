package security

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// egressProxyArg turns the forge binary into the loopback egress proxy. The
// sandbox wrapper spawns it before applying any restriction (so the proxy stays
// unrestricted), then points the sandboxed command's proxy environment at the
// address printed on the helper's stdout.
const egressProxyArg = "__forge-egress-proxy"

// egressAllowEnv is the environment fallback for the egress allowlist. Entries
// are comma or whitespace separated host[:port] values; "*.example.com" matches
// any subdomain.
const egressAllowEnv = "FORGE_SANDBOX_EGRESS_ALLOW"

const egressProxyHandshakeTimeout = 30 * time.Second

// EgressRule is one parsed allowlist entry. A zero port means any port.
type EgressRule struct {
	Host     string
	Wildcard bool
	Port     int
}

// EgressPolicy is the parsed egress allowlist. The zero policy denies every
// destination, which is what a network-denied sandbox wants by default.
type EgressPolicy struct {
	rules []EgressRule
}

// ParseEgressPolicy parses allowlist entries. Invalid entries are returned so
// the plan note can state that they were ignored instead of silently dropping
// them.
func ParseEgressPolicy(entries []string) (EgressPolicy, []string) {
	var policy EgressPolicy
	var invalid []string
	for _, raw := range entries {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			continue
		}
		rule, err := parseEgressRule(entry)
		if err != nil {
			invalid = append(invalid, entry)
			continue
		}
		policy.rules = append(policy.rules, rule)
	}
	return policy, invalid
}

// Len reports how many rules the policy holds.
func (p EgressPolicy) Len() int { return len(p.rules) }

// Empty reports whether the policy permits nothing.
func (p EgressPolicy) Empty() bool { return len(p.rules) == 0 }

// Allows reports whether host:port may be reached through the proxy. Hosts are
// compared case-insensitively after stripping a trailing dot; wildcard rules
// ("*.example.com") match every subdomain but not the bare parent domain.
func (p EgressPolicy) Allows(host string, port int) bool {
	h := normalizeEgressHost(host)
	if h == "" || port < 0 || port > 65535 {
		return false
	}
	for _, rule := range p.rules {
		if rule.Port != 0 && rule.Port != port {
			continue
		}
		if rule.Wildcard {
			if strings.HasSuffix(h, "."+rule.Host) {
				return true
			}
			continue
		}
		if h == rule.Host {
			return true
		}
	}
	return false
}

// String renders the policy for notes: the rule count plus the first few
// entries, so a misconfiguration is visible instead of guessed.
func (p EgressPolicy) String() string {
	if len(p.rules) == 0 {
		return "空（全部拒绝）"
	}
	shown := make([]string, 0, 3)
	for i, rule := range p.rules {
		if i == 3 {
			shown = append(shown, "…")
			break
		}
		entry := rule.Host
		if rule.Wildcard {
			entry = "*." + entry
		}
		if rule.Port != 0 {
			entry += ":" + strconv.Itoa(rule.Port)
		}
		shown = append(shown, entry)
	}
	return fmt.Sprintf("%d 项（%s）", len(p.rules), strings.Join(shown, ", "))
}

func parseEgressRule(entry string) (EgressRule, error) {
	host, portText := entry, ""
	if h, p, err := net.SplitHostPort(entry); err == nil {
		host, portText = h, p
	} else if strings.Count(entry, ":") == 1 {
		// host:port without brackets; a bare IPv6 literal has more colons and
		// falls through as a host-only rule.
		host, portText, _ = strings.Cut(entry, ":")
	}
	host = normalizeEgressHost(host)
	wildcard := false
	if strings.HasPrefix(host, "*.") {
		wildcard = true
		host = strings.TrimPrefix(host, "*.")
	}
	if strings.Contains(host, "*") {
		return EgressRule{}, fmt.Errorf("通配符只支持 *. 前缀：%s", entry)
	}
	if host == "" || strings.ContainsAny(host, " /\\") {
		return EgressRule{}, fmt.Errorf("无效域名：%s", entry)
	}
	port := 0
	if portText != "" {
		n, err := strconv.Atoi(strings.TrimSpace(portText))
		if err != nil || n < 1 || n > 65535 {
			return EgressRule{}, fmt.Errorf("无效端口：%s", entry)
		}
		port = n
	}
	return EgressRule{Host: host, Wildcard: wildcard, Port: port}, nil
}

// normalizeEgressHost lower-cases a host and removes the decoration that makes
// equivalent destinations compare unequal ("." suffix, IPv6 brackets).
func normalizeEgressHost(host string) string {
	h := strings.TrimSpace(host)
	h = strings.TrimPrefix(h, "[")
	h = strings.TrimSuffix(h, "]")
	h = strings.ToLower(h)
	return strings.TrimSuffix(h, ".")
}

var (
	egressAllowlistMu sync.RWMutex
	egressAllowlist   []string
)

// SetEgressAllowlist installs the process-wide default egress allowlist from a
// comma or whitespace separated string. An empty value clears the override and
// falls back to FORGE_SANDBOX_EGRESS_ALLOW.
func SetEgressAllowlist(raw string) {
	egressAllowlistMu.Lock()
	defer egressAllowlistMu.Unlock()
	egressAllowlist = splitEgressAllowlist(raw)
}

// EgressAllowlist reports the effective default allowlist (explicit value
// first, then the environment fallback).
func EgressAllowlist() []string {
	return defaultEgressAllowlist()
}

func splitEgressAllowlist(raw string) []string {
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ';' || r == ' ' || r == '\t' || r == '\n' || r == '\r'
	})
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		if v := strings.TrimSpace(f); v != "" {
			out = append(out, v)
		}
	}
	return out
}

func defaultEgressAllowlist() []string {
	egressAllowlistMu.RLock()
	defer egressAllowlistMu.RUnlock()
	if len(egressAllowlist) > 0 {
		return append([]string{}, egressAllowlist...)
	}
	if raw := strings.TrimSpace(os.Getenv(egressAllowEnv)); raw != "" {
		return splitEgressAllowlist(raw)
	}
	return nil
}

// resolveEgressPolicy combines the per-call allowlist with the process default.
func resolveEgressPolicy(opts SandboxOptions) (EgressPolicy, []string) {
	return ParseEgressPolicy(egressEntriesFor(opts))
}

// egressEntriesFor returns the raw allowlist entries for a command: the
// per-call list wins, otherwise the process default applies.
func egressEntriesFor(opts SandboxOptions) []string {
	if len(opts.EgressAllow) > 0 {
		return append([]string{}, opts.EgressAllow...)
	}
	return defaultEgressAllowlist()
}

// egressProxyActive reports whether a command must be routed through the local
// proxy: either the allowlist is explicitly configured (domain filtering even
// when network is allowed) or the command may not use the network directly.
func egressProxyActive(network bool, policy EgressPolicy) bool {
	return !network || !policy.Empty()
}

// egressProxyEnv builds the environment that points clients at the loopback
// proxy. Upper- and lower-case forms are both set because tools disagree on
// which one wins; NO_PROXY keeps loopback destinations from looping back into
// the proxy (Landlock still bounds direct loopback connects when egress is
// enforced).
func egressProxyEnv(addr string) []string {
	httpURL := "http://" + addr
	socksURL := "socks5://" + addr
	const noProxy = "localhost,127.0.0.1,::1"
	return []string{
		"http_proxy=" + httpURL,
		"https_proxy=" + httpURL,
		"all_proxy=" + socksURL,
		"HTTP_PROXY=" + httpURL,
		"HTTPS_PROXY=" + httpURL,
		"ALL_PROXY=" + socksURL,
		"no_proxy=" + noProxy,
		"NO_PROXY=" + noProxy,
	}
}

// mergeEnvOverrides appends overrides to base after dropping base entries with
// the same key: getenv returns the first match, so a plain append would let the
// host proxy settings shadow the sandbox proxy.
func mergeEnvOverrides(base, overrides []string) []string {
	keys := make(map[string]bool, len(overrides))
	for _, kv := range overrides {
		if k, _, ok := strings.Cut(kv, "="); ok {
			keys[k] = true
		}
	}
	out := make([]string, 0, len(base)+len(overrides))
	for _, kv := range base {
		if k, _, ok := strings.Cut(kv, "="); ok && keys[k] {
			continue
		}
		out = append(out, kv)
	}
	return append(out, overrides...)
}

// egressProxyConfig is the helper payload: only the allowlist, because the
// proxy never needs credentials or the host environment.
type egressProxyConfig struct {
	Allow []string `json:"allow,omitempty"`
}

func encodeEgressProxyConfig(cfg egressProxyConfig) (string, error) {
	raw, err := json.Marshal(cfg)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func decodeEgressProxyConfig(encoded string) (egressProxyConfig, error) {
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil {
		return egressProxyConfig{}, fmt.Errorf("代理配置编码无效：%w", err)
	}
	var cfg egressProxyConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return egressProxyConfig{}, fmt.Errorf("代理配置内容无效：%w", err)
	}
	return cfg, nil
}

// runEgressProxyHelper is the helper process entry point. It listens on an
// ephemeral loopback port, prints the address, and exits when the writer end of
// its stdin pipe (held by the sandboxed command) closes — so the proxy never
// outlives the command it serves.
func runEgressProxyHelper(encoded string) int {
	cfg, err := decodeEgressProxyConfig(encoded)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[egress] %v\n", err)
		return 125
	}
	policy, _ := ParseEgressPolicy(cfg.Allow)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Fprintf(os.Stderr, "[egress] 无法监听回环端口：%v\n", err)
		return 126
	}
	fmt.Println(ln.Addr().String())
	go func() {
		_, _ = io.Copy(io.Discard, os.Stdin)
		_ = ln.Close()
	}()
	proxy := newEgressProxy(policy)
	if err := proxy.serve(ln); err != nil && !errors.Is(err, net.ErrClosed) {
		return 1
	}
	return 0
}

// egressProxy is a minimal HTTP/CONNECT/SOCKS5 forward proxy that only relays
// destinations the allowlist permits. It resolves names once and dials the
// resolved IP so a second DNS answer cannot move the target after the check.
type egressProxy struct {
	policy EgressPolicy
	dialer *net.Dialer
}

func newEgressProxy(policy EgressPolicy) *egressProxy {
	return &egressProxy{policy: policy, dialer: &net.Dialer{Timeout: 10 * time.Second}}
}

func (p *egressProxy) serve(ln net.Listener) error {
	for {
		conn, err := ln.Accept()
		if err != nil {
			return err
		}
		go p.handle(conn)
	}
}

func (p *egressProxy) handle(conn net.Conn) {
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(egressProxyHandshakeTimeout))
	reader := bufio.NewReader(conn)
	first, err := reader.Peek(1)
	if err != nil {
		return
	}
	if first[0] == 0x05 {
		p.handleSOCKS5(conn, reader)
		return
	}
	p.handleHTTP(conn, reader)
}

// handleHTTP serves both proxy forms: CONNECT tunnels and absolute-form plain
// HTTP requests. Responses are relayed verbatim and the connection closes after
// one exchange.
func (p *egressProxy) handleHTTP(conn net.Conn, reader *bufio.Reader) {
	req, err := http.ReadRequest(reader)
	if err != nil {
		writeEgressStatus(conn, http.StatusBadRequest)
		return
	}
	if req.Method == http.MethodConnect {
		host, port := splitEgressTarget(req.URL.Host, req.Host, 443)
		if !p.policy.Allows(host, port) {
			writeEgressStatus(conn, http.StatusForbidden)
			return
		}
		upstream, err := p.dialTarget(host, port)
		if err != nil {
			writeEgressStatus(conn, http.StatusBadGateway)
			return
		}
		defer upstream.Close()
		_ = conn.SetDeadline(time.Time{})
		if _, err := io.WriteString(conn, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
			return
		}
		relayTunnel(conn, reader, upstream)
		return
	}
	if req.URL == nil || req.URL.Host == "" {
		writeEgressStatus(conn, http.StatusBadRequest)
		return
	}
	port := 80
	if ps := req.URL.Port(); ps != "" {
		n, err := strconv.Atoi(ps)
		if err != nil || n < 1 || n > 65535 {
			writeEgressStatus(conn, http.StatusBadRequest)
			return
		}
		port = n
	}
	host := req.URL.Hostname()
	if !p.policy.Allows(host, port) {
		writeEgressStatus(conn, http.StatusForbidden)
		return
	}
	upstream, err := p.dialTarget(host, port)
	if err != nil {
		writeEgressStatus(conn, http.StatusBadGateway)
		return
	}
	defer upstream.Close()
	req.RequestURI = ""
	req.URL.Scheme = ""
	req.URL.Host = ""
	req.Header.Del("Proxy-Connection")
	req.Header.Del("Proxy-Authorization")
	req.Header.Set("Connection", "close")
	req.Close = true
	if err := req.Write(upstream); err != nil {
		return
	}
	_ = conn.SetDeadline(time.Time{})
	_, _ = io.Copy(conn, upstream)
}

// handleSOCKS5 accepts the no-auth method and the CONNECT command only.
func (p *egressProxy) handleSOCKS5(conn net.Conn, reader *bufio.Reader) {
	header := make([]byte, 2)
	if _, err := io.ReadFull(reader, header); err != nil || header[0] != 0x05 {
		return
	}
	methods := make([]byte, int(header[1]))
	if _, err := io.ReadFull(reader, methods); err != nil {
		return
	}
	// Only the no-auth method is offered; if the client did not ask for it,
	// answer 0xFF (no acceptable methods) instead of silently picking one.
	if !containsByte(methods, 0x00) {
		_, _ = conn.Write([]byte{0x05, 0xFF})
		return
	}
	if _, err := conn.Write([]byte{0x05, 0x00}); err != nil {
		return
	}
	request := make([]byte, 4)
	if _, err := io.ReadFull(reader, request); err != nil {
		return
	}
	if request[0] != 0x05 {
		return
	}
	if request[1] != 0x01 {
		writeSOCKSReply(conn, 0x07) // command not supported
		return
	}
	var host string
	switch request[3] {
	case 0x01:
		buf := make([]byte, 4)
		if _, err := io.ReadFull(reader, buf); err != nil {
			return
		}
		host = net.IP(buf).String()
	case 0x03:
		length := make([]byte, 1)
		if _, err := io.ReadFull(reader, length); err != nil {
			return
		}
		buf := make([]byte, int(length[0]))
		if _, err := io.ReadFull(reader, buf); err != nil {
			return
		}
		host = string(buf)
	case 0x04:
		buf := make([]byte, 16)
		if _, err := io.ReadFull(reader, buf); err != nil {
			return
		}
		host = net.IP(buf).String()
	default:
		writeSOCKSReply(conn, 0x08) // address type not supported
		return
	}
	portBytes := make([]byte, 2)
	if _, err := io.ReadFull(reader, portBytes); err != nil {
		return
	}
	port := int(binary.BigEndian.Uint16(portBytes))
	if !p.policy.Allows(host, port) {
		writeSOCKSReply(conn, 0x02) // connection not allowed by ruleset
		return
	}
	upstream, err := p.dialTarget(host, port)
	if err != nil {
		writeSOCKSReply(conn, 0x05) // connection refused
		return
	}
	defer upstream.Close()
	if _, err := conn.Write([]byte{0x05, 0x00, 0x00, 0x01, 0, 0, 0, 0, 0, 0}); err != nil {
		return
	}
	_ = conn.SetDeadline(time.Time{})
	relayTunnel(conn, reader, upstream)
}

// isBlockedDialIP reports whether an address is unsafe to reach through the
// egress proxy after hostname resolution: loopback, private, link-local
// (including cloud metadata 169.254.169.254), CGNAT, unspecified, multicast,
// and IPv4-mapped IPv6 forms of those ranges.
func isBlockedDialIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() ||
		ip.IsInterfaceLocalMulticast() || ip.IsMulticast() || ip.IsUnspecified() {
		return true
	}
	// Carrier-grade NAT 100.64.0.0/10 is not classified private by net.IP.
	if v4 := ip.To4(); v4 != nil && v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127 {
		return true
	}
	return false
}

// dialTarget resolves a host once and dials the resolved address, so the
// destination that was checked is the destination that is reached. Hostnames
// that resolve to loopback/private/link-local addresses are refused to prevent
// SSRF and DNS-rebinding bypasses; literal IPs still follow the explicit
// egress policy allowlist.
func (p *egressProxy) dialTarget(host string, port int) (net.Conn, error) {
	if ip := net.ParseIP(host); ip != nil {
		return p.dialer.Dial("tcp", net.JoinHostPort(ip.String(), strconv.Itoa(port)))
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	if len(addrs) == 0 {
		return nil, fmt.Errorf("域名 %s 无解析结果", host)
	}
	var lastErr error
	dialed := false
	for _, addr := range addrs {
		if isBlockedDialIP(addr.IP) {
			lastErr = fmt.Errorf("域名 %s 解析到受限地址 %s，已拒绝连接", host, addr.IP.String())
			continue
		}
		conn, dialErr := p.dialer.Dial("tcp", net.JoinHostPort(addr.IP.String(), strconv.Itoa(port)))
		if dialErr == nil {
			return conn, nil
		}
		lastErr = dialErr
		dialed = true
	}
	if lastErr == nil && !dialed {
		lastErr = fmt.Errorf("域名 %s 无可用地址", host)
	}
	return nil, lastErr
}

func splitEgressTarget(primary, fallback string, defaultPort int) (string, int) {
	target := strings.TrimSpace(primary)
	if target == "" {
		target = strings.TrimSpace(fallback)
	}
	host, portText, err := net.SplitHostPort(target)
	if err != nil {
		return normalizeEgressHost(target), defaultPort
	}
	port := defaultPort
	if n, convErr := strconv.Atoi(portText); convErr == nil && n > 0 && n <= 65535 {
		port = n
	}
	return normalizeEgressHost(host), port
}

// relayTunnel forwards a tunnel in both directions. buffered holds bytes the
// client sent together with its handshake; they must be replayed ahead of the
// socket or the first payload (a pipelined request, a TLS ClientHello, ...) is
// silently dropped.
func relayTunnel(client net.Conn, buffered *bufio.Reader, upstream net.Conn) {
	done := make(chan struct{}, 2)
	copyTo := func(dst net.Conn, src io.Reader) {
		_, _ = io.Copy(dst, src)
		if cw, ok := dst.(interface{ CloseWrite() error }); ok {
			_ = cw.CloseWrite()
		}
		done <- struct{}{}
	}
	go copyTo(upstream, io.MultiReader(buffered, client))
	go copyTo(client, upstream)
	<-done
	<-done
}

func containsByte(haystack []byte, want byte) bool {
	for _, b := range haystack {
		if b == want {
			return true
		}
	}
	return false
}

func writeEgressStatus(w io.Writer, code int) {
	_, _ = fmt.Fprintf(w, "HTTP/1.1 %d %s\r\nContent-Length: 0\r\nConnection: close\r\n\r\n", code, http.StatusText(code))
}

func writeSOCKSReply(w io.Writer, code byte) {
	_, _ = w.Write([]byte{0x05, code, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
}
