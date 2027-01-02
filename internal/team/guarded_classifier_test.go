package team_test

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/team"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

type unguardedTestTool struct{}

func (unguardedTestTool) Name() string                { return "read_file" }
func (unguardedTestTool) Description() string         { return "unguarded tool" }
func (unguardedTestTool) Parameters() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (unguardedTestTool) Execute(context.Context, json.RawMessage) (*synth.ToolResult, error) {
	return synth.NewToolResult(""), nil
}

// TestTeamParallelClassifierUsesGuardedRedline verifies the subagent loop
// delegates parallel read-only decisions to the real guarded tool wrapper:
// effective readOnly + Guard policy mode decide, and unguarded tools stay serial.
func TestTeamParallelClassifierUsesGuardedRedline(t *testing.T) {
	tmp := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: tmp, DataDir: tmp, Mode: config.ModeBuild, Yes: true})
	policy := security.NewPolicy(config.ApprovalWrites)
	guard := &tools.Guard{Cfg: &cfg, Policy: policy}
	byName := map[string]synth.Tool{}
	for _, tl := range tools.ScopedSubagentTools(&cfg, guard, tmp, false) {
		byName[tl.Name()] = tl
	}
	readTool := byName["read_file"]
	writeTool := byName["edit_file"]
	if readTool == nil || writeTool == nil {
		t.Fatalf("ScopedSubagentTools missing guarded read/edit tools: %v", byName)
	}

	coord := &team.Coordinator{Cfg: cfg}
	readArgs := json.RawMessage(`{"path":"a.txt"}`)
	writeArgs := json.RawMessage(`{"path":"a.txt"}`)

	if !team.ParallelReadOnlyForTest(coord, readTool, readArgs) {
		t.Fatalf("guarded read_file should be parallel-safe")
	}
	if team.ParallelReadOnlyForTest(coord, writeTool, writeArgs) {
		t.Fatalf("guarded edit_file must stay serial")
	}
	if team.ParallelReadOnlyForTest(coord, unguardedTestTool{}, readArgs) {
		t.Fatalf("unguarded tool must stay serial")
	}
	if !tools.ToolParallelReadOnlyAllowed(readTool, readArgs) {
		t.Fatalf("tools.ToolParallelReadOnlyAllowed disagrees on guarded read_file")
	}
	if tools.ToolParallelReadOnlyAllowed(writeTool, writeArgs) {
		t.Fatalf("tools.ToolParallelReadOnlyAllowed allowed guarded edit_file")
	}

	// The Guard policy mode (not just cfg.Approval) must force serial execution.
	policy.SetMode(config.ApprovalAll)
	if team.ParallelReadOnlyForTest(coord, readTool, readArgs) {
		t.Fatalf("ApprovalAll guard policy must keep guarded read_file serial")
	}
	if tools.ToolParallelReadOnlyAllowed(readTool, readArgs) {
		t.Fatalf("tools.ToolParallelReadOnlyAllowed ignored ApprovalAll policy")
	}

	// Invalid JSON arguments must fail closed.
	policy.SetMode(config.ApprovalWrites)
	if team.ParallelReadOnlyForTest(coord, readTool, json.RawMessage(`{bad`)) {
		t.Fatalf("invalid arguments must not be treated as parallel-safe")
	}
}
