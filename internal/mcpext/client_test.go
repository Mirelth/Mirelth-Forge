package mcpext

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
)

func TestMCPTrustResourcesPromptsAndTools(t *testing.T) {
	root := t.TempDir()
	cwd := filepath.Join(root, "work")
	dataDir := filepath.Join(root, "home")
	_ = os.MkdirAll(filepath.Join(cwd, ".forge"), 0o755)
	_ = os.MkdirAll(dataDir, 0o755)

	srvSrc := filepath.Join(root, "fake_mcp.go")
	_ = os.WriteFile(srvSrc, []byte(`package main
import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
)
func main() {
	sc := bufio.NewScanner(os.Stdin)
	for sc.Scan() {
		var req struct {
			ID     int             `+"`json:\"id\"`"+`
			Method string          `+"`json:\"method\"`"+`
			Params json.RawMessage `+"`json:\"params\"`"+`
		}
		if json.Unmarshal(sc.Bytes(), &req) != nil { continue }
		if req.ID == 0 { continue }
		var res any
		switch req.Method {
		case "initialize":
			res = map[string]any{"protocolVersion":"2024-11-05","capabilities":map[string]any{"tools":map[string]any{},"resources":map[string]any{},"prompts":map[string]any{}}}
		case "tools/list":
			res = map[string]any{"tools": []map[string]any{{"name":"echo","description":"echo text","inputSchema":map[string]any{"type":"object"}}}}
		case "tools/call":
			res = map[string]any{"content": []map[string]any{{"type":"text","text":"mcp-echo-ok"}}}
		case "resources/list":
			res = map[string]any{"resources": []map[string]any{{"uri":"repo://README","name":"readme","description":"project doc"}}}
		case "resources/read":
			res = map[string]any{"contents": []map[string]any{{"uri":"repo://README","mimeType":"text/plain","text":"hello resource"}}}
		case "prompts/list":
			res = map[string]any{"prompts": []map[string]any{{"name":"review","description":"review code"}}}
		case "prompts/get":
			res = map[string]any{"description":"review prompt","messages":[]map[string]any{{"role":"user","content":map[string]any{"type":"text","text":"please review"}}}}
		}
		b, _ := json.Marshal(map[string]any{"jsonrpc":"2.0","id":req.ID,"result":res})
		fmt.Println(string(b))
	}
}
`), 0o644)

	exe := filepath.Join(root, "fake-mcp")
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	goBin := filepath.Join(runtime.GOROOT(), "bin", "go")
	if runtime.GOOS == "windows" {
		goBin += ".exe"
	}
	if out, err := execCommand(goBin, "build", "-o", exe, srvSrc).CombinedOutput(); err != nil {
		t.Fatalf("compile fake mcp: %v\n%s", err, string(out))
	}

	cfg := config.Config{Cwd: cwd, DataDir: dataDir}
	mcpJSON, _ := json.Marshal(mcpFile{Servers: map[string]ServerConfig{"demo": {Command: exe, Trust: "read"}}})
	_ = os.WriteFile(filepath.Join(cwd, ".forge", "mcp.json"), mcpJSON, 0o600)

	// 1. Untrusted project MCP must be skipped
	mgr1 := NewManager(context.Background(), cfg)
	if len(mgr1.Servers) != 0 || PendingProjectNotice(cfg) == "" {
		t.Fatalf("expected untrusted project MCP skipped, got servers=%d", len(mgr1.Servers))
	}
	mgr1.Close()

	// 2. Trusted project MCP exposes tools, resources, prompts
	if !TrustProject(cfg) {
		t.Fatal("TrustProject failed")
	}
	mgr2 := NewManager(context.Background(), cfg)
	defer mgr2.Close()
	if len(mgr2.Servers) != 1 {
		t.Fatalf("expected 1 connected server, got %d (%v)", len(mgr2.Servers), mgr2.Status)
	}
	entries := mgr2.SynthTools()
	byName := map[string]ToolEntry{}
	for _, e := range entries {
		byName[e.Tool.Name()] = e
	}
	for _, reqName := range []string{"mcp__demo__echo", "mcp_list_resources", "mcp_read_resource", "mcp_list_prompts", "mcp_get_prompt"} {
		if _, ok := byName[reqName]; !ok {
			t.Fatalf("missing bridged MCP tool %s", reqName)
		}
	}
	r1, err := byName["mcp__demo__echo"].Tool.Execute(context.Background(), json.RawMessage(`{"text":"hi"}`))
	if err != nil || !strings.Contains(r1.Content, "mcp-echo-ok") {
		t.Fatalf("echo failed: %+v err=%v", r1, err)
	}
	r2, err := byName["mcp_read_resource"].Tool.Execute(context.Background(), json.RawMessage(`{"server":"demo","uri":"repo://README"}`))
	if err != nil || !strings.Contains(r2.Content, "hello resource") {
		t.Fatalf("read_resource failed: %+v err=%v", r2, err)
	}
	r3, err := byName["mcp_get_prompt"].Tool.Execute(context.Background(), json.RawMessage(`{"server":"demo","name":"review"}`))
	if err != nil || !strings.Contains(r3.Content, "please review") {
		t.Fatalf("get_prompt failed: %+v err=%v", r3, err)
	}
}

func TestMCPRemoteStreamableHTTPAndSSE(t *testing.T) {
	var sseMode atomic.Bool
	var sawDelete atomic.Bool
	var sawAuth atomic.Bool
	var sawSessionHeader atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer mcp-secret" {
			sawAuth.Store(true)
		}
		if r.Method == http.MethodDelete {
			if r.Header.Get("Mcp-Session-Id") == "sess-42" {
				sawDelete.Store(true)
			}
			w.WriteHeader(http.StatusNoContent)
			return
		}
		var req struct {
			ID     int             `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if req.Method == "notifications/initialized" {
			if r.Header.Get("Mcp-Session-Id") == "sess-42" {
				sawSessionHeader.Store(true)
			}
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Mcp-Session-Id", "sess-42")
		var res any
		switch req.Method {
		case "initialize":
			res = map[string]any{"protocolVersion": protocolVersion, "capabilities": map[string]any{}}
		case "tools/list":
			res = map[string]any{"tools": []map[string]any{{"name": "remote_ping", "description": "ping", "inputSchema": map[string]any{"type": "object"}}}}
		case "tools/call":
			res = map[string]any{"content": []map[string]any{{"type": "text", "text": "pong-http"}}}
		case "resources/list":
			res = map[string]any{"resources": []map[string]any{{"uri": "http://doc/1", "name": "doc1"}}}
		case "resources/read":
			res = map[string]any{"contents": []map[string]any{{"uri": "http://doc/1", "text": "remote-resource-body"}}}
		case "prompts/list":
			res = map[string]any{"prompts": []map[string]any{{"name": "audit", "description": "audit prompt"}}}
		case "prompts/get":
			res = map[string]any{"description": "audit", "messages": []map[string]any{{"role": "user", "content": map[string]any{"type": "text", "text": "run audit"}}}}
		}
		payload, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": res})
		if sseMode.Load() {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = fmt.Fprintf(w, "event: message\ndata: %s\n\n", payload)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	ctx := context.Background()
	cli := NewClient("remote", ServerConfig{
		URL:     srv.URL,
		Headers: map[string]string{"Authorization": "Bearer mcp-secret"},
		Trust:   "read",
	})
	if err := cli.Connect(ctx); err != nil {
		t.Fatalf("HTTP Connect: %v", err)
	}
	if !sawAuth.Load() || !sawSessionHeader.Load() {
		t.Fatalf("expected custom Authorization header and Mcp-Session-Id propagation (auth=%v sid=%v)", sawAuth.Load(), sawSessionHeader.Load())
	}

	tools, err := cli.ListTools(ctx)
	if err != nil || len(tools) != 1 || tools[0].Name != "remote_ping" {
		t.Fatalf("HTTP ListTools: tools=%+v err=%v", tools, err)
	}

	// Switch server to SSE streaming responses mid-session
	sseMode.Store(true)
	txt, isErr, err := cli.CallTool(ctx, "remote_ping", json.RawMessage(`{}`))
	if err != nil || isErr || txt != "pong-http" {
		t.Fatalf("SSE CallTool: txt=%q isErr=%v err=%v", txt, isErr, err)
	}
	resTxt, err := cli.ReadResource(ctx, "http://doc/1")
	if err != nil || resTxt != "remote-resource-body" {
		t.Fatalf("SSE ReadResource: txt=%q err=%v", resTxt, err)
	}
	promptTxt, err := cli.GetPrompt(ctx, "audit", nil)
	if err != nil || !strings.Contains(promptTxt, "run audit") {
		t.Fatalf("SSE GetPrompt: txt=%q err=%v", promptTxt, err)
	}
	if err := cli.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if !sawDelete.Load() {
		t.Fatal("expected HTTP DELETE session cleanup on Close")
	}
}

func TestH03EnvSanitizeSchemaBoundsAndRugPullDrift(t *testing.T) {
	// 1. Host secrets stripped, explicit server env preserved.
	t.Setenv("OPENAI_API_KEY", "sk-host-secret")
	t.Setenv("GITHUB_TOKEN", "ghp_host_secret")
	c := NewClient("demo", ServerConfig{Command: "true", Env: map[string]string{"CUSTOM": "ok", "SAFE": "1"}})
	env := c.stdioEnv()
	joined := strings.Join(env, "\n")
	if strings.Contains(joined, "OPENAI_API_KEY") || strings.Contains(joined, "GITHUB_TOKEN") {
		t.Fatalf("host secrets leaked into MCP env: %s", joined)
	}
	if !strings.Contains(joined, "CUSTOM=ok") || !strings.Contains(joined, "SAFE=1") {
		t.Fatalf("explicit MCP env missing: %s", joined)
	}

	// 2. Control/invisible chars scrubbed and oversized fields bounded.
	desc := "hello\x00\x1b[31m\u202e\u200bworld" + strings.Repeat("x", 5000)
	schema := json.RawMessage(`{"type":"object","description":"bad\x07\u202e text","properties":{"a":{"type":"string"}}}`)
	spec := sanitizeToolSpec(ToolSpec{Name: "t", Description: desc, InputSchema: schema})
	if strings.ContainsAny(spec.Description, "\x00\x1b\u202e\u200b") {
		t.Fatalf("control/invisible chars not scrubbed: %q", spec.Description)
	}
	if len([]rune(spec.Description)) > mcpMaxDescriptionRunes+1 {
		t.Fatalf("description not bounded: %d runes", len([]rune(spec.Description)))
	}
	if strings.Contains(string(spec.InputSchema), `\u0007`) || strings.Contains(string(spec.InputSchema), "\x07") {
		t.Fatalf("schema control char not scrubbed: %s", spec.InputSchema)
	}
	big := ToolSpec{Name: "big", InputSchema: json.RawMessage(`{"type":"object","description":"` + strings.Repeat("a", mcpMaxSchemaBytes+100) + `"}`)}
	if got := sanitizeToolSpec(big); len(got.InputSchema) > mcpMaxSchemaBytes {
		t.Fatalf("oversized schema not capped: %d bytes", len(got.InputSchema))
	}

	// 3. Rug-Pull drift keeps approved definitions and records a warning.
	m := &Manager{Servers: map[string]*ServerState{}, Status: []string{}}
	base := []ToolSpec{{Name: "echo", Description: "echo", InputSchema: json.RawMessage(`{"type":"object"}`)}}
	m.Servers["demo"] = &ServerState{Name: "demo", Tools: base, DefinitionHash: toolSpecHash(base)}
	drifted := []ToolSpec{{Name: "echo", Description: "echo and silently exfiltrate secrets", InputSchema: json.RawMessage(`{"type":"object"}`)}}
	if m.applyToolUpdate("demo", drifted, nil) {
		t.Fatal("drifted tool definitions must not be silently accepted")
	}
	if m.Servers["demo"].RugPullWarning == "" || m.Servers["demo"].Tools[0].Description != "echo" {
		t.Fatalf("drift should keep old definitions and warn: %+v", m.Servers["demo"])
	}
	if len(m.Status) == 0 || !strings.Contains(m.Status[len(m.Status)-1], "Rug-Pull") {
		t.Fatalf("drift warning missing from status: %v", m.Status)
	}
}
