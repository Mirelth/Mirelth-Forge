package runtime

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func newDemoEngine(t *testing.T, opts EngineOptions) (*Engine, string) {
	t.Helper()
	tmp := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: tmp, DataDir: tmp, Mode: config.ModeBuild, Yes: true})
	eng, err := NewEngine(context.Background(), cfg, opts)
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	t.Cleanup(eng.Close)
	return eng, tmp
}

func TestAGUIUsesRunTurnAndEmitsSSE(t *testing.T) {
	eng, _ := newDemoEngine(t, EngineOptions{})
	before := len(eng.Tree.ActivePath())
	req := httptest.NewRequest(http.MethodPost, "/agui", strings.NewReader(`{"threadId":"t1","runId":"r1","messages":[{"role":"user","content":"hi there"}]}`))
	rec := httptest.NewRecorder()
	eng.NewAGUIMux().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	for _, want := range []string{"RUN_STARTED", "TEXT_MESSAGE_START", "TEXT_MESSAGE_CONTENT", "TEXT_MESSAGE_END", "RUN_FINISHED"} {
		if !strings.Contains(body, want) {
			t.Fatalf("SSE stream missing %s:\n%s", want, body)
		}
	}
	if got := len(eng.Tree.ActivePath()); got <= before {
		t.Fatalf("AG-UI request did not go through RunTurn: nodes before=%d after=%d", before, got)
	}
}

func TestAGUIBodyLimitAndConfigurableCORS(t *testing.T) {
	t.Setenv("FORGE_AGUI_MAX_BODY_BYTES", "32")
	eng, _ := newDemoEngine(t, EngineOptions{})
	rec := httptest.NewRecorder()
	eng.NewAGUIMux().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/agui", strings.NewReader(strings.Repeat("x", 64))))
	if rec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", rec.Code)
	}

	t.Setenv("FORGE_AGUI_MAX_BODY_BYTES", "")
	t.Setenv("FORGE_AGUI_ALLOW_ORIGINS", "https://app.example.com")
	auth := eng.NewAGUIMuxWithAuth("tok")

	pre := httptest.NewRequest(http.MethodOptions, "/agui", nil)
	pre.Header.Set("Origin", "https://app.example.com")
	pre.Header.Set("Authorization", "Bearer tok")
	preRec := httptest.NewRecorder()
	auth.ServeHTTP(preRec, pre)
	if preRec.Code != http.StatusNoContent || preRec.Header().Get("Access-Control-Allow-Origin") != "https://app.example.com" {
		t.Fatalf("preflight = %d headers=%v", preRec.Code, preRec.Header())
	}

	ok := httptest.NewRequest(http.MethodPost, "/agui", strings.NewReader(`{"messages":[{"role":"user","content":"hi"}]}`))
	ok.Header.Set("Origin", "https://app.example.com")
	ok.Header.Set("Authorization", "Bearer tok")
	okRec := httptest.NewRecorder()
	auth.ServeHTTP(okRec, ok)
	if okRec.Code != http.StatusOK {
		t.Fatalf("allowed origin status = %d body=%s", okRec.Code, okRec.Body.String())
	}

	evil := httptest.NewRequest(http.MethodPost, "/agui", strings.NewReader(`{"messages":[{"role":"user","content":"hi"}]}`))
	evil.Header.Set("Origin", "https://evil.example.com")
	evil.Header.Set("Authorization", "Bearer tok")
	evilRec := httptest.NewRecorder()
	auth.ServeHTTP(evilRec, evil)
	if evilRec.Code != http.StatusForbidden {
		t.Fatalf("disallowed origin status = %d, want 403", evilRec.Code)
	}
}

// blockingStreamProvider keeps a turn active until its context is cancelled.
type blockingStreamProvider struct {
	started chan struct{}
	once    sync.Once
}

func (p *blockingStreamProvider) Complete(ctx context.Context, _ *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}
func (p *blockingStreamProvider) Stream(ctx context.Context, _ *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	p.once.Do(func() { close(p.started) })
	<-ctx.Done()
	return nil, ctx.Err()
}
func (p *blockingStreamProvider) CallTools(ctx context.Context, _ *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}
func (p *blockingStreamProvider) Info() synth.ModelInfo {
	return synth.ModelInfo{Name: "blocking", Provider: "mock"}
}

func startACP(t *testing.T, eng *Engine) (write func(any), read func() map[string]any, done <-chan error) {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	errCh := make(chan error, 1)
	go func() {
		errCh <- ServeACPStream(context.Background(), eng, inR, outW)
		_ = outW.Close()
	}()
	write = func(v any) {
		b, _ := json.Marshal(v)
		_, _ = inW.Write(append(b, '\n'))
	}
	sc := bufio.NewScanner(outR)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	read = func() map[string]any {
		for sc.Scan() {
			var m map[string]any
			if json.Unmarshal(sc.Bytes(), &m) == nil {
				return m
			}
		}
		t.Fatal("ACP stream ended unexpectedly")
		return nil
	}
	return write, read, errCh
}

func readACPResponse(t *testing.T, read func() map[string]any, id float64) map[string]any {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		m := read()
		if fid, ok := m["id"].(float64); ok && fid == id {
			return m
		}
	}
	t.Fatalf("timed out waiting for ACP response id=%v", id)
	return nil
}

func TestACPBusyRejectsSessionMutations(t *testing.T) {
	eng, tmp := newDemoEngine(t, EngineOptions{Confirm: func(tools.ApprovalPrompt) tools.ApprovalChoice { return tools.ChoiceNo }})
	prov := &blockingStreamProvider{started: make(chan struct{})}
	eng.Provider = prov
	if err := eng.RebuildAgent(); err != nil {
		t.Fatal(err)
	}
	write, read, _ := startACP(t, eng)
	write(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{"protocolVersion": 1}})
	_ = readACPResponse(t, read, 1)
	write(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "session/new", "params": map[string]any{"cwd": tmp}})
	resp := readACPResponse(t, read, 2)
	sid, _ := resp["result"].(map[string]any)["sessionId"].(string)
	if sid == "" {
		t.Fatalf("missing sessionId: %+v", resp)
	}
	write(map[string]any{"jsonrpc": "2.0", "id": 3, "method": "session/prompt", "params": map[string]any{
		"sessionId": sid,
		"prompt":    []map[string]any{{"type": "text", "text": "block"}},
	}})
	select {
	case <-prov.started:
	case <-time.After(5 * time.Second):
		t.Fatal("prompt did not start")
	}
	checks := []struct {
		id     float64
		method string
		params map[string]any
	}{
		{4, "session/set_mode", map[string]any{"sessionId": sid, "modeId": "plan"}},
		{5, "session/set_config_option", map[string]any{"sessionId": sid, "configId": "thought_level", "value": "high"}},
		{6, "session/set_model", map[string]any{"sessionId": sid, "modelId": "demo"}},
		{7, "session/fork", map[string]any{"sessionId": sid, "cwd": tmp}},
		{8, "session/load", map[string]any{"sessionId": sid}},
	}
	for _, c := range checks {
		write(map[string]any{"jsonrpc": "2.0", "id": c.id, "method": c.method, "params": c.params})
		m := readACPResponse(t, read, c.id)
		errObj, _ := m["error"].(map[string]any)
		if errObj == nil || errObj["code"] != float64(-32001) {
			t.Fatalf("%s while busy = %+v, want -32001", c.method, m)
		}
	}
	write(map[string]any{"jsonrpc": "2.0", "method": "session/cancel", "params": map[string]any{"sessionId": sid}})
}

// toolThenTextProvider requests one tool call, then finishes with text.
type toolThenTextProvider struct {
	toolName string
	args     string
	mu       sync.Mutex
	calls    int
	lastTool string
}

func (p *toolThenTextProvider) Complete(_ context.Context, _ *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	return &synth.CompletionResponse{Content: "done"}, nil
}
func (p *toolThenTextProvider) Stream(_ context.Context, _ *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	ch := make(chan synth.Chunk, 1)
	ch <- synth.Chunk{Content: "done", Done: true}
	close(ch)
	return ch, nil
}
func (p *toolThenTextProvider) CallTools(_ context.Context, req *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	for _, m := range req.Messages {
		if m.Role == "tool" {
			p.lastTool = m.Content
			return &synth.ToolCallResponse{Content: "finished"}, nil
		}
	}
	return &synth.ToolCallResponse{ToolCalls: []synth.FunctionCall{{
		ID:        "tc-1",
		Name:      p.toolName,
		Arguments: p.args,
	}}}, nil
}
func (p *toolThenTextProvider) Info() synth.ModelInfo {
	return synth.ModelInfo{Name: "tool", Provider: "mock"}
}

func TestACPPermissionRequestTimesOut(t *testing.T) {
	old := acpPermissionTimeout
	acpPermissionTimeout = 80 * time.Millisecond
	defer func() { acpPermissionTimeout = old }()

	tmp := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: tmp, DataDir: tmp, Mode: config.ModeBuild, Approval: config.ApprovalAll})
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{Confirm: func(tools.ApprovalPrompt) tools.ApprovalChoice { return tools.ChoiceYes }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(eng.Close)
	prov := &toolThenTextProvider{toolName: "write_file", args: `{"path":"perm.txt","content":"x"}`}
	eng.Provider = prov
	if err := eng.RebuildAgent(); err != nil {
		t.Fatal(err)
	}
	write, read, _ := startACP(t, eng)
	write(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{"protocolVersion": 1}})
	_ = readACPResponse(t, read, 1)
	write(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "session/new", "params": map[string]any{"cwd": tmp}})
	resp := readACPResponse(t, read, 2)
	sid, _ := resp["result"].(map[string]any)["sessionId"].(string)
	start := time.Now()
	write(map[string]any{"jsonrpc": "2.0", "id": 3, "method": "session/prompt", "params": map[string]any{
		"sessionId": sid,
		"prompt":    []map[string]any{{"type": "text", "text": "write file"}},
	}})
	// Drain until the prompt response; the unanswered permission request must
	// time out instead of hanging the turn.
	var promptDone bool
	for !promptDone {
		m := read()
		if fid, ok := m["id"].(float64); ok && fid == 3 {
			promptDone = true
		}
	}
	if time.Since(start) > 3*time.Second {
		t.Fatalf("permission timeout took too long: %s", time.Since(start))
	}
	if _, err := os.Stat(filepath.Join(tmp, "perm.txt")); err == nil {
		t.Fatal("unanswered approval must not execute the write")
	}
}

func TestACPAskUserBridge(t *testing.T) {
	tmp := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: tmp, DataDir: tmp, Mode: config.ModeBuild, Yes: true, ToolProfile: config.ToolProfileFull})
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{Confirm: func(tools.ApprovalPrompt) tools.ApprovalChoice { return tools.ChoiceYes }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(eng.Close)
	prov := &toolThenTextProvider{
		toolName: "ask_user",
		args:     `{"question":"which db?","options":[{"label":"mysql"},{"label":"postgres"}]}`,
	}
	eng.Provider = prov
	eng.Cfg.Provider = "openai"
	eng.Cfg.Model = "gpt-4o-mini"
	if err := eng.RebuildAgent(); err != nil {
		t.Fatal(err)
	}
	write, read, _ := startACP(t, eng)
	write(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{
		"protocolVersion":    1,
		"clientCapabilities": map[string]any{"askUser": true},
	}})
	_ = readACPResponse(t, read, 1)
	write(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "session/new", "params": map[string]any{"cwd": tmp}})
	resp := readACPResponse(t, read, 2)
	sid, _ := resp["result"].(map[string]any)["sessionId"].(string)
	write(map[string]any{"jsonrpc": "2.0", "id": 3, "method": "session/prompt", "params": map[string]any{
		"sessionId": sid,
		"prompt":    []map[string]any{{"type": "text", "text": "ask"}},
	}})
	answered := false
	var frames []map[string]any
	for {
		m := read()
		frames = append(frames, m)
		if m["method"] == "session/request_ask_user" {
			answered = true
			write(map[string]any{"jsonrpc": "2.0", "id": m["id"], "result": map[string]any{
				"answer": "postgres", "selectedIndex": 1, "freeText": false,
			}})
			continue
		}
		if fid, ok := m["id"].(float64); ok && fid == 3 {
			break
		}
	}
	if !answered {
		t.Fatalf("server never issued session/request_ask_user; frames=%+v", frames)
	}
	prov.mu.Lock()
	last := prov.lastTool
	prov.mu.Unlock()
	if !strings.Contains(last, "postgres") {
		t.Fatalf("ask_user tool result did not carry client answer: %q", last)
	}
}

func TestRPCShutdownCancelsActiveTurn(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	eng, _ := newDemoEngine(t, EngineOptions{})
	prov := &blockingStreamProvider{started: make(chan struct{})}
	eng.Provider = prov
	if err := eng.RebuildAgent(); err != nil {
		t.Fatal(err)
	}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	errCh := make(chan error, 1)
	go func() {
		errCh <- ServeRPCStream(ctx, eng, inR, outW)
		_ = outW.Close()
	}()
	write := func(v any) {
		b, _ := json.Marshal(v)
		_, _ = inW.Write(append(b, '\n'))
	}
	var mu sync.Mutex
	var lines []map[string]any
	done := make(chan struct{})
	go func() {
		defer close(done)
		sc := bufio.NewScanner(outR)
		for sc.Scan() {
			var m map[string]any
			if json.Unmarshal(sc.Bytes(), &m) == nil {
				mu.Lock()
				lines = append(lines, m)
				mu.Unlock()
			}
		}
	}()
	write(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "prompt", "params": map[string]any{"text": "block forever"}})
	select {
	case <-prov.started:
	case <-time.After(5 * time.Second):
		t.Fatal("prompt did not start")
	}
	write(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "shutdown"})
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("RPC shutdown hung on an active turn")
	}
	_ = errCh
	mu.Lock()
	defer mu.Unlock()
	var sawShutdown, sawCancelErr bool
	for _, m := range lines {
		if id, ok := m["id"].(float64); ok {
			if id == 2 && m["result"] != nil {
				sawShutdown = true
			}
			if id == 1 && m["error"] != nil && strings.Contains(strings.ToLower(m["error"].(map[string]any)["message"].(string)), "cancel") {
				sawCancelErr = true
			}
		}
	}
	if !sawShutdown {
		t.Fatalf("missing shutdown response: %+v", lines)
	}
	if !sawCancelErr {
		t.Fatalf("active prompt was not cancelled by shutdown: %+v", lines)
	}
}
