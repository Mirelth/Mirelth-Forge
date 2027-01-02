package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func TestEngineRunTurnPlanGateUndoAndAGUI(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	cwd := filepath.Join(root, "work")
	home := filepath.Join(root, "home")
	_ = os.MkdirAll(cwd, 0o755)
	_ = os.MkdirAll(home, 0o755)
	_ = os.WriteFile(filepath.Join(cwd, "AGENTS.md"), []byte("始终用中文回复"), 0o644)
	_ = os.WriteFile(filepath.Join(cwd, "app.go"), []byte("package main\n"), 0o644)

	cfg := config.Load(config.Overrides{
		Provider: "demo",
		Cwd:      cwd,
		DataDir:  home,
		Mode:     config.ModePlan,
		Yes:      true,
	})
	eng, err := NewEngine(ctx, cfg, EngineOptions{})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	// 1. RunTurn with @app.go in Plan mode
	out, err := eng.RunTurn(ctx, "请分析 @app.go", nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if out.Answer == "" || len(out.Refs) != 1 || out.Refs[0].Path != "app.go" {
		t.Fatalf("unexpected RunTurn output: %+v", out)
	}

	// 2. Nonlinear tree fork & checkout
	if err := eng.Tree.Fork("alt", ""); err != nil {
		t.Fatalf("Fork: %v", err)
	}
	if _, err := eng.RunTurn(ctx, "分支上的问题", nil, nil, nil, nil); err != nil {
		t.Fatalf("RunTurn on fork: %v", err)
	}
	if len(eng.Tree.ActivePath()) != 4 {
		t.Fatalf("expected 4 nodes on fork path, got %d", len(eng.Tree.ActivePath()))
	}
	if err := eng.Tree.Checkout("main"); err != nil {
		t.Fatal(err)
	}
	if len(eng.Tree.ActivePath()) != 2 {
		t.Fatalf("expected 2 nodes on main path, got %d", len(eng.Tree.ActivePath()))
	}

	// 3. AG-UI endpoint & healthz
	mux := eng.NewAGUIMux()
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"service":"forge"`) {
		t.Fatalf("unexpected /healthz response: %d %s", rec.Code, rec.Body.String())
	}

	// 3b. Auth-wrapped AG-UI mux enforces Bearer token & loopback Origin
	authMux := eng.NewAGUIMuxWithAuth("secret-tok")
	unauthReq := httptest.NewRequest(http.MethodPost, "/agui", strings.NewReader(`{}`))
	unauthRec := httptest.NewRecorder()
	authMux.ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", unauthRec.Code)
	}
	badOriginReq := httptest.NewRequest(http.MethodPost, "/agui", strings.NewReader(`{}`))
	badOriginReq.Header.Set("Origin", "https://evil.example.com")
	badOriginReq.Header.Set("Authorization", "Bearer secret-tok")
	badOriginRec := httptest.NewRecorder()
	authMux.ServeHTTP(badOriginRec, badOriginReq)
	if badOriginRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-site origin, got %d", badOriginRec.Code)
	}
	okReq := httptest.NewRequest(http.MethodPost, "/agui", strings.NewReader(`{"threadId":"t1","runId":"r1","messages":[{"role":"user","content":"hi"}]}`))
	okReq.Header.Set("Authorization", "Bearer secret-tok")
	okReq.Header.Set("Origin", "http://localhost:3000")
	okRec := httptest.NewRecorder()
	authMux.ServeHTTP(okRec, okReq)
	if okRec.Code == http.StatusUnauthorized || okRec.Code == http.StatusForbidden {
		t.Fatalf("expected authorized loopback request to pass auth middleware, got %d", okRec.Code)
	}

	// 3c. /wasm-trust pins Ed25519 key and loads tool into engine registry
	wasmDir := filepath.Join(cwd, ".forge", "wasm")
	_ = os.MkdirAll(wasmDir, 0o755)
	priv, pub, _ := synth.WASMGenerateKeyPair()
	wbytes := security.BuildSampleAuditWASM()
	wsig, _, _ := synth.WASMSignWASM(wbytes, priv)
	wmeta, _ := json.Marshal(synth.WASMToolMetadata{
		Name: "trusted_probe", Description: "probe", Version: "1.0.0",
		ExecuteFunc: "tool_execute", Parameters: json.RawMessage(`{"type":"object"}`),
		Signature: wsig, PublicKey: pub,
	})
	_ = os.WriteFile(filepath.Join(wasmDir, "trusted_probe.wasm"), wbytes, 0o644)
	_ = os.WriteFile(filepath.Join(wasmDir, "trusted_probe.meta.json"), wmeta, 0o644)
	var imgs []string
	wtOut, _ := ExecuteSlash(ctx, eng, "/wasm-trust", &imgs)
	if _, ok := eng.Registry.Get("trusted_probe"); !strings.Contains(wtOut, "trusted_probe") || !ok {
		t.Fatalf("expected /wasm-trust to load trusted_probe into registry, got %q", wtOut)
	}

	// 4. Offline selftest passes
	if code := RunSelftest(ctx); code != 0 {
		t.Fatalf("RunSelftest returned %d", code)
	}
}

func TestRunTurnMultimodalWireFormat(t *testing.T) {
	var capturedBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		bodyStr := string(raw)
		if strings.Contains(bodyStr, `"image_url"`) {
			capturedBody = bodyStr
		}
		if strings.Contains(bodyStr, `"stream":true`) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"id\":\"cmpl-1\",\"choices\":[{\"delta\":{\"content\":\"看\"}}]}\n\n")
			_, _ = io.WriteString(w, "data: {\"id\":\"cmpl-1\",\"choices\":[{\"delta\":{\"content\":\"到了图片\"},\"finish_reason\":\"stop\"}]}\n\n")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"cmpl-2","choices":[{"message":{"role":"assistant","content":"已结合视觉分析与 ui.go 完成排查"},"finish_reason":"stop"}]}`)
	}))
	defer srv.Close()

	root := t.TempDir()
	cwd := filepath.Join(root, "work")
	home := filepath.Join(root, "home")
	_ = os.MkdirAll(filepath.Join(cwd, ".forge"), 0o755)
	_ = os.MkdirAll(home, 0o755)
	_ = os.WriteFile(filepath.Join(cwd, "shot.png"), []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 1, 2, 3, 4}, 0o644)

	stopMarker := filepath.Join(cwd, "stop_hook_ran.txt")
	stopHookJSON, _ := json.Marshal(map[string]any{
		"Stop": []map[string]any{{"command": "echo stopped > " + stopMarker}},
	})
	_ = os.WriteFile(filepath.Join(cwd, ".forge", "hooks.json"), stopHookJSON, 0o600)

	cfg := config.Load(config.Overrides{
		Provider: "openai",
		BaseURL:  srv.URL,
		Model:    "gpt-4o",
		APIKey:   "sk-mm-test",
		Cwd:      cwd,
		DataDir:  home,
		Yes:      true,
	})
	if !tools.TrustProjectHooks(cfg) {
		t.Fatal("TrustProjectHooks failed")
	}
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	var streamed strings.Builder
	out, err := eng.RunTurn(context.Background(), "分析 @shot.png", nil, func(tok string) {
		streamed.WriteString(tok)
	}, nil, nil)
	if err != nil {
		t.Fatalf("RunTurn multimodal: %v (body=%s)", err, capturedBody)
	}
	if out.Answer != "看到了图片" || streamed.String() != "看到了图片" {
		t.Fatalf("unexpected multimodal answer: out=%q streamed=%q", out.Answer, streamed.String())
	}
	u := eng.UsageSnapshot()
	if u.InputTokens <= 0 || u.OutputTokens <= 0 {
		t.Fatalf("expected multimodal turn to record token usage, got %+v", u)
	}
	if _, herr := os.Stat(stopMarker); herr != nil {
		t.Fatalf("expected Stop hook to run after multimodal turn: %v", herr)
	}

	var parsed struct {
		Messages []struct {
			Role    string `json:"role"`
			Content any    `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal([]byte(capturedBody), &parsed); err != nil {
		t.Fatalf("unmarshal request body: %v\nbody=%s", err, capturedBody)
	}
	if len(parsed.Messages) < 2 {
		t.Fatalf("expected system+user messages, got %d", len(parsed.Messages))
	}
	last := parsed.Messages[len(parsed.Messages)-1]
	parts, ok := last.Content.([]any)
	if !ok || len(parts) != 2 {
		t.Fatalf("expected 2 content parts in user multimodal message, got %#v", last.Content)
	}
	if !strings.Contains(capturedBody, `"type":"image_url"`) || !strings.Contains(capturedBody, `data:image/png;base64,`) {
		t.Fatalf("missing image_url base64 data URI in wire payload: %s", capturedBody)
	}
	if len(eng.Tree.ActivePath()) != 2 {
		t.Fatalf("expected 2 nodes saved in session tree, got %d", len(eng.Tree.ActivePath()))
	}

	// Image + code file ref bridges vision analysis into the full Agent loop
	_ = os.WriteFile(filepath.Join(cwd, "ui.go"), []byte("package main\nfunc render() {}\n"), 0o644)
	var visionThought strings.Builder
	bridgedOut, err := eng.RunTurn(context.Background(), "结合 @shot.png 和 @ui.go 说明问题", nil, nil, func(th string) {
		visionThought.WriteString(th)
	}, nil)
	if err != nil {
		t.Fatalf("RunTurn multimodal+code bridge: %v", err)
	}
	if !strings.Contains(visionThought.String(), "[视觉分析]") || bridgedOut.Answer == "" {
		t.Fatalf("expected vision thought bridge + agent answer, got thought=%q ans=%q", visionThought.String(), bridgedOut.Answer)
	}
}

func TestBranchMemoryIsolationSubagentsAndSlashCommands(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	cwd := filepath.Join(root, "work")
	home := filepath.Join(root, "home")
	_ = os.MkdirAll(cwd, 0o755)
	_ = os.MkdirAll(home, 0o755)
	_ = os.WriteFile(filepath.Join(cwd, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644)

	cfg := config.Load(config.Overrides{
		Provider: "demo",
		Cwd:      cwd,
		DataDir:  home,
		Mode:     config.ModeBuild,
		Yes:      true,
	})
	eng, err := NewEngine(ctx, cfg, EngineOptions{})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	// 1. MemorySessionID is branch-scoped and tracks /fork + /checkout
	mainSession := eng.MemorySessionID()
	if !strings.HasSuffix(mainSession, ":main") {
		t.Fatalf("expected :main memory session id, got %s", mainSession)
	}

	var pending []string
	out, quit := ExecuteSlash(ctx, eng, "/fork exp", &pending)
	if quit || !strings.Contains(out, "exp") {
		t.Fatalf("unexpected /fork output: %q quit=%v", out, quit)
	}
	if !strings.HasSuffix(eng.MemorySessionID(), ":exp") || eng.agentBranch != "exp" {
		t.Fatalf("expected agent rebuilt on exp branch, got sid=%s branch=%s", eng.MemorySessionID(), eng.agentBranch)
	}

	// Direct Tree.Checkout without slash command still syncs agentBranch on RunTurn
	if err := eng.Tree.Checkout("main"); err != nil {
		t.Fatal(err)
	}
	longChinese := strings.Repeat("中文历史记录测试", 300)
	eng.Tree.Append("user", longChinese, "", 0)
	turnOut, err := eng.RunTurn(ctx, "继续", nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("RunTurn after direct checkout: %v", err)
	}
	if eng.agentBranch != "main" || !utf8.ValidString(turnOut.Answer) {
		t.Fatalf("expected main branch sync & valid UTF-8, got branch=%s ans=%q", eng.agentBranch, turnOut.Answer)
	}

	// 2. spawn_agent tool is registered and executes through role-based Coordinator + TeamBoard
	exec := synth.NewToolExecutor(eng.Registry)
	sres, err := exec.Execute(ctx, &synth.ToolFunctionCall{
		ID:   "sub-1",
		Name: "spawn_agent",
		Args: `{"tasks":[{"name":"exp-a","role":"explorer","task":"概括项目结构"},{"name":"rev-b","role":"reviewer","task":"检查入口风险"}]}`,
	})
	if err != nil || sres.IsError || !strings.Contains(sres.Content, "exp-a") || !strings.Contains(sres.Content, "rev-b") {
		t.Fatalf("spawn_agent via registry failed: res=%+v err=%v", sres, err)
	}
	bres, err := exec.Execute(ctx, &synth.ToolFunctionCall{
		ID:   "tb-1",
		Name: "team_board",
		Args: `{}`,
	})
	if err != nil || bres.IsError || !strings.Contains(bres.Content, "exp-a") {
		t.Fatalf("team_board tool failed: res=%+v err=%v", bres, err)
	}

	// 3. Common slash commands including /agents, /team, /debate, /skills, /hooks
	for _, cmd := range []string{"/help", "/plan", "/build", "/tree", "/checkpoints", "/allow bash:git status*", "/allow", "/deny bash:git status*", "/at main", "/lsp", "/wasm", "/mcp", "/skills", "/hooks", "/model", "/agents", "/colony board", "/ants board", "/team board", "/team 分析项目入口", "/debate 模块拆分策略", "/clear"} {
		res, q := ExecuteSlash(ctx, eng, cmd, &pending)
		if q || strings.TrimSpace(res) == "" {
			t.Fatalf("slash %q returned empty/quit: res=%q quit=%v", cmd, res, q)
		}
	}
	if _, q := ExecuteSlash(ctx, eng, "/quit", &pending); !q {
		t.Fatalf("expected /quit to request exit")
	}
}

func TestAllowUnconfiguredBootAndApplyConfig(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	t.Setenv("FORGE_API_KEY", "")
	t.Setenv("SYNTH_LLM_API_KEY", "")
	t.Setenv("OPENAI_API_KEY", "")

	cfg := config.Load(config.Overrides{Provider: "openai", Cwd: tmp, DataDir: tmp})
	eng, err := NewEngine(ctx, cfg, EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatalf("NewEngine with AllowUnconfigured failed: %v", err)
	}
	defer eng.Close()

	// Switching via ApplyConfig to demo succeeds and saves config.json
	next := eng.Cfg
	next.Provider = "demo"
	next.Model = "synth-demo"
	next.ContextLength = 200000
	next.ThinkingEffort = config.ThinkingHigh
	if err := eng.ApplyConfig(next, true, false); err != nil {
		t.Fatalf("ApplyConfig failed: %v", err)
	}
	out, err := eng.RunTurn(ctx, "hello", nil, nil, nil, nil)
	if err != nil || out.Answer == "" {
		t.Fatalf("RunTurn after ApplyConfig failed: out=%+v err=%v", out, err)
	}
}

func TestCompactUsageAndResumeSession(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: tmp, DataDir: tmp, Yes: true})
	eng, err := NewEngine(ctx, cfg, EngineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	for i := 0; i < 3; i++ {
		if _, err := eng.RunTurn(ctx, "第几轮测试内容 "+strings.Repeat("代码细节 ", 20), nil, nil, nil, nil); err != nil {
			t.Fatalf("RunTurn %d: %v", i, err)
		}
	}
	u := eng.UsageSnapshot()
	if u.InputTokens == 0 || u.OutputTokens == 0 || u.ContextTokens == 0 {
		t.Fatalf("expected non-zero usage stats, got %+v", u)
	}

	summary, compacted, _, err := eng.Compact(ctx, "保留接口设计")
	if err != nil || compacted == 0 || !strings.Contains(summary, "保留接口设计") {
		t.Fatalf("Compact failed: summary=%q compacted=%d err=%v", summary, compacted, err)
	}

	var pending []string
	if costOut, q := ExecuteSlash(ctx, eng, "/cost", &pending); q || !strings.Contains(costOut, "Token 用量") {
		t.Fatalf("/cost failed: %q", costOut)
	}

	// Resume into a brand-new Engine instance
	savedID := eng.Tree.ID
	eng2, err := NewEngine(ctx, cfg, EngineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer eng2.Close()
	loaded, err := session.Load(tmp, savedID)
	if err != nil {
		t.Fatalf("session.Load: %v", err)
	}
	if err := eng2.ResumeSession(ctx, loaded); err != nil {
		t.Fatalf("ResumeSession: %v", err)
	}
	if eng2.Tree.ID != savedID || len(eng2.Tree.ActiveContextPath()) == 0 {
		t.Fatalf("expected resumed session %s, got %s", savedID, eng2.Tree.ID)
	}
}

func TestSetProviderAndModelKeyIsolation(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	t.Setenv("OPENAI_API_KEY", "sk-openai-123")
	t.Setenv("ANTHROPIC_API_KEY", "")
	t.Setenv("DEEPSEEK_API_KEY", "sk-ds-456")

	cfg := config.Load(config.Overrides{Provider: "openai", Cwd: tmp, DataDir: tmp, Yes: true})
	eng, err := NewEngine(ctx, cfg, EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	if eng.Cfg.APIKey != "sk-openai-123" {
		t.Fatalf("expected initial openai key, got %q", eng.Cfg.APIKey)
	}

	if err := eng.SetProviderAndModel("anthropic", ""); err == nil {
		t.Fatalf("expected error switching to anthropic without ANTHROPIC_API_KEY (must not leak openai key)")
	}
	if eng.Cfg.Provider != "openai" {
		t.Fatalf("expected provider to remain openai after failed switch, got %q", eng.Cfg.Provider)
	}

	if err := eng.SetProviderAndModel("deepseek", ""); err != nil {
		t.Fatalf("SetProviderAndModel(deepseek): %v", err)
	}
	if eng.Cfg.APIKey != "sk-ds-456" {
		t.Fatalf("expected deepseek env key after switch, got %q", eng.Cfg.APIKey)
	}

	t.Setenv("ANTHROPIC_API_KEY", "sk-ant-999")
	if err := eng.SetProviderAndModel("anthropic", ""); err != nil {
		t.Fatalf("SetProviderAndModel(anthropic with env key): %v", err)
	}
	if eng.Cfg.APIKey != "sk-ant-999" {
		t.Fatalf("expected anthropic env key after switch, got %q", eng.Cfg.APIKey)
	}
}

func TestConfigureLoggingSilentAndFile(t *testing.T) {
	t.Setenv("FORGE_DEBUG_LOG", "")
	cleanupSilent, err := ConfigureLogging("")
	if err != nil {
		t.Fatalf("ConfigureLogging silent: %v", err)
	}
	slog.Info("should be discarded")
	cleanupSilent()

	logFile := filepath.Join(t.TempDir(), "logs", "forge-debug.log")
	cleanupFile, err := ConfigureLogging(logFile)
	if err != nil {
		t.Fatalf("ConfigureLogging file: %v", err)
	}
	slog.Debug("debug-entry-visible", "k", "v")
	cleanupFile()

	raw, err := os.ReadFile(logFile)
	if err != nil || !bytes.Contains(raw, []byte("debug-entry-visible")) {
		t.Fatalf("expected debug log entry in %s, got err=%v raw=%q", logFile, err, string(raw))
	}
}

func TestEngineUsageSnapshotConcurrentRace(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: tmp, DataDir: tmp, Yes: true})
	eng, err := NewEngine(ctx, cfg, EngineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	stop := make(chan struct{})
	var readerWG sync.WaitGroup
	for i := 0; i < 3; i++ {
		readerWG.Add(1)
		go func() {
			defer readerWG.Done()
			for {
				select {
				case <-stop:
					return
				default:
					_ = eng.UsageSnapshot()
					_, _, _ = eng.Tree.SnapshotMeta()
					_ = eng.Tree.Branch()
					_ = eng.Tree.NodeCount()
					_ = eng.Snapshots.Count()
					time.Sleep(time.Millisecond)
				}
			}
		}()
	}

	for i := 0; i < 3; i++ {
		if _, err := eng.RunTurn(ctx, "并发读取测试", nil, nil, nil, nil); err != nil {
			close(stop)
			readerWG.Wait()
			t.Fatalf("RunTurn %d: %v", i, err)
		}
	}
	close(stop)
	readerWG.Wait()
}

func TestRepeatedPromptDoesNotReturnEmptyOnSharedSQLiteMemory(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	cwd := filepath.Join(root, "work")
	home := filepath.Join(root, "home")
	_ = os.MkdirAll(cwd, 0o755)
	_ = os.MkdirAll(home, 0o755)

	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: cwd, DataDir: home, Yes: true})

	eng1, err := NewEngine(ctx, cfg, EngineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	out1, err := eng1.RunTurn(ctx, "hello", nil, nil, nil, nil)
	eng1.Close()
	if err != nil || strings.TrimSpace(out1.Answer) == "" {
		t.Fatalf("first RunTurn failed or empty: out=%+v err=%v", out1, err)
	}

	eng2, err := NewEngine(ctx, cfg, EngineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	out2, err := eng2.RunTurn(ctx, "hello", nil, nil, nil, nil)
	eng2.Close()
	if err != nil || strings.TrimSpace(out2.Answer) == "" {
		t.Fatalf("second RunTurn with shared SQLite memory returned empty/error: out=%+v err=%v", out2, err)
	}
}
