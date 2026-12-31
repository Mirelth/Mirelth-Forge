// Package browser provides a headless Chrome/Edge driver over the Chrome
// DevTools Protocol. Every network request is intercepted with Fetch.enable and
// blocked unless its host resolves to a public unicast address, so a page
// cannot pivot into loopback, private, link-local, or NAT64 space.
package browser

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Find returns the first available Chromium-family browser path.
func Find() string {
	if v := strings.TrimSpace(os.Getenv("FORGE_BROWSER_PATH")); v != "" {
		if _, err := os.Stat(v); err == nil {
			return v
		}
	}
	var candidates []string
	switch runtime.GOOS {
	case "windows":
		for _, base := range []string{os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)"), os.Getenv("LocalAppData")} {
			if base == "" {
				continue
			}
			candidates = append(candidates,
				filepath.Join(base, "Google", "Chrome", "Application", "chrome.exe"),
				filepath.Join(base, "Microsoft", "Edge", "Application", "msedge.exe"),
			)
		}
	case "darwin":
		candidates = append(candidates,
			"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
			"/Applications/Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
		)
	default:
		candidates = append(candidates, "/usr/bin/google-chrome", "/usr/bin/chromium", "/usr/bin/chromium-browser", "/usr/bin/microsoft-edge")
	}
	for _, c := range candidates {
		if c != "" {
			if _, err := os.Stat(c); err == nil {
				return c
			}
		}
	}
	for _, name := range []string{"google-chrome", "chrome", "chromium", "chromium-browser", "msedge", "microsoft-edge"} {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	return ""
}

// Available reports whether a usable browser binary was found.
func Available() bool { return Find() != "" }

type cdpMessage struct {
	ID     int64           `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

type cdpHandlerEntry struct {
	id int64
	fn func(json.RawMessage)
}

type cdpClient struct {
	ws        *wsConn
	mu        sync.Mutex
	nextID    int64
	nextSubID int64
	pending   map[int64]chan cdpMessage
	handlers  map[string][]cdpHandlerEntry
	closed    bool
}

func newCDPClient(ws *wsConn) *cdpClient {
	c := &cdpClient{ws: ws, pending: map[int64]chan cdpMessage{}, handlers: map[string][]cdpHandlerEntry{}}
	go c.readLoop()
	return c
}

func (c *cdpClient) readLoop() {
	for {
		raw, err := c.ws.ReadMessage()
		if err != nil {
			c.mu.Lock()
			c.closed = true
			for _, ch := range c.pending {
				close(ch)
			}
			c.pending = map[int64]chan cdpMessage{}
			c.mu.Unlock()
			return
		}
		var msg cdpMessage
		if json.Unmarshal(raw, &msg) != nil {
			continue
		}
		if msg.ID != 0 {
			c.mu.Lock()
			ch := c.pending[msg.ID]
			delete(c.pending, msg.ID)
			c.mu.Unlock()
			if ch != nil {
				ch <- msg
			}
			continue
		}
		c.mu.Lock()
		hs := append([]cdpHandlerEntry{}, c.handlers[msg.Method]...)
		c.mu.Unlock()
		for _, h := range hs {
			go h.fn(msg.Params)
		}
	}
}

func (c *cdpClient) on(method string, fn func(json.RawMessage)) {
	_ = c.onUnsub(method, fn)
}

func (c *cdpClient) onUnsub(method string, fn func(json.RawMessage)) func() {
	c.mu.Lock()
	c.nextSubID++
	id := c.nextSubID
	c.handlers[method] = append(c.handlers[method], cdpHandlerEntry{id: id, fn: fn})
	c.mu.Unlock()
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		list := c.handlers[method]
		for i, entry := range list {
			if entry.id == id {
				list = append(list[:i], list[i+1:]...)
				break
			}
		}
		if len(list) == 0 {
			delete(c.handlers, method)
		} else {
			c.handlers[method] = list
		}
	}
}

func (c *cdpClient) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	id := atomic.AddInt64(&c.nextID, 1)
	ch := make(chan cdpMessage, 1)
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, fmt.Errorf("浏览器连接已关闭")
	}
	c.pending[id] = ch
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
	}()
	if params == nil {
		params = map[string]any{}
	}
	raw, err := json.Marshal(map[string]any{"id": id, "method": method, "params": params})
	if err != nil {
		return nil, err
	}
	if err := c.ws.WriteText(raw); err != nil {
		return nil, err
	}
	select {
	case msg, ok := <-ch:
		if !ok {
			return nil, fmt.Errorf("浏览器连接已断开")
		}
		if msg.Error != nil {
			return nil, fmt.Errorf("CDP %s: %s", method, msg.Error.Message)
		}
		return msg.Result, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (c *cdpClient) waitEvent(ctx context.Context, method string) <-chan struct{} {
	ch := make(chan struct{}, 1)
	var unsubOnce sync.Once
	var unsub func()
	unsub = c.onUnsub(method, func(json.RawMessage) {
		unsubOnce.Do(unsub)
		select {
		case ch <- struct{}{}:
		default:
		}
	})
	if ctx != nil {
		go func() {
			<-ctx.Done()
			unsubOnce.Do(unsub)
		}()
	}
	return ch
}

func (c *cdpClient) close() {
	c.mu.Lock()
	closed := c.closed
	c.closed = true
	c.mu.Unlock()
	if !closed {
		_ = c.ws.Close()
	}
}

// cdpConn is the subset of the DevTools client a Session uses. *cdpClient is
// the production implementation; tests inject a scripted connection so the
// observe/ref and program layers can be exercised without launching Chrome.
type cdpConn interface {
	call(ctx context.Context, method string, params any) (json.RawMessage, error)
	on(method string, fn func(json.RawMessage))
	waitEvent(ctx context.Context, method string) <-chan struct{}
	close()
}

// DialogEvent captures a JavaScript alert/confirm/prompt/beforeunload dialog
// that was automatically handled so CDP never deadlocks waiting for user input.
type DialogEvent struct {
	Type    string `json:"type"`
	Message string `json:"message"`
	URL     string `json:"url,omitempty"`
}

const maxBrowserDiagnostics = 10

// Session is one headless browser instance with a single active page.
type Session struct {
	cmd         *exec.Cmd
	userDataDir string
	port        int
	cdp         cdpConn
	mu          sync.Mutex
	hostCache   map[string]bool
	hostCacheAt map[string]time.Time
	lastURL     string

	diagMu        sync.Mutex
	dialogs       []DialogEvent
	consoleErrors []string

	// allowLoopback is the explicit --browser-allow-loopback opt-in. It only
	// relaxes loopback hosts; cloud metadata, link-local and private ranges stay
	// permanently blocked in isPublicIP/CheckOpenURL.
	allowLoopback atomic.Bool

	// Ref registry for observe. refs is keyed by backendDOMNodeId; refInfo is
	// keyed by the public @eN ref. Both are cleared when the document changes.
	refMu    sync.Mutex
	docToken string
	refs     map[int]string
	refInfo  map[string]refInfo
	nextRef  int
}

// New launches the browser and connects to its first page target.
func New(ctx context.Context) (*Session, error) {
	bin := Find()
	if bin == "" {
		return nil, fmt.Errorf("未找到 Chrome/Edge/Chromium（可用 FORGE_BROWSER_PATH 指定）")
	}
	dir, err := os.MkdirTemp("", "forge-browser-*")
	if err != nil {
		return nil, err
	}
	args := []string{
		"--headless=new",
		"--disable-gpu",
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-extensions",
		"--disable-plugins",
		"--disable-dev-shm-usage",
		"--disable-sync",
		"--disable-background-networking",
		"--disable-component-update",
		"--disable-domain-reliability",
		"--disable-features=Translate,MediaRouter,OptimizationHints,InterestFeedContentSuggestions",
		"--metrics-recording-only",
		"--no-pings",
		"--block-new-web-contents",
		"--remote-debugging-address=127.0.0.1",
		"--remote-debugging-port=0",
		"--user-data-dir=" + dir,
		"about:blank",
	}
	cmd := exec.Command(bin, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	cmd.Stdout = io.Discard
	if err := cmd.Start(); err != nil {
		_ = os.RemoveAll(dir)
		return nil, fmt.Errorf("启动浏览器失败：%w", err)
	}
	fail := func(err error) (*Session, error) {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		_, _ = cmd.Process.Wait()
		_ = os.RemoveAll(dir)
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return nil, fmt.Errorf("%w（%s）", err, msg)
		}
		return nil, err
	}
	port, wsPath, err := waitDevTools(dir, 15*time.Second)
	if err != nil {
		return fail(err)
	}
	pageWS, err := pageWebSocketURL(ctx, port)
	if err != nil {
		return fail(err)
	}
	_ = wsPath
	ws, err := dialWS(ctx, pageWS)
	if err != nil {
		return fail(err)
	}
	s := &Session{cmd: cmd, userDataDir: dir, port: port, cdp: newCDPClient(ws), hostCache: map[string]bool{}}
	for _, method := range []string{"Page.enable", "Runtime.enable", "Network.enable"} {
		if _, err := s.cdp.call(ctx, method, nil); err != nil {
			s.Close()
			return nil, err
		}
	}
	if _, err := s.cdp.call(ctx, "Fetch.enable", map[string]any{
		"patterns": []map[string]any{{"urlPattern": "*", "requestStage": "Request"}},
	}); err != nil {
		s.Close()
		return nil, err
	}
	s.attachEventHandlers()
	return s, nil
}

func (s *Session) attachEventHandlers() {
	if s == nil || s.cdp == nil {
		return
	}
	s.cdp.on("Fetch.requestPaused", func(raw json.RawMessage) { s.handlePaused(raw) })
	s.cdp.on("Page.javascriptDialogOpening", func(raw json.RawMessage) { s.handleDialog(raw) })
	s.cdp.on("Runtime.consoleAPICalled", func(raw json.RawMessage) { s.handleConsoleAPI(raw) })
	s.cdp.on("Runtime.exceptionThrown", func(raw json.RawMessage) { s.handleException(raw) })
}

func (s *Session) handleDialog(raw json.RawMessage) {
	var ev DialogEvent
	if json.Unmarshal(raw, &ev) != nil {
		return
	}
	s.diagMu.Lock()
	if len(s.dialogs) >= maxBrowserDiagnostics {
		s.dialogs = append(s.dialogs[1:], ev)
	} else {
		s.dialogs = append(s.dialogs, ev)
	}
	s.diagMu.Unlock()
	if s.cdp == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _ = s.cdp.call(ctx, "Page.handleJavaScriptDialog", map[string]any{
		"accept":     strings.EqualFold(ev.Type, "alert"),
		"promptText": "",
	})
}

func (s *Session) recordConsoleError(msg string) {
	msg = strings.TrimSpace(msg)
	if msg == "" {
		return
	}
	s.diagMu.Lock()
	defer s.diagMu.Unlock()
	if len(s.consoleErrors) >= maxBrowserDiagnostics {
		s.consoleErrors = append(s.consoleErrors[1:], msg)
	} else {
		s.consoleErrors = append(s.consoleErrors, msg)
	}
}

func (s *Session) handleConsoleAPI(raw json.RawMessage) {
	var ev struct {
		Type string `json:"type"`
		Args []struct {
			Value       any    `json:"value"`
			Description string `json:"description"`
		} `json:"args"`
	}
	if json.Unmarshal(raw, &ev) != nil || ev.Type != "error" {
		return
	}
	parts := make([]string, 0, len(ev.Args))
	for _, a := range ev.Args {
		if a.Description != "" {
			parts = append(parts, a.Description)
		} else if a.Value != nil {
			parts = append(parts, fmt.Sprint(a.Value))
		}
	}
	if len(parts) > 0 {
		s.recordConsoleError("console.error: " + strings.Join(parts, " "))
	}
}

func (s *Session) handleException(raw json.RawMessage) {
	var ev struct {
		ExceptionDetails struct {
			Text      string `json:"text"`
			Exception *struct {
				Description string `json:"description"`
			} `json:"exception"`
		} `json:"exceptionDetails"`
	}
	if json.Unmarshal(raw, &ev) != nil {
		return
	}
	msg := strings.TrimSpace(ev.ExceptionDetails.Text)
	if ev.ExceptionDetails.Exception != nil && strings.TrimSpace(ev.ExceptionDetails.Exception.Description) != "" {
		msg = strings.TrimSpace(ev.ExceptionDetails.Exception.Description)
	}
	if msg != "" {
		s.recordConsoleError("exception: " + msg)
	}
}

// RecentDialogs returns a copy of dialogs auto-handled on the current page.
func (s *Session) RecentDialogs() []DialogEvent {
	if s == nil {
		return nil
	}
	s.diagMu.Lock()
	defer s.diagMu.Unlock()
	return append([]DialogEvent(nil), s.dialogs...)
}

// TakeDialogs returns and clears dialogs auto-handled on the current page.
func (s *Session) TakeDialogs() []DialogEvent {
	if s == nil {
		return nil
	}
	s.diagMu.Lock()
	defer s.diagMu.Unlock()
	out := append([]DialogEvent(nil), s.dialogs...)
	s.dialogs = nil
	return out
}

// RecentErrors returns a copy of console/runtime errors captured on the current page.
func (s *Session) RecentErrors() []string {
	if s == nil {
		return nil
	}
	s.diagMu.Lock()
	defer s.diagMu.Unlock()
	return append([]string(nil), s.consoleErrors...)
}

func (s *Session) clearDiagnostics() {
	s.diagMu.Lock()
	s.dialogs = nil
	s.consoleErrors = nil
	s.diagMu.Unlock()
}

func (s *Session) formatDiagnostics() string {
	if s == nil {
		return ""
	}
	s.diagMu.Lock()
	errs := append([]string(nil), s.consoleErrors...)
	dialogs := append([]DialogEvent(nil), s.dialogs...)
	s.diagMu.Unlock()
	var parts []string
	if len(dialogs) > 0 {
		items := make([]string, 0, len(dialogs))
		for _, d := range dialogs {
			items = append(items, fmt.Sprintf("%s(%q)", d.Type, d.Message))
		}
		parts = append(parts, "dialogs: "+strings.Join(items, "; "))
	}
	if len(errs) > 0 {
		parts = append(parts, "page errors: "+strings.Join(errs, " | "))
	}
	return strings.Join(parts, "; ")
}

func (s *Session) withDiagnostics(err error) error {
	if err == nil {
		return nil
	}
	if diag := s.formatDiagnostics(); diag != "" {
		return fmt.Errorf("%w [%s]", err, diag)
	}
	return err
}

func waitDevTools(dir string, timeout time.Duration) (int, string, error) {
	path := filepath.Join(dir, "DevToolsActivePort")
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		raw, err := os.ReadFile(path)
		if err == nil {
			lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
			if len(lines) >= 1 {
				var port int
				if _, err := fmt.Sscanf(strings.TrimSpace(lines[0]), "%d", &port); err == nil && port > 0 {
					wsPath := ""
					if len(lines) > 1 {
						wsPath = strings.TrimSpace(lines[1])
					}
					return port, wsPath, nil
				}
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	return 0, "", fmt.Errorf("等待浏览器 DevTools 端口超时")
}

func pageWebSocketURL(ctx context.Context, port int) (string, error) {
	base := fmt.Sprintf("http://127.0.0.1:%d", port)
	client := &http.Client{Timeout: 5 * time.Second}
	for _, path := range []string{"/json/list", "/json"} {
		req, _ := http.NewRequestWithContext(ctx, http.MethodGet, base+path, nil)
		resp, err := client.Do(req)
		if err != nil {
			continue
		}
		var targets []struct {
			Type                 string `json:"type"`
			WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&targets)
		_ = resp.Body.Close()
		for _, t := range targets {
			if t.Type == "page" && t.WebSocketDebuggerURL != "" {
				return t.WebSocketDebuggerURL, nil
			}
		}
	}
	// Create a page if none exists.
	req, _ := http.NewRequestWithContext(ctx, http.MethodPut, base+"/json/new?about:blank", nil)
	if resp, err := client.Do(req); err == nil {
		var t struct {
			WebSocketDebuggerURL string `json:"webSocketDebuggerUrl"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&t)
		_ = resp.Body.Close()
		if t.WebSocketDebuggerURL != "" {
			return t.WebSocketDebuggerURL, nil
		}
	}
	return "", fmt.Errorf("未找到可用的浏览器页面目标")
}

func isPublicIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	if v4 := ip.To4(); v4 != nil {
		ip = v4
		if v4[0] == 0 || v4[0] == 10 || v4[0] == 127 {
			return false
		}
		if v4[0] == 169 && v4[1] == 254 {
			return false
		}
		if v4[0] == 172 && v4[1] >= 16 && v4[1] <= 31 {
			return false
		}
		if v4[0] == 192 && v4[1] == 168 {
			return false
		}
		if v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127 {
			return false
		}
		if v4[0] == 192 && v4[1] == 0 && v4[2] == 0 {
			return false
		}
		if v4[0] == 198 && (v4[1] == 18 || v4[1] == 19) {
			return false
		}
		if v4[0] >= 224 {
			return false
		}
	}
	return ip.IsGlobalUnicast() && !ip.IsPrivate() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() && !ip.IsUnspecified() && !ip.IsMulticast()
}

func (s *Session) hostPublic(host string) bool {
	h := strings.ToLower(strings.Trim(host, "[]"))
	if h == "" {
		return false
	}
	allowLoopback := s.allowLoopback.Load()
	if IsLoopbackHost(h) {
		// localhost / *.localhost / 127.0.0.0/8 / ::1 are only reachable after
		// an explicit loopback opt-in; metadata and private ranges never are.
		return allowLoopback
	}
	ttl := browserDNSCacheTTL()
	if ttl > 0 {
		s.mu.Lock()
		if v, ok := s.hostCache[h]; ok {
			expiry, hasExpiry := s.hostCacheAt[h]
			if hasExpiry && time.Now().Before(expiry) {
				s.mu.Unlock()
				return v
			}
			// Expired entry: re-resolve instead of trusting a stale verdict, which
			// closes the DNS-rebinding window on long-lived sessions.
			delete(s.hostCache, h)
			delete(s.hostCacheAt, h)
		}
		s.mu.Unlock()
	}
	allowed := false
	if ip := net.ParseIP(h); ip != nil {
		allowed = hostIPAllowed(ip, allowLoopback)
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		ips, err := net.DefaultResolver.LookupIP(ctx, "ip", h)
		if err == nil && len(ips) > 0 {
			allowed = true
			for _, ip := range ips {
				if !hostIPAllowed(ip, allowLoopback) {
					allowed = false
					break
				}
			}
		}
	}
	if ttl > 0 {
		s.mu.Lock()
		if s.hostCache != nil {
			s.hostCache[h] = allowed
			if s.hostCacheAt == nil {
				s.hostCacheAt = map[string]time.Time{}
			}
			s.hostCacheAt[h] = time.Now().Add(ttl)
		}
		s.mu.Unlock()
	}
	return allowed
}

// browserDNSCacheTTL caps how long a host allow/deny verdict is cached before
// the host must be resolved again. FORGE_BROWSER_DNS_TTL_SEC overrides it.
func browserDNSCacheTTL() time.Duration {
	if raw := strings.TrimSpace(os.Getenv("FORGE_BROWSER_DNS_TTL_SEC")); raw != "" {
		var sec int
		if _, err := fmt.Sscanf(raw, "%d", &sec); err == nil {
			if sec <= 0 {
				return 0
			}
			if sec > 3600 {
				sec = 3600
			}
			return time.Duration(sec) * time.Second
		}
	}
	return 30 * time.Second
}

// hostIPAllowed accepts public unicast addresses always, loopback only when the
// operator explicitly opted in, and keeps metadata/link-local/private/reserved
// ranges permanently blocked.
func hostIPAllowed(ip net.IP, allowLoopback bool) bool {
	if ip == nil {
		return false
	}
	if ip.IsLoopback() {
		return allowLoopback
	}
	return isPublicIP(ip)
}

// SetAllowLoopback opts navigation and subresource requests into loopback hosts
// (localhost, *.localhost, 127.0.0.0/8, ::1). Cloud metadata 169.254.169.254,
// link-local, private RFC1918/ULA and other reserved ranges stay permanently
// blocked regardless of this switch.
func (s *Session) SetAllowLoopback(allow bool) {
	if s == nil {
		return
	}
	s.allowLoopback.Store(allow)
	s.mu.Lock()
	if s.hostCache != nil {
		s.hostCache = map[string]bool{}
	}
	s.hostCacheAt = nil
	s.mu.Unlock()
}

// AllowLoopback reports whether loopback navigation is currently permitted.
func (s *Session) AllowLoopback() bool {
	return s != nil && s.allowLoopback.Load()
}

func (s *Session) urlAllowed(raw string, navigation bool) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	switch u.Scheme {
	case "http", "https":
		return s.hostPublic(u.Hostname())
	case "about", "blob":
		return !navigation
	case "data":
		return !navigation && strings.HasPrefix(strings.ToLower(raw), "data:image/")
	default:
		return false
	}
}

func (s *Session) handlePaused(raw json.RawMessage) {
	var p struct {
		RequestID string `json:"requestId"`
		Request   struct {
			URL string `json:"url"`
		} `json:"request"`
	}
	if json.Unmarshal(raw, &p) != nil || p.RequestID == "" {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if s.urlAllowed(p.Request.URL, false) {
		_, _ = s.cdp.call(ctx, "Fetch.continueRequest", map[string]any{"requestId": p.RequestID})
		return
	}
	_, _ = s.cdp.call(ctx, "Fetch.failRequest", map[string]any{"requestId": p.RequestID, "errorReason": "BlockedByClient"})
}

// Navigate loads a URL and waits briefly for the load event.
func (s *Session) Navigate(ctx context.Context, rawURL string) error {
	if !s.urlAllowed(rawURL, true) {
		if err := CheckOpenURL(rawURL, s.allowLoopback.Load()); err != nil {
			return err
		}
		return fmt.Errorf("拒绝访问：仅允许公网 http/https 地址（不允许内网、回环、IP 字面量内网或非 http 协议；本地回环可用 --browser-allow-loopback 显式授权）")
	}
	loaded := s.cdp.waitEvent(ctx, "Page.loadEventFired")
	res, err := s.cdp.call(ctx, "Page.navigate", map[string]any{"url": rawURL})
	if err != nil {
		return err
	}
	var nav struct {
		ErrorText string `json:"errorText"`
	}
	if json.Unmarshal(res, &nav) == nil && nav.ErrorText != "" {
		return fmt.Errorf("页面加载失败：%s", nav.ErrorText)
	}
	s.mu.Lock()
	s.lastURL = rawURL
	s.mu.Unlock()
	s.clearDiagnostics()
	// Navigation starts a new document lifecycle: old refs are invalid even
	// before the next observe assigns new ones.
	s.refMu.Lock()
	s.docToken = ""
	s.refs = map[int]string{}
	s.refInfo = map[string]refInfo{}
	s.nextRef = 0
	s.refMu.Unlock()
	select {
	case <-loaded:
	case <-time.After(20 * time.Second):
		// SPAs may keep loading; return the DOM anyway.
	case <-ctx.Done():
		return ctx.Err()
	}
	return nil
}

// Evaluate runs JavaScript in the page and returns its value as text.
func (s *Session) Evaluate(ctx context.Context, expression string) (string, error) {
	res, err := s.cdp.call(ctx, "Runtime.evaluate", map[string]any{
		"expression":    expression,
		"returnByValue": true,
		"awaitPromise":  true,
	})
	if err != nil {
		return "", err
	}
	var out struct {
		Result struct {
			Type  string          `json:"type"`
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text string `json:"text"`
		} `json:"exceptionDetails"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		return "", err
	}
	if out.ExceptionDetails != nil {
		return "", fmt.Errorf("页面脚本出错：%s", out.ExceptionDetails.Text)
	}
	if len(out.Result.Value) == 0 || string(out.Result.Value) == "null" {
		return "", nil
	}
	var str string
	if json.Unmarshal(out.Result.Value, &str) == nil {
		return str, nil
	}
	return string(out.Result.Value), nil
}

// Open navigates and returns the page title and visible text.
func (s *Session) Open(ctx context.Context, rawURL string, maxChars int) (string, error) {
	if err := s.Navigate(ctx, rawURL); err != nil {
		return "", err
	}
	text, err := s.Evaluate(ctx, `(() => { const t = document.title || ''; const b = document.body ? (document.body.innerText || document.body.textContent || '') : ''; return t + "\n\n" + b; })()`)
	if err != nil {
		return "", s.withDiagnostics(err)
	}
	if dialogs := s.TakeDialogs(); len(dialogs) > 0 {
		notes := make([]string, 0, len(dialogs))
		for _, d := range dialogs {
			notes = append(notes, fmt.Sprintf("%s: %s", d.Type, d.Message))
		}
		text = "[Auto-handled dialogs: " + strings.Join(notes, "; ") + "]\n\n" + text
	}
	if maxChars <= 0 {
		maxChars = 12000
	}
	runes := []rune(text)
	if len(runes) > maxChars {
		text = string(runes[:maxChars]) + "\n…（已截断）"
	}
	return text, nil
}

// ExtractText returns innerText for a selector, or a JSON array for all=true.
func (s *Session) ExtractText(ctx context.Context, selector string, all bool) (string, error) {
	sel, _ := json.Marshal(selector)
	var expr string
	if all {
		expr = fmt.Sprintf(`(() => Array.from(document.querySelectorAll(%s)).map(e => (e.innerText || e.textContent || '').trim()))()`, sel)
	} else {
		expr = fmt.Sprintf(`(() => { const e = document.querySelector(%s); return e ? (e.innerText || e.textContent || '') : 'NOT_FOUND'; })()`, sel)
	}
	return s.Evaluate(ctx, expr)
}

// Click clicks the first element matching selector.
func (s *Session) Click(ctx context.Context, selector string) error {
	sel, _ := json.Marshal(selector)
	out, err := s.Evaluate(ctx, fmt.Sprintf(`(() => { const e = document.querySelector(%s); if (!e) return 'NOT_FOUND'; e.scrollIntoView({block:'center'}); e.click(); return 'OK'; })()`, sel))
	if err != nil {
		return s.withDiagnostics(err)
	}
	if out == "NOT_FOUND" {
		return s.withDiagnostics(fmt.Errorf("未找到元素：%s", selector))
	}
	return nil
}

// Type focuses an element and inserts text, optionally submitting its form.
func (s *Session) Type(ctx context.Context, selector, text string, submit bool) error {
	sel, _ := json.Marshal(selector)
	out, err := s.Evaluate(ctx, fmt.Sprintf(`(() => { const e = document.querySelector(%s); if (!e) return 'NOT_FOUND'; e.focus(); if ('value' in e) { e.value = ''; } return 'OK'; })()`, sel))
	if err != nil {
		return s.withDiagnostics(err)
	}
	if out == "NOT_FOUND" {
		return s.withDiagnostics(fmt.Errorf("未找到元素：%s", selector))
	}
	if _, err := s.cdp.call(ctx, "Input.insertText", map[string]any{"text": text}); err != nil {
		return err
	}
	if submit {
		_, err = s.Evaluate(ctx, fmt.Sprintf(`(() => { const e = document.querySelector(%s); if (!e) return 'NOT_FOUND'; const f = e.form; if (f) { f.requestSubmit ? f.requestSubmit() : f.submit(); return 'OK'; } return 'NO_FORM'; })()`, sel))
		return err
	}
	return nil
}

// Screenshot captures the viewport as PNG bytes.
func (s *Session) Screenshot(ctx context.Context) ([]byte, error) {
	res, err := s.cdp.call(ctx, "Page.captureScreenshot", map[string]any{"format": "png"})
	if err != nil {
		return nil, err
	}
	var out struct {
		Data string `json:"data"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		return nil, err
	}
	return base64.StdEncoding.DecodeString(out.Data)
}

// Close terminates the browser and removes its temporary profile.
func (s *Session) Close() error {
	if s == nil {
		return nil
	}
	if s.cdp != nil {
		s.cdp.close()
	}
	if s.cmd != nil && s.cmd.Process != nil {
		_ = s.cmd.Process.Kill()
		_, _ = s.cmd.Process.Wait()
	}
	if s.userDataDir != "" {
		_ = os.RemoveAll(s.userDataDir)
	}
	return nil
}
