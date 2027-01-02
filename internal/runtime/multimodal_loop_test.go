package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func encodeTestPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.RGBA{R: uint8(40 * x), G: uint8(60 * y), B: 200, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func TestVisionToolsPureImageRoutesNativeLoopWithSidecarAndBudgetFolding(t *testing.T) {
	t.Setenv("FORGE_NATIVE_LOOP", "")
	t.Setenv("FORGE_AUTO_MEMORY", "0")
	root := t.TempDir()
	cwd := filepath.Join(root, "work")
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cwd, "shot.png"), encodeTestPNG(t, 2, 2), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cwd, "probe.txt"), []byte("probe-body"), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := config.Load(config.Overrides{
		Provider: "openai", APIKey: "sk-test", Model: "gpt-4o", BaseURL: "http://127.0.0.1:1/v1",
		Cwd: cwd, DataDir: dataDir, MaxTurns: 4, Yes: true,
	})
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	// Keep only the newest history node verbatim so older turns fold through
	// the token-budget path shared with the native loop.
	eng.Cfg.Compaction.KeepRecentTokens = 20
	aged := "aged-" + strings.Repeat("历史信息", 800) + "-tail"
	eng.Tree.Append("user", aged, "", 0)
	eng.Tree.Append("assistant", "recent-reply", "", 0)

	provider := &streamTurnProvider{
		rounds: []streamTurnRound{
			{calls: []synth.FunctionCall{{ID: "t1", Name: "read_file", Arguments: `{"path":"probe.txt"}`}}},
			{text: "已根据图片调用工具完成"},
		},
	}
	eng.Provider = provider
	if err := eng.RebuildAgent(); err != nil {
		t.Fatalf("RebuildAgent: %v", err)
	}
	if !eng.shouldUseNativeLoop() {
		t.Fatal("expected native loop for the scripted stream-turn provider")
	}

	out, err := eng.RunTurn(context.Background(), "请看这张图片后说明并检查工程", []string{filepath.Join(cwd, "shot.png")}, nil, nil, nil)
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if out.Answer != "已根据图片调用工具完成" || out.ToolCalls != 1 {
		t.Fatalf("unexpected output: %+v", out)
	}
	if provider.streamTurns != 2 || provider.legacyStreams != 0 || provider.legacyCallTools != 0 {
		t.Fatalf("turn calls=%d legacyStream=%d legacyCallTools=%d, want 2/0/0",
			provider.streamTurns, provider.legacyStreams, provider.legacyCallTools)
	}

	if len(provider.requests) != 2 {
		t.Fatalf("requests = %d, want 2", len(provider.requests))
	}
	first := provider.requests[0]
	if len(first.Tools) == 0 {
		t.Fatal("native multimodal round must advertise tools")
	}
	checkNativeMultimodalMessages(t, first.Messages, true, true)
	second := provider.requests[1]
	checkNativeMultimodalMessages(t, second.Messages, true, true)
	sawToolResult := false
	for _, m := range second.Messages {
		if m.Role == "tool" && m.ToolCallID == "t1" && strings.Contains(m.Content, "probe-body") {
			sawToolResult = true
		}
	}
	if !sawToolResult {
		t.Fatalf("second round missing tool result for t1: %+v", second.Messages)
	}
}

func checkNativeMultimodalMessages(t *testing.T, messages []synth.ChatMessage, wantSidecar, wantFoldedHistory bool) {
	t.Helper()
	sawSidecar := false
	sawFolded := false
	sawNote := false
	for i, m := range messages {
		if strings.Contains(m.Content, "历史轮次已折叠") {
			sawFolded = true
		}
		if m.Role == "user" && strings.Contains(m.Content, "<attached-images>") {
			sawNote = true
		}
		if m.Role != "tool" || !config.ToolMessageHasImages(m.Content) {
			continue
		}
		_, refs := config.SplitToolImageContent(m.Content)
		if len(refs) != 1 {
			t.Fatalf("tool message image refs = %d, want 1", len(refs))
		}
		ref := refs[0]
		if ref.Source != "user_attachment" || ref.MIME != "image/png" || ref.Width != 2 || ref.Height != 2 {
			t.Fatalf("unexpected sidecar ref: %+v", ref)
		}
		if _, err := os.Stat(ref.Path); err != nil {
			t.Fatalf("sidecar handle %s missing: %v", ref.Path, err)
		}
		if !strings.HasPrefix(m.ToolCallID, "forge-user-image-") {
			t.Fatalf("unexpected synthetic image tool id %q", m.ToolCallID)
		}
		if i == 0 || messages[i-1].Role != "assistant" || len(messages[i-1].ToolCalls) != 1 ||
			messages[i-1].ToolCalls[0].ID != m.ToolCallID {
			t.Fatalf("sidecar tool result not paired with synthetic assistant call: %+v", messages)
		}
		sawSidecar = true
	}
	if wantSidecar && !sawSidecar {
		t.Fatalf("missing sidecar image tool message: %+v", messages)
	}
	if wantFoldedHistory && !sawFolded {
		t.Fatalf("token-budget history folding missing from native loop request: %+v", messages)
	}
	if wantSidecar && !sawNote {
		t.Fatalf("user attachment note missing: %+v", messages)
	}
}

func sidecarRefsFromMessages(messages []synth.ChatMessage) []config.ToolImageRef {
	var out []config.ToolImageRef
	for _, m := range messages {
		if m.Role != "tool" || !config.ToolMessageHasImages(m.Content) {
			continue
		}
		_, refs := config.SplitToolImageContent(m.Content)
		out = append(out, refs...)
	}
	return out
}

func TestVisionToolsSidecarOriginalPathsAlignWithDuplicateAttachments(t *testing.T) {
	t.Setenv("FORGE_NATIVE_LOOP", "")
	t.Setenv("FORGE_AUTO_MEMORY", "0")
	root := t.TempDir()
	cwd := filepath.Join(root, "work")
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	shotPath := filepath.Join(cwd, "shot.png")
	aPath := filepath.Join(cwd, "a.png")
	bPath := filepath.Join(cwd, "b.png")
	if err := os.WriteFile(shotPath, encodeTestPNG(t, 2, 2), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(aPath, encodeTestPNG(t, 3, 2), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(bPath, encodeTestPNG(t, 2, 3), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := config.Load(config.Overrides{
		Provider: "openai", APIKey: "sk-test", Model: "gpt-4o", BaseURL: "http://127.0.0.1:1/v1",
		Cwd: cwd, DataDir: dataDir, MaxTurns: 4, Yes: true,
	})
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	provider := &streamTurnProvider{
		rounds: []streamTurnRound{{text: "ok"}},
	}
	eng.Provider = provider
	if err := eng.RebuildAgent(); err != nil {
		t.Fatalf("RebuildAgent: %v", err)
	}

	// Duplicate @ image token, explicit repeat of the @ image, and a repeated
	// explicit image: ContentParts dedupe to shot(2x2), a(3x2), b(2x3).
	if _, err := eng.RunTurn(context.Background(), "看 @shot.png @shot.png @a.png", []string{shotPath, bPath, bPath}, nil, nil, nil); err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if len(provider.requests) != 1 {
		t.Fatalf("requests = %d, want 1", len(provider.requests))
	}
	refs := sidecarRefsFromMessages(provider.requests[0].Messages)
	if len(refs) != 3 {
		t.Fatalf("sidecar refs = %d, want 3: %+v", len(refs), refs)
	}
	want := []struct {
		path string
		w, h int
	}{
		{shotPath, 2, 2},
		{aPath, 3, 2},
		{bPath, 2, 3},
	}
	for i, w := range want {
		ref := refs[i]
		if ref.Width != w.w || ref.Height != w.h {
			t.Fatalf("ref[%d] dims = %dx%d, want %dx%d (ref=%+v)", i, ref.Width, ref.Height, w.w, w.h, ref)
		}
		wantInfo, err := os.Stat(w.path)
		if err != nil {
			t.Fatalf("stat %s: %v", w.path, err)
		}
		gotInfo, err := os.Stat(ref.OriginalPath)
		if err != nil {
			t.Fatalf("ref[%d] OriginalPath %q missing: %v", i, ref.OriginalPath, err)
		}
		if !os.SameFile(wantInfo, gotInfo) {
			t.Fatalf("ref[%d] OriginalPath = %q, want %q", i, ref.OriginalPath, w.path)
		}
	}
}

type nestedRunTurnProbeTool struct {
	eng *Engine
	mu  sync.Mutex
	out string
	err error
}

func (t *nestedRunTurnProbeTool) Name() string        { return "nested_probe" }
func (t *nestedRunTurnProbeTool) Description() string { return "runs a nested RunTurn probe" }
func (t *nestedRunTurnProbeTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object"}`)
}
func (t *nestedRunTurnProbeTool) Execute(ctx context.Context, _ json.RawMessage) (*synth.ToolResult, error) {
	out, err := t.eng.RunTurn(ctx, "inner nested turn", nil, nil, nil, nil)
	t.mu.Lock()
	t.err = err
	if out != nil {
		t.out = out.Answer
	}
	t.mu.Unlock()
	if err != nil {
		return synth.NewToolErrorResult(err.Error()), nil
	}
	return synth.NewToolResult("nested:" + out.Answer), nil
}

type nestedSidecarProbeProvider struct {
	mu           sync.Mutex
	outerRounds  int
	nestedRounds int
	requests     []config.TurnStreamRequest
}

func (p *nestedSidecarProbeProvider) Complete(context.Context, *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	return nil, nil
}
func (p *nestedSidecarProbeProvider) Stream(context.Context, *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	return nil, nil
}
func (p *nestedSidecarProbeProvider) CallTools(context.Context, *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	return nil, nil
}
func (p *nestedSidecarProbeProvider) Info() synth.ModelInfo {
	return synth.ModelInfo{Name: "nested-sidecar-probe", Provider: "openai"}
}

func (p *nestedSidecarProbeProvider) StreamTurn(_ context.Context, req *config.TurnStreamRequest) (<-chan config.TurnStreamEvent, error) {
	isNested := false
	if req != nil {
		for _, m := range req.Messages {
			if strings.Contains(m.Content, "inner nested turn") {
				isNested = true
				break
			}
		}
	}
	p.mu.Lock()
	if req != nil {
		cp := *req
		cp.Messages = append([]synth.ChatMessage(nil), req.Messages...)
		p.requests = append(p.requests, cp)
	}
	var ev config.TurnStreamEvent
	if isNested {
		p.nestedRounds++
		ev = config.TurnStreamEvent{TextDelta: "inner-done", Done: true}
	} else {
		p.outerRounds++
		if p.outerRounds == 1 {
			ev = config.TurnStreamEvent{
				ToolCalls: []synth.FunctionCall{{ID: "n1", Name: "nested_probe", Arguments: `{}`}},
				Done:      true,
			}
		} else {
			ev = config.TurnStreamEvent{TextDelta: "outer-done", Done: true}
		}
	}
	p.mu.Unlock()
	ch := make(chan config.TurnStreamEvent, 1)
	ch <- ev
	close(ch)
	return ch, nil
}

func TestNestedRunTurnDoesNotReinjectOuterImageSidecar(t *testing.T) {
	t.Setenv("FORGE_NATIVE_LOOP", "")
	t.Setenv("FORGE_AUTO_MEMORY", "0")
	root := t.TempDir()
	cwd := filepath.Join(root, "work")
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	shotPath := filepath.Join(cwd, "shot.png")
	if err := os.WriteFile(shotPath, encodeTestPNG(t, 2, 2), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := config.Load(config.Overrides{
		Provider: "openai", APIKey: "sk-test", Model: "gpt-4o", BaseURL: "http://127.0.0.1:1/v1",
		Cwd: cwd, DataDir: dataDir, MaxTurns: 6, Yes: true,
	})
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	provider := &nestedSidecarProbeProvider{}
	eng.Provider = provider
	if err := eng.RebuildAgent(); err != nil {
		t.Fatalf("RebuildAgent: %v", err)
	}
	probeTool := &nestedRunTurnProbeTool{eng: eng}
	if err := eng.Registry.Register(probeTool); err != nil {
		t.Fatalf("register nested probe tool: %v", err)
	}

	out, err := eng.RunTurn(context.Background(), "看这张图片", []string{shotPath}, nil, nil, nil)
	if err != nil {
		t.Fatalf("outer RunTurn: %v", err)
	}
	if out.Answer != "outer-done" {
		t.Fatalf("outer answer = %q, want outer-done", out.Answer)
	}
	probeTool.mu.Lock()
	nestedErr, nestedOut := probeTool.err, probeTool.out
	probeTool.mu.Unlock()
	if nestedErr != nil {
		t.Fatalf("nested RunTurn: %v", nestedErr)
	}
	if nestedOut != "inner-done" {
		t.Fatalf("nested answer = %q, want inner-done", nestedOut)
	}
	provider.mu.Lock()
	outerRounds, nestedRounds := provider.outerRounds, provider.nestedRounds
	requests := append([]config.TurnStreamRequest(nil), provider.requests...)
	provider.mu.Unlock()
	if outerRounds != 2 || nestedRounds != 1 {
		t.Fatalf("rounds outer=%d nested=%d, want 2/1", outerRounds, nestedRounds)
	}
	outerWithSidecar := 0
	for _, req := range requests {
		isNested := false
		for _, m := range req.Messages {
			if strings.Contains(m.Content, "inner nested turn") {
				isNested = true
				break
			}
		}
		if isNested {
			if refs := sidecarRefsFromMessages(req.Messages); len(refs) != 0 {
				t.Fatalf("nested RunTurn re-injected stale sidecar: %+v", refs)
			}
			for _, m := range req.Messages {
				if strings.Contains(m.Content, "forge-tool-image:") ||
					strings.Contains(m.Content, "<attached-images>") ||
					strings.Contains(m.Content, "forge-user-image-") {
					t.Fatalf("nested RunTurn leaked outer attachment metadata: %q", m.Content)
				}
			}
			continue
		}
		if refs := sidecarRefsFromMessages(req.Messages); len(refs) == 1 {
			outerWithSidecar++
		}
	}
	if outerWithSidecar != 2 {
		t.Fatalf("outer rounds with image sidecar = %d, want 2", outerWithSidecar)
	}
}

func TestVisionWithoutToolsKeepsLegacyMultimodalTurn(t *testing.T) {
	t.Setenv("FORGE_AUTO_MEMORY", "0")
	config.RegisterRuntimeModel(config.ModelSpec{
		ID: "legacy-vision-only-test", Provider: "openai", ContextWindow: 128000, Vision: true, ToolCall: false,
	})
	if config.ModelSupports("legacy-vision-only-test", "vision") == false ||
		config.ModelSupports("legacy-vision-only-test", "tools") {
		t.Fatal("test model capability registration failed")
	}

	var mu sync.Mutex
	sawImage := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		body := string(raw)
		if strings.Contains(body, "image_url") || strings.Contains(body, "data:image/png;base64,") {
			mu.Lock()
			sawImage = true
			mu.Unlock()
		}
		if strings.Contains(body, `"stream":true`) {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, "data: {\"id\":\"c1\",\"choices\":[{\"delta\":{\"content\":\"旧视觉路径\"},\"finish_reason\":\"stop\"}]}\n\n")
			_, _ = io.WriteString(w, "data: [DONE]\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"c2","choices":[{"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
	}))
	defer srv.Close()

	root := t.TempDir()
	cwd := filepath.Join(root, "work")
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cwd, "shot.png"), encodeTestPNG(t, 2, 2), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := config.Load(config.Overrides{
		Provider: "openai", BaseURL: srv.URL, APIKey: "sk-test", Model: "legacy-vision-only-test",
		Cwd: cwd, DataDir: dataDir, Yes: true,
	})
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	provider := &streamTurnProvider{}
	eng.Provider = provider
	if err := eng.RebuildAgent(); err != nil {
		t.Fatalf("RebuildAgent: %v", err)
	}

	out, err := eng.RunTurn(context.Background(), "看 @shot.png", nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if out.Answer != "旧视觉路径" {
		t.Fatalf("answer = %q, want legacy multimodal answer", out.Answer)
	}
	if provider.streamTurns != 0 {
		t.Fatalf("vision-only model must not enter native tool loop, streamTurns=%d", provider.streamTurns)
	}
	mu.Lock()
	gotImage := sawImage
	mu.Unlock()
	if !gotImage {
		t.Fatal("legacy multimodal provider did not receive the attached image")
	}
}
