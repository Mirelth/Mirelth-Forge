package runtime

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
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

type scriptedRPCProvider struct {
	mu    sync.Mutex
	calls int
}

func (p *scriptedRPCProvider) Complete(_ context.Context, _ *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	return &synth.CompletionResponse{Content: "done"}, nil
}

func (p *scriptedRPCProvider) Stream(_ context.Context, _ *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	ch := make(chan synth.Chunk, 1)
	ch <- synth.Chunk{Content: "done", Done: true}
	close(ch)
	return ch, nil
}

func (p *scriptedRPCProvider) CallTools(_ context.Context, req *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	hasToolResult := false
	for _, m := range req.Messages {
		if m.Role == "tool" {
			hasToolResult = true
			break
		}
	}
	if !hasToolResult {
		return &synth.ToolCallResponse{
			ToolCalls: []synth.FunctionCall{{
				ID:        "tc-1",
				Name:      "write_file",
				Arguments: `{"path":"rpc_out.txt","content":"rpc-ok"}`,
			}},
		}, nil
	}
	return &synth.ToolCallResponse{Content: "finished tool call"}, nil
}

func (p *scriptedRPCProvider) Info() synth.ModelInfo {
	return synth.ModelInfo{Name: "scripted", Provider: "mock"}
}

func TestServeRPCBidirectionalApprovalAndCancel(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	tmp := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: tmp, DataDir: tmp, Mode: config.ModeBuild})
	eng, err := NewEngine(ctx, cfg, EngineOptions{
		Confirm: func(_ tools.ApprovalPrompt) tools.ApprovalChoice { return tools.ChoiceNo },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	eng.Provider = &scriptedRPCProvider{}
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

	writeReq := func(v any) {
		b, _ := json.Marshal(v)
		_, _ = inW.Write(append(b, '\n'))
	}

	sc := bufio.NewScanner(outR)
	readLine := func() map[string]any {
		for sc.Scan() {
			var m map[string]any
			if json.Unmarshal(sc.Bytes(), &m) != nil {
				continue
			}
			if m["method"] == "event" {
				continue
			}
			return m
		}
		t.Fatalf("unexpected EOF reading RPC output (err=%v)", sc.Err())
		return nil
	}

	// 1. Initialize with bidirectional approval capability
	writeReq(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
		"params": map[string]any{"capabilities": map[string]any{"approval": true}},
	})
	initResp := readLine()
	resMap, _ := initResp["result"].(map[string]any)
	caps, _ := resMap["capabilities"].(map[string]any)
	if caps == nil || caps["bidirectionalApproval"] != true {
		t.Fatalf("expected bidirectionalApproval capability, got %+v", initResp)
	}

	// 2. Prompt triggers write_file -> server sends approval/request -> client denies
	writeReq(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "prompt", "params": map[string]any{"text": "write rpc_out.txt"}})
	appReq1 := readLine()
	if appReq1["method"] != "approval/request" {
		t.Fatalf("expected approval/request, got %+v", appReq1)
	}
	writeReq(map[string]any{"jsonrpc": "2.0", "id": appReq1["id"], "result": map[string]any{"choice": "no"}})
	p1Resp := readLine()
	if p1Resp["id"] != float64(2) {
		t.Fatalf("expected prompt id=2 response, got %+v", p1Resp)
	}
	if _, statErr := os.Stat(filepath.Join(tmp, "rpc_out.txt")); statErr == nil {
		t.Fatal("rpc_out.txt must not exist after denial")
	}

	// 3. Second prompt -> client approves -> file created
	writeReq(map[string]any{"jsonrpc": "2.0", "id": 3, "method": "prompt", "params": map[string]any{"text": "write rpc_out.txt again"}})
	appReq2 := readLine()
	if appReq2["method"] != "approval/request" {
		t.Fatalf("expected second approval/request, got %+v", appReq2)
	}
	writeReq(map[string]any{"jsonrpc": "2.0", "id": appReq2["id"], "result": map[string]any{"choice": "yes"}})
	p2Resp := readLine()
	if p2Resp["id"] != float64(3) || p2Resp["error"] != nil {
		t.Fatalf("expected successful prompt id=3 response, got %+v", p2Resp)
	}
	raw, rerr := os.ReadFile(filepath.Join(tmp, "rpc_out.txt"))
	if rerr != nil || string(raw) != "rpc-ok" {
		t.Fatalf("expected rpc_out.txt written after approval, got raw=%q err=%v", string(raw), rerr)
	}

	// 4. Cancel when idle returns cancelled=false cleanly, then shutdown
	writeReq(map[string]any{"jsonrpc": "2.0", "id": 4, "method": "cancel"})
	cResp := readLine()
	if cRes, _ := cResp["result"].(map[string]any); cRes == nil || cRes["cancelled"] != false {
		t.Fatalf("expected cancelled=false when idle, got %+v", cResp)
	}
	writeReq(map[string]any{"jsonrpc": "2.0", "id": 5, "method": "shutdown"})
	sResp := readLine()
	if sResp["id"] != float64(5) {
		t.Fatalf("expected shutdown response, got %+v", sResp)
	}
	_ = inW.Close()
	if err := <-errCh; err != nil {
		t.Fatalf("ServeRPCStream returned error: %v", err)
	}
}

func TestServeRPCCancelDuringPendingApprovalAndStatusNonBlocking(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	tmp := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: tmp, DataDir: tmp, Mode: config.ModeBuild})
	eng, err := NewEngine(ctx, cfg, EngineOptions{
		Confirm: func(_ tools.ApprovalPrompt) tools.ApprovalChoice { return tools.ChoiceNo },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	eng.Provider = &scriptedRPCProvider{}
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

	writeReq := func(v any) {
		b, _ := json.Marshal(v)
		_, _ = inW.Write(append(b, '\n'))
	}

	frames := make(chan map[string]any, 16)
	go func() {
		sc := bufio.NewScanner(outR)
		for sc.Scan() {
			var m map[string]any
			if json.Unmarshal(sc.Bytes(), &m) != nil || m["method"] == "event" {
				continue
			}
			frames <- m
		}
		close(frames)
	}()

	nextFrame := func() map[string]any {
		select {
		case m, ok := <-frames:
			if !ok {
				t.Fatal("unexpected EOF on RPC output")
			}
			return m
		case <-time.After(10 * time.Second): // tolerate heavy parallel package load
			t.Fatal("timed out waiting for RPC frame (possible deadlock)")
			return nil
		}
	}

	writeReq(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
		"params": map[string]any{"capabilities": map[string]any{"approval": true}},
	})
	_ = nextFrame()

	// Start prompt and receive approval/request, intentionally do NOT reply to approval
	writeReq(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "prompt", "params": map[string]any{"text": "write"}})
	appReq := nextFrame()
	if appReq["method"] != "approval/request" {
		t.Fatalf("expected approval/request, got %+v", appReq)
	}

	// Poll status while approval is pending — must respond immediately without deadlocking
	writeReq(map[string]any{"jsonrpc": "2.0", "id": 3, "method": "status"})
	statusResp := nextFrame()
	if statusResp["id"] != float64(3) || statusResp["error"] != nil {
		t.Fatalf("expected non-blocking status response id=3, got %+v", statusResp)
	}

	// Send cancel while approval is pending — must unblock Confirm and finish prompt
	writeReq(map[string]any{"jsonrpc": "2.0", "id": 4, "method": "cancel"})
	gotCancel, gotPromptErr := false, false
	for !gotCancel || !gotPromptErr {
		f := nextFrame()
		switch f["id"] {
		case float64(4):
			res, _ := f["result"].(map[string]any)
			if res == nil || res["cancelled"] != true {
				t.Fatalf("expected cancelled=true, got %+v", f)
			}
			gotCancel = true
		case float64(2):
			if f["error"] == nil {
				t.Fatalf("expected cancelled prompt id=2 to return error, got %+v", f)
			}
			gotPromptErr = true
		}
	}
	if _, statErr := os.Stat(filepath.Join(tmp, "rpc_out.txt")); statErr == nil {
		t.Fatal("rpc_out.txt must not exist after cancel")
	}

	writeReq(map[string]any{"jsonrpc": "2.0", "id": 5, "method": "shutdown"})
	_ = nextFrame()
	_ = inW.Close()
	if err := <-errCh; err != nil {
		t.Fatalf("ServeRPCStream returned error: %v", err)
	}
}

func TestCustomCommandsDiscoveryAndExpansion(t *testing.T) {
	tmp := t.TempDir()
	cmdDir := filepath.Join(tmp, ".forge", "commands")
	if err := os.MkdirAll(cmdDir, 0o755); err != nil {
		t.Fatal(err)
	}
	md := "---\ndescription: 审查指定 PR 或模块\n---\n请全面审查 $1，重点关注：$ARGUMENTS\n"
	if err := os.WriteFile(filepath.Join(cmdDir, "review.md"), []byte(md), 0o644); err != nil {
		t.Fatal(err)
	}

	list := ListCustomCommands(tmp, tmp)
	if len(list) != 1 || list[0].Name != "review" || list[0].Description != "审查指定 PR 或模块" {
		t.Fatalf("unexpected custom commands: %+v", list)
	}

	spec, prompt, ok := ExpandCustomCommand(tmp, tmp, "/review internal/team 并发安全性")
	if !ok || spec.Name != "review" {
		t.Fatalf("ExpandCustomCommand failed: ok=%v spec=%+v", ok, spec)
	}
	if !strings.Contains(prompt, "审查 internal/team") || !strings.Contains(prompt, "internal/team 并发安全性") {
		t.Fatalf("unexpected expanded prompt: %q", prompt)
	}
}

func TestLifecycleHooksAllEvents(t *testing.T) {
	tmp := t.TempDir()
	hooksDir := filepath.Join(tmp, ".forge")
	if err := os.MkdirAll(hooksDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Block UserPromptSubmit when command exits non-zero
	cfgJSON := `{"UserPromptSubmit":[{"command":"exit 1"}],"SessionStart":[{"command":"echo started"}]}`
	if err := os.WriteFile(filepath.Join(hooksDir, "hooks.json"), []byte(cfgJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: tmp, DataDir: tmp, Yes: true})

	// Untrusted project hooks must NOT fire
	if out := tools.RunLifecycleHooks(context.Background(), cfg, tools.HookUserPromptSubmit, map[string]any{"prompt": "hi"}); out.Blocked {
		t.Fatal("untrusted project hook should not block")
	}

	// After trusting, UserPromptSubmit blocks
	if !tools.TrustProjectHooks(cfg) {
		t.Fatal("TrustProjectHooks failed")
	}
	if out := tools.RunLifecycleHooks(context.Background(), cfg, tools.HookUserPromptSubmit, map[string]any{"prompt": "hi"}); !out.Blocked {
		t.Fatal("trusted UserPromptSubmit hook should block on exit 1")
	}
	if out := tools.RunLifecycleHooks(context.Background(), cfg, tools.HookSessionStart, nil); !strings.Contains(out.Message, "started") {
		t.Fatalf("expected SessionStart output, got %+v", out)
	}
}

func TestServeRPCStreamInitializePromptStatusShutdown(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: tmp, DataDir: tmp, Yes: true})
	eng, err := NewEngine(ctx, cfg, EngineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize"}`,
		`{"jsonrpc":"2.0","id":2,"method":"prompt","params":{"text":"hello rpc"}}`,
		`{"jsonrpc":"2.0","id":3,"method":"status"}`,
		`{"jsonrpc":"2.0","id":4,"method":"shutdown"}`,
	}, "\n") + "\n"

	var outBuf bytes.Buffer
	if err := ServeRPCStream(ctx, eng, strings.NewReader(input), &outBuf); err != nil {
		t.Fatalf("ServeRPCStream: %v", err)
	}

	var gotInit, gotPrompt, gotStatus, gotShutdown bool
	for _, line := range strings.Split(strings.TrimSpace(outBuf.String()), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("invalid JSON-RPC line %q: %v", line, err)
		}
		if id, ok := m["id"].(float64); ok {
			if m["error"] != nil {
				// shutdown unconditionally cancels an in-flight turn, so the
				// prompt response may surface the cancellation.
				if int(id) != 2 || !strings.Contains(fmt.Sprint(m["error"]), "context canceled") {
					t.Fatalf("unexpected RPC error on id %v: %v", id, m["error"])
				}
			}
			switch int(id) {
			case 1:
				gotInit = true
			case 2:
				gotPrompt = true
			case 3:
				gotStatus = true
			case 4:
				gotShutdown = true
			}
		}
	}
	if !gotInit || !gotPrompt || !gotStatus || !gotShutdown {
		t.Fatalf("missing RPC responses: init=%v prompt=%v status=%v shutdown=%v\nraw:\n%s",
			gotInit, gotPrompt, gotStatus, gotShutdown, outBuf.String())
	}
}
