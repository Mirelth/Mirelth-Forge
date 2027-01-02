package security

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestParseEgressPolicy(t *testing.T) {
	policy, invalid := ParseEgressPolicy([]string{
		"example.com",
		"API.Example.COM:443",
		"*.github.com",
		"*.internal.example.com:8443",
		"127.0.0.1:3000",
		"[::1]:8080",
		"  ",
		"bad host",
		"*.x*y",
		"example.com:0",
		"example.com:99999",
	})
	if len(policy.rules) != 6 {
		t.Fatalf("rules=%+v, want 6 valid entries", policy.rules)
	}
	if len(invalid) != 4 {
		t.Fatalf("invalid=%v, want 4 rejected entries", invalid)
	}
}

func TestEgressPolicyAllows(t *testing.T) {
	policy, _ := ParseEgressPolicy([]string{
		"example.com",
		"*.example.org",
		"api.example.net:443",
		"127.0.0.1",
		"[::1]:9000",
	})
	cases := []struct {
		host string
		port int
		want bool
	}{
		{"example.com", 443, true},
		{"EXAMPLE.com.", 80, true},
		{"sub.example.com", 80, false},
		{"a.example.org", 443, true},
		{"a.b.example.org", 22, true},
		{"example.org", 443, false},
		{"api.example.net", 443, true},
		{"api.example.net", 80, false},
		{"127.0.0.1", 8080, true},
		{"::1", 9000, true},
		{"::1", 9001, false},
		{"", 80, false},
	}
	for _, tc := range cases {
		if got := policy.Allows(tc.host, tc.port); got != tc.want {
			t.Errorf("Allows(%q,%d)=%v, want %v", tc.host, tc.port, got, tc.want)
		}
	}
	empty, _ := ParseEgressPolicy(nil)
	if empty.Allows("example.com", 443) {
		t.Fatal("an empty policy must deny every destination")
	}
}

func startTestProxy(t *testing.T, entries []string) (string, func()) {
	t.Helper()
	policy, _ := ParseEgressPolicy(entries)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	proxy := newEgressProxy(policy)
	done := make(chan struct{})
	go func() {
		_ = proxy.serve(ln)
		close(done)
	}()
	return ln.Addr().String(), func() {
		_ = ln.Close()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
	}
}

func TestEgressProxyHTTPForwardsAllowedAndBlocksDenied(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "proxy-ok")
	}))
	defer upstream.Close()
	u, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	addr, stop := startTestProxy(t, []string{u.Host})
	defer stop()
	client := &http.Client{
		Timeout:   5 * time.Second,
		Transport: &http.Transport{Proxy: http.ProxyURL(&url.URL{Scheme: "http", Host: addr})},
	}
	resp, err := client.Get(upstream.URL)
	if err != nil {
		t.Fatalf("allowed request failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "proxy-ok" {
		t.Fatalf("status=%d body=%q, want 200 proxy-ok", resp.StatusCode, body)
	}

	deniedAddr, stopDenied := startTestProxy(t, []string{"127.0.0.1:1"})
	defer stopDenied()
	deniedClient := &http.Client{
		Timeout:   5 * time.Second,
		Transport: &http.Transport{Proxy: http.ProxyURL(&url.URL{Scheme: "http", Host: deniedAddr})},
	}
	resp, err = deniedClient.Get(upstream.URL)
	if err != nil {
		t.Fatalf("denied request should still return the proxy response: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("denied status=%d, want 403", resp.StatusCode)
	}
}

func TestEgressProxyConnectTunnel(t *testing.T) {
	upstream := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "tunnel-ok")
	}))
	defer upstream.Close()
	u, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	addr, stop := startTestProxy(t, []string{u.Host})
	defer stop()
	proxyURL, _ := url.Parse("http://" + addr)
	client := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			Proxy:           http.ProxyURL(proxyURL),
			TLSClientConfig: upstream.Client().Transport.(*http.Transport).TLSClientConfig,
		},
	}
	resp, err := client.Get(upstream.URL)
	if err != nil {
		t.Fatalf("CONNECT through proxy failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(body) != "tunnel-ok" {
		t.Fatalf("body=%q, want tunnel-ok", body)
	}

	deniedAddr, stopDenied := startTestProxy(t, nil)
	defer stopDenied()
	conn, err := net.DialTimeout("tcp", deniedAddr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	fmt.Fprintf(conn, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", u.Host, u.Host)
	respText, _ := bufio.NewReader(conn).ReadString('\n')
	if !strings.Contains(respText, "403") {
		t.Fatalf("denied CONNECT reply=%q, want 403", respText)
	}
}

func TestEgressProxySOCKS5(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "socks-ok")
	}))
	defer upstream.Close()
	u, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	host, portText, err := net.SplitHostPort(u.Host)
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(portText)

	addr, stop := startTestProxy(t, []string{u.Host})
	defer stop()
	conn, err := dialSOCKS5(addr, host, port)
	if err != nil {
		t.Fatalf("SOCKS5 handshake failed: %v", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	path := u.Path
	if path == "" {
		path = "/"
	}
	fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: %s\r\nConnection: close\r\n\r\n", path, u.Host)
	body, _ := io.ReadAll(conn)
	if !strings.Contains(string(body), "socks-ok") {
		t.Fatalf("SOCKS5 response=%q, want socks-ok", body)
	}

	deniedAddr, stopDenied := startTestProxy(t, nil)
	defer stopDenied()
	if _, err := dialSOCKS5(deniedAddr, host, port); err == nil {
		t.Fatal("SOCKS5 must reject a destination outside the allowlist")
	}
}

// dialSOCKS5 performs the no-auth CONNECT handshake and returns the tunnel.
func dialSOCKS5(proxyAddr, host string, port int) (net.Conn, error) {
	conn, err := net.DialTimeout("tcp", proxyAddr, 5*time.Second)
	if err != nil {
		return nil, err
	}
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	if _, err := conn.Write([]byte{0x05, 0x01, 0x00}); err != nil {
		conn.Close()
		return nil, err
	}
	reply := make([]byte, 2)
	if _, err := io.ReadFull(conn, reply); err != nil {
		conn.Close()
		return nil, err
	}
	if reply[0] != 0x05 || reply[1] != 0x00 {
		conn.Close()
		return nil, fmt.Errorf("method reply=%v", reply)
	}
	request := []byte{0x05, 0x01, 0x00, 0x03, byte(len(host))}
	request = append(request, host...)
	request = append(request, byte(port>>8), byte(port&0xff))
	if _, err := conn.Write(request); err != nil {
		conn.Close()
		return nil, err
	}
	head := make([]byte, 4)
	if _, err := io.ReadFull(conn, head); err != nil {
		conn.Close()
		return nil, err
	}
	if head[1] != 0x00 {
		conn.Close()
		return nil, fmt.Errorf("SOCKS5 CONNECT rejected with code 0x%02x", head[1])
	}
	var addrLen int
	switch head[3] {
	case 0x01:
		addrLen = 4
	case 0x04:
		addrLen = 16
	case 0x03:
		length := make([]byte, 1)
		if _, err := io.ReadFull(conn, length); err != nil {
			conn.Close()
			return nil, err
		}
		addrLen = int(length[0])
	default:
		conn.Close()
		return nil, fmt.Errorf("SOCKS5 reply atyp 0x%02x", head[3])
	}
	if _, err := io.ReadFull(conn, make([]byte, addrLen+2)); err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

func TestEgressProxyEnvAndEnvMerge(t *testing.T) {
	env := egressProxyEnv("127.0.0.1:4444")
	seen := map[string]string{}
	for _, kv := range env {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			t.Fatalf("malformed env entry %q", kv)
		}
		seen[k] = v
	}
	for _, key := range []string{"http_proxy", "https_proxy", "all_proxy", "HTTP_PROXY", "HTTPS_PROXY", "ALL_PROXY"} {
		if seen[key] == "" {
			t.Fatalf("missing %s in %v", key, env)
		}
	}
	if !strings.Contains(seen["all_proxy"], "socks5://127.0.0.1:4444") {
		t.Fatalf("all_proxy=%q must point at the SOCKS listener", seen["all_proxy"])
	}
	if !strings.Contains(seen["no_proxy"], "127.0.0.1") {
		t.Fatalf("no_proxy=%q must exempt loopback", seen["no_proxy"])
	}

	base := []string{"PATH=/bin", "http_proxy=http://host-proxy:3128", "HTTPS_PROXY=http://host-proxy:3128", "KEEP=1"}
	merged := mergeEnvOverrides(base, env)
	counts := map[string]int{}
	for _, kv := range merged {
		k, _, _ := strings.Cut(kv, "=")
		counts[k]++
	}
	if counts["http_proxy"] != 1 || counts["HTTPS_PROXY"] != 1 {
		t.Fatalf("host proxy variables must be replaced, not duplicated: %v", counts)
	}
	if counts["KEEP"] != 1 || counts["PATH"] != 1 {
		t.Fatalf("unrelated variables must be preserved: %v", merged)
	}
	for _, kv := range merged {
		if strings.HasPrefix(kv, "http_proxy=") && !strings.Contains(kv, "127.0.0.1:4444") {
			t.Fatalf("sandbox proxy must win over the host setting: %v", merged)
		}
	}
}

func TestEgressAllowlistDefaults(t *testing.T) {
	t.Setenv(egressAllowEnv, "env.example.com, *.env.org:8443")
	SetEgressAllowlist("")
	t.Cleanup(func() { SetEgressAllowlist("") })
	got := EgressAllowlist()
	if len(got) != 2 || got[0] != "env.example.com" || got[1] != "*.env.org:8443" {
		t.Fatalf("env fallback=%v", got)
	}
	SetEgressAllowlist("flag.example.com:443")
	got = EgressAllowlist()
	if len(got) != 1 || got[0] != "flag.example.com:443" {
		t.Fatalf("explicit allowlist must win over the environment: %v", got)
	}
	policy, invalid := resolveEgressPolicy(SandboxOptions{EgressAllow: []string{"per-call.example.com"}})
	if len(invalid) != 0 || policy.Len() != 1 || !policy.Allows("per-call.example.com", 80) {
		t.Fatalf("per-call allowlist must win: %+v", policy)
	}
}

// TestEgressProxyHelperLifecycle runs the real helper entry point: it must print
// its loopback address, accept HTTP proxy traffic, and exit once the launcher's
// stdin pipe closes (that is how the proxy follows the sandboxed command).
func TestEgressProxyHelperLifecycle(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Skipf("no executable: %v", err)
	}
	encoded, err := encodeEgressProxyConfig(egressProxyConfig{})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, egressProxyArg, encoded)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper: %v", err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
	}()
	deadline := time.Now().Add(10 * time.Second)
	addrCh := make(chan string, 1)
	go func() {
		line, readErr := bufio.NewReader(stdout).ReadString('\n')
		if readErr == nil {
			addrCh <- strings.TrimSpace(line)
		}
		close(addrCh)
	}()
	var addr string
	select {
	case a, ok := <-addrCh:
		if !ok || a == "" {
			t.Fatal("helper did not report a listen address")
		}
		addr = a
	case <-time.After(10 * time.Second):
		t.Fatal("helper startup timed out")
	}
	if _, _, err := net.SplitHostPort(addr); err != nil {
		t.Fatalf("helper address %q is not host:port: %v", addr, err)
	}
	if conn, err := net.DialTimeout("tcp", addr, 5*time.Second); err == nil {
		_ = conn.Close()
	} else {
		t.Fatalf("helper is not listening: %v", err)
	}
	_ = stdin.Close()
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("helper must exit cleanly after stdin closes: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("helper did not exit after stdin closed (deadline %s)", deadline.Format(time.RFC3339))
	}
}

// startEchoServer runs a raw TCP echo server so tunnel tests can prove that
// bytes sent before the tunnel is ready still reach the upstream.
func startEchoServer(t *testing.T) (string, int, func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("echo listen: %v", err)
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				_, _ = io.Copy(c, c)
			}(conn)
		}
	}()
	host, portText, err := net.SplitHostPort(ln.Addr().String())
	if err != nil {
		ln.Close()
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(portText)
	return host, port, func() { _ = ln.Close() }
}

func TestEgressProxyConnectPreservesEarlyBytes(t *testing.T) {
	host, port, stopEcho := startEchoServer(t)
	defer stopEcho()
	target := net.JoinHostPort(host, strconv.Itoa(port))
	addr, stopProxy := startTestProxy(t, []string{target})
	defer stopProxy()
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	payload := []byte("EARLY-TLS-HELLO")
	// The CONNECT request and the first payload arrive in one write, which is
	// what a pipelining client does. The proxy's bufio.Reader holds the payload
	// after http.ReadRequest, so it must be replayed into the tunnel.
	request := fmt.Sprintf("CONNECT %s HTTP/1.1\r\nHost: %s\r\n\r\n", target, target)
	if _, err := conn.Write(append([]byte(request), payload...)); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(conn)
	status, err := reader.ReadString('\n')
	if err != nil || !strings.Contains(status, "200") {
		t.Fatalf("CONNECT status=%q err=%v", status, err)
	}
	if _, err := reader.ReadString('\n'); err != nil {
		t.Fatalf("CONNECT header terminator: %v", err)
	}
	got := make([]byte, len(payload))
	if _, err := io.ReadFull(reader, got); err != nil {
		t.Fatalf("early tunnel bytes were lost: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("echo=%q, want %q", got, payload)
	}
}

func TestEgressProxySOCKS5PreservesEarlyBytes(t *testing.T) {
	host, port, stopEcho := startEchoServer(t)
	defer stopEcho()
	target := net.JoinHostPort(host, strconv.Itoa(port))
	addr, stopProxy := startTestProxy(t, []string{target})
	defer stopProxy()
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	payload := []byte("EARLY-SOCKS-PAYLOAD")
	// Greeting, request and the first payload go out together so the payload is
	// already sitting in the proxy's buffered reader when the tunnel starts.
	request := []byte{0x05, 0x01, 0x00}
	request = append(request, 0x05, 0x01, 0x00, 0x03, byte(len(host)))
	request = append(request, host...)
	request = append(request, byte(port>>8), byte(port&0xff))
	request = append(request, payload...)
	if _, err := conn.Write(request); err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(conn)
	method := make([]byte, 2)
	if _, err := io.ReadFull(reader, method); err != nil || method[0] != 0x05 || method[1] != 0x00 {
		t.Fatalf("method reply=%v err=%v", method, err)
	}
	head := make([]byte, 4)
	if _, err := io.ReadFull(reader, head); err != nil || head[1] != 0x00 {
		t.Fatalf("CONNECT reply=%v err=%v", head, err)
	}
	if _, err := io.ReadFull(reader, make([]byte, 6)); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(payload))
	if _, err := io.ReadFull(reader, got); err != nil {
		t.Fatalf("early tunnel bytes were lost: %v", err)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("echo=%q, want %q", got, payload)
	}
}

func TestEgressProxySOCKS5RejectsMissingNoAuth(t *testing.T) {
	addr, stop := startTestProxy(t, nil)
	defer stop()
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	// The client offers only username/password (0x02); the proxy has no auth
	// method to select and must answer 0xFF.
	if _, err := conn.Write([]byte{0x05, 0x01, 0x02}); err != nil {
		t.Fatal(err)
	}
	reply := make([]byte, 2)
	if _, err := io.ReadFull(conn, reply); err != nil {
		t.Fatalf("method reply: %v", err)
	}
	if reply[0] != 0x05 || reply[1] != 0xFF {
		t.Fatalf("method reply=%v, want 05 ff", reply)
	}
	if _, err := conn.Read(make([]byte, 1)); err == nil {
		t.Fatal("connection must close after refusing every method")
	}
}

func TestH04DialTargetRejectsSSRFRanges(t *testing.T) {
	blocked := []string{
		"127.0.0.1", "::1", "10.0.0.1", "172.16.5.4", "192.168.1.1",
		"169.254.169.254", "0.0.0.0", "::", "fe80::1", "fc00::1", "224.0.0.1",
		"::ffff:127.0.0.1", "::ffff:169.254.169.254", "100.64.0.1",
		"64:ff9b::a9fe:a9fe", "192.0.0.1", "198.18.0.1", "2001:db8::1",
	}
	for _, s := range blocked {
		ip := net.ParseIP(s)
		if ip == nil {
			t.Fatalf("bad test IP %q", s)
		}
		if !isBlockedDialIP(ip) {
			t.Errorf("isBlockedDialIP(%s) = false, want true", s)
		}
	}
	for _, s := range []string{"93.184.216.34", "8.8.8.8", "2606:4700:4700::1111"} {
		if isBlockedDialIP(net.ParseIP(s)) {
			t.Errorf("isBlockedDialIP(%s) = true, want false", s)
		}
	}
	p := newEgressProxy(EgressPolicy{})
	if conn, err := p.dialTarget("localhost", 80); err == nil {
		conn.Close()
		t.Fatal("dialTarget(localhost) must be refused as loopback SSRF")
	}
}
