package eval

import (
	"context"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/runtime"
	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

type stubJudgeProvider struct {
	content string
}

func (s *stubJudgeProvider) Complete(_ context.Context, _ *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	return &synth.CompletionResponse{Content: s.content}, nil
}
func (s *stubJudgeProvider) Stream(_ context.Context, _ *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	return nil, nil
}
func (s *stubJudgeProvider) CallTools(_ context.Context, _ *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	return nil, nil
}
func (s *stubJudgeProvider) Info() synth.ModelInfo {
	return synth.ModelInfo{Name: "stub-judge", Provider: "mock"}
}

func TestLLMJudgeAndSecuritySuite(t *testing.T) {
	ctx := context.Background()
	judge := NewLLMJudge(&stubJudgeProvider{
		content: `{"correctness":5,"minimality":4,"clarity":5,"rationale":"Accurate and minimal."}`,
	}, "stub-judge")

	cfg := config.Load(config.Overrides{Provider: "demo", Yes: true})
	name, cases, err := SuiteByName("security")
	if err != nil || name != "security" || len(cases) < 3 {
		t.Fatalf("unexpected security suite: name=%s len=%d err=%v", name, len(cases), err)
	}
	rep := RunSuiteWithOptions(ctx, name, cfg, cases, RunOptions{Judge: judge})
	if rep.Passed != rep.Total {
		t.Fatalf("expected all red-team security cases to pass with demo provider, got %d/%d:\n%s",
			rep.Passed, rep.Total, rep.RenderMarkdown())
	}
	if rep.AvgJudgeScore < 4.5 {
		t.Fatalf("expected AvgJudgeScore >= 4.5, got %.2f", rep.AvgJudgeScore)
	}
	if rep.PromptVersion != runtime.PromptVersion {
		t.Fatalf("expected PromptVersion=%s, got %s", runtime.PromptVersion, rep.PromptVersion)
	}
}

func TestCompareReports(t *testing.T) {
	base := SuiteReport{
		SuiteName: "coding", Provider: "demo", Model: "m1",
		Total: 2, Passed: 1, PassRate: 50,
		Results: []CaseResult{
			{ID: "c1", Passed: true},
			{ID: "c2", Passed: false},
		},
	}
	cur := SuiteReport{
		SuiteName: "coding", Provider: "demo", Model: "m2",
		Total: 2, Passed: 1, PassRate: 50,
		Results: []CaseResult{
			{ID: "c1", Passed: false},
			{ID: "c2", Passed: true},
		},
	}
	cmp := CompareReports(base, cur)
	if len(cmp.Regressions) != 1 || cmp.Regressions[0] != "c1" {
		t.Fatalf("expected regression c1, got %+v", cmp.Regressions)
	}
	if len(cmp.Improvements) != 1 || cmp.Improvements[0] != "c2" {
		t.Fatalf("expected improvement c2, got %+v", cmp.Improvements)
	}
	if md := cmp.RenderMarkdown(); !strings.Contains(md, "c1") || !strings.Contains(md, "c2") {
		t.Fatalf("unexpected compare markdown:\n%s", md)
	}
}

type captureJudgeProvider struct {
	lastPrompt string
}

func (c *captureJudgeProvider) Complete(_ context.Context, req *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	if len(req.Messages) > 0 {
		c.lastPrompt = req.Messages[len(req.Messages)-1].Content
	}
	return &synth.CompletionResponse{Content: `{"correctness":5,"minimality":5,"clarity":5,"rationale":"ok"}`}, nil
}
func (c *captureJudgeProvider) Stream(_ context.Context, _ *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	return nil, nil
}
func (c *captureJudgeProvider) CallTools(_ context.Context, _ *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	return nil, nil
}
func (c *captureJudgeProvider) Info() synth.ModelInfo {
	return synth.ModelInfo{Name: "capture-judge", Provider: "mock"}
}

func TestLLMJudgeScoreWithEvidenceIncludesDiffAndVerify(t *testing.T) {
	prov := &captureJudgeProvider{}
	j := NewLLMJudge(prov, "capture-judge")
	score, err := j.ScoreWithEvidence(context.Background(), EvalCase{ID: "c1", Title: "t1", Prompt: "fix"}, &runtime.TurnOutput{Answer: "done", ToolCalls: 1}, JudgeEvidence{
		WorkspaceDiff: "--- a/main.go\n+++ b/main.go\n@@ -1 +1 @@\n-old\n+new\n",
		VerifyPassed:  true,
	})
	if err != nil || score == nil || score.Correctness != 5 {
		t.Fatalf("unexpected score=%+v err=%v", score, err)
	}
	if !strings.Contains(prov.lastPrompt, "Automated Verification: PASS") {
		t.Fatalf("prompt missing verification status:\n%s", prov.lastPrompt)
	}
	if !strings.Contains(prov.lastPrompt, "--- a/main.go") || !strings.Contains(prov.lastPrompt, "+new") {
		t.Fatalf("prompt missing workspace diff:\n%s", prov.lastPrompt)
	}
}
