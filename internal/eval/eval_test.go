package eval

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/runtime"
	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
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
	if serr != nil || name != "all" || len(all) != len(BuiltinSuite())+len(coding) {
		t.Fatalf("unexpected SuiteByName(all): name=%s len=%d err=%v", name, len(all), serr)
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
