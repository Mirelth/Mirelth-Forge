package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/security"
)

type ServerSpec struct {
	Command     string
	Args        []string
	LanguageID  string
	InstallHint string
}

var servers = map[string]ServerSpec{
	"ts": {
		Command:     "typescript-language-server",
		Args:        []string{"--stdio"},
		LanguageID:  "typescript",
		InstallHint: "npm i -g typescript typescript-language-server",
	},
	"js": {
		Command:     "typescript-language-server",
		Args:        []string{"--stdio"},
		LanguageID:  "javascript",
		InstallHint: "npm i -g typescript typescript-language-server",
	},
	"py": {
		Command:     "pyright-langserver",
		Args:        []string{"--stdio"},
		LanguageID:  "python",
		InstallHint: "npm i -g pyright",
	},
	"go": {
		Command:     "gopls",
		Args:        []string{"serve"},
		LanguageID:  "go",
		InstallHint: "go install golang.org/x/tools/gopls@latest",
	},
	"rs": {
		Command:     "rust-analyzer",
		Args:        nil,
		LanguageID:  "rust",
		InstallHint: "rustup component add rust-analyzer",
	},
	"c": {
		Command:     "clangd",
		Args:        []string{"--stdio"},
		LanguageID:  "c",
		InstallHint: "apt install clangd / brew install llvm（或安装 clangd 并加入 PATH）",
	},
	"cpp": {
		Command:     "clangd",
		Args:        []string{"--stdio"},
		LanguageID:  "cpp",
		InstallHint: "apt install clangd / brew install llvm（或安装 clangd 并加入 PATH）",
	},
	"java": {
		Command:     "jdtls",
		Args:        nil,
		LanguageID:  "java",
		InstallHint: "下载 Eclipse JDT LS 并将 jdtls 加入 PATH",
	},
}

var (
	customServersMu sync.RWMutex
	customServers   = map[string]ServerSpec{}
	envServerExts   = map[string]bool{}
	lastEnvRaw      = "\x00"
)

// RegisterServerSpec registers a custom LSP server for the given extensions
// (e.g. []string{".foo", ".bar"}). Custom entries take precedence over
// built-in specs.
func RegisterServerSpec(exts []string, spec ServerSpec) {
	if strings.TrimSpace(spec.Command) == "" {
		return
	}
	customServersMu.Lock()
	defer customServersMu.Unlock()
	for _, ext := range exts {
		e := normalizeExt(ext)
		if e == "" {
			continue
		}
		customServers[e] = spec
	}
}

// ResetCustomServers clears custom server registrations (tests/provider switches).
func ResetCustomServers() {
	customServersMu.Lock()
	customServers = map[string]ServerSpec{}
	envServerExts = map[string]bool{}
	lastEnvRaw = "\x00"
	customServersMu.Unlock()
}

func normalizeExt(ext string) string {
	e := strings.ToLower(strings.TrimSpace(ext))
	if e == "" {
		return ""
	}
	if !strings.HasPrefix(e, ".") {
		e = "." + e
	}
	return e
}

// CustomServerEntry is one JSON entry accepted by FORGE_LSP_SERVERS /
// FORGE_LSP_CONFIG or LoadCustomServersFile.
type CustomServerEntry struct {
	Command     string   `json:"command"`
	Args        []string `json:"args,omitempty"`
	LanguageID  string   `json:"languageId,omitempty"`
	InstallHint string   `json:"installHint,omitempty"`
	Extensions  []string `json:"extensions"`
}

// LoadCustomServersJSON parses a JSON array (or {"servers": [...]}) and
// registers every entry.
func LoadCustomServersJSON(raw []byte) error {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil
	}
	var entries []CustomServerEntry
	if strings.HasPrefix(trimmed, "{") {
		var wrapper struct {
			Servers []CustomServerEntry `json:"servers"`
		}
		if err := json.Unmarshal(raw, &wrapper); err != nil {
			return fmt.Errorf("解析自定义 LSP 配置失败：%w", err)
		}
		entries = wrapper.Servers
	} else if err := json.Unmarshal(raw, &entries); err != nil {
		return fmt.Errorf("解析自定义 LSP 配置失败：%w", err)
	}
	for _, entry := range entries {
		if strings.TrimSpace(entry.Command) == "" || len(entry.Extensions) == 0 {
			return fmt.Errorf("自定义 LSP 配置项缺少 command 或 extensions")
		}
		RegisterServerSpec(entry.Extensions, ServerSpec{
			Command:     strings.TrimSpace(entry.Command),
			Args:        entry.Args,
			LanguageID:  entry.LanguageID,
			InstallHint: entry.InstallHint,
		})
	}
	return nil
}

// LoadCustomServersFile loads a custom LSP registry JSON file.
func LoadCustomServersFile(path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return LoadCustomServersJSON(raw)
}

func applyEnvCustomServers() {
	raw := strings.TrimSpace(os.Getenv("FORGE_LSP_SERVERS"))
	if raw == "" {
		if path := strings.TrimSpace(os.Getenv("FORGE_LSP_CONFIG")); path != "" {
			if data, err := os.ReadFile(path); err == nil {
				raw = strings.TrimSpace(string(data))
			}
		}
	}
	customServersMu.Lock()
	if raw == lastEnvRaw {
		customServersMu.Unlock()
		return
	}
	for ext := range envServerExts {
		delete(customServers, ext)
	}
	envServerExts = map[string]bool{}
	lastEnvRaw = raw
	customServersMu.Unlock()
	if raw == "" {
		return
	}
	var entries []CustomServerEntry
	if strings.HasPrefix(raw, "{") {
		var wrapper struct {
			Servers []CustomServerEntry `json:"servers"`
		}
		if json.Unmarshal([]byte(raw), &wrapper) == nil {
			entries = wrapper.Servers
		}
	} else {
		_ = json.Unmarshal([]byte(raw), &entries)
	}
	for _, entry := range entries {
		if strings.TrimSpace(entry.Command) == "" {
			continue
		}
		customServersMu.Lock()
		for _, ext := range entry.Extensions {
			e := normalizeExt(ext)
			if e == "" {
				continue
			}
			customServers[e] = ServerSpec{Command: strings.TrimSpace(entry.Command), Args: entry.Args, LanguageID: entry.LanguageID, InstallHint: entry.InstallHint}
			envServerExts[e] = true
		}
		customServersMu.Unlock()
	}
}

func SpecFor(file string) (ServerSpec, bool) {
	applyEnvCustomServers()
	ext := strings.ToLower(filepath.Ext(file))
	customServersMu.RLock()
	if spec, ok := customServers[ext]; ok {
		customServersMu.RUnlock()
		return spec, true
	}
	customServersMu.RUnlock()
	switch ext {
	case ".ts", ".tsx", ".mts", ".cts":
		return servers["ts"], true
	case ".js", ".jsx", ".mjs", ".cjs":
		return servers["js"], true
	case ".py":
		return servers["py"], true
	case ".go":
		return servers["go"], true
	case ".rs":
		return servers["rs"], true
	case ".c":
		return servers["c"], true
	case ".h", ".cc", ".cpp", ".cxx", ".hpp", ".hh", ".hxx":
		return servers["cpp"], true
	case ".java":
		return servers["java"], true
	default:
		return ServerSpec{}, false
	}
}

func SupportedExtensions() []string {
	return []string{".ts", ".tsx", ".js", ".jsx", ".py", ".go", ".rs", ".c", ".h", ".cc", ".cpp", ".cxx", ".hpp", ".hh", ".hxx", ".java"}
}

type Diagnostic struct {
	Range struct {
		Start struct {
			Line      int `json:"line"`
			Character int `json:"character"`
		} `json:"start"`
	} `json:"range"`
	Severity int    `json:"severity"`
	Message  string `json:"message"`
	Source   string `json:"source"`
}

var severityNames = []string{"", "error", "warning", "info", "hint"}

func fileURI(abs string) string {
	slashed := filepath.ToSlash(abs)
	if runtime.GOOS == "windows" && len(slashed) >= 2 && slashed[1] == ':' {
		slashed = strings.ToUpper(slashed[:1]) + slashed[1:]
		return "file:///" + slashed
	}
	if !strings.HasPrefix(slashed, "/") {
		slashed = "/" + slashed
	}
	return "file://" + slashed
}

func uriKey(raw string) string {
	if dec, err := url.PathUnescape(raw); err == nil {
		raw = dec
	}
	if runtime.GOOS == "windows" {
		return strings.ToLower(raw)
	}
	return raw
}

// ResolveOnPath locates command exclusively in explicit PATH entries and strictly skips cwd.
func ResolveOnPath(command, cwd string) string {
	norm := func(p string) string {
		abs, _ := filepath.Abs(p)
		if runtime.GOOS == "windows" {
			return strings.ToLower(abs)
		}
		return abs
	}
	skip := norm(cwd)
	exts := []string{""}
	if runtime.GOOS == "windows" {
		rawExt := os.Getenv("PATHEXT")
		if rawExt == "" {
			rawExt = ".COM;.EXE;.BAT;.CMD"
		}
		exts = nil
		for _, e := range strings.Split(rawExt, ";") {
			if strings.TrimSpace(e) != "" {
				exts = append(exts, e)
			}
		}
	}
	for _, raw := range filepath.SplitList(os.Getenv("PATH")) {
		dir := strings.Trim(strings.TrimSpace(raw), `"`)
		if dir == "" {
			continue
		}
		base, err := filepath.Abs(dir)
		if err != nil || norm(base) == skip {
			continue
		}
		for _, ext := range exts {
			cand := filepath.Join(base, command+ext)
			info, err := os.Stat(cand)
			if err != nil || info.IsDir() {
				continue
			}
			if runtime.GOOS != "windows" && info.Mode()&0o111 == 0 {
				continue
			}
			return cand
		}
	}
	return ""
}

const maxLSPMessageBytes = 16 << 20

type lspRPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

type lspResponse struct {
	Result json.RawMessage
	Error  *lspRPCError
}

type Client struct {
	mu       sync.Mutex
	poolKey  string
	binary   string
	cwd      string
	cmd      *exec.Cmd
	stdin    io.WriteCloser
	nextID   int
	pending  map[int]chan lspResponse
	diags    map[string][]Diagnostic
	diagSeq  map[string]int
	waiters  map[string][]chan struct{}
	openDoc  map[string]int
	initOnce sync.Once
	initErr  error
	closed   bool
	lastUse  time.Time
	waitDone chan struct{}
}

var (
	poolMu sync.Mutex
	pool   = map[string]*Client{}
)

func newClient(poolKey, binary string, spec ServerSpec, cwd string) (*Client, error) {
	cmd := exec.Command(binary, spec.Args...)
	cmd.Dir = cwd
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	c := &Client{
		poolKey: poolKey,
		binary:  binary,
		cwd:     cwd,
		cmd:     cmd,
		stdin:   stdin,
		nextID:   1,
		pending:  map[int]chan lspResponse{},
		diags:    map[string][]Diagnostic{},
		diagSeq:  map[string]int{},
		waiters:  map[string][]chan struct{}{},
		openDoc:  map[string]int{},
		lastUse:  time.Now(),
		waitDone: make(chan struct{}),
	}
	go c.readLoop(stdout)
	go func() {
		_ = cmd.Wait()
		close(c.waitDone)
		c.markClosed()
	}()
	return c, nil
}

func (c *Client) markClosed() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	for id, ch := range c.pending {
		close(ch)
		delete(c.pending, id)
	}
	for k, list := range c.waiters {
		for _, ch := range list {
			close(ch)
		}
		delete(c.waiters, k)
	}
	c.mu.Unlock()

	poolMu.Lock()
	if pool[c.poolKey] == c {
		delete(pool, c.poolKey)
	}
	poolMu.Unlock()
}

func (c *Client) readLoop(r io.Reader) {
	br := bufio.NewReader(r)
	for {
		contentLen := -1
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				c.markClosed()
				return
			}
			trimmed := strings.TrimRight(line, "\r\n")
			if trimmed == "" {
				break
			}
			if strings.HasPrefix(strings.ToLower(trimmed), "content-length:") {
				v := strings.TrimSpace(trimmed[len("content-length:"):])
				contentLen, _ = strconv.Atoi(v)
			}
		}
		if contentLen <= 0 {
			continue
		}
		if contentLen > maxLSPMessageBytes {
			c.markClosed()
			return
		}
		body := make([]byte, contentLen)
		if _, err := io.ReadFull(br, body); err != nil {
			c.markClosed()
			return
		}
		c.handleFrame(body)
	}
}

func (c *Client) handleFrame(body []byte) {
	var msg struct {
		ID     *int            `json:"id"`
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
		Result json.RawMessage `json:"result"`
		Error  *lspRPCError     `json:"error"`
	}
	if json.Unmarshal(body, &msg) != nil {
		return
	}
	if msg.ID != nil && msg.Method == "" {
		c.mu.Lock()
		ch := c.pending[*msg.ID]
		delete(c.pending, *msg.ID)
		c.mu.Unlock()
		if ch != nil {
			ch <- lspResponse{Result: msg.Result, Error: msg.Error}
			close(ch)
		}
		return
	}
	if msg.Method == "textDocument/publishDiagnostics" {
		var p struct {
			URI         string       `json:"uri"`
			Diagnostics []Diagnostic `json:"diagnostics"`
		}
		if json.Unmarshal(msg.Params, &p) == nil {
			key := uriKey(p.URI)
			c.mu.Lock()
			c.diags[key] = p.Diagnostics
			c.diagSeq[key]++
			list := c.waiters[key]
			delete(c.waiters, key)
			c.mu.Unlock()
			for _, ch := range list {
				close(ch)
			}
		}
		return
	}
	if msg.ID != nil && msg.Method != "" {
		_ = c.send(map[string]any{"jsonrpc": "2.0", "id": *msg.ID, "result": nil})
	}
}

func (c *Client) send(payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	frame := fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(raw), string(raw))
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return fmt.Errorf("LSP 服务器已关闭")
	}
	_, err = io.WriteString(c.stdin, frame)
	return err
}

func (c *Client) request(ctx context.Context, method string, params any) (json.RawMessage, error) {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, fmt.Errorf("LSP 服务器已关闭")
	}
	id := c.nextID
	c.nextID++
	ch := make(chan lspResponse, 1)
	c.pending[id] = ch
	c.mu.Unlock()

	if err := c.send(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params}); err != nil {
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, err
	}
	select {
	case res, ok := <-ch:
		if !ok {
			return nil, fmt.Errorf("LSP 连接已断开")
		}
		if res.Error != nil {
			return nil, fmt.Errorf("LSP %s 错误（%d）：%s", method, res.Error.Code, res.Error.Message)
		}
		return res.Result, nil
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return nil, ctx.Err()
	}
}

func (c *Client) notify(method string, params any) {
	_ = c.send(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
}

func (c *Client) ensureInitialized(ctx context.Context) error {
	c.initOnce.Do(func() {
		initCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		defer cancel()
		rootURI := fileURI(c.cwd)
		_, err := c.request(initCtx, "initialize", map[string]any{
			"processId": os.Getpid(),
			"rootUri":   rootURI,
			"capabilities": map[string]any{
				"textDocument": map[string]any{
					"publishDiagnostics": map[string]any{"relatedInformation": false},
					"diagnostic":         map[string]any{"dynamicRegistration": false},
				},
			},
			"workspaceFolders": []map[string]any{{"uri": rootURI, "name": filepath.Base(c.cwd)}},
		})
		if err != nil {
			c.initErr = err
			return
		}
		c.notify("initialized", map[string]any{})
		time.Sleep(150 * time.Millisecond)
	})
	return c.initErr
}

func (c *Client) syncDocument(ctx context.Context, abs string, spec ServerSpec) (string, error) {
	if err := c.ensureInitialized(ctx); err != nil {
		return "", err
	}
	textBytes, err := os.ReadFile(abs)
	if err != nil {
		return "", err
	}
	uri := fileURI(abs)
	key := uriKey(uri)

	c.mu.Lock()
	c.lastUse = time.Now()
	ver, warm := c.openDoc[key]
	if !warm {
		c.openDoc[key] = 1
	} else {
		c.openDoc[key] = ver + 1
	}
	c.mu.Unlock()

	if !warm {
		c.notify("textDocument/didOpen", map[string]any{
			"textDocument": map[string]any{
				"uri":        uri,
				"languageId": spec.LanguageID,
				"version":    1,
				"text":       string(textBytes),
			},
		})
	} else {
		c.notify("textDocument/didChange", map[string]any{
			"textDocument":   map[string]any{"uri": uri, "version": ver + 1},
			"contentChanges": []map[string]any{{"text": string(textBytes)}},
		})
	}
	return uri, nil
}

type lspPosition struct {
	Line      int `json:"line"`
	Character int `json:"character"`
}

type lspRange struct {
	Start lspPosition `json:"start"`
	End   lspPosition `json:"end"`
}

type lspLocation struct {
	URI   string   `json:"uri"`
	Range lspRange `json:"range"`
}

type lspLocationLink struct {
	TargetURI            string   `json:"targetUri"`
	TargetSelectionRange lspRange `json:"targetSelectionRange"`
	TargetRange          lspRange `json:"targetRange"`
}

type lspDocumentSymbol struct {
	Name           string              `json:"name"`
	Detail         string              `json:"detail,omitempty"`
	Kind           int                 `json:"kind"`
	Range          lspRange            `json:"range"`
	SelectionRange lspRange            `json:"selectionRange"`
	Children       []lspDocumentSymbol `json:"children,omitempty"`
}

type lspSymbolInfo struct {
	Name     string      `json:"name"`
	Kind     int         `json:"kind"`
	Location lspLocation `json:"location"`
}

func uriToDisplayPath(cwd, rawURI string) string {
	u, err := url.Parse(rawURI)
	if err != nil || u.Scheme != "file" {
		return rawURI
	}
	p := u.Path
	if runtime.GOOS == "windows" && len(p) >= 3 && p[0] == '/' && p[2] == ':' {
		p = p[1:]
	}
	p = filepath.FromSlash(p)
	if rel, rerr := filepath.Rel(cwd, p); rerr == nil {
		return filepath.ToSlash(rel)
	}
	return filepath.ToSlash(p)
}

func readPreviewLine(cwd, rawURI string, line0 int) string {
	u, err := url.Parse(rawURI)
	if err != nil || u.Scheme != "file" {
		return ""
	}
	p := u.Path
	if runtime.GOOS == "windows" && len(p) >= 3 && p[0] == '/' && p[2] == ':' {
		p = p[1:]
	}
	p = filepath.FromSlash(p)
	if _, rerr := security.ResolveWithin(cwd, p); rerr != nil {
		return ""
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	lines := strings.Split(string(raw), "\n")
	if line0 < 0 || line0 >= len(lines) {
		return ""
	}
	return strings.TrimSpace(lines[line0])
}

func parseLocations(raw json.RawMessage) []lspLocation {
	trim := strings.TrimSpace(string(raw))
	if trim == "" || trim == "null" {
		return nil
	}
	if strings.HasPrefix(trim, "{") {
		var single lspLocation
		if json.Unmarshal(raw, &single) == nil && single.URI != "" {
			return []lspLocation{single}
		}
		return nil
	}
	var locs []lspLocation
	if json.Unmarshal(raw, &locs) == nil && len(locs) > 0 && locs[0].URI != "" {
		return locs
	}
	var links []lspLocationLink
	if json.Unmarshal(raw, &links) == nil && len(links) > 0 {
		out := make([]lspLocation, 0, len(links))
		for _, lk := range links {
			r := lk.TargetSelectionRange
			if r.Start.Line == 0 && r.Start.Character == 0 && (lk.TargetRange.Start.Line != 0 || lk.TargetRange.Start.Character != 0) {
				r = lk.TargetRange
			}
			out = append(out, lspLocation{URI: lk.TargetURI, Range: r})
		}
		return out
	}
	return nil
}

func formatLocations(cwd string, locs []lspLocation, emptyMsg string, maxCount int) string {
	if len(locs) == 0 {
		return emptyMsg
	}
	truncated := len(locs) > maxCount
	if truncated {
		locs = locs[:maxCount]
	}
	var out []string
	for _, loc := range locs {
		disp := uriToDisplayPath(cwd, loc.URI)
		line := loc.Range.Start.Line + 1
		col := loc.Range.Start.Character + 1
		preview := readPreviewLine(cwd, loc.URI, loc.Range.Start.Line)
		if preview != "" {
			out = append(out, fmt.Sprintf("%s:%d:%d  %s", disp, line, col, preview))
		} else {
			out = append(out, fmt.Sprintf("%s:%d:%d", disp, line, col))
		}
	}
	if truncated {
		out = append(out, fmt.Sprintf("… 仅显示前 %d 项", maxCount))
	}
	return strings.Join(out, "\n")
}

func symbolKindName(k int) string {
	names := map[int]string{
		1: "File", 2: "Module", 3: "Namespace", 4: "Package", 5: "Class", 6: "Method",
		7: "Property", 8: "Field", 9: "Constructor", 10: "Enum", 11: "Interface",
		12: "Function", 13: "Variable", 14: "Constant", 15: "String", 23: "Struct",
	}
	if n, ok := names[k]; ok {
		return n
	}
	return "Symbol"
}

func acquireDocClient(ctx context.Context, cwd, target string) (*Client, string, string, error) {
	abs, err := security.ResolveWithin(cwd, target)
	if err != nil {
		return nil, "", "", err
	}
	info, err := os.Stat(abs)
	if err != nil || info.IsDir() {
		return nil, "", "", fmt.Errorf("文件不存在：%s", target)
	}
	spec, ok := SpecFor(abs)
	if !ok {
		return nil, "", "", fmt.Errorf("暂不支持该文件类型的 LSP 操作：%s（支持 ts/tsx/js/jsx/py/go/rs）", filepath.Ext(abs))
	}
	client, err := acquireClient(spec, cwd)
	if err != nil {
		return nil, "", "", err
	}
	uri, err := client.syncDocument(ctx, abs, spec)
	if err != nil {
		return nil, "", "", err
	}
	return client, abs, uri, nil
}

// GotoDefinition queries textDocument/definition at 1-based line and character.
func GotoDefinition(ctx context.Context, cwd, target string, line, col int) (string, error) {
	if line < 1 {
		line = 1
	}
	if col < 1 {
		col = 1
	}
	client, _, uri, err := acquireDocClient(ctx, cwd, target)
	if err != nil {
		return "", err
	}
	qCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	raw, err := client.request(qCtx, "textDocument/definition", map[string]any{
		"textDocument": map[string]any{"uri": uri},
		"position":     map[string]any{"line": line - 1, "character": col - 1},
	})
	if err != nil {
		return "", err
	}
	return formatLocations(cwd, parseLocations(raw), "未找到符号定义位置", 20), nil
}

// FindReferences queries textDocument/references at 1-based line and character.
func FindReferences(ctx context.Context, cwd, target string, line, col int, includeDecl bool) (string, error) {
	if line < 1 {
		line = 1
	}
	if col < 1 {
		col = 1
	}
	client, _, uri, err := acquireDocClient(ctx, cwd, target)
	if err != nil {
		return "", err
	}
	qCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	raw, err := client.request(qCtx, "textDocument/references", map[string]any{
		"textDocument": map[string]any{"uri": uri},
		"position":     map[string]any{"line": line - 1, "character": col - 1},
		"context":      map[string]any{"includeDeclaration": includeDecl},
	})
	if err != nil {
		return "", err
	}
	return formatLocations(cwd, parseLocations(raw), "未找到引用位置", 80), nil
}

// Hover queries textDocument/hover at 1-based line and character.
func Hover(ctx context.Context, cwd, target string, line, col int) (string, error) {
	if line < 1 {
		line = 1
	}
	if col < 1 {
		col = 1
	}
	client, _, uri, err := acquireDocClient(ctx, cwd, target)
	if err != nil {
		return "", err
	}
	qCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	raw, err := client.request(qCtx, "textDocument/hover", map[string]any{
		"textDocument": map[string]any{"uri": uri},
		"position":     map[string]any{"line": line - 1, "character": col - 1},
	})
	if err != nil {
		return "", err
	}
	if len(raw) == 0 || strings.TrimSpace(string(raw)) == "null" {
		return "该位置无 Hover 类型/文档信息", nil
	}
	var hv struct {
		Contents json.RawMessage `json:"contents"`
	}
	if err := json.Unmarshal(raw, &hv); err != nil || len(hv.Contents) == 0 {
		return "该位置无 Hover 类型/文档信息", nil
	}
	var str string
	if json.Unmarshal(hv.Contents, &str) == nil {
		if strings.TrimSpace(str) == "" {
			return "该位置无 Hover 类型/文档信息", nil
		}
		return strings.TrimSpace(str), nil
	}
	var mc struct {
		Value string `json:"value"`
	}
	if json.Unmarshal(hv.Contents, &mc) == nil && strings.TrimSpace(mc.Value) != "" {
		return strings.TrimSpace(mc.Value), nil
	}
	var arr []json.RawMessage
	if json.Unmarshal(hv.Contents, &arr) == nil && len(arr) > 0 {
		var parts []string
		for _, item := range arr {
			var s string
			if json.Unmarshal(item, &s) == nil && strings.TrimSpace(s) != "" {
				parts = append(parts, strings.TrimSpace(s))
				continue
			}
			var obj struct {
				Language string `json:"language"`
				Value    string `json:"value"`
			}
			if json.Unmarshal(item, &obj) == nil && strings.TrimSpace(obj.Value) != "" {
				parts = append(parts, strings.TrimSpace(obj.Value))
			}
		}
		if len(parts) > 0 {
			return strings.Join(parts, "\n\n"), nil
		}
	}
	return "该位置无 Hover 类型/文档信息", nil
}

// DocumentSymbols queries textDocument/documentSymbol for target file.
func DocumentSymbols(ctx context.Context, cwd, target string) (string, error) {
	client, _, uri, err := acquireDocClient(ctx, cwd, target)
	if err != nil {
		return "", err
	}
	qCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	raw, err := client.request(qCtx, "textDocument/documentSymbol", map[string]any{
		"textDocument": map[string]any{"uri": uri},
	})
	if err != nil {
		return "", err
	}
	if len(raw) == 0 || strings.TrimSpace(string(raw)) == "null" {
		return "文件中未发现符号", nil
	}

	var docSyms []lspDocumentSymbol
	if json.Unmarshal(raw, &docSyms) == nil && len(docSyms) > 0 && (docSyms[0].SelectionRange.Start.Line > 0 || docSyms[0].Range.End.Line > 0 || len(docSyms[0].Children) > 0 || docSyms[0].Name != "") {
		// Check whether it actually populated Range/SelectionRange vs SymbolInformation (which uses Location).
		if docSyms[0].Range.End.Line > 0 || docSyms[0].SelectionRange.Start.Line > 0 || len(docSyms[0].Children) > 0 || !strings.Contains(string(raw), `"location"`) {
			var lines []string
			var walk func(syms []lspDocumentSymbol, depth int)
			walk = func(syms []lspDocumentSymbol, depth int) {
				for _, s := range syms {
					if len(lines) >= 200 {
						return
					}
					r := s.SelectionRange
					if r.Start.Line == 0 && s.Range.Start.Line > 0 {
						r = s.Range
					}
					indent := strings.Repeat("  ", depth)
					detail := ""
					if s.Detail != "" {
						detail = " " + s.Detail
					}
					lines = append(lines, fmt.Sprintf("%s%s [%s] :%d%s", indent, s.Name, symbolKindName(s.Kind), r.Start.Line+1, detail))
					if len(s.Children) > 0 {
						walk(s.Children, depth+1)
					}
				}
			}
			walk(docSyms, 0)
			if len(lines) > 0 {
				return strings.Join(lines, "\n"), nil
			}
		}
	}

	var symInfos []lspSymbolInfo
	if json.Unmarshal(raw, &symInfos) == nil && len(symInfos) > 0 {
		var lines []string
		for _, s := range symInfos {
			if len(lines) >= 200 {
				break
			}
			lines = append(lines, fmt.Sprintf("%s [%s] :%d", s.Name, symbolKindName(s.Kind), s.Location.Range.Start.Line+1))
		}
		if len(lines) > 0 {
			return strings.Join(lines, "\n"), nil
		}
	}
	return "文件中未发现符号", nil
}

// AutoDiagnoseIfAvailable runs fast incremental LSP diagnostics after an edit only
// if a supported language server binary is already installed on PATH.
func AutoDiagnoseIfAvailable(ctx context.Context, cwd, target string) string {
	abs, err := security.ResolveWithin(cwd, target)
	if err != nil {
		return ""
	}
	spec, ok := SpecFor(abs)
	if !ok || ResolveOnPath(spec.Command, cwd) == "" {
		return ""
	}
	dCtx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()
	out, err := Diagnose(dCtx, cwd, target)
	if err != nil || strings.Contains(out, "LSP 未报告诊断问题") {
		return ""
	}
	return out
}

func (c *Client) checkDocument(ctx context.Context, abs string, spec ServerSpec) ([]Diagnostic, error) {
	if err := c.ensureInitialized(ctx); err != nil {
		return nil, err
	}
	textBytes, err := os.ReadFile(abs)
	if err != nil {
		return nil, err
	}
	uri := fileURI(abs)
	key := uriKey(uri)

	c.mu.Lock()
	c.lastUse = time.Now()
	prevSeq := c.diagSeq[key]
	ver, warm := c.openDoc[key]
	if !warm {
		c.openDoc[key] = 1
	} else {
		c.openDoc[key] = ver + 1
	}
	waitCh := make(chan struct{})
	c.waiters[key] = append(c.waiters[key], waitCh)
	c.mu.Unlock()

	if !warm {
		c.notify("textDocument/didOpen", map[string]any{
			"textDocument": map[string]any{
				"uri":        uri,
				"languageId": spec.LanguageID,
				"version":    1,
				"text":       string(textBytes),
			},
		})
	} else {
		c.notify("textDocument/didChange", map[string]any{
			"textDocument":   map[string]any{"uri": uri, "version": ver + 1},
			"contentChanges": []map[string]any{{"text": string(textBytes)}},
		})
	}

	timeout := 10 * time.Second
	if warm {
		timeout = 4 * time.Second
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case <-waitCh:
	case <-timer.C:
	case <-ctx.Done():
	}

	c.mu.Lock()
	gotSeq := c.diagSeq[key]
	diags := append([]Diagnostic(nil), c.diags[key]...)
	// Remove our waiter if the notification did not arrive, so timed-out or
	// cancelled checks do not accumulate closed channels in the map.
	if list := c.waiters[key]; len(list) > 0 {
		kept := list[:0]
		for _, ch := range list {
			if ch != waitCh {
				kept = append(kept, ch)
			}
		}
		if len(kept) == 0 {
			delete(c.waiters, key)
		} else {
			c.waiters[key] = kept
		}
	}
	c.mu.Unlock()

	if gotSeq > prevSeq {
		return diags, nil
	}

	// Fallback: LSP 3.17 pull diagnostics
	pullCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if raw, err := c.request(pullCtx, "textDocument/diagnostic", map[string]any{
		"textDocument": map[string]any{"uri": uri},
	}); err == nil && len(raw) > 0 {
		var pulled struct {
			Items []Diagnostic `json:"items"`
		}
		if json.Unmarshal(raw, &pulled) == nil && pulled.Items != nil {
			return pulled.Items, nil
		}
	}
	return diags, nil
}

func (c *Client) Dispose() {
	c.mu.Lock()
	already := c.closed
	c.mu.Unlock()
	if !already {
		ctx, cancel := context.WithTimeout(context.Background(), 1200*time.Millisecond)
		_, _ = c.request(ctx, "shutdown", map[string]any{})
		cancel()
		c.notify("exit", map[string]any{})
	}
	if c.cmd != nil && c.cmd.Process != nil {
		if c.waitDone != nil {
			select {
			case <-c.waitDone:
			case <-time.After(300 * time.Millisecond):
				_ = c.cmd.Process.Kill()
				select {
				case <-c.waitDone:
				case <-time.After(500 * time.Millisecond):
				}
			}
		} else {
			done := make(chan struct{})
			go func() {
				_ = c.cmd.Process.Kill()
				close(done)
			}()
			<-done
		}
	}
	c.markClosed()
}

func acquireClient(spec ServerSpec, cwd string) (*Client, error) {
	bin := ResolveOnPath(spec.Command, cwd)
	if bin == "" {
		return nil, fmt.Errorf("语言服务器不可用：%s。安装方法：%s", spec.Command, spec.InstallHint)
	}
	key := cwd + "\x00" + spec.Command
	poolMu.Lock()
	existing := pool[key]
	if existing != nil {
		existing.mu.Lock()
		ok := !existing.closed && existing.binary == bin
		existing.mu.Unlock()
		if ok {
			poolMu.Unlock()
			return existing, nil
		}
		delete(pool, key)
		go existing.Dispose()
	}
	poolMu.Unlock()

	client, err := newClient(key, bin, spec, cwd)
	if err != nil {
		return nil, err
	}
	poolMu.Lock()
	pool[key] = client
	poolMu.Unlock()
	return client, nil
}

func DisposeAll() {
	poolMu.Lock()
	clients := make([]*Client, 0, len(pool))
	for k, c := range pool {
		clients = append(clients, c)
		delete(pool, k)
	}
	poolMu.Unlock()
	for _, c := range clients {
		c.Dispose()
	}
}

func Diagnose(ctx context.Context, cwd, target string) (string, error) {
	abs, err := security.ResolveWithin(cwd, target)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(abs)
	if err != nil || info.IsDir() {
		return "", fmt.Errorf("文件不存在：%s", target)
	}
	spec, ok := SpecFor(abs)
	if !ok {
		return "", fmt.Errorf("暂不支持该文件类型的诊断：%s（支持 ts/tsx/js/jsx/py/go/rs）", filepath.Ext(abs))
	}

	for attempt := 0; attempt < 2; attempt++ {
		client, err := acquireClient(spec, cwd)
		if err != nil {
			return "", err
		}
		list, err := client.checkDocument(ctx, abs, spec)
		if err != nil {
			client.Dispose()
			if attempt == 0 {
				continue
			}
			return "", err
		}
		if len(list) == 0 {
			return fmt.Sprintf("%s：LSP 未报告诊断问题（%s）。仅覆盖单文件及其可见依赖。", target, spec.Command), nil
		}
		limit := len(list)
		if limit > 50 {
			limit = 50
		}
		var lines []string
		for _, d := range list[:limit] {
			sev := "error"
			if d.Severity > 0 && d.Severity < len(severityNames) {
				sev = severityNames[d.Severity]
			}
			msg := strings.Join(strings.Fields(d.Message), " ")
			src := ""
			if d.Source != "" {
				src = fmt.Sprintf(" (%s)", d.Source)
			}
			lines = append(lines, fmt.Sprintf("%s:%d:%d [%s] %s%s",
				target, d.Range.Start.Line+1, d.Range.Start.Character+1, sev, msg, src))
		}
		return fmt.Sprintf("%s：%d 条诊断\n%s", target, len(list), strings.Join(lines, "\n")), nil
	}
	return "", fmt.Errorf("LSP 诊断失败：%s", spec.Command)
}
