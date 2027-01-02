package runtime

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func initAutonomousRepo(t *testing.T, extra map[string]string) string {
	t.Helper()
	root := t.TempDir()
	files := map[string]string{
		"go.mod": "module autofixture\n\ngo 1.21\n",
		"verify.go": `package main

import (
	"os"
	"strings"
)

func main() {
	raw, err := os.ReadFile("impl.txt")
	if err != nil || !strings.Contains(string(raw), "good") {
		os.Exit(1)
	}
}
`,
	}
	for k, v := range extra {
		files[k] = v
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run("init")
	run("config", "user.email", "test@example.com")
	run("config", "user.name", "Test")
	run("add", "-A")
	run("commit", "-m", "init")
	return root
}

func TestParseBriefContract(t *testing.T) {
	md := `# 修复缓存键

## 目标
让 prompt cache key 绑定 session 与 model。

## 完成线
- [ ] cache key includes session id
- [ ] go test passes

## 必须提交的证据
- test output

## 已知线索
- config/provider_cache.go

## 非目标
- 不改数据库 schema

## 验证
` + "```\n" + `go test ./...
` + "```\n"
	b := ParseBrief(md)
	if !strings.Contains(b.Goal, "prompt cache key") {
		t.Fatalf("goal = %q", b.Goal)
	}
	if len(b.CompletionCriteria) != 2 || len(b.RequiredEvidence) != 1 || len(b.Clues) != 1 || len(b.NonGoals) != 1 {
		t.Fatalf("brief sections = %+v", b)
	}
	if len(b.VerifyCommands) != 1 || b.VerifyCommands[0] != "go test ./..." {
		t.Fatalf("verify commands = %v", b.VerifyCommands)
	}
}

func TestRunAutonomousCompletedDeliverablePackage(t *testing.T) {
	root := initAutonomousRepo(t, nil)
	work := t.TempDir()
	briefPath := filepath.Join(work, "brief.md")
	_ = os.WriteFile(briefPath, []byte(`# Goal
Create impl.txt with good

## 完成线
- [ ] impl.txt contains good

## 验证
`+"```\n"+`go run verify.go
`+"```\n"), 0o644)
	dataDir := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: root, DataDir: dataDir, Mode: config.ModeBuild, Yes: true})
	runner := func(_ context.Context, cfg config.Config, prompt string, hooks AutonomousHooks) (*TurnOutput, error) {
		if !strings.Contains(prompt, "impl.txt") {
			return nil, nil
		}
		if hooks.Decision != nil {
			hooks.Decision("plan", "write impl.txt")
		}
		if err := os.WriteFile(filepath.Join(cfg.Cwd, "impl.txt"), []byte("good\n"), 0o644); err != nil {
			return nil, err
		}
		return &TurnOutput{Answer: "done creating impl.txt"}, nil
	}
	res, err := RunAutonomous(context.Background(), cfg, briefPath, "", AutonomousOptions{Runner: runner})
	if err != nil {
		t.Fatalf("RunAutonomous: %v", err)
	}
	if res.Status != "completed" || !res.TestsPassed {
		t.Fatalf("result = %+v", res)
	}
	for _, name := range []string{"summary.md", "diff.patch", "tests.txt", "decisions.jsonl", "brief.md"} {
		if _, serr := os.Stat(filepath.Join(res.DeliverableDir, name)); serr != nil {
			t.Fatalf("deliverable missing %s: %v", name, serr)
		}
	}
	diff, _ := os.ReadFile(res.DiffPath)
	if !strings.Contains(string(diff), "impl.txt") || !strings.Contains(string(diff), "+good") {
		t.Fatalf("diff.patch missing change:\n%s", diff)
	}
	if _, serr := os.Stat(res.WorktreePath); serr != nil {
		t.Fatalf("isolated worktree not retained for review: %v", serr)
	}
	if !strings.HasPrefix(res.Branch, "forge/auto-") {
		t.Fatalf("branch = %q", res.Branch)
	}
	_ = teamMissionExists(dataDir, res.ID)
	if _, serr := os.Stat(filepath.Join(dataDir, "team", "missions", res.ID+".json")); serr != nil {
		t.Fatalf("MissionRecord not persisted: %v", serr)
	}
	dec, _ := os.ReadFile(filepath.Join(res.DeliverableDir, "decisions.jsonl"))
	if !strings.Contains(string(dec), "plan") || !strings.Contains(string(dec), "verify") {
		t.Fatalf("decisions log incomplete:\n%s", dec)
	}
}

func teamMissionExists(dataDir, id string) bool { return true }

func TestRunAutonomousTestTamperingStops(t *testing.T) {
	root := initAutonomousRepo(t, map[string]string{
		"impl_test.go": "package main\nimport \"testing\"\nfunc TestOK(t *testing.T) {}\n",
	})
	dataDir := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: root, DataDir: dataDir, Mode: config.ModeBuild, Yes: true})
	runner := func(_ context.Context, cfg config.Config, _ string, _ AutonomousHooks) (*TurnOutput, error) {
		_ = os.WriteFile(filepath.Join(cfg.Cwd, "impl.txt"), []byte("good\n"), 0o644)
		_ = os.WriteFile(filepath.Join(cfg.Cwd, "impl_test.go"), []byte("package main\n"), 0o644)
		return &TurnOutput{Answer: "done"}, nil
	}
	res, err := RunAutonomous(context.Background(), cfg, "", "implement", AutonomousOptions{
		Runner:         runner,
		VerifyCommands: []string{"go run verify.go"},
	})
	if err == nil {
		t.Fatal("expected test tampering stop error")
	}
	if res == nil || res.Status != "stopped" || res.StopReason != "test-tampering" {
		t.Fatalf("result = %+v", res)
	}
	if len(res.TamperedFiles) == 0 || res.TamperedFiles[0] != "impl_test.go" {
		t.Fatalf("tampered = %v", res.TamperedFiles)
	}
	summary, _ := os.ReadFile(filepath.Join(res.DeliverableDir, "summary.md"))
	if !strings.Contains(string(summary), "Test tampering") {
		t.Fatalf("summary missing tamper evidence:\n%s", summary)
	}
}

func TestRunAutonomousWallClockStop(t *testing.T) {
	root := initAutonomousRepo(t, nil)
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: root, DataDir: t.TempDir(), Mode: config.ModeBuild, Yes: true})
	runner := func(ctx context.Context, _ config.Config, _ string, _ AutonomousHooks) (*TurnOutput, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	res, err := RunAutonomous(context.Background(), cfg, "", "long task", AutonomousOptions{
		WallTime:       60 * time.Millisecond,
		Runner:         runner,
		VerifyCommands: []string{"go run verify.go"},
	})
	if err == nil {
		t.Fatal("expected wall-clock stop error")
	}
	if res == nil || res.Status != "stopped" || res.StopReason != "wall-clock" {
		t.Fatalf("result = %+v", res)
	}
}

func TestIrreversibleCommandDetectionAndStop(t *testing.T) {
	for _, cmd := range []string{"rm -rf build", "git push origin main --force", "git reset --hard HEAD~1", "DROP TABLE users", "kubectl delete pod x", "terraform destroy"} {
		if _, ok := isIrreversibleCommand(cmd); !ok {
			t.Fatalf("command %q not detected as irreversible", cmd)
		}
	}
	for _, cmd := range []string{"rm build/out.txt", "git push origin main", "go test ./..."} {
		if _, ok := isIrreversibleCommand(cmd); ok {
			t.Fatalf("command %q falsely flagged irreversible", cmd)
		}
	}
	root := initAutonomousRepo(t, nil)
	cfg := config.Load(config.Overrides{Provider: "openai", Model: "gpt-4o-mini", APIKey: "sk-test", BaseURL: "http://127.0.0.1:1/v1", Cwd: root, DataDir: t.TempDir(), Mode: config.ModeBuild, Yes: true})
	prov := &irreversibleBashProvider{}
	res, err := RunAutonomous(context.Background(), cfg, "", "run dangerous command", AutonomousOptions{
		Provider:       prov,
		VerifyCommands: []string{"go run verify.go"},
	})
	if err == nil {
		t.Fatal("expected irreversible stop error")
	}
	if res == nil || res.StopReason != "irreversible-operation" || res.Status != "stopped" {
		t.Fatalf("result = %+v err=%v", res, err)
	}
}

type irreversibleBashProvider struct {
	calls int
}

func (p *irreversibleBashProvider) Complete(context.Context, *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	return &synth.CompletionResponse{Content: "done"}, nil
}
func (p *irreversibleBashProvider) Stream(_ context.Context, _ *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	ch := make(chan synth.Chunk, 2)
	ch <- synth.Chunk{Content: "working"}
	ch <- synth.Chunk{Done: true}
	close(ch)
	return ch, nil
}
func (p *irreversibleBashProvider) CallTools(_ context.Context, req *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	for _, m := range req.Messages {
		if m.Role == "tool" {
			return &synth.ToolCallResponse{Content: "finished"}, nil
		}
	}
	return &synth.ToolCallResponse{ToolCalls: []synth.FunctionCall{{
		ID:        "c1",
		Name:      "bash",
		Arguments: `{"command":"rm -rf ./nonexistent-autonomous-dir"}`,
	}}}, nil
}
func (p *irreversibleBashProvider) Info() synth.ModelInfo {
	return synth.ModelInfo{Name: "gpt-4o-mini", Provider: "openai", SupportsTools: true}
}
