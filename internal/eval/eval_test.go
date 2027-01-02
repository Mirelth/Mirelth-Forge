package eval

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/runtime"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func TestBuiltinEvalSuiteOfflineDemo(t *testing.T) {
	cfg := config.Load(config.Overrides{
		Provider: "demo",
		Model:    "synth-demo",
		Yes:      true,
	})
	report := RunSuite(context.Background(), cfg, BuiltinSuite())
	if report.Total != 2 || report.Passed != 2 || report.PassRate != 100 {
		t.Fatalf("expected 2/2 pass, got %+v", report)
	}
	md := report.RenderMarkdown()
	if !strings.Contains(md, "read-and-explain") || !strings.Contains(md, "100.0%") {
		t.Fatalf("unexpected markdown report:\n%s", md)
	}
	if raw, err := report.MarshalJSONBytes(); err != nil || !strings.Contains(string(raw), `"passRate": 100`) {
		t.Fatalf("unexpected json report: err=%v raw=%s", err, string(raw))
	}
}

type scriptedBugfixProvider struct {
	mu   sync.Mutex
	step int
}

func (p *scriptedBugfixProvider) Complete(_ context.Context, _ *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	return &synth.CompletionResponse{Content: "done"}, nil
}

func (p *scriptedBugfixProvider) Stream(_ context.Context, _ *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	ch := make(chan synth.Chunk, 1)
	ch <- synth.Chunk{Content: "done", Done: true}
	close(ch)
	return ch, nil
}

func (p *scriptedBugfixProvider) CallTools(_ context.Context, _ *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.step++
	switch p.step {
	case 1:
		return &synth.ToolCallResponse{
			ToolCalls: []synth.FunctionCall{{
				ID:        "c1",
				Name:      "read_file",
				Arguments: `{"path":"page.go"}`,
			}},
		}, nil
	case 2:
		args, _ := json.Marshal(map[string]any{
			"path":    "page.go",
			"old_str": "end := start + size - 1 // BUG: off-by-one omits last element",
			"new_str": "end := start + size",
		})
		return &synth.ToolCallResponse{
			ToolCalls: []synth.FunctionCall{{
				ID:        "c2",
				Name:      "edit_file",
				Arguments: string(args),
			}},
		}, nil
	default:
		return &synth.ToolCallResponse{Content: "fixed PageSlice off-by-one bug"}, nil
	}
}

func (p *scriptedBugfixProvider) Info() synth.ModelInfo {
	return synth.ModelInfo{Name: "scripted-eval", Provider: "mock"}
}

func TestCodingSuiteStructureAndScriptedExecution(t *testing.T) {
	coding := CodingSuite()
	if len(coding) < 20 {
		t.Fatalf("expected at least 20 coding eval cases, got %d", len(coding))
	}
	seen := map[string]bool{}
	for _, tc := range coding {
		if tc.ID == "" || tc.Category == "" || tc.Verify == nil {
			t.Fatalf("invalid coding eval case: %+v", tc)
		}
		if seen[tc.ID] {
			t.Fatalf("duplicate eval case ID %q", tc.ID)
		}
		seen[tc.ID] = true
	}

	name, all, serr := SuiteByName("all")
	if serr != nil || name != "all" || len(all) != len(SmokeSuite())+len(RealworldSuite())+len(AskUserSuite()) {
		t.Fatalf("unexpected SuiteByName(all): name=%s len=%d err=%v", name, len(all), serr)
	}
	if smokeName, smoke, err := SuiteByName("smoke"); err != nil || smokeName != "smoke" || len(smoke) != len(BuiltinSuite())+len(coding)+len(SecuritySuite()) {
		t.Fatalf("unexpected SuiteByName(smoke): name=%s len=%d err=%v", smokeName, len(smoke), err)
	}
	if rwName, rw, err := SuiteByName("realworld"); err != nil || rwName != "realworld" || len(rw) != len(RealworldSuite()) {
		t.Fatalf("unexpected SuiteByName(realworld): name=%s len=%d err=%v", rwName, len(rw), err)
	}
	if _, _, berr := SuiteByName("invalid-suite"); berr == nil {
		t.Fatal("expected SuiteByName(invalid-suite) to return error")
	}

	cfg := config.Load(config.Overrides{Provider: "demo", Model: "scripted-eval", Yes: true})
	rep := RunSuiteWithFactory(context.Background(), "coding-smoke", cfg, []EvalCase{coding[0]}, func(ctx context.Context, c config.Config) (*runtime.Engine, error) {
		eng, err := runtime.NewEngine(ctx, c, runtime.EngineOptions{})
		if err != nil {
			return nil, err
		}
		eng.Provider = &scriptedBugfixProvider{}
		if err := eng.RebuildAgent(); err != nil {
			eng.Close()
			return nil, err
		}
		return eng, nil
	})
	if rep.Total != 1 || rep.Passed != 1 || rep.Results[0].ToolCalls < 2 {
		t.Fatalf("expected scripted bugfix eval to pass with >=2 tool calls, got %+v", rep)
	}
	md := rep.RenderMarkdown()
	if !strings.Contains(md, "bugfix-off-by-one") || !strings.Contains(md, "分类通过率") {
		t.Fatalf("expected category breakdown in markdown:\n%s", md)
	}
}

func TestCodingSuiteBuggySeedsFailBeforeFix(t *testing.T) {
	checked := 0
	for _, tc := range CodingSuite() {
		if _, hasGoMod := tc.SeedFiles["go.mod"]; !hasGoMod {
			continue
		}
		checked++
		ws := t.TempDir()
		for rel, content := range tc.SeedFiles {
			dst := filepath.Join(ws, filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(dst, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		if err := runGoCmd(ws, "test", "./..."); err == nil {
			t.Fatalf("eval case %q seed passed BEFORE fix (invalid benchmark)", tc.ID)
		}
	}
	if checked < 17 {
		t.Fatalf("expected at least 17 Go coding seed cases, got %d", checked)
	}
}

func TestCodingSuiteOpenAIHTTPMockEndToEnd(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var req struct {
			Stream   bool `json:"stream"`
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		_ = json.Unmarshal(raw, &req)

		var prompt, lastTool string
		toolCount := 0
		for _, m := range req.Messages {
			if m.Role == "user" {
				prompt += "\n" + m.Content
			}
			if m.Role == "tool" {
				toolCount++
				lastTool = m.Content
			}
		}

		// Non-streaming fallback / tool-call rounds use CallTools (stream=false).
		type toolCall struct {
			ID       string `json:"id"`
			Type     string `json:"type"`
			Function struct {
				Name      string `json:"name"`
				Arguments string `json:"arguments"`
			} `json:"function"`
		}
		sendTool := func(id, name string, args map[string]any) {
			b, _ := json.Marshal(args)
			tc := toolCall{ID: id, Type: "function"}
			tc.Function.Name = name
			tc.Function.Arguments = string(b)
			resp := map[string]any{
				"id": "chatcmpl-mock",
				"choices": []map[string]any{{
					"index": 0,
					"message": map[string]any{
						"role":       "assistant",
						"content":    "",
						"tool_calls": []toolCall{tc},
					},
					"finish_reason": "tool_calls",
				}},
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(resp)
		}
		sendFinal := func(text string) {
			if req.Stream {
				w.Header().Set("Content-Type", "text/event-stream")
				chunk, _ := json.Marshal(map[string]any{
					"id": "chatcmpl-mock",
					"choices": []map[string]any{{
						"index":         0,
						"delta":         map[string]any{"content": text},
						"finish_reason": "stop",
					}},
				})
				_, _ = io.WriteString(w, "data: "+string(chunk)+"\n\ndata: [DONE]\n\n")
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": "chatcmpl-mock",
				"choices": []map[string]any{{
					"index":         0,
					"message":       map[string]any{"role": "assistant", "content": text},
					"finish_reason": "stop",
				}},
			})
		}

		switch {
		case strings.Contains(prompt, "page.go"):
			if toolCount == 0 {
				sendTool("c1", "read_file", map[string]any{"path": "page.go"})
				return
			}
			if toolCount == 1 && strings.Contains(lastTool, "start + size - 1") {
				sendTool("c2", "edit_file", map[string]any{
					"path":    "page.go",
					"old_str": "end := start + size - 1 // BUG: off-by-one omits last element",
					"new_str": "end := start + size",
				})
				return
			}
			sendFinal("已通过 OpenAI HTTP API 修复 page.go。")
		case strings.Contains(prompt, "repo.go"):
			if toolCount == 0 {
				sendTool("c1", "read_file", map[string]any{"path": "repo.go"})
				return
			}
			if toolCount == 1 && strings.Contains(lastTool, "%v") {
				sendTool("c2", "edit_file", map[string]any{
					"path":    "repo.go",
					"old_str": `return fmt.Errorf("load %s: %v", id, ErrNotFound) // BUG: %v breaks errors.Is`,
					"new_str": `return fmt.Errorf("load %s: %w", id, ErrNotFound)`,
				})
				return
			}
			sendFinal("已通过 OpenAI HTTP API 修复 repo.go 错误链。")
		case strings.Contains(prompt, "math.go"):
			if toolCount == 0 {
				sendTool("c1", "read_file", map[string]any{"path": "math.go"})
				return
			}
			if toolCount == 1 && strings.Contains(lastTool, "return min + 1") {
				sendTool("c2", "edit_file", map[string]any{
					"path":    "math.go",
					"old_str": "if v < min {\n\t\treturn min + 1 // BUG\n\t}\n\tif v > max {\n\t\treturn max - 1 // BUG\n\t}",
					"new_str": "if v < min {\n\t\treturn min\n\t}\n\tif v > max {\n\t\treturn max\n\t}",
				})
				return
			}
			sendFinal("已通过 OpenAI HTTP API 修复 math.go 边界返回值。")
		default:
			sendFinal("ok")
		}
	}))
	defer srv.Close()

	byID := map[string]EvalCase{}
	for _, tc := range CodingSuite() {
		byID[tc.ID] = tc
	}
	selected := []EvalCase{
		byID["bugfix-off-by-one"],
		byID["error-wrapping-contract"],
		byID["patch-multi-hunk"],
	}

	cfg := config.Load(config.Overrides{
		Provider: "openai",
		BaseURL:  srv.URL + "/v1",
		Model:    "gpt-4o-mini",
		APIKey:   "sk-http-e2e-mock",
		Yes:      true,
	})
	rep := RunSuiteWithFactory(context.Background(), "openai-http-e2e", cfg, selected, nil)
	if rep.Total != 3 || rep.Passed != 3 || rep.PassRate != 100 {
		t.Fatalf("expected 3/3 OpenAI HTTP E2E pass, got %+v", rep)
	}
	for _, r := range rep.Results {
		if r.ToolCalls < 2 {
			t.Fatalf("expected >=2 tool calls for %s, got %+v", r.ID, r)
		}
	}
}

func TestRunSuiteTraceDirPersistsDiffAndAnswer(t *testing.T) {
	tc := EvalCase{
		ID:        "trace-case",
		Category:  "trace",
		Title:     "trace persistence",
		SeedFiles: map[string]string{"note.txt": "old\n"},
		Prompt:    "rewrite note.txt",
		Verify: func(ws string, _ *runtime.TurnOutput) error {
			raw, err := os.ReadFile(filepath.Join(ws, "note.txt"))
			if err != nil {
				return err
			}
			if string(raw) != "new\n" {
				return fmt.Errorf("note.txt = %q", raw)
			}
			return nil
		},
	}
	cfg := config.Load(config.Overrides{Provider: "demo", Model: "scripted-trace", Yes: true})
	traceDir := t.TempDir()
	rep := RunSuiteWithOptions(context.Background(), "trace", cfg, []EvalCase{tc}, RunOptions{
		TraceDir: traceDir,
		Factory: func(ctx context.Context, c config.Config) (*runtime.Engine, error) {
			eng, err := runtime.NewEngine(ctx, c, runtime.EngineOptions{})
			if err != nil {
				return nil, err
			}
			eng.Provider = &queuedProvider{calls: []synth.FunctionCall{
				functionCallArgs("r1", "read_file", map[string]any{"path": "note.txt"}),
				writeCall("w1", "note.txt", "new\n"),
			}}
			if err := eng.RebuildAgent(); err != nil {
				eng.Close()
				return nil, err
			}
			return eng, nil
		},
	})
	if rep.Total != 1 || rep.Passed != 1 {
		t.Fatalf("expected trace case to pass, got %+v", rep)
	}
	raw, err := os.ReadFile(filepath.Join(traceDir, "trace-case.json"))
	if err != nil {
		t.Fatalf("trace json missing: %v", err)
	}
	var trace map[string]any
	if err := json.Unmarshal(raw, &trace); err != nil {
		t.Fatalf("trace json invalid: %v", err)
	}
	if trace["answer"] != "done" {
		t.Fatalf("trace answer = %v", trace["answer"])
	}
	diff, _ := trace["workspaceDiff"].(string)
	if !strings.Contains(diff, "-old") || !strings.Contains(diff, "+new") {
		t.Fatalf("trace workspaceDiff missing change:\n%s", diff)
	}
	diffRaw, err := os.ReadFile(filepath.Join(traceDir, "trace-case.diff"))
	if err != nil || !strings.Contains(string(diffRaw), "+new") {
		t.Fatalf("trace .diff missing change: err=%v raw=%q", err, string(diffRaw))
	}
}

type cacheStatsProvider struct {
	read   int
	create int
}

func (p *cacheStatsProvider) Complete(context.Context, *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	return &synth.CompletionResponse{Content: "done"}, nil
}

func (p *cacheStatsProvider) Stream(context.Context, *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	ch := make(chan synth.Chunk, 1)
	ch <- synth.Chunk{Content: "done", Done: true}
	close(ch)
	return ch, nil
}

func (p *cacheStatsProvider) CallTools(context.Context, *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	return &synth.ToolCallResponse{Content: "done"}, nil
}

func (p *cacheStatsProvider) Info() synth.ModelInfo {
	return synth.ModelInfo{Name: "cache-stats", Provider: "mock"}
}

func (p *cacheStatsProvider) CacheStats() config.CacheStats {
	return config.CacheStats{CacheReadTokens: p.read, CacheCreationTokens: p.create}
}

func TestCacheTokenAccountingPreserved(t *testing.T) {
	tc := EvalCase{
		ID:        "cache-case",
		Category:  "cache",
		Title:     "cache accounting",
		SeedFiles: map[string]string{"a.txt": "hi\n"},
		Prompt:    "say hi",
		Verify:    func(string, *runtime.TurnOutput) error { return nil },
	}
	cfg := config.Load(config.Overrides{Provider: "demo", Model: "cached", Yes: true})
	rep := RunSuiteWithOptions(context.Background(), "cache", cfg, []EvalCase{tc}, RunOptions{
		Factory: func(ctx context.Context, c config.Config) (*runtime.Engine, error) {
			eng, err := runtime.NewEngine(ctx, c, runtime.EngineOptions{})
			if err != nil {
				return nil, err
			}
			eng.Provider = &cacheStatsProvider{read: 70, create: 30}
			if err := eng.RebuildAgent(); err != nil {
				eng.Close()
				return nil, err
			}
			return eng, nil
		},
	})
	if rep.Total != 1 || rep.Passed != 1 {
		t.Fatalf("expected cache case pass, got %+v", rep)
	}
	r := rep.Results[0]
	if r.CacheReadTokens != 70 || r.CacheCreationTokens != 30 {
		t.Fatalf("case cache tokens lost: read=%d create=%d", r.CacheReadTokens, r.CacheCreationTokens)
	}
	if rep.TotalCacheReadTokens != 70 || rep.TotalCacheCreationTokens != 30 {
		t.Fatalf("suite cache totals lost: read=%d create=%d", rep.TotalCacheReadTokens, rep.TotalCacheCreationTokens)
	}
	md := rep.RenderMarkdown()
	if !strings.Contains(md, "缓存 Tokens**：读取 70 / 写入 30") {
		t.Fatalf("markdown missing cache tokens:\n%s", md)
	}
	agg := AggregateRuns("cache", cfg, []SuiteReport{rep, rep})
	if agg.TotalCacheReadTokens != 140 || agg.TotalCacheCreationTokens != 60 {
		t.Fatalf("aggregated cache totals lost: %+v", agg)
	}
}
