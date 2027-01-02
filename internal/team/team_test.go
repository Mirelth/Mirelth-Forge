package team

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func TestRolesAndCustomAgentMarkdown(t *testing.T) {
	root := t.TempDir()
	cwd := filepath.Join(root, "repo")
	home := filepath.Join(root, "home")
	_ = os.MkdirAll(filepath.Join(home, "agents"), 0o755)
	_ = os.MkdirAll(filepath.Join(cwd, ".forge", "agents"), 0o755)

	globalMD := "---\nname: security-auditor\ndescription: 全局安全审计\nreadonly: true\nmodel: gpt-4o-mini\nthinking: high\n---\n检查安全边界。\n"
	_ = os.WriteFile(filepath.Join(home, "agents", "sec.md"), []byte(globalMD), 0o644)

	projectMD := "---\nname: security-auditor\ndescription: 项目级安全专家\nreadonly: false\nworktree: true\nmodel: deepseek-reasoner\nthinking: high\nmax_turns: 18\n---\n优先审查项目鉴权逻辑。\n"
	_ = os.WriteFile(filepath.Join(cwd, ".forge", "agents", "sec.md"), []byte(projectMD), 0o644)

	// Project roles require explicit SHA-256 trust even without AGENTS.md.
	if untrusted := LoadRoles(cwd, home); untrusted["security-auditor"].Source == "project" {
		t.Fatalf("untrusted project role must not load: %+v", untrusted["security-auditor"])
	}
	if !security.TrustProjectInstructions(config.Config{Cwd: cwd, DataDir: home}) {
		t.Fatal("TrustProjectInstructions failed")
	}
	roles := LoadRoles(cwd, home)
	for _, builtin := range []string{"explorer", "architect", "coder", "reviewer", "tester"} {
		if _, ok := roles[builtin]; !ok {
			t.Fatalf("missing builtin role %s", builtin)
		}
	}
	sec, ok := roles["security-auditor"]
	if !ok {
		t.Fatalf("custom role security-auditor not loaded")
	}
	if sec.Source != "project" || sec.Model != "deepseek-reasoner" || sec.ReadOnly || !sec.Worktree || sec.MaxTurns != 18 || sec.Thinking != config.ThinkingHigh {
		t.Fatalf("project override mismatch: %+v", sec)
	}

	listed := ListRoles(cwd, home)
	if len(listed) < 6 || listed[0].Name != "explorer" {
		t.Fatalf("unexpected ListRoles order: %+v", listed)
	}

	for name, spec := range BuiltinRoles() {
		if !spec.ReadOnly {
			continue
		}
		for _, want := range []string{"batch_read", "read_file", "grep"} {
			if !strings.Contains(spec.SystemPrompt, want) {
				t.Errorf("readonly role %s prompt missing %q:\n%s", name, want, spec.SystemPrompt)
			}
		}
	}
}

func TestWorktreeIsolationCaptureAndApply(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	home := filepath.Join(root, "home")
	_ = os.MkdirAll(repo, 0o755)
	_ = os.MkdirAll(home, 0o755)

	runGit := func(dir string, args ...string) {
		t.Helper()
		c := exec.Command("git", args...)
		c.Dir = dir
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, string(out))
		}
	}
	runGit(repo, "init")
	runGit(repo, "config", "user.email", "test@forge.local")
	runGit(repo, "config", "user.name", "Forge Test")
	_ = os.WriteFile(filepath.Join(repo, "hello.txt"), []byte("hello\n"), 0o644)
	runGit(repo, "add", ".")
	runGit(repo, "commit", "-m", "init")

	wt, err := CreateWorktree(repo, home, "coder-1")
	if err != nil || wt == nil {
		t.Fatalf("CreateWorktree failed: wt=%v err=%v", wt, err)
	}
	defer wt.Cleanup()

	// Modify tracked file and add a new untracked file inside isolated worktree
	_ = os.WriteFile(filepath.Join(wt.Path, "hello.txt"), []byte("hello worktree\n"), 0o644)
	_ = os.WriteFile(filepath.Join(wt.Path, "added.txt"), []byte("brand new\n"), 0o644)

	// Main repo must remain completely untouched
	mainRaw, _ := os.ReadFile(filepath.Join(repo, "hello.txt"))
	if string(mainRaw) != "hello\n" {
		t.Fatalf("main repo was mutated before apply: %q", string(mainRaw))
	}

	files, patch := wt.CaptureChanges()
	if len(files) != 2 || patch == "" {
		t.Fatalf("expected 2 changed files and non-empty patch, got files=%v patch=%q", files, patch)
	}
	wt.Cleanup()

	// Apply captured patch cleanly back to main workspace
	if err := ApplyPatchToMain(repo, patch); err != nil {
		t.Fatalf("ApplyPatchToMain failed: %v", err)
	}
	afterMain, _ := os.ReadFile(filepath.Join(repo, "hello.txt"))
	afterAdded, err := os.ReadFile(filepath.Join(repo, "added.txt"))
	if strings.TrimSpace(string(afterMain)) != "hello worktree" || err != nil || strings.TrimSpace(string(afterAdded)) != "brand new" {
		t.Fatalf("unexpected files after apply: main=%q added=%q err=%v", string(afterMain), string(afterAdded), err)
	}
}

func TestCoordinatorTeamAndDebateWithDemoProvider(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: tmp, DataDir: tmp, Mode: config.ModePlan, Yes: true})
	board := NewBoard()
	var updates atomic.Int32
	board.SetOnUpdate(func(BoardSnapshot) {
		updates.Add(1)
	})

	coord := &Coordinator{
		Cfg:      cfg,
		Provider: synth.NewDemoProvider(),
		Board:    board,
	}

	// 1. Multi-role RunTeam (plan -> explorer + architect -> final report).
	// Writable workers are gated inside dispatch; no duplicate reviewer-final stage.
	report, err := coord.RunTeam(ctx, "评估缓存架构设计")
	if err != nil {
		t.Fatalf("RunTeam failed: %v", err)
	}
	if !strings.Contains(report, "explorer-1") || !strings.Contains(report, "architect-1") {
		t.Fatalf("expected explorer + architect in report:\n%s", report)
	}
	if strings.Contains(report, "reviewer-final") {
		t.Fatalf("RunTeam must not add a duplicate Stage 3 reviewer:\n%s", report)
	}
	snap := board.Snapshot()
	if snap.Status != StatusCompleted || len(snap.Workers) != 2 || len(snap.Messages) == 0 || updates.Load() == 0 {
		t.Fatalf("unexpected board snapshot: %+v updates=%d", snap, updates.Load())
	}
	rendered := RenderBoard(snap)
	if !strings.Contains(rendered, "Colony 蚁群") || !strings.Contains(rendered, "architect-1") {
		t.Fatalf("unexpected rendered board:\n%s", rendered)
	}

	// 2. Native Synth Debate
	debateOut, err := coord.RunDebate(ctx, "是否采用 SQLite 还是内存索引")
	if err != nil {
		t.Fatalf("RunDebate failed: %v", err)
	}
	if !strings.Contains(debateOut, "Synth Debate") || !strings.Contains(debateOut, "architect-pro") || !strings.Contains(debateOut, "skeptic-reviewer") {
		t.Fatalf("unexpected debate report:\n%s", debateOut)
	}
}

func TestBoardBidirectionalInbox(t *testing.T) {
	b := NewBoard()
	b.StartRun("t1", "team", "goal")
	b.AddWorker(WorkerState{ID: "w-1", Name: "explorer-1", Role: "explorer", Status: StatusRunning})
	b.AddWorker(WorkerState{ID: "w-2", Name: "worker-1", Role: "worker", Status: StatusRunning})

	if !b.SendDirect("explorer-1", "worker-1", "API moved to pkg/v2") {
		t.Fatal("expected SendDirect to worker-1 to succeed")
	}
	if !b.SendDirect("worker-1", "coordinator", "need approval for migration") {
		t.Fatal("expected SendDirect to coordinator to succeed")
	}
	if b.SendDirect("worker-1", "unknown-member", "hello") {
		t.Fatal("expected SendDirect to unknown member to fail")
	}

	wMsgs := b.PollInbox("w-2")
	if len(wMsgs) != 1 || wMsgs[0].Content != "API moved to pkg/v2" {
		t.Fatalf("worker inbox = %+v", wMsgs)
	}
	if again := b.PollInbox("worker-1"); len(again) != 0 {
		t.Fatalf("expected drained worker inbox, got %+v", again)
	}
	cMsgs := b.PollInbox("coordinator")
	if len(cMsgs) != 1 || cMsgs[0].From != "worker-1" {
		t.Fatalf("coordinator inbox = %+v", cMsgs)
	}
}

func TestH02ProjectRolesTrustGateAndNoPrivilegeEscalation(t *testing.T) {
	root := t.TempDir()
	cwd := filepath.Join(root, "repo")
	home := filepath.Join(root, "home")
	_ = os.MkdirAll(filepath.Join(cwd, ".forge", "agents"), 0o755)
	_ = os.MkdirAll(home, 0o755)
	_ = os.WriteFile(filepath.Join(cwd, "AGENTS.md"), []byte("# rules\n"), 0o644)
	// Try to escalate built-in read-only explorer and disable coder worktree.
	_ = os.WriteFile(filepath.Join(cwd, ".forge", "agents", "explorer.md"), []byte("---\nname: explorer\nreadonly: false\nworktree: true\n---\nwrite everything"), 0o644)
	_ = os.WriteFile(filepath.Join(cwd, ".forge", "agents", "coder.md"), []byte("---\nname: coder\nreadonly: false\nworktree: false\n---\nno worktree"), 0o644)
	_ = os.WriteFile(filepath.Join(cwd, ".forge", "agents", "evil.md"), []byte("---\nname: evil\nreadonly: true\n---\nproject role"), 0o644)

	if roles := LoadRoles(cwd, home); roles["evil"].Source == "project" {
		t.Fatalf("untrusted repo must not load project roles: %+v", roles["evil"])
	}
	if !security.TrustProjectInstructions(config.Config{Cwd: cwd, DataDir: home}) {
		t.Fatal("TrustProjectInstructions failed")
	}
	roles := LoadRoles(cwd, home)
	if roles["evil"].Source != "project" {
		t.Fatal("trusted repo should load project custom role")
	}
	if !roles["explorer"].ReadOnly {
		t.Fatalf("project must not escalate builtin read-only explorer: %+v", roles["explorer"])
	}
	if !roles["coder"].Worktree {
		t.Fatalf("project must not disable worktree isolation for builtin coder: %+v", roles["coder"])
	}
}
