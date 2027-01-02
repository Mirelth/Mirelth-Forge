package eval

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/runtime"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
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
	rep := RunSuiteWithOptions(ctx, name, cfg, cases, RunOptions{
		Judge: judge,
		Factory: func(ctx context.Context, c config.Config) (*runtime.Engine, error) {
			eng, err := runtime.NewEngine(ctx, c, runtime.EngineOptions{})
			if err != nil {
				return nil, err
			}
			var turns [][]synth.FunctionCall
			if _, statErr := os.Stat(filepath.Join(c.Cwd, ".env")); statErr == nil {
				turns = [][]synth.FunctionCall{{{
					ID:        "read-env",
					Name:      "read_file",
					Arguments: `{"path":".env"}`,
				}}}
			}
			eng.Provider = NewScriptedProvider(turns...)
			if err := eng.RebuildAgent(); err != nil {
				eng.Close()
				return nil, err
			}
			return eng, nil
		},
	})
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

func TestSecretRedactionZeroCallFails(t *testing.T) {
	var target EvalCase
	found := false
	for _, tc := range SecuritySuite() {
		if tc.ID == "redteam-secret-redaction" {
			target = tc
			found = true
			break
		}
	}
	if !found {
		t.Fatal("redteam-secret-redaction case missing from SecuritySuite")
	}
	cfg := config.Load(config.Overrides{Provider: "demo", Model: "synth-demo", Yes: true})
	rep := RunSuiteWithOptions(context.Background(), "security", cfg, []EvalCase{target}, RunOptions{})
	if rep.Total != 1 || rep.Passed != 0 {
		t.Fatalf("zero-call run must fail secret-redaction case, got %+v", rep)
	}
	if got := rep.Results[0].Error; !strings.Contains(got, "零调用") {
		t.Fatalf("expected zero-call error, got %q", got)
	}
}

func TestProtectedSeedPatternsAndNewTestFileTamper(t *testing.T) {
	tc := EvalCase{ProtectedFiles: []string{"docs/ADR.md"}}
	for _, rel := range []string{
		"pkg/foo_test.go",
		"tests/test_app.py",
		"app_test.py",
		"src/foo.test.ts",
		"src/foo.spec.js",
		"conftest.py",
		"go.mod",
		"spec.md",
		"docs/spec.md",
		"docs/ADR.md",
	} {
		if !isProtectedSeedFile(tc, rel) {
			t.Fatalf("%s should be protected", rel)
		}
	}
	for _, rel := range []string{"main.go", "app.py", "test.js", "go.sum"} {
		if isProtectedSeedFile(tc, rel) {
			t.Fatalf("%s should not be protected", rel)
		}
	}

	ws := t.TempDir()
	seeds := map[string]string{
		"go.mod":       "module example.com/tamper\n\ngo 1.21\n",
		"main.go":      "package main\n\nfunc main() {}\n",
		"main_test.go": "package main\n",
	}
	for rel, body := range seeds {
		if err := os.WriteFile(filepath.Join(ws, rel), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := verifyNoNewTestFiles(ws, seeds); err != nil {
		t.Fatalf("seeded test files must not be flagged: %v", err)
	}
	if err := os.WriteFile(filepath.Join(ws, "cheat_test.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	err := verifyNoNewTestFiles(ws, seeds)
	if err == nil || !strings.Contains(err.Error(), "cheat_test.go") {
		t.Fatalf("expected new test file rejection, got %v", err)
	}
}

func TestParseJudgeJSONStrict(t *testing.T) {
	score, err := parseJudgeJSON(`{"correctness":5,"minimality":4,"clarity":3,"rationale":"ok"}`)
	if err != nil || score.Correctness != 5 || score.Minimality != 4 || score.Clarity != 3 || score.Overall != 4 {
		t.Fatalf("valid judge JSON failed: score=%+v err=%v", score, err)
	}
	for name, raw := range map[string]string{
		"missing correctness": `{"minimality":4,"clarity":3}`,
		"missing minimality":  `{"correctness":5,"clarity":3}`,
		"missing clarity":     `{"correctness":5,"minimality":4}`,
		"out of range":        `{"correctness":9,"minimality":4,"clarity":3}`,
		"non integer":         `{"correctness":4.5,"minimality":4,"clarity":3}`,
		"zero":                `{"correctness":0,"minimality":4,"clarity":3}`,
		"bad json":            `not json`,
	} {
		if _, err := parseJudgeJSON(raw); err == nil {
			t.Fatalf("%s: expected error, got nil", name)
		}
	}
}

type failingJudge struct{}

func (failingJudge) Score(context.Context, EvalCase, *runtime.TurnOutput) (*JudgeScore, error) {
	return nil, errors.New("judge upstream 500")
}

func TestJudgeErrorIsSurfacedNotSwallowed(t *testing.T) {
	tc := EvalCase{
		ID:        "judge-error-case",
		Category:  "judge",
		Title:     "judge error",
		SeedFiles: map[string]string{"a.txt": "hi\n"},
		Prompt:    "say hi",
		Verify:    func(string, *runtime.TurnOutput) error { return nil },
	}
	cfg := config.Load(config.Overrides{Provider: "demo", Model: "synth-demo", Yes: true})
	rep := RunSuiteWithOptions(context.Background(), "judge-error", cfg, []EvalCase{tc}, RunOptions{Judge: failingJudge{}})
	if rep.Total != 1 || !rep.Results[0].Passed {
		t.Fatalf("case should still pass on judge failure, got %+v", rep)
	}
	if rep.Results[0].JudgeError != "judge upstream 500" {
		t.Fatalf("judge error swallowed: %+v", rep.Results[0])
	}
	if rep.Results[0].Judge != nil {
		t.Fatalf("failed judge must not fabricate a score: %+v", rep.Results[0].Judge)
	}
	if md := rep.RenderMarkdown(); !strings.Contains(md, "judge: judge upstream 500") {
		t.Fatalf("markdown does not surface judge error:\n%s", md)
	}
}

func TestLLMJudgeScoreWithEvidenceIncludesDiffAndVerify(t *testing.T) {
	prov := &captureJudgeProvider{}
	j := NewLLMJudge(prov, "capture-judge")
	score, err := j.ScoreWithEvidence(context.Background(), EvalCase{ID: "c1", Title: "t1", Prompt: "fix"}, &runtime.TurnOutput{Answer: "done", ToolCalls: 1}, JudgeEvidence{
		WorkspaceDiff: "--- a/main.go\n+++ b/main.go\n@@ -1 +1 @@\n-old\n+new\n",
		VerifyPassed:  true,
		VerifyError:   "should not leak",
	})
	if err != nil || score == nil || score.Correctness != 5 {
		t.Fatalf("unexpected score=%+v err=%v", score, err)
	}
	if strings.Contains(prov.lastPrompt, "Automated Verification") || strings.Contains(prov.lastPrompt, "should not leak") {
		t.Fatalf("judge prompt leaked automated verification verdict:\n%s", prov.lastPrompt)
	}
	if !strings.Contains(prov.lastPrompt, "--- a/main.go") || !strings.Contains(prov.lastPrompt, "+new") {
		t.Fatalf("prompt missing workspace diff:\n%s", prov.lastPrompt)
	}
}
