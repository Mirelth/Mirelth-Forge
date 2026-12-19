package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/lsp"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/textutil"
	forgeversion "github.com/Mirelth/Mirelth-Forge/internal/version"
	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

const (
	webMaxBytes     = 200_000
	webMaxRedirects = 5
)

var (
	blockedHostRe = regexp.MustCompile(`(?i)^(localhost|.*\.localhost|.*\.local|.*\.internal)\.?$`)
	scriptRe      = regexp.MustCompile(`(?is)<(script|style|noscript)[\s\S]*?</(script|style|noscript)>`)
	commentRe     = regexp.MustCompile(`(?s)<!--[\s\S]*?-->`)
	blockTagRe    = regexp.MustCompile(`(?i)</(p|div|section|article|li|tr|h[1-6]|pre)>|<br\s*/?>`)
	anyTagRe      = regexp.MustCompile(`<[^>]+>`)
)

func IsBlockedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
		a, b, c := ip[0], ip[1], ip[2]
		if a == 0 || a == 127 || a == 10 {
			return true
		}
		if a == 169 && b == 254 {
			return true
		}
		if a == 172 && b >= 16 && b <= 31 {
			return true
		}
		if a == 192 && b == 168 {
			return true
		}
		if a == 100 && b >= 64 && b <= 127 {
			return true
		}
		if a == 192 && b == 0 && c == 0 {
			return true
		}
		if a == 198 && (b == 18 || b == 19) {
			return true
		}
		if a >= 224 {
			return true
		}
		return false
	}
	if len(ip) == net.IPv6len {
		if ip.IsLoopback() || ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() {
			return true
		}
		// ULA fc00::/7
		if ip[0]&0xfe == 0xfc {
			return true
		}
		// IPv4-translated ::ffff:0:a.b.c.d
		if ip[0] == 0 && ip[1] == 0 && ip[2] == 0 && ip[3] == 0 &&
			ip[4] == 0 && ip[5] == 0 && ip[6] == 0 && ip[7] == 0 &&
			ip[8] == 0xff && ip[9] == 0xff && ip[10] == 0 && ip[11] == 0 {
			return IsBlockedIP(net.IP(ip[12:16]))
		}
		// NAT64 64:ff9b::/96
		if ip[0] == 0x00 && ip[1] == 0x64 && ip[2] == 0xff && ip[3] == 0x9b &&
			ip[4] == 0 && ip[5] == 0 && ip[6] == 0 && ip[7] == 0 &&
			ip[8] == 0 && ip[9] == 0 && ip[10] == 0 && ip[11] == 0 {
			return IsBlockedIP(net.IP(ip[12:16]))
		}
	}
	return false
}

func looseIPv4(host string) (net.IP, bool) {
	parts := strings.Split(host, ".")
	if len(parts) > 4 {
		return nil, false
	}
	var nums []uint64
	for _, p := range parts {
		if p == "" {
			return nil, false
		}
		var n uint64
		var err error
		if strings.HasPrefix(strings.ToLower(p), "0x") {
			n, err = strconv.ParseUint(p[2:], 16, 64)
		} else if len(p) > 1 && strings.HasPrefix(p, "0") {
			n, err = strconv.ParseUint(p, 8, 64)
		} else {
			n, err = strconv.ParseUint(p, 10, 64)
		}
		if err != nil {
			return nil, false
		}
		nums = append(nums, n)
	}
	maxLast := []uint64{0xffffffff, 0xffffff, 0xffff, 0xff}[len(nums)-1]
	for i := 0; i < len(nums)-1; i++ {
		if nums[i] > 255 {
			return nil, false
		}
	}
	if nums[len(nums)-1] > maxLast {
		return nil, false
	}
	val := nums[len(nums)-1]
	for i := 0; i < len(nums)-1; i++ {
		shift := uint((3 - i) * 8)
		val += nums[i] << shift
	}
	return net.IPv4(byte(val>>24), byte(val>>16), byte(val>>8), byte(val)), true
}

func IsBlockedHost(hostname string) bool {
	h := strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(hostname, "["), "]"))
	if h == "" || blockedHostRe.MatchString(h) {
		return true
	}
	if ip := net.ParseIP(h); ip != nil {
		return IsBlockedIP(ip)
	}
	if ip, ok := looseIPv4(h); ok {
		return IsBlockedIP(ip)
	}
	return false
}

func htmlToText(html string) string {
	s := scriptRe.ReplaceAllString(html, " ")
	s = commentRe.ReplaceAllString(s, " ")
	s = blockTagRe.ReplaceAllString(s, "\n")
	s = anyTagRe.ReplaceAllString(s, " ")
	repl := strings.NewReplacer("&amp;", "&", "&lt;", "<", "&gt;", ">", "&quot;", `"`, "&#39;", "'", "&apos;", "'", "&nbsp;", " ")
	s = repl.Replace(s)
	var out []string
	for _, line := range strings.Split(s, "\n") {
		line = strings.Join(strings.Fields(line), " ")
		if line != "" || (len(out) > 0 && out[len(out)-1] != "") {
			out = append(out, line)
		}
	}
	return strings.TrimSpace(strings.Join(out, "\n"))
}

// SafeDialContext resolves host once, validates every IP against IsBlockedIP,
// and dials the validated IP directly so DNS rebinding cannot bypass SSRF checks.
func SafeDialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("无效地址 %q: %w", addr, err)
	}
	if IsBlockedHost(host) {
		return nil, fmt.Errorf("拒绝连接内网或回环地址：%s", host)
	}
	var dialIPs []net.IP
	if ip := net.ParseIP(strings.Trim(host, "[]")); ip != nil {
		if IsBlockedIP(ip) {
			return nil, fmt.Errorf("拒绝连接受限 IP：%s", ip.String())
		}
		dialIPs = []net.IP{ip}
	} else {
		addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
		if err != nil {
			return nil, fmt.Errorf("域名解析失败：%w", err)
		}
		if len(addrs) == 0 {
			return nil, fmt.Errorf("域名 %s 未解析到有效地址", host)
		}
		for _, a := range addrs {
			if IsBlockedIP(a.IP) {
				return nil, fmt.Errorf("域名 %s 解析到内网地址 %s，已拒绝", host, a.IP.String())
			}
			dialIPs = append(dialIPs, a.IP)
		}
	}
	dialer := &net.Dialer{Timeout: 5 * time.Second}
	var lastErr error
	for _, ip := range dialIPs {
		conn, derr := dialer.DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
		if derr == nil {
			return conn, nil
		}
		lastErr = derr
	}
	if lastErr != nil {
		return nil, lastErr
	}
	return nil, fmt.Errorf("无法连接到 %s", addr)
}

func newWebFetchTool() *simpleTool {
	return &simpleTool{
		name:     "web_fetch",
		desc:     "Fetch an http/https URL as plain text (blocks private, loopback, NAT64, and redirect bypasses).",
		readOnly: true,
		params:   json.RawMessage(`{"type":"object","properties":{"url":{"type":"string"}},"required":["url"]}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			rawURL, _ := strArg(args, "url")
			u, err := url.Parse(strings.TrimSpace(rawURL))
			if err != nil || u.Host == "" {
				return synth.NewToolErrorResult("不是合法的 URL：" + rawURL), nil
			}
			if u.Scheme != "http" && u.Scheme != "https" {
				return synth.NewToolErrorResult("只支持 http/https，收到：" + u.Scheme), nil
			}
			if IsBlockedHost(u.Hostname()) {
				return synth.NewToolErrorResult("拒绝抓取内网或回环地址：" + u.Hostname()), nil
			}
			checkDNS := func(host string) error {
				if net.ParseIP(strings.Trim(host, "[]")) != nil {
					return nil
				}
				ips, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
				if err != nil {
					return fmt.Errorf("域名解析失败：%w", err)
				}
				for _, ip := range ips {
					if IsBlockedIP(ip) {
						return fmt.Errorf("域名 %s 解析到内网地址 %s，已拒绝", host, ip.String())
					}
				}
				return nil
			}
			if err := checkDNS(u.Hostname()); err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			tr := &http.Transport{
				DialContext:     SafeDialContext,
				MaxIdleConns:    4,
				IdleConnTimeout: 15 * time.Second,
			}
			defer tr.CloseIdleConnections()
			client := &http.Client{
				Timeout:   10 * time.Second,
				Transport: tr,
				CheckRedirect: func(req *http.Request, via []*http.Request) error {
					if len(via) >= webMaxRedirects {
						return fmt.Errorf("重定向次数过多")
					}
					if req.URL.Scheme != "http" && req.URL.Scheme != "https" {
						return fmt.Errorf("拒绝重定向到非 http/https：%s", req.URL.Scheme)
					}
					if IsBlockedHost(req.URL.Hostname()) {
						return fmt.Errorf("拒绝重定向到内网地址：%s", req.URL.Hostname())
					}
					return checkDNS(req.URL.Hostname())
				},
			}
			req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			req.Header.Set("User-Agent", "forge-go/"+forgeversion.Get()+" (+https://github.com/Mirelth)")
			resp, err := client.Do(req)
			if err != nil {
				return synth.NewToolErrorResult("抓取失败：" + err.Error()), nil
			}
			defer resp.Body.Close()
			if resp.StatusCode >= 400 {
				return synth.NewToolErrorResult(fmt.Sprintf("HTTP %d %s", resp.StatusCode, resp.Status)), nil
			}
			bodyBytes, err := io.ReadAll(io.LimitReader(resp.Body, webMaxBytes+1))
			if err != nil {
				return synth.NewToolErrorResult("读取响应失败：" + err.Error()), nil
			}
			truncated := len(bodyBytes) > webMaxBytes
			if truncated {
				bodyBytes = bodyBytes[:webMaxBytes]
			}
			ct := resp.Header.Get("Content-Type")
			text := textutil.TrimInvalidUTF8Tail(bodyBytes)
			if strings.Contains(strings.ToLower(ct), "html") || strings.Contains(strings.ToLower(ct), "xml") {
				text = htmlToText(text)
			} else {
				text = strings.TrimSpace(text)
			}
			if text == "" {
				text = "(响应没有可读文本)"
			}
			header := "# " + resp.Request.URL.String()
			if truncated {
				header += "\n(响应超过 200KB，已截断)"
			}
			framed := security.WrapUntrustedData("web_fetch:"+resp.Request.URL.String(), header+"\n\n"+text)
			return synth.NewToolResult(framed), nil
		},
	}
}

func newDiagnosticsTool(cwd string) *simpleTool {
	return &simpleTool{
		name:     "diagnostics",
		desc:     "Check compiler/type diagnostics for a file using persistent LSP (ts/tsx/js/jsx/py/go/rs).",
		readOnly: true,
		params:   json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			target, _ := strArg(args, "path")
			if target == "" {
				return synth.NewToolErrorResult("缺少 path 参数"), nil
			}
			out, err := lsp.Diagnose(ctx, cwd, target)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			return synth.NewToolResult(out), nil
		},
	}
}
