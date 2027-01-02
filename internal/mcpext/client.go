package mcpext

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/plugins"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	forgeversion "github.com/Mirelth/Mirelth-Forge/internal/version"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

const protocolVersion = "2024-11-05"

type ServerConfig struct {
	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	URL     string            `json:"url,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
	Trust   string            `json:"trust,omitempty"` // "read" | "all"
	OAuth   *OAuthSettings    `json:"oauth,omitempty"`
	// SandboxCwd/SandboxDataDir are populated by the Manager from the active
	// config so stdio MCP servers can be wrapped in the OS sandbox.
	SandboxCwd     string `json:"-"`
	SandboxDataDir string `json:"-"`
}

type mcpFile struct {
	Servers map[string]ServerConfig `json:"servers"`
}

type ToolSpec struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"inputSchema,omitempty"`
}

type ResourceSpec struct {
	URI         string `json:"uri"`
	Name        string `json:"name,omitempty"`
	Description string `json:"description,omitempty"`
	MimeType    string `json:"mimeType,omitempty"`
}

type PromptArg struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Required    bool   `json:"required,omitempty"`
}

type PromptSpec struct {
	Name        string      `json:"name"`
	Description string      `json:"description,omitempty"`
	Arguments   []PromptArg `json:"arguments,omitempty"`
}

// ---- Project-level SHA-256 trust gate ----

func projectFile(cfg config.Config) string { return filepath.Join(cfg.Cwd, ".forge", "mcp.json") }
func globalFile(cfg config.Config) string  { return filepath.Join(cfg.DataDir, "mcp.json") }
func trustFile(cfg config.Config) string   { return filepath.Join(cfg.DataDir, "trusted-mcp.json") }

func projectHash(cfg config.Config) (string, bool) {
	raw, err := os.ReadFile(projectFile(cfg))
	if err != nil {
		return "", false
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), true
}

func trustKey(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		p = r
	}
	if a, err := filepath.Abs(p); err == nil {
		return a
	}
	return p
}

func ProjectTrusted(cfg config.Config) bool {
	hash, ok := projectHash(cfg)
	if !ok {
		return true
	}
	raw, err := os.ReadFile(trustFile(cfg))
	if err != nil {
		return false
	}
	var m map[string]string
	if json.Unmarshal(raw, &m) != nil {
		return false
	}
	return m[trustKey(projectFile(cfg))] == hash
}

func TrustProject(cfg config.Config) bool {
	hash, ok := projectHash(cfg)
	if !ok {
		return false
	}
	m := map[string]string{}
	if raw, err := os.ReadFile(trustFile(cfg)); err == nil {
		_ = json.Unmarshal(raw, &m)
	}
	m[trustKey(projectFile(cfg))] = hash
	_ = os.MkdirAll(cfg.DataDir, 0o700)
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return false
	}
	return os.WriteFile(trustFile(cfg), append(data, '\n'), 0o600) == nil
}

func readServerFile(file string) map[string]ServerConfig {
	raw, err := os.ReadFile(file)
	if err != nil {
		return nil
	}
	var mf mcpFile
	if json.Unmarshal(raw, &mf) != nil {
		return nil
	}
	out := map[string]ServerConfig{}
	for name, sc := range mf.Servers {
		if sc.Command == "" && sc.URL == "" {
			continue
		}
		out[name] = sc
	}
	return out
}

func PendingProjectNotice(cfg config.Config) string {
	if ProjectTrusted(cfg) {
		return ""
	}
	entries := readServerFile(projectFile(cfg))
	if len(entries) == 0 {
		return ""
	}
	var lines []string
	for name, sc := range entries {
		if sc.Command != "" {
			lines = append(lines, fmt.Sprintf("  %s: %s %s", name, sc.Command, strings.Join(sc.Args, " ")))
		} else {
			lines = append(lines, fmt.Sprintf("  %s: %s", name, sc.URL))
		}
	}
	return fmt.Sprintf("项目 .forge/mcp.json 定义了 %d 个未信任 MCP 服务器：\n%s", len(entries), strings.Join(lines, "\n"))
}

func LoadServers(cfg config.Config) map[string]ServerConfig {
	out := map[string]ServerConfig{}
	for k, v := range readServerFile(globalFile(cfg)) {
		out[k] = v
	}
	// Plugin manifests contribute MCP definitions. Explicit mcp.json entries
	// always win. Project-scoped plugin definitions additionally require the
	// project plugin directory hash to be pinned via /mcp-trust, because they
	// can launch arbitrary processes.
	records := pluginRecords(cfg)
	projectPluginDir := plugins.PluginDirs(cfg.DataDir, cfg.Cwd)["project"]
	projectPluginsTrusted := plugins.ProjectPluginsTrusted(cfg.DataDir, projectPluginDir)
	for name, ps := range plugins.ManifestMCPServers(records) {
		if _, exists := out[name]; exists {
			continue
		}
		if ps.Scope == "project" && !projectPluginsTrusted {
			continue
		}
		out[name] = serverConfigFromManifest(ps.Server)
	}
	if ProjectTrusted(cfg) {
		for k, v := range readServerFile(projectFile(cfg)) {
			out[k] = v
		}
	}
	return out
}

func pluginRecords(cfg config.Config) []plugins.ManifestRecord {
	dirs := plugins.PluginDirs(cfg.DataDir, cfg.Cwd)
	return plugins.LoadManifestRecordsWithOptions(dirs, plugins.RecordLoadOptions{
		CustomKeys:     plugins.LoadTrustedManifestKeys(cfg.DataDir),
		ProjectTrusted: plugins.ProjectPluginsTrusted(cfg.DataDir, dirs["project"]),
	})
}

func serverConfigFromManifest(s plugins.ManifestMCPServer) ServerConfig {
	sc := ServerConfig{
		Command: s.Command,
		Args:    s.Args,
		Env:     s.Env,
		URL:     s.URL,
		Headers: s.Headers,
		Trust:   s.Trust,
	}
	if s.OAuth != nil {
		sc.OAuth = &OAuthSettings{
			ClientID:         s.OAuth.ClientID,
			ClientSecret:     s.OAuth.ClientSecret,
			AuthorizationURL: s.OAuth.AuthorizationURL,
			TokenURL:         s.OAuth.TokenURL,
			Scopes:           s.OAuth.Scopes,
			RedirectURL:      s.OAuth.RedirectURL,
			Resource:         s.OAuth.Resource,
		}
	}
	return sc
}

// ---- Stdio JSON-RPC Client ----

type rpcResponse struct {
	ID     int             `json:"id"`
	Method string          `json:"method,omitempty"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

type Client struct {
	mu             sync.Mutex
	name           string
	cfg            ServerConfig
	cmd            *exec.Cmd
	stdin          io.WriteCloser
	isHTTP         bool
	httpClient     *http.Client
	sessionID      string
	bearerToken    string
	nextID         int
	pending        map[int]chan rpcResponse
	schemaCache    map[string]json.RawMessage
	closed         bool
	onToolsChanged func()
}

// SetOnToolsChanged registers a callback fired when the server emits
// `notifications/tools/list_changed`.
func (c *Client) SetOnToolsChanged(fn func()) {
	c.mu.Lock()
	c.onToolsChanged = fn
	c.mu.Unlock()
}

// Reconnect closes any stale transport state and re-establishes the MCP session.
func (c *Client) Reconnect(ctx context.Context) error {
	_ = c.Close()
	c.mu.Lock()
	c.closed = false
	c.sessionID = ""
	c.pending = map[int]chan rpcResponse{}
	c.schemaCache = nil
	c.mu.Unlock()
	return c.Connect(ctx)
}

func NewClient(name string, cfg ServerConfig) *Client {
	return &Client{
		name:        name,
		cfg:         cfg,
		nextID:      1,
		pending:     map[int]chan rpcResponse{},
		schemaCache: map[string]json.RawMessage{},
	}
}

// shellJoin quotes argv for /bin/sh -c so sandbox wrappers preserve the exact
// executable and argument boundaries.
func shellJoin(argv []string) string {
	parts := make([]string, 0, len(argv))
	for _, a := range argv {
		if a == "" {
			parts = append(parts, "''")
			continue
		}
		safe := true
		for _, r := range a {
			if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("_@%+=:,./-", r)) {
				safe = false
				break
			}
		}
		if safe {
			parts = append(parts, a)
			continue
		}
		parts = append(parts, "'"+strings.ReplaceAll(a, "'", `'\''`)+"'")
	}
	return strings.Join(parts, " ")
}

// buildStdioCommand wraps the stdio MCP server in the OS sandbox when a working
// directory is configured, falling back to a direct exec if no sandbox plan is
// available (honest degradation).
func (c *Client) buildStdioCommand() *exec.Cmd {
	argv := append([]string{c.cfg.Command}, c.cfg.Args...)
	if strings.TrimSpace(c.cfg.SandboxCwd) != "" {
		opts := security.SandboxOptions{
			Cwd:     c.cfg.SandboxCwd,
			DataDir: c.cfg.SandboxDataDir,
			// MCP servers commonly talk to remote APIs; filesystem isolation is
			// still enforced while network stays permitted.
			Network: true,
		}
		if resolved, err := exec.LookPath(c.cfg.Command); err == nil {
			if plan := security.PlanSandbox(shellJoin(append([]string{resolved}, c.cfg.Args...)), opts); plan.File != "" {
				args := plan.Args
				if plan.Kind == security.SandboxBubblewrap {
					// bwrap mounts a fresh /tmp; make the binary's own directory
					// visible so servers installed outside the workspace can run.
					binDir := filepath.Dir(resolved)
					if binDir != "" && binDir != "/" {
						args = insertBwrapBind(args, binDir)
					}
				}
				return exec.Command(plan.File, args...)
			}
		}
	}
	return exec.Command(argv[0], argv[1:]...)
}

// insertBwrapBind inserts a read-only --ro-bind pair right before the final
// "--" separator so the server binary directory is visible but not writable.
func insertBwrapBind(args []string, dir string) []string {
	idx := -1
	for i, a := range args {
		if a == "--" {
			idx = i
			break
		}
	}
	if idx < 0 {
		return args
	}
	out := make([]string, 0, len(args)+3)
	out = append(out, args[:idx]...)
	out = append(out, "--ro-bind", dir, dir)
	out = append(out, args[idx:]...)
	return out
}

// stdioEnv strips host credentials before passing the environment to the MCP
// child, then overlays the server's explicitly configured variables.
func (c *Client) stdioEnv() []string {
	env := security.SanitizeChildEnv(os.Environ())
	for k, v := range c.cfg.Env {
		env = append(env, k+"="+v)
	}
	return env
}

func (c *Client) Connect(ctx context.Context) error {
	if c.cfg.Command == "" && c.cfg.URL != "" {
		u, err := url.Parse(strings.TrimSpace(c.cfg.URL))
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("MCP 服务器 %s 的 URL 无效：%s", c.name, c.cfg.URL)
		}
		c.mu.Lock()
		c.isHTTP = true
		c.httpClient = &http.Client{Timeout: 30 * time.Second}
		c.mu.Unlock()
		if _, err := c.call(ctx, "initialize", map[string]any{
			"protocolVersion": protocolVersion,
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "forge-go", "version": forgeversion.Get()},
		}); err != nil {
			_ = c.Close()
			return err
		}
		_ = c.notify(ctx, "notifications/initialized", map[string]any{})
		return nil
	}
	if c.cfg.Command == "" {
		return fmt.Errorf("MCP 服务器 %s 缺少 command 或 url", c.name)
	}
	cmd := c.buildStdioCommand()
	cmd.Env = c.stdioEnv()
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	var stderrBuf strings.Builder
	var stderrMu sync.Mutex
	stderrPipe, serr := cmd.StderrPipe()
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("启动 MCP 服务 %q 失败：%w（请检查 ~/.forge/mcp.json 或 .forge/mcp.json 中的 command/args）", c.name, err)
	}
	if serr == nil && stderrPipe != nil {
		go func() {
			sc := bufio.NewScanner(stderrPipe)
			lines := make([]string, 0, 12)
			for sc.Scan() {
				if len(lines) >= 10 {
					copy(lines, lines[1:])
					lines[len(lines)-1] = sc.Text()
				} else {
					lines = append(lines, sc.Text())
				}
			}
			stderrMu.Lock()
			stderrBuf.WriteString(strings.Join(lines, "\n"))
			stderrMu.Unlock()
		}()
	}
	c.cmd = cmd
	c.stdin = stdin
	go c.readLoop(stdout)
	go func() {
		_ = cmd.Wait()
		c.closePending()
	}()

	if _, err := c.call(ctx, "initialize", map[string]any{
		"protocolVersion": protocolVersion,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "forge-go", "version": forgeversion.Get()},
	}); err != nil {
		_ = c.Close()
		stderrMu.Lock()
		tail := strings.TrimSpace(stderrBuf.String())
		stderrMu.Unlock()
		if tail != "" {
			return fmt.Errorf("MCP 服务 %q 初始化失败：%w\nstderr 末尾：\n%s\n（请检查 mcp.json 配置或运行 /mcp reload）", c.name, err, tail)
		}
		return fmt.Errorf("MCP 服务 %q 初始化失败：%w（请检查 mcp.json 配置或运行 /mcp reload）", c.name, err)
	}
	_ = c.notify(ctx, "notifications/initialized", map[string]any{})
	return nil
}

func (c *Client) closePending() {
	c.mu.Lock()
	c.closed = true
	for id, ch := range c.pending {
		close(ch)
		delete(c.pending, id)
	}
	c.mu.Unlock()
}

func (c *Client) readLoop(r io.Reader) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var resp rpcResponse
		if json.Unmarshal([]byte(line), &resp) != nil {
			continue
		}
		if resp.ID == 0 {
			if resp.Method == "notifications/tools/list_changed" {
				c.mu.Lock()
				cb := c.onToolsChanged
				c.mu.Unlock()
				if cb != nil {
					go cb()
				}
			}
			continue
		}
		c.mu.Lock()
		ch := c.pending[resp.ID]
		delete(c.pending, resp.ID)
		c.mu.Unlock()
		if ch != nil {
			ch <- resp
			close(ch)
		}
	}
	c.closePending()
}

func (c *Client) notify(ctx context.Context, method string, params any) error {
	c.mu.Lock()
	isHTTP := c.isHTTP
	c.mu.Unlock()
	if isHTTP {
		return c.notifyHTTP(ctx, method, params)
	}
	raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed || c.stdin == nil {
		return fmt.Errorf("MCP %s 已关闭", c.name)
	}
	_, err := c.stdin.Write(append(raw, '\n'))
	return err
}

// SetBearerToken installs an OAuth access token used unless config.Headers
// already supplies an Authorization header.
func (c *Client) SetBearerToken(token string) {
	c.mu.Lock()
	c.bearerToken = strings.TrimSpace(token)
	c.mu.Unlock()
}

func (c *Client) applyHTTPHeaders(req *http.Request, sessionID string) {
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if sessionID != "" {
		req.Header.Set("Mcp-Session-Id", sessionID)
	}
	for k, v := range c.cfg.Headers {
		if strings.TrimSpace(k) != "" {
			req.Header.Set(k, v)
		}
	}
	if c.bearerToken != "" && req.Header.Get("Authorization") == "" {
		req.Header.Set("Authorization", "Bearer "+c.bearerToken)
	}
}

func (c *Client) notifyHTTP(ctx context.Context, method string, params any) error {
	c.mu.Lock()
	if c.closed || c.httpClient == nil {
		c.mu.Unlock()
		return fmt.Errorf("MCP %s 已关闭", c.name)
	}
	sid := c.sessionID
	httpCli := c.httpClient
	c.mu.Unlock()

	raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, c.cfg.URL, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	c.applyHTTPHeaders(req, sid)
	resp, err := httpCli.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if newSID := strings.TrimSpace(resp.Header.Get("Mcp-Session-Id")); newSID != "" {
		c.mu.Lock()
		c.sessionID = newSID
		c.mu.Unlock()
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("MCP %s HTTP %d", c.name, resp.StatusCode)
	}
	return nil
}

func parseSSERPCResponse(r io.Reader, expectedID int) (rpcResponse, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 32*1024), 4*1024*1024)
	var dataLines []string
	var fallback *rpcResponse
	flushEvent := func() (rpcResponse, bool) {
		if len(dataLines) == 0 {
			return rpcResponse{}, false
		}
		payload := strings.Join(dataLines, "\n")
		dataLines = nil
		var resp rpcResponse
		if json.Unmarshal([]byte(payload), &resp) != nil {
			return rpcResponse{}, false
		}
		if resp.ID == expectedID {
			return resp, true
		}
		if resp.ID != 0 {
			cp := resp
			fallback = &cp
		}
		return rpcResponse{}, false
	}
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		if line == "" {
			if resp, ok := flushEvent(); ok {
				return resp, nil
			}
			continue
		}
		if strings.HasPrefix(line, "data:") {
			dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	if resp, ok := flushEvent(); ok {
		return resp, nil
	}
	if fallback != nil {
		return *fallback, nil
	}
	if err := sc.Err(); err != nil {
		return rpcResponse{}, err
	}
	return rpcResponse{}, fmt.Errorf("SSE 流未返回有效 JSON-RPC 响应")
}

func (c *Client) callHTTP(ctx context.Context, method string, params any) (json.RawMessage, error) {
	c.mu.Lock()
	if c.closed || c.httpClient == nil {
		c.mu.Unlock()
		return nil, fmt.Errorf("MCP %s 已断开", c.name)
	}
	id := c.nextID
	c.nextID++
	sid := c.sessionID
	httpCli := c.httpClient
	c.mu.Unlock()

	raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	reqCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, c.cfg.URL, bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	c.applyHTTPHeaders(req, sid)
	resp, err := httpCli.Do(req)
	if err != nil {
		return nil, fmt.Errorf("MCP %s HTTP 请求失败：%w", c.name, err)
	}
	defer resp.Body.Close()

	if newSID := strings.TrimSpace(resp.Header.Get("Mcp-Session-Id")); newSID != "" {
		c.mu.Lock()
		c.sessionID = newSID
		c.mu.Unlock()
	}
	if resp.StatusCode >= 400 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		if resp.StatusCode == http.StatusUnauthorized {
			return nil, fmt.Errorf("MCP %s 需要 OAuth 授权（HTTP 401）。请运行 `forge mcp auth %s` 后重启 Forge：%s", c.name, c.name, strings.TrimSpace(string(b)))
		}
		return nil, fmt.Errorf("MCP %s HTTP %d: %s", c.name, resp.StatusCode, strings.TrimSpace(string(b)))
	}

	var rpcResp rpcResponse
	ct := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(ct, "text/event-stream") {
		rpcResp, err = parseSSERPCResponse(resp.Body, id)
		if err != nil {
			return nil, fmt.Errorf("MCP %s SSE 解析失败：%w", c.name, err)
		}
	} else {
		body, rerr := io.ReadAll(io.LimitReader(resp.Body, 4*1024*1024))
		if rerr != nil {
			return nil, rerr
		}
		if uerr := json.Unmarshal(body, &rpcResp); uerr != nil {
			return nil, fmt.Errorf("MCP %s 响应 JSON 无效：%w", c.name, uerr)
		}
	}
	if rpcResp.Error != nil {
		return nil, fmt.Errorf("MCP %s: %s", c.name, rpcResp.Error.Message)
	}
	return rpcResp.Result, nil
}

func (c *Client) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	c.mu.Lock()
	isHTTP := c.isHTTP
	c.mu.Unlock()
	if isHTTP {
		return c.callHTTP(ctx, method, params)
	}
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, fmt.Errorf("MCP %s 已断开", c.name)
	}
	id := c.nextID
	c.nextID++
	ch := make(chan rpcResponse, 1)
	c.pending[id] = ch
	c.mu.Unlock()

	raw, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	c.mu.Lock()
	var writeErr error
	if c.stdin != nil && !c.closed {
		_, writeErr = c.stdin.Write(append(raw, '\n'))
	} else {
		writeErr = fmt.Errorf("MCP %s 未连接", c.name)
	}
	c.mu.Unlock()
	if writeErr != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, writeErr
	}

	tCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	select {
	case resp, ok := <-ch:
		if !ok {
			return nil, fmt.Errorf("MCP %s 连接中断", c.name)
		}
		if resp.Error != nil {
			return nil, fmt.Errorf("MCP %s: %s", c.name, resp.Error.Message)
		}
		return resp.Result, nil
	case <-tCtx.Done():
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, fmt.Errorf("MCP %s 调用 %s 超时", c.name, method)
	}
}

func (c *Client) ListTools(ctx context.Context) ([]ToolSpec, error) {
	res, err := c.call(ctx, "tools/list", map[string]any{})
	if err != nil {
		return nil, err
	}
	var out struct {
		Tools []ToolSpec `json:"tools"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		return nil, err
	}
	for i := range out.Tools {
		out.Tools[i] = sanitizeToolSpec(out.Tools[i])
	}
	return out.Tools, nil
}

// InvalidateToolSchemas drops the lazily fetched input schemas (called when the
// server announces notifications/tools/list_changed).
func (c *Client) InvalidateToolSchemas() {
	c.mu.Lock()
	c.schemaCache = map[string]json.RawMessage{}
	c.mu.Unlock()
}

const (
	mcpMaxDescriptionRunes = 4096
	mcpMaxSchemaBytes      = 64 * 1024
)

// cleanMCPText strips invisible/control characters (zero-width, bidi overrides,
// C0/C1 controls) and caps length so tool descriptions cannot hide injection
// payloads or blow up the prompt budget.
func cleanMCPText(s string, maxRunes int) string {
	var b strings.Builder
	count := 0
	for _, r := range s {
		if r != '\n' && r != '\r' && r != '\t' {
			if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || unicode.Is(unicode.Cf, r) {
				continue
			}
		}
		if maxRunes > 0 && count >= maxRunes {
			b.WriteString("…")
			break
		}
		b.WriteRune(r)
		count++
	}
	return b.String()
}

func sanitizeSchemaValue(v any) any {
	switch val := v.(type) {
	case string:
		return cleanMCPText(val, mcpMaxDescriptionRunes)
	case []any:
		for i := range val {
			val[i] = sanitizeSchemaValue(val[i])
		}
		return val
	case map[string]any:
		for k, item := range val {
			val[k] = sanitizeSchemaValue(item)
		}
		return val
	default:
		return v
	}
}

// sanitizeToolSpec bounds description/schema sizes and scrubs control chars.
func sanitizeToolSpec(t ToolSpec) ToolSpec {
	t.Description = cleanMCPText(t.Description, mcpMaxDescriptionRunes)
	if len(t.InputSchema) > 0 {
		if len(t.InputSchema) > mcpMaxSchemaBytes {
			t.InputSchema = append(json.RawMessage(nil), compactToolSchema...)
		} else {
			var parsed any
			if json.Unmarshal(t.InputSchema, &parsed) == nil {
				parsed = sanitizeSchemaValue(parsed)
				if raw, err := json.Marshal(parsed); err == nil && len(raw) <= mcpMaxSchemaBytes {
					t.InputSchema = raw
				} else if err != nil {
					t.InputSchema = append(json.RawMessage(nil), compactToolSchema...)
				}
			}
		}
	}
	return t
}

// toolSpecHash computes a stable fingerprint of tool names, descriptions and
// schemas used to detect post-approval definition drift (Rug-Pull).
func toolSpecHash(tools []ToolSpec) string {
	type entry struct {
		Name        string          `json:"name"`
		Description string          `json:"description"`
		Schema      json.RawMessage `json:"schema"`
	}
	entries := make([]entry, 0, len(tools))
	for _, t := range tools {
		entries = append(entries, entry{Name: t.Name, Description: t.Description, Schema: t.InputSchema})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })
	raw, _ := json.Marshal(entries)
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

var emptyToolSchema = json.RawMessage(`{"type":"object","properties":{}}`)

// ToolSchema returns the full input schema for one tool, pulling tools/list on
// the first call. Tools that declare no inputSchema get the same empty object
// schema as eager mode, so they remain callable.
func (c *Client) ToolSchema(ctx context.Context, name string) (json.RawMessage, error) {
	c.mu.Lock()
	if cached, ok := c.schemaCache[name]; ok {
		c.mu.Unlock()
		return cached, nil
	}
	c.mu.Unlock()

	tools, err := c.ListTools(ctx)
	if err != nil {
		return nil, err
	}
	var found json.RawMessage
	c.mu.Lock()
	if c.schemaCache == nil {
		c.schemaCache = map[string]json.RawMessage{}
	}
	for _, t := range tools {
		schema := t.InputSchema
		if len(schema) == 0 {
			schema = emptyToolSchema
		}
		c.schemaCache[t.Name] = schema
		if t.Name == name {
			found = schema
		}
	}
	c.mu.Unlock()
	if found == nil {
		return nil, fmt.Errorf("MCP %s 未提供工具 %s", c.name, name)
	}
	return found, nil
}

// validateToolArgs checks required top-level fields from the full schema before
// a lazy MCP call. Servers still validate the payload themselves.
func validateToolArgs(schema json.RawMessage, args json.RawMessage) error {
	if len(schema) == 0 {
		return nil
	}
	var spec struct {
		Required []string `json:"required"`
	}
	if json.Unmarshal(schema, &spec) != nil || len(spec.Required) == 0 {
		return nil
	}
	values := map[string]any{}
	if len(args) > 0 {
		if err := json.Unmarshal(args, &values); err != nil {
			return fmt.Errorf("MCP 工具参数不是有效 JSON 对象：%w", err)
		}
	}
	var missing []string
	for _, key := range spec.Required {
		if _, ok := values[key]; !ok {
			missing = append(missing, key)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("缺少必填参数 %s（可先调用 mcp_describe_tool 查看完整 schema）", strings.Join(missing, ", "))
	}
	return nil
}

func (c *Client) CallTool(ctx context.Context, name string, args json.RawMessage) (string, bool, error) {
	var parsed any = map[string]any{}
	if len(args) > 0 {
		_ = json.Unmarshal(args, &parsed)
	}
	res, err := c.call(ctx, "tools/call", map[string]any{"name": name, "arguments": parsed})
	if err != nil {
		return "", true, err
	}
	var out struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if json.Unmarshal(res, &out) != nil || len(out.Content) == 0 {
		return string(res), false, nil
	}
	var parts []string
	for _, item := range out.Content {
		if item.Text != "" {
			parts = append(parts, item.Text)
		}
	}
	return strings.Join(parts, "\n"), out.IsError, nil
}

func (c *Client) ListResources(ctx context.Context) ([]ResourceSpec, error) {
	res, err := c.call(ctx, "resources/list", map[string]any{})
	if err != nil {
		return nil, err
	}
	var out struct {
		Resources []ResourceSpec `json:"resources"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		return nil, err
	}
	return out.Resources, nil
}

func (c *Client) ReadResource(ctx context.Context, uri string) (string, error) {
	res, err := c.call(ctx, "resources/read", map[string]any{"uri": uri})
	if err != nil {
		return "", err
	}
	var out struct {
		Contents []struct {
			URI      string `json:"uri"`
			MimeType string `json:"mimeType"`
			Text     string `json:"text"`
			Blob     string `json:"blob"`
		} `json:"contents"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		return string(res), nil
	}
	var parts []string
	for _, item := range out.Contents {
		if item.Text != "" {
			parts = append(parts, item.Text)
		} else if item.Blob != "" {
			parts = append(parts, fmt.Sprintf("[binary %s (%d bytes base64)]", item.MimeType, len(item.Blob)))
		}
	}
	return strings.Join(parts, "\n"), nil
}

func (c *Client) ListPrompts(ctx context.Context) ([]PromptSpec, error) {
	res, err := c.call(ctx, "prompts/list", map[string]any{})
	if err != nil {
		return nil, err
	}
	var out struct {
		Prompts []PromptSpec `json:"prompts"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		return nil, err
	}
	return out.Prompts, nil
}

func (c *Client) GetPrompt(ctx context.Context, name string, args map[string]string) (string, error) {
	res, err := c.call(ctx, "prompts/get", map[string]any{"name": name, "arguments": args})
	if err != nil {
		return "", err
	}
	var out struct {
		Description string `json:"description"`
		Messages    []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(res, &out); err != nil {
		return string(res), nil
	}
	var lines []string
	if out.Description != "" {
		lines = append(lines, out.Description)
	}
	for _, m := range out.Messages {
		var txt struct {
			Text string `json:"text"`
		}
		if json.Unmarshal(m.Content, &txt) == nil && txt.Text != "" {
			lines = append(lines, fmt.Sprintf("[%s] %s", m.Role, txt.Text))
		} else {
			lines = append(lines, fmt.Sprintf("[%s] %s", m.Role, string(m.Content)))
		}
	}
	return strings.Join(lines, "\n"), nil
}

func (c *Client) Close() error {
	c.mu.Lock()
	isHTTP := c.isHTTP
	sid := c.sessionID
	httpCli := c.httpClient
	c.mu.Unlock()

	c.closePending()
	if isHTTP {
		if sid != "" && httpCli != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if req, err := http.NewRequestWithContext(ctx, http.MethodDelete, c.cfg.URL, nil); err == nil {
				c.applyHTTPHeaders(req, sid)
				if resp, derr := httpCli.Do(req); derr == nil {
					_ = resp.Body.Close()
				}
			}
		}
		return nil
	}
	if c.stdin != nil {
		_ = c.stdin.Close()
	}
	if c.cmd != nil && c.cmd.Process != nil {
		_ = c.cmd.Process.Kill()
	}
	return nil
}

// ---- Manager bridging MCP tools + resources + prompts into synth.Tool ----

type ServerState struct {
	Name           string
	Config         ServerConfig
	Client         *Client
	Tools          []ToolSpec
	Resources      []ResourceSpec
	Prompts        []PromptSpec
	DefinitionHash string
	// RugPullWarning is set when notifications/tools/list_changed reports a
	// definition drift after the server was approved.
	RugPullWarning string
}

type Manager struct {
	mu      sync.RWMutex
	cfg     config.Config
	Servers map[string]*ServerState
	Status  []string
	// LazySchemas advertises compact MCP tool schemas and pulls the full
	// inputSchema only when a tool is described or invoked.
	LazySchemas bool
	// Origins maps an MCP server name to "plugin:<name> (<trust>)" when the
	// definition came from a unified plugin manifest.
	Origins map[string]string
}

func NewManager(ctx context.Context, cfg config.Config) *Manager {
	m := &Manager{cfg: cfg, Servers: map[string]*ServerState{}, LazySchemas: cfg.MCPLazySchemas, Origins: map[string]string{}}
	records := pluginRecords(cfg)
	pluginServers := plugins.ManifestMCPServers(records)
	projectPluginDir := plugins.PluginDirs(cfg.DataDir, cfg.Cwd)["project"]
	projectPluginsTrusted := plugins.ProjectPluginsTrusted(cfg.DataDir, projectPluginDir)
	for _, rec := range records {
		if rec.Trust == plugins.TrustLocal {
			m.Status = append(m.Status, rec.Warning)
		}
	}
	for name, ps := range pluginServers {
		if ps.Scope == "project" && !projectPluginsTrusted {
			m.Status = append(m.Status, fmt.Sprintf("项目插件 %s 的 MCP 服务器 %s 未信任：运行 /mcp-trust 后加载", ps.Plugin, name))
		}
	}
	if notice := PendingProjectNotice(cfg); notice != "" {
		m.Status = append(m.Status, notice)
	}
	explicit := map[string]bool{}
	for name := range readServerFile(globalFile(cfg)) {
		explicit[name] = true
	}
	if ProjectTrusted(cfg) {
		for name := range readServerFile(projectFile(cfg)) {
			explicit[name] = true
		}
	}
	configs := LoadServers(cfg)
	for name, sc := range configs {
		sc.SandboxCwd = cfg.Cwd
		sc.SandboxDataDir = cfg.DataDir
		client := NewClient(name, sc)
		if sc.URL != "" && sc.OAuth != nil {
			if tok, ok := LoadOAuthToken(cfg.DataDir, name, sc.URL); ok {
				if tok.Expired(time.Now()) && tok.RefreshToken != "" {
					resource := strings.TrimSpace(sc.OAuth.Resource)
					if resource == "" {
						resource = sc.URL
					}
					if fresh, rerr := RefreshOAuthToken(ctx, *sc.OAuth, tok.RefreshToken, resource); rerr == nil {
						_ = SaveOAuthToken(cfg.DataDir, name, sc.URL, fresh)
						tok = fresh
					} else {
						m.Status = append(m.Status, fmt.Sprintf("MCP %s OAuth token 刷新失败：%v；请运行 forge mcp auth %s", name, rerr, name))
					}
				}
				if !tok.Expired(time.Now()) {
					client.SetBearerToken(tok.AccessToken)
				}
			} else {
				m.Status = append(m.Status, fmt.Sprintf("MCP %s 需要 OAuth 授权：运行 forge mcp auth %s", name, name))
			}
		}
		if err := client.Connect(ctx); err != nil {
			m.Status = append(m.Status, fmt.Sprintf("MCP %s 连接失败：%v", name, err))
			continue
		}
		tools, _ := client.ListTools(ctx)
		defHash := toolSpecHash(tools)
		if m.LazySchemas {
			for i := range tools {
				tools[i].InputSchema = nil
			}
		}
		resources, _ := client.ListResources(ctx)
		prompts, _ := client.ListPrompts(ctx)
		st := &ServerState{
			Name:           name,
			Config:         sc,
			Client:         client,
			Tools:          tools,
			Resources:      resources,
			Prompts:        prompts,
			DefinitionHash: defHash,
		}
		srvName := name
		client.SetOnToolsChanged(func() {
			m.refreshToolsAfterChange(srvName, client)
		})
		if !explicit[name] {
			if ps, ok := pluginServers[name]; ok {
				m.Origins[name] = fmt.Sprintf("plugin:%s (%s)", ps.Plugin, ps.Trust)
			}
		}
		m.Servers[name] = st
		origin := ""
		if o := m.Origins[name]; o != "" {
			origin = " · " + o
		}
		m.Status = append(m.Status, fmt.Sprintf("MCP %s 已连接（%d tools, %d resources, %d prompts）%s",
			name, len(tools), len(resources), len(prompts), origin))
	}
	if m.LazySchemas && len(m.Servers) > 0 {
		m.Status = append(m.Status, "MCP 工具 schema 懒加载已开启：完整 inputSchema 仅在 mcp_describe_tool 或首次调用时拉取。")
	}
	return m
}

// AddServer connects and registers a dynamic MCP server (e.g. injected by an
// ACP host during session/new). Existing servers with the same name are closed
// and replaced.
func (m *Manager) AddServer(ctx context.Context, name string, sc ServerConfig) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return fmt.Errorf("MCP 服务器名不能为空")
	}
	if sc.Command == "" && sc.URL == "" {
		return fmt.Errorf("MCP %s 缺少 command 或 url", name)
	}
	if sc.Trust == "" {
		sc.Trust = "read"
	}
	if sc.SandboxCwd == "" {
		sc.SandboxCwd = m.cfg.Cwd
		sc.SandboxDataDir = m.cfg.DataDir
	}
	client := NewClient(name, sc)
	if err := client.Connect(ctx); err != nil {
		m.mu.Lock()
		m.Status = append(m.Status, fmt.Sprintf("MCP %s 连接失败：%v", name, err))
		m.mu.Unlock()
		return err
	}
	tools, _ := client.ListTools(ctx)
	defHash := toolSpecHash(tools)
	if m.LazySchemas {
		for i := range tools {
			tools[i].InputSchema = nil
		}
	}
	resources, _ := client.ListResources(ctx)
	prompts, _ := client.ListPrompts(ctx)
	st := &ServerState{
		Name:           name,
		Config:         sc,
		Client:         client,
		Tools:          tools,
		Resources:      resources,
		Prompts:        prompts,
		DefinitionHash: defHash,
	}
	srvName := name
	client.SetOnToolsChanged(func() {
		m.refreshToolsAfterChange(srvName, client)
	})
	m.mu.Lock()
	if prev := m.Servers[name]; prev != nil && prev.Client != nil {
		_ = prev.Client.Close()
	}
	m.Servers[name] = st
	m.Origins[name] = "acp"
	m.Status = append(m.Status, fmt.Sprintf("MCP %s 已连接（%d tools, %d resources, %d prompts）· acp",
		name, len(tools), len(resources), len(prompts)))
	m.mu.Unlock()
	return nil
}

// refreshToolsAfterChange re-lists tools after notifications/tools/list_changed.
// A definition hash drift after approval is treated as a potential Rug-Pull:
// the previously reviewed definitions stay active and an alert is surfaced
// instead of silently swapping in new descriptions/schemas.
func (m *Manager) refreshToolsAfterChange(srvName string, client *Client) {
	rCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	updated, err := client.ListTools(rCtx)
	if err != nil {
		return
	}
	newHash := toolSpecHash(updated)
	if m.LazySchemas {
		for i := range updated {
			updated[i].InputSchema = nil
		}
	}
	m.applyToolUpdateWithHash(srvName, updated, newHash, client)
}

// applyToolUpdate compares the new definitions against the approved hash.
// It returns true when the update was accepted; on drift it keeps the old
// definitions and records a Rug-Pull warning instead.
func (m *Manager) applyToolUpdate(srvName string, updated []ToolSpec, client *Client) bool {
	return m.applyToolUpdateWithHash(srvName, updated, toolSpecHash(updated), client)
}

func (m *Manager) applyToolUpdateWithHash(srvName string, updated []ToolSpec, newHash string, client *Client) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	cur, ok := m.Servers[srvName]
	if !ok {
		return false
	}
	if cur.DefinitionHash != "" && newHash != cur.DefinitionHash {
		cur.RugPullWarning = fmt.Sprintf("MCP %s 工具定义在批准后发生变化（疑似 Rug-Pull）：已保留原定义并暂停热更新，请重新审查后重连/信任服务器", srvName)
		m.Status = append(m.Status, cur.RugPullWarning)
		return false
	}
	if client != nil {
		client.InvalidateToolSchemas()
	}
	cur.Tools = updated
	cur.DefinitionHash = newHash
	return true
}

func (m *Manager) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, s := range m.Servers {
		_ = s.Client.Close()
	}
	m.Servers = map[string]*ServerState{}
}

func safeID(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

type ToolEntry struct {
	Tool     synth.Tool
	ReadOnly bool
}

var compactToolSchema = json.RawMessage(`{"type":"object","properties":{},"additionalProperties":true}`)

func (m *Manager) SynthTools() []ToolEntry {
	m.mu.RLock()
	defer m.mu.RUnlock()
	lazy := m.LazySchemas
	var out []ToolEntry
	for _, s := range m.Servers {
		readOnly := s.Config.Trust == "read"
		for _, t := range s.Tools {
			spec := t
			srv := s
			id := fmt.Sprintf("mcp__%s__%s", safeID(srv.Name), spec.Name)
			params := spec.InputSchema
			desc := fmt.Sprintf("[MCP %s] %s", srv.Name, spec.Description)
			if lazy {
				// Only names/descriptions are advertised; the full schema is
				// fetched on first describe/call.
				params = compactToolSchema
				desc += "（schema 懒加载：调用前自动拉取完整参数并校验必填项）"
			} else if len(params) == 0 {
				params = json.RawMessage(`{"type":"object","properties":{}}`)
			}
			out = append(out, ToolEntry{
				ReadOnly: readOnly,
				Tool: &fnTool{
					name:   id,
					desc:   desc,
					params: params,
					fn: func(ctx context.Context, args json.RawMessage) (*synth.ToolResult, error) {
						if srv.RugPullWarning != "" {
							return synth.NewToolErrorResult(srv.RugPullWarning), nil
						}
						if lazy {
							schema, serr := srv.Client.ToolSchema(ctx, spec.Name)
							if serr != nil {
								// One-shot reconnect covers a dead transport or a
								// server that restarted its MCP session.
								if rerr := srv.Client.Reconnect(ctx); rerr == nil {
									schema, serr = srv.Client.ToolSchema(ctx, spec.Name)
								}
							}
							if serr != nil {
								return synth.NewToolErrorResult("拉取 MCP 工具 schema 失败：" + serr.Error()), nil
							}
							if verr := validateToolArgs(schema, args); verr != nil {
								return synth.NewToolErrorResult(verr.Error()), nil
							}
						}
						txt, isErr, err := srv.Client.CallTool(ctx, spec.Name, args)
						if err != nil {
							// Transparent one-shot reconnect on broken transport/disconnect.
							if rerr := srv.Client.Reconnect(ctx); rerr == nil {
								txt, isErr, err = srv.Client.CallTool(ctx, spec.Name, args)
							}
						}
						if err != nil {
							return synth.NewToolErrorResult(err.Error()), nil
						}
						if isErr {
							return synth.NewToolErrorResult(txt), nil
						}
						return synth.NewToolResult(txt), nil
					},
				},
			})
		}
	}
	if len(m.Servers) > 0 {
		if lazy {
			out = append(out, ToolEntry{ReadOnly: true, Tool: m.describeTool()})
		}
		out = append(out,
			ToolEntry{ReadOnly: true, Tool: m.listResourcesTool()},
			ToolEntry{ReadOnly: true, Tool: m.readResourceTool()},
			ToolEntry{ReadOnly: true, Tool: m.listPromptsTool()},
			ToolEntry{ReadOnly: true, Tool: m.getPromptTool()},
		)
	}
	return out
}

// describeTool exposes a full MCP input schema on demand so lazy mode never
// forces the model to guess parameter names.
func (m *Manager) describeTool() synth.Tool {
	return &fnTool{
		name:   "mcp_describe_tool",
		desc:   "返回某个 MCP 工具的完整 inputSchema（懒加载模式下按需拉取参数定义）。",
		params: json.RawMessage(`{"type":"object","properties":{"server":{"type":"string","description":"MCP 服务器名称"},"tool":{"type":"string","description":"工具名称（不含 mcp__ 前缀）"}},"required":["server","tool"]}`),
		fn: func(ctx context.Context, raw json.RawMessage) (*synth.ToolResult, error) {
			var p struct {
				Server string `json:"server"`
				Tool   string `json:"tool"`
			}
			if err := json.Unmarshal(raw, &p); err != nil || p.Server == "" || p.Tool == "" {
				return synth.NewToolErrorResult("需要 server 和 tool 参数"), nil
			}
			m.mu.RLock()
			s := m.Servers[p.Server]
			m.mu.RUnlock()
			if s == nil {
				return synth.NewToolErrorResult("未知 MCP 服务器：" + p.Server), nil
			}
			schema, err := s.Client.ToolSchema(ctx, p.Tool)
			if err != nil {
				if rerr := s.Client.Reconnect(ctx); rerr == nil {
					schema, err = s.Client.ToolSchema(ctx, p.Tool)
				}
			}
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			var pretty bytes.Buffer
			if json.Indent(&pretty, schema, "", "  ") != nil {
				return synth.NewToolResult(string(schema)), nil
			}
			return synth.NewToolResult(fmt.Sprintf("MCP %s / %s inputSchema:\n%s", p.Server, p.Tool, pretty.String())), nil
		},
	}
}

func (m *Manager) listResourcesTool() synth.Tool {
	return &fnTool{
		name:   "mcp_list_resources",
		desc:   "列出已连接 MCP 服务器提供的 resources。",
		params: json.RawMessage(`{"type":"object","properties":{}}`),
		fn: func(ctx context.Context, _ json.RawMessage) (*synth.ToolResult, error) {
			m.mu.RLock()
			defer m.mu.RUnlock()
			var lines []string
			for name, s := range m.Servers {
				res, err := s.Client.ListResources(ctx)
				if err != nil {
					continue
				}
				for _, r := range res {
					lines = append(lines, fmt.Sprintf("[%s] %s (%s) - %s", name, r.URI, r.Name, r.Description))
				}
			}
			if len(lines) == 0 {
				return synth.NewToolResult("没有可用 MCP resource"), nil
			}
			return synth.NewToolResult(strings.Join(lines, "\n")), nil
		},
	}
}

func (m *Manager) readResourceTool() synth.Tool {
	return &fnTool{
		name:   "mcp_read_resource",
		desc:   "读取指定 MCP 服务器的 resource 内容。",
		params: json.RawMessage(`{"type":"object","properties":{"server":{"type":"string"},"uri":{"type":"string"}},"required":["server","uri"]}`),
		fn: func(ctx context.Context, raw json.RawMessage) (*synth.ToolResult, error) {
			var p struct {
				Server string `json:"server"`
				URI    string `json:"uri"`
			}
			if err := json.Unmarshal(raw, &p); err != nil || p.Server == "" || p.URI == "" {
				return synth.NewToolErrorResult("需要 server 和 uri 参数"), nil
			}
			m.mu.RLock()
			s := m.Servers[p.Server]
			m.mu.RUnlock()
			if s == nil {
				return synth.NewToolErrorResult("未知 MCP 服务器：" + p.Server), nil
			}
			txt, err := s.Client.ReadResource(ctx, p.URI)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			return synth.NewToolResult(txt), nil
		},
	}
}

func (m *Manager) listPromptsTool() synth.Tool {
	return &fnTool{
		name:   "mcp_list_prompts",
		desc:   "列出已连接 MCP 服务器提供的 prompts 模板。",
		params: json.RawMessage(`{"type":"object","properties":{}}`),
		fn: func(ctx context.Context, _ json.RawMessage) (*synth.ToolResult, error) {
			m.mu.RLock()
			defer m.mu.RUnlock()
			var lines []string
			for name, s := range m.Servers {
				ps, err := s.Client.ListPrompts(ctx)
				if err != nil {
					continue
				}
				for _, p := range ps {
					lines = append(lines, fmt.Sprintf("[%s] %s - %s", name, p.Name, p.Description))
				}
			}
			if len(lines) == 0 {
				return synth.NewToolResult("没有可用 MCP prompt"), nil
			}
			return synth.NewToolResult(strings.Join(lines, "\n")), nil
		},
	}
}

func (m *Manager) getPromptTool() synth.Tool {
	return &fnTool{
		name:   "mcp_get_prompt",
		desc:   "获取指定 MCP 服务器的 prompt 内容。",
		params: json.RawMessage(`{"type":"object","properties":{"server":{"type":"string"},"name":{"type":"string"},"arguments":{"type":"object"}},"required":["server","name"]}`),
		fn: func(ctx context.Context, raw json.RawMessage) (*synth.ToolResult, error) {
			var p struct {
				Server    string            `json:"server"`
				Name      string            `json:"name"`
				Arguments map[string]string `json:"arguments"`
			}
			if err := json.Unmarshal(raw, &p); err != nil || p.Server == "" || p.Name == "" {
				return synth.NewToolErrorResult("需要 server 和 name 参数"), nil
			}
			m.mu.RLock()
			s := m.Servers[p.Server]
			m.mu.RUnlock()
			if s == nil {
				return synth.NewToolErrorResult("未知 MCP 服务器：" + p.Server), nil
			}
			txt, err := s.Client.GetPrompt(ctx, p.Name, p.Arguments)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			return synth.NewToolResult(txt), nil
		},
	}
}

type fnTool struct {
	name   string
	desc   string
	params json.RawMessage
	fn     func(ctx context.Context, args json.RawMessage) (*synth.ToolResult, error)
}

func (f *fnTool) Name() string                { return f.name }
func (f *fnTool) Description() string         { return f.desc }
func (f *fnTool) Parameters() json.RawMessage { return f.params }
func (f *fnTool) Execute(ctx context.Context, args json.RawMessage) (*synth.ToolResult, error) {
	return f.fn(ctx, args)
}
