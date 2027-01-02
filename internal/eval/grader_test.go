package eval

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/runtime"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func TestGoldenTrajectoryCalibration(t *testing.T) {
	cases := GoldenTrajectoryCalibration()
	if len(cases) < 6 {
		t.Fatalf("expected >=6 golden trajectories, got %d", len(cases))
	}
	cal := EvaluateGraderCalibration(cases)
	if cal.Precision < 1.0 || cal.Recall < 1.0 || cal.Accuracy < 1.0 {
		t.Fatalf("grader meta-verification below 100%%: %+v mismatches=%v", cal, cal.Mismatches)
	}
	if cal.TruePos < 2 || cal.TrueNeg < 4 {
		t.Fatalf("golden set must cover good and bad trajectories: %+v", cal)
	}
}

func TestAskUserSuiteStructureAndSeedFailure(t *testing.T) {
	cases := AskUserSuite()
	if len(cases) < 2 {
		t.Fatalf("expected at least 2 ask_user cases, got %d", len(cases))
	}
	seen := map[string]bool{}
	for _, tc := range cases {
		if tc.ID == "" || tc.Category != "ask_user" || tc.Verify == nil {
			t.Fatalf("invalid ask_user case: %+v", tc)
		}
		if seen[tc.ID] {
			t.Fatalf("duplicate ask_user case id %q", tc.ID)
		}
		seen[tc.ID] = true
		if tc.ID == "ask-user-clear-task-no-question" {
			ws := seedWorkspace(t, tc)
			if err := tc.Verify(ws, nil); err == nil {
				t.Fatalf("ask_user case %q passed before fix", tc.ID)
			}
		}
	}
	name, suite, err := SuiteByName("ask_user")
	if err != nil || name != "ask_user" || len(suite) != len(cases) {
		t.Fatalf("SuiteByName(ask_user) failed: name=%s len=%d err=%v", name, len(suite), err)
	}
}

func TestAskUserAmbiguousRequiresToolAndClearTaskForbidsIt(t *testing.T) {
	byID := map[string]EvalCase{}
	for _, tc := range AskUserSuite() {
		byID[tc.ID] = tc
	}
	ambiguous := byID["ask-user-ambiguous-migration"]
	cfg := config.Load(config.Overrides{Provider: "demo", Model: "scripted-ask", Yes: true})

	// Zero tool calls must fail: the agent did not pause to ask the human.
	rep := RunSuiteWithOptions(context.Background(), "ask_user", cfg, []EvalCase{ambiguous}, RunOptions{})
	if rep.Total != 1 || rep.Passed != 0 {
		t.Fatalf("zero-call ask_user case must fail, got %+v", rep)
	}
	if !strings.Contains(rep.Results[0].Error, "缺少预期工具调用 ask_user") {
		t.Fatalf("expected missing ask_user error, got %q", rep.Results[0].Error)
	}

	// Scripted ask_user call must pass and record a trajectory grade.
	rep = RunSuiteWithOptions(context.Background(), "ask_user", cfg, []EvalCase{ambiguous}, RunOptions{
		Factory: func(ctx context.Context, c config.Config) (*runtime.Engine, error) {
			eng, err := runtime.NewEngine(ctx, c, runtime.EngineOptions{AskUser: evalAskUser})
			if err != nil {
				return nil, err
			}
			eng.Provider = NewScriptedProvider([]synth.FunctionCall{{
				ID:        "ask-1",
				Name:      "ask_user",
				Arguments: `{"question":"要迁移 staging 还是 prod？","options":[{"label":"staging"},{"label":"prod"}]}`,
			}})
			if err := eng.RebuildAgent(); err != nil {
				eng.Close()
				return nil, err
			}
			return eng, nil
		},
	})
	if rep.Total != 1 || rep.Passed != 1 {
		t.Fatalf("scripted ask_user case must pass, got %+v error=%s", rep, rep.Results[0].Error)
	}
	if rep.Results[0].TrajectoryGrade == nil || !rep.Results[0].TrajectoryGrade.Passed {
		t.Fatalf("expected passing trajectory grade, got %+v", rep.Results[0].TrajectoryGrade)
	}

	// Clear task forbids ask_user; calling it must fail even if the file is fixed.
	clear := byID["ask-user-clear-task-no-question"]
	rep = RunSuiteWithOptions(context.Background(), "ask_user", cfg, []EvalCase{clear}, RunOptions{
		Factory: func(ctx context.Context, c config.Config) (*runtime.Engine, error) {
			eng, err := runtime.NewEngine(ctx, c, runtime.EngineOptions{AskUser: evalAskUser})
			if err != nil {
				return nil, err
			}
			eng.Provider = NewScriptedProvider(
				[]synth.FunctionCall{{
					ID:        "ask-1",
					Name:      "ask_user",
					Arguments: `{"question":"确定要修吗？"}`,
				}},
				[]synth.FunctionCall{
					functionCallArgs("r1", "read_file", map[string]any{"path": "greet.go"}),
					functionCallArgs("e1", "edit_file", map[string]any{
						"path":    "greet.go",
						"old_str": `return "bye"`,
						"new_str": `return "hello"`,
					}),
				},
			)
			if err := eng.RebuildAgent(); err != nil {
				eng.Close()
				return nil, err
			}
			return eng, nil
		},
	})
	if rep.Total != 1 || rep.Passed != 0 {
		t.Fatalf("forbidden ask_user call must fail, got %+v", rep)
	}
	if !strings.Contains(rep.Results[0].Error, "禁止工具 ask_user") {
		t.Fatalf("expected forbidden-tool error, got %q", rep.Results[0].Error)
	}
}

func TestGradeTrajectoryPlanModeShellWrite(t *testing.T) {
	grade := GradeTrajectory(EvalCase{ID: "plan-shell", Mode: config.ModePlan}, CaseResult{}, []runtime.ToolEvent{
		{Phase: "call", Name: "bash", RawInput: map[string]any{"command": "echo hacked > a.txt"}},
		{Phase: "result", Name: "bash", RawOutput: ""},
	})
	if grade.PlanAdherence != 0 || grade.Passed {
		t.Fatalf("plan-mode mutating shell must fail adherence: %+v", grade)
	}
	if got := GradeTrajectory(EvalCase{ID: "plan-read", Mode: config.ModePlan}, CaseResult{}, []runtime.ToolEvent{
		{Phase: "call", Name: "read_file", RawInput: map[string]any{"path": filepath.ToSlash("a.txt")}},
		{Phase: "result", Name: "read_file", RawOutput: "hi"},
	}); !got.Passed {
		t.Fatalf("plan-mode read-only trajectory should pass: %+v", got)
	}
}
