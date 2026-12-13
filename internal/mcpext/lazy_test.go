package mcpext

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
)

func newLazyMCPServer(t *testing.T) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var listCalls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if json.Unmarshal(raw, &req) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if len(req.ID) == 0 || string(req.ID) == "null" {
			w.WriteHeader(http.StatusOK)
			return
		}
		var result any
		switch req.Method {
		case "initialize":
			result = map[string]any{"protocolVersion": protocolVersion, "capabilities": map[string]any{}}
		case "tools/list":
			listCalls.Add(1)
			result = map[string]any{"tools": []map[string]any{{
				"name":        "echo",
				"description": "echo text",
				"inputSchema": map[string]any{
					"type":       "object",
					"properties": map[string]any{"text": map[string]any{"type": "string"}},
					"required":   []string{"text"},
				},
			}}}
		case "tools/call":
			result = map[string]any{"content": []map[string]any{{"type": "text", "text": "mcp-echo-ok"}}}
		case "resources/list":
			result = map[string]any{"resources": []any{}}
		case "prompts/list":
			result = map[string]any{"prompts": []any{}}
		default:
			result = map[string]any{}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
	}))
	t.Cleanup(srv.Close)
	return srv, &listCalls
}

func writeMCPConfig(t *testing.T, cfg config.Config, url string) {
	t.Helper()
	if err := os.MkdirAll(cfg.DataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(mcpFile{Servers: map[string]ServerConfig{"demo": {URL: url, Trust: "read"}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(globalFile(cfg), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestMCPLazySchemaPulledOnFirstUse(t *testing.T) {
	srv, listCalls := newLazyMCPServer(t)
	cfg := config.Config{Cwd: t.TempDir(), DataDir: t.TempDir(), MCPLazySchemas: true}
	writeMCPConfig(t, cfg, srv.URL)

	mgr := NewManager(context.Background(), cfg)
	defer mgr.Close()
	if len(mgr.Servers) != 1 {
		t.Fatalf("servers = %d (%v)", len(mgr.Servers), mgr.Status)
	}
	if got := listCalls.Load(); got != 1 {
		t.Fatalf("connect should list tools once, got %d", got)
	}
	if mgr.Servers["demo"].Tools[0].InputSchema != nil {
		t.Fatal("lazy mode must not retain the full inputSchema after discovery")
	}

	byName := map[string]ToolEntry{}
	for _, e := range mgr.SynthTools() {
		byName[e.Tool.Name()] = e
	}
	echo := byName["mcp__demo__echo"].Tool
	if echo == nil {
		t.Fatal("missing mcp__demo__echo")
	}
	params := string(echo.Parameters())
	if !strings.Contains(params, "additionalProperties") || strings.Contains(params, `"required"`) {
		t.Fatalf("lazy mode should advertise a compact schema, got %s", params)
	}
	if _, ok := byName["mcp_describe_tool"]; !ok {
		t.Fatal("lazy mode should expose mcp_describe_tool")
	}

	// Invoking the tool pulls the full schema (second tools/list) and enforces
	// required arguments before calling the server.
	res, err := echo.Execute(context.Background(), json.RawMessage(`{}`))
	if err != nil || !res.IsError || !strings.Contains(res.Content, "缺少必填参数") {
		t.Fatalf("missing required arg should fail locally: %+v err=%v", res, err)
	}
	if got := listCalls.Load(); got != 2 {
		t.Fatalf("first invocation should pull schemas, tools/list calls = %d", got)
	}
	res, err = echo.Execute(context.Background(), json.RawMessage(`{"text":"hi"}`))
	if err != nil || res.IsError || !strings.Contains(res.Content, "mcp-echo-ok") {
		t.Fatalf("echo failed: %+v err=%v", res, err)
	}
	if got := listCalls.Load(); got != 2 {
		t.Fatalf("schema should be cached after the first pull, tools/list calls = %d", got)
	}

	desc, err := byName["mcp_describe_tool"].Tool.Execute(context.Background(), json.RawMessage(`{"server":"demo","tool":"echo"}`))
	if err != nil || desc.IsError || !strings.Contains(desc.Content, `"required"`) {
		t.Fatalf("mcp_describe_tool failed: %+v err=%v", desc, err)
	}
}

func TestMCPEagerSchemaModeUnchanged(t *testing.T) {
	srv, listCalls := newLazyMCPServer(t)
	cfg := config.Config{Cwd: t.TempDir(), DataDir: t.TempDir(), MCPLazySchemas: false}
	writeMCPConfig(t, cfg, srv.URL)
	mgr := NewManager(context.Background(), cfg)
	defer mgr.Close()

	byName := map[string]ToolEntry{}
	for _, e := range mgr.SynthTools() {
		byName[e.Tool.Name()] = e
	}
	if _, ok := byName["mcp_describe_tool"]; ok {
		t.Fatal("eager mode should not register mcp_describe_tool")
	}
	echo := byName["mcp__demo__echo"].Tool
	if echo == nil || !strings.Contains(string(echo.Parameters()), `"required"`) {
		t.Fatalf("eager mode should advertise the full schema: %s", echo.Parameters())
	}
	if got := listCalls.Load(); got != 1 {
		t.Fatalf("eager mode should not refetch schemas, got %d", got)
	}
}

func TestUpsertServerValidatesAndTrustGatesProject(t *testing.T) {
	cfg := config.Config{Cwd: t.TempDir(), DataDir: t.TempDir()}
	path, err := UpsertServer(cfg, "global", "demo", ServerConfig{Command: "echo", Args: []string{"hi"}})
	if err != nil {
		t.Fatal(err)
	}
	if path != globalFile(cfg) {
		t.Fatalf("path = %s", path)
	}
	servers := LoadServers(cfg)
	if got, ok := servers["demo"]; !ok || got.Command != "echo" {
		t.Fatalf("global server = %+v", servers)
	}

	for name, sc := range map[string]ServerConfig{
		"both":    {Command: "x", URL: "https://example.com"},
		"nouri":   {URL: "http://example.com/mcp"},
		"badsche": {URL: "ftp://example.com"},
	} {
		if _, err := UpsertServer(cfg, "global", name, sc); err == nil {
			t.Fatalf("server %q should be rejected", name)
		}
	}
	if _, err := UpsertServer(cfg, "global", "bad name!", ServerConfig{Command: "x"}); err == nil {
		t.Fatal("invalid server name should be rejected")
	}

	// Project entries stay untrusted (and therefore unloaded) until the user
	// explicitly trusts the updated file.
	if _, err := UpsertServer(cfg, "project", "proj", ServerConfig{URL: "https://mcp.example.com"}); err != nil {
		t.Fatal(err)
	}
	if ProjectTrusted(cfg) {
		t.Fatal("freshly written project mcp.json must not be trusted automatically")
	}
	if _, ok := LoadServers(cfg)["proj"]; ok {
		t.Fatal("untrusted project server must not load")
	}
	if !TrustProject(cfg) {
		t.Fatal("TrustProject failed")
	}
	if _, ok := LoadServers(cfg)["proj"]; !ok {
		t.Fatal("trusted project server should load")
	}
}

func TestRunOAuthFlowReportsMissingConfig(t *testing.T) {
	cfg := config.Config{Cwd: t.TempDir(), DataDir: t.TempDir()}
	if err := RunOAuthFlow(context.Background(), cfg, "missing", io.Discard); err == nil || !strings.Contains(err.Error(), "未找到") {
		t.Fatalf("missing server error = %v", err)
	}
	if err := os.MkdirAll(cfg.DataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(mcpFile{Servers: map[string]ServerConfig{
		"remote": {URL: "https://mcp.example.com"},
		"stdio":  {Command: "echo"},
	}})
	if err := os.WriteFile(globalFile(cfg), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := RunOAuthFlow(context.Background(), cfg, "remote", io.Discard); err == nil || !strings.Contains(err.Error(), "没有 oauth 配置") {
		t.Fatalf("remote without oauth error = %v", err)
	}
	if err := RunOAuthFlow(context.Background(), cfg, "stdio", io.Discard); err == nil || !strings.Contains(err.Error(), "无需 OAuth") {
		t.Fatalf("stdio OAuth error = %v", err)
	}
}
