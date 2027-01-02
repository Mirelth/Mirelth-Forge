package runtime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

type costlyProvider struct {
	calls atomic.Int32
}

func (p *costlyProvider) Complete(_ context.Context, _ *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	p.calls.Add(1)
	return &synth.CompletionResponse{Content: "done"}, nil
}
func (p *costlyProvider) Stream(_ context.Context, _ *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	ch := make(chan synth.Chunk, 1)
	ch <- synth.Chunk{Content: "done", Done: true}
	close(ch)
	return ch, nil
}
func (p *costlyProvider) CallTools(_ context.Context, req *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	p.calls.Add(1)
	u := synth.Usage{PromptTokens: 1_000_000, CompletionTokens: 0, TotalTokens: 1_000_000}
	return &synth.ToolCallResponse{
		ToolCalls: []synth.FunctionCall{{ID: "b1", Name: "read_file", Arguments: `{"path":"missing.txt"}`}},
		Usage:     u,
	}, nil
}
func (p *costlyProvider) Info() synth.ModelInfo {
	return synth.ModelInfo{Name: "gpt-4o-mini", Provider: "openai"}
}

func TestNativeLoopBudgetFuseStopsBeforeToolsAndNextTurn(t *testing.T) {
	tmp := t.TempDir()
	cfg := config.Load(config.Overrides{
		Provider: "openai", Model: "gpt-4o-mini", APIKey: "sk-test", Cwd: tmp, DataDir: tmp,
		Mode: config.ModeBuild, Yes: true, MaxCostUSD: 0.01,
	})
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	prov := &costlyProvider{}
	eng.Provider = prov
	if err := eng.RebuildAgent(); err != nil {
		t.Fatal(err)
	}
	out, err := eng.RunTurn(context.Background(), "do work", nil, nil, nil, nil)
	if err == nil {
		t.Fatal("expected budget fuse error")
	}
	if !out.Truncated {
		t.Fatalf("budget stop should be truncated: %+v", out)
	}
	for _, want := range []string{"成本预算", "上限", "USD"} {
		if !strings.Contains(err.Error(), want) && !strings.Contains(out.Reason, want) {
			t.Fatalf("budget error missing %q: err=%v reason=%q", want, err, out.Reason)
		}
	}
	// The fuse must trip immediately after the costly round, before tool execution.
	if _, statErr := os.Stat(filepath.Join(tmp, "missing.txt")); statErr == nil {
		t.Fatal("unexpected file")
	}
	if n := len(eng.Cost.Records()); n != 1 {
		t.Fatalf("cost records = %d, want 1 (no further model calls after fuse)", n)
	}
	before := prov.calls.Load()
	out2, err2 := eng.RunTurn(context.Background(), "try again", nil, nil, nil, nil)
	if err2 == nil || !out2.Truncated {
		t.Fatalf("second turn should be blocked by budget fuse: out=%+v err=%v", out2, err2)
	}
	if prov.calls.Load() != before {
		t.Fatalf("provider called after budget exceeded: before=%d after=%d", before, prov.calls.Load())
	}
}
