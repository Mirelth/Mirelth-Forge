package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
	"github.com/Mirelth/Mirelth-Forge/internal/team"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

// BriefContract is the machine-readable contract parsed from a markdown brief.
type BriefContract struct {
	Goal               string   `json:"goal"`
	CompletionCriteria []string `json:"completionCriteria,omitempty"`
	RequiredEvidence   []string `json:"requiredEvidence,omitempty"`
	Clues              []string `json:"clues,omitempty"`
	NonGoals           []string `json:"nonGoals,omitempty"`
	VerifyCommands     []string `json:"verifyCommands,omitempty"`
	Raw                string   `json:"raw,omitempty"`
}

func briefSectionKey(line string) string {
	t := strings.ToLower(strings.TrimSpace(strings.TrimLeft(line, "#")))
	t = strings.TrimSpace(t)
	switch {
	case strings.Contains(t, "完成线") || strings.Contains(t, "完成标准") || strings.Contains(t, "验收") || strings.Contains(t, "acceptance") || strings.Contains(t, "criteria") || strings.Contains(t, "definition of done"):
		return "criteria"
	case strings.Contains(t, "证据") || strings.Contains(t, "evidence"):
		return "evidence"
	case strings.Contains(t, "验证") || strings.Contains(t, "verify") || strings.Contains(t, "command"):
		return "verify"
	case strings.Contains(t, "线索") || strings.Contains(t, "已知") || strings.Contains(t, "clue") || strings.Contains(t, "context"):
		return "clues"
	case strings.Contains(t, "非目标") || strings.Contains(t, "约束") || strings.Contains(t, "non-goal") || strings.Contains(t, "constraint") || strings.Contains(t, "out of scope"):
		return "nongoals"
	case strings.Contains(t, "目标") || strings.Contains(t, "goal") || strings.Contains(t, "objective") || strings.Contains(t, "任务"):
		return "goal"
	}
	return ""
}

// ParseBrief extracts the executable brief contract from markdown. Headings in
// Chinese or English are recognized; list items map to their section and fenced
// code/command lines under a verify heading become VerifyCommands.
func ParseBrief(text string) BriefContract {
	b := BriefContract{Raw: text}
	section := ""
	inFence := false
	for _, rawLine := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(rawLine)
		if strings.HasPrefix(line, "```") {
			inFence = !inFence
			continue
		}
		if !inFence && strings.HasPrefix(line, "#") {
			if key := briefSectionKey(line); key != "" {
				section = key
			} else {
				section = ""
			}
			continue
		}
		if line == "" {
			continue
		}
		item := strings.TrimSpace(strings.TrimLeft(line, "-*0123456789.)[] "))
		item = strings.TrimSpace(item)
		if section == "verify" {
			if inFence || strings.HasPrefix(strings.TrimSpace(rawLine), "$") || strings.HasPrefix(line, "- ") || strings.HasPrefix(line, "* ") {
				cmd := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(rawLine), "$"))
				cmd = strings.TrimSpace(strings.TrimLeft(cmd, "-* "))
				if cmd != "" {
					b.VerifyCommands = append(b.VerifyCommands, cmd)
				}
			}
			continue
		}
		if item == "" {
			continue
		}
		switch section {
		case "goal":
			if b.Goal == "" {
				b.Goal = item
			}
		case "criteria":
			if strings.HasPrefix(strings.ToLower(line), "- [ ]") || strings.HasPrefix(strings.ToLower(line), "- [x]") {
				b.CompletionCriteria = append(b.CompletionCriteria, item)
			} else if strings.HasPrefix(line, "-") || strings.HasPrefix(line, "*") || strings.Contains(line, ".") {
				b.CompletionCriteria = append(b.CompletionCriteria, item)
			}
		case "evidence":
			b.RequiredEvidence = append(b.RequiredEvidence, item)
		case "clues":
			b.Clues = append(b.Clues, item)
		case "nongoals":
			b.NonGoals = append(b.NonGoals, item)
		}
	}
	if b.Goal == "" {
		for _, line := range strings.Split(text, "\n") {
			if t := strings.TrimSpace(line); t != "" && !strings.HasPrefix(t, "#") {
				b.Goal = t
				break
			}
		}
	}
	return b
}

// DecisionLogEntry is one structured decision event persisted to decisions.jsonl
// and mirrored into the workspace progress ledger.
type DecisionLogEntry struct {
	At     string `json:"at"`
	Kind   string `json:"kind"`
	Detail string `json:"detail"`
}

// AutonomousHooks are callbacks the runner can invoke for stop conditions and
// decision logging during an autonomous turn.
type AutonomousHooks struct {
	Decision func(kind, detail string)
	Stop     func(reason, detail string)
}

// AutonomousOptions configures the overnight autonomous workflow.
type AutonomousOptions struct {
	WallTime       time.Duration
	VerifyCommands []string
	MaxNoProgress  int
	KeepWorktree   bool
	ApplyDistill   bool
	DistillVerify  func(ctx context.Context, cand DistillCandidate) (bool, bool, string)
	Provider       synth.Provider
	Runner         func(ctx context.Context, cfg config.Config, prompt string, hooks AutonomousHooks) (*TurnOutput, error)
}

// AutonomousResult summarizes one autonomous run and its deliverable package.
type AutonomousResult struct {
	ID             string             `json:"id"`
	Status         string             `json:"status"` // completed | verify-failed | stopped | failed
	StopReason     string             `json:"stopReason,omitempty"`
	StopDetail     string             `json:"stopDetail,omitempty"`
	WorktreePath   string             `json:"worktreePath"`
	Branch         string             `json:"branch"`
	DeliverableDir string             `json:"deliverableDir"`
	DiffPath       string             `json:"diffPath,omitempty"`
	Brief          BriefContract      `json:"brief"`
	ChangedFiles   []string           `json:"changedFiles,omitempty"`
	TestsPassed    bool               `json:"testsPassed"`
	TestOutput     string             `json:"testOutput,omitempty"`
	Decisions      []DecisionLogEntry `json:"decisions,omitempty"`
	CostUSD        float64            `json:"costUsd"`
	TamperedFiles  []string           `json:"tamperedFiles,omitempty"`
}

var autonomousIrreversiblePatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\brm\s+(-[a-z]*r[a-z]*f|-[a-z]*f[a-z]*r|-rf|-fr)\b`),
	regexp.MustCompile(`(?i)\bgit\s+push\b[^\n]*(\s-f\b|--force\b|--force-with-lease\b)`),
	regexp.MustCompile(`(?i)\bgit\s+reset\s+--hard\b`),
	regexp.MustCompile(`(?i)\bDROP\s+(TABLE|DATABASE|SCHEMA)\b`),
	regexp.MustCompile(`(?i)\bkubectl\s+delete\b`),
	regexp.MustCompile(`(?i)\bterraform\s+destroy\b`),
}

func isIrreversibleCommand(text string) (string, bool) {
	for _, re := range autonomousIrreversiblePatterns {
		if re.MatchString(text) {
			return re.FindString(text), true
		}
	}
	return "", false
}

func isProtectedTestFile(rel string) bool {
	base := filepath.Base(rel)
	low := strings.ToLower(base)
	if low == "go.mod" || low == "go.sum" || low == "spec.md" {
		return true
	}
	if strings.HasSuffix(low, "_test.go") || strings.HasPrefix(low, "test_") && strings.HasSuffix(low, ".py") ||
		strings.HasSuffix(low, "_test.py") || strings.Contains(low, ".test.") || strings.Contains(low, ".spec.") {
		return true
	}
	return false
}

func snapshotProtectedTests(root string) map[string]string {
	out := map[string]string{}
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "node_modules" || name == "vendor" || name == ".forge" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, rerr := filepath.Rel(root, path)
		if rerr != nil || !isProtectedTestFile(rel) {
			return nil
		}
		raw, rerr := os.ReadFile(path)
		if rerr != nil {
			return nil
		}
		sum := sha256.Sum256(raw)
		out[filepath.ToSlash(rel)] = hex.EncodeToString(sum[:])
		return nil
	})
	return out
}

func detectTestTampering(root string, before map[string]string) []string {
	after := snapshotProtectedTests(root)
	var changed []string
	for path, sum := range before {
		if newSum, ok := after[path]; !ok || newSum != sum {
			changed = append(changed, path)
		}
	}
	return changed
}

func autonomousIsMutatingTool(name string) bool {
	switch name {
	case "write_file", "edit_file", "multi_edit", "apply_patch", "bash", "run_code",
		"lsp_rename", "lsp_code_action", "create_file", "delete_file", "move_file":
		return true
	}
	return false
}

func autonomousDefaultRunner(hooks AutonomousHooks) func(context.Context, config.Config, string, AutonomousHooks) (*TurnOutput, error) {
	return nil
}

func buildAutonomousPrompt(brief BriefContract, briefText string) string {
	var sb strings.Builder
	if strings.TrimSpace(brief.Goal) != "" {
		sb.WriteString("Goal: " + strings.TrimSpace(brief.Goal) + "\n")
	}
	if len(brief.CompletionCriteria) > 0 {
		sb.WriteString("\nCompletion criteria:\n")
		for _, c := range brief.CompletionCriteria {
			sb.WriteString("- " + c + "\n")
		}
	}
	if len(brief.RequiredEvidence) > 0 {
		sb.WriteString("\nRequired evidence:\n")
		for _, e := range brief.RequiredEvidence {
			sb.WriteString("- " + e + "\n")
		}
	}
	if len(brief.Clues) > 0 {
		sb.WriteString("\nKnown clues:\n")
		for _, c := range brief.Clues {
			sb.WriteString("- " + c + "\n")
		}
	}
	if len(brief.NonGoals) > 0 {
		sb.WriteString("\nNon-goals / hard constraints:\n")
		for _, n := range brief.NonGoals {
			sb.WriteString("- " + n + "\n")
		}
	}
	if len(brief.VerifyCommands) > 0 {
		sb.WriteString("\nVerification commands:\n")
		for _, v := range brief.VerifyCommands {
			sb.WriteString("- `" + v + "`\n")
		}
	}
	out := strings.TrimSpace(sb.String())
	if out == "" {
		return strings.TrimSpace(briefText)
	}
	return out
}

func runAutonomousDefaultRunner(ctx context.Context, cfg config.Config, prompt string, hooks AutonomousHooks, injected synth.Provider, noProgressLimit int) (*TurnOutput, error) {
	cfg.Interactive = false
	eng, err := NewEngine(ctx, cfg, EngineOptions{
		Confirm: func(req tools.ApprovalPrompt) tools.ApprovalChoice {
			// Independent irreversible-operation stop layer: NEVER auto-approve
			// even in --autonomous unattended mode.
			if req.Rule != nil && strings.HasPrefix(req.Rule.Label, "irreversible:") {
				if hooks.Stop != nil {
					hooks.Stop("irreversible-operation", fmt.Sprintf("%s: %s", req.ToolName, req.Rule.Label))
				}
				return tools.ChoiceNo
			}
			args := map[string]any{}
			if req.ToolName == "bash" && req.Detail != "" {
				args["command"] = req.Detail
			}
			if irrev, reason := security.IrreversibleAction(req.ToolName, args); irrev {
				if hooks.Stop != nil {
					hooks.Stop("irreversible-operation", fmt.Sprintf("%s: %s", req.ToolName, reason))
				}
				return tools.ChoiceNo
			}
			if hit, ok := isIrreversibleCommand(req.Detail); ok {
				if hooks.Stop != nil {
					hooks.Stop("irreversible-operation", fmt.Sprintf("%s: %s", req.ToolName, hit))
				}
				return tools.ChoiceNo
			}
			return tools.ChoiceYes
		},
	})
	if err != nil {
		return nil, err
	}
	defer eng.Close()
	if injected != nil {
		eng.Provider = injected
		if err := eng.RebuildAgent(); err != nil {
			return nil, err
		}
	}
	var mu sync.Mutex
	noProgress := 0
	roundMutated := false
	wasMutating := map[string]bool{}
	eng.SetOnRoundEnd(func(round int, hadToolCalls bool) {
		if !hadToolCalls {
			return
		}
		mu.Lock()
		if roundMutated {
			noProgress = 0
		} else {
			noProgress++
		}
		roundMutated = false
		count := noProgress
		mu.Unlock()
		if noProgressLimit > 0 && count >= noProgressLimit && hooks.Stop != nil {
			hooks.Stop("no-progress", fmt.Sprintf("连续 %d 轮无工作区进展", count))
		}
	})
	defer eng.SetOnRoundEnd(nil)
	eng.SetOnToolEvent(func(ev ToolEvent) {
		switch ev.Phase {
		case "call":
			mu.Lock()
			wasMutating[ev.ToolCallID] = autonomousIsMutatingTool(ev.Name)
			mu.Unlock()
			detail := ev.Detail
			if raw, err := json.Marshal(ev.RawInput); err == nil && len(ev.RawInput) > 0 {
				detail = string(raw)
			}
			if irrev, reason := security.IrreversibleAction(ev.Name, ev.RawInput); irrev {
				if hooks.Stop != nil {
					hooks.Stop("irreversible-operation", fmt.Sprintf("%s: %s", ev.Name, reason))
				}
				return
			}
			if detail != "" {
				if hit, ok := isIrreversibleCommand(detail); ok {
					if hooks.Stop != nil {
						hooks.Stop("irreversible-operation", fmt.Sprintf("%s: %s", ev.Name, hit))
					}
					return
				}
			}
			if hooks.Decision != nil {
				hooks.Decision("tool_call", ev.Name+" "+truncateForLog(detail, 240))
			}
		case "result":
			mu.Lock()
			mutating := wasMutating[ev.ToolCallID]
			delete(wasMutating, ev.ToolCallID)
			if mutating && !ev.IsError {
				roundMutated = true
				noProgress = 0
			}
			mu.Unlock()
			if hooks.Decision != nil {
				status := "ok"
				if ev.IsError {
					status = "error"
				}
				hooks.Decision("tool_result", fmt.Sprintf("%s %s", ev.Name, status))
			}
		}
	})
	defer eng.SetOnToolEvent(nil)
	return eng.RunTurn(ctx, prompt, nil, nil, nil, nil)
}

func truncateForLog(s string, n int) string {
	s = strings.ReplaceAll(strings.TrimSpace(s), "\n", " ")
	if n > 0 && len(s) > n {
		return s[:n] + "…"
	}
	return s
}

func appendDecision(path string, entries *[]DecisionLogEntry, kind, detail string) {
	entry := DecisionLogEntry{At: time.Now().UTC().Format(time.RFC3339Nano), Kind: kind, Detail: detail}
	*entries = append(*entries, entry)
	line, err := json.Marshal(entry)
	if err != nil || path == "" {
		return
	}
	_ = os.MkdirAll(filepath.Dir(path), 0o700)
	if kind == "tool_call" {
		fmt.Fprintf(os.Stderr, "[autonomous] tool %s\n", truncateForLog(detail, 120))
	} else if kind == "stop" {
		fmt.Fprintf(os.Stderr, "[autonomous] STOP %s\n", truncateForLog(detail, 160))
	}
	f, ferr := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if ferr != nil {
		return
	}
	_, _ = f.Write(append(line, '\n'))
	_ = f.Close()
}

func resolveAutonomousVerifyCommands(brief BriefContract, opts AutonomousOptions) []string {
	if len(opts.VerifyCommands) > 0 {
		return append([]string(nil), opts.VerifyCommands...)
	}
	if len(brief.VerifyCommands) > 0 {
		return append([]string(nil), brief.VerifyCommands...)
	}
	return nil
}

// RunAutonomous implements the five-switch overnight workflow: isolated
// worktree, unattended approval with irreversible-operation stop, countable
// brief completion line, structured decision log, and hard stops (wall clock,
// USD budget via engine fuse, 3 consecutive no-progress, test tampering) plus
// a next-day deliverable package containing summary, diff, tests and decisions.
func RunAutonomous(ctx context.Context, cfg config.Config, briefPath, prompt string, opts AutonomousOptions) (*AutonomousResult, error) {
	briefText := ""
	if strings.TrimSpace(briefPath) != "" {
		raw, err := os.ReadFile(briefPath)
		if err != nil {
			return nil, fmt.Errorf("读取 brief 失败：%w", err)
		}
		briefText = string(raw)
	}
	if strings.TrimSpace(briefText) == "" {
		briefText = prompt
	}
	if strings.TrimSpace(briefText) == "" {
		return nil, fmt.Errorf("--autonomous 需要 --brief <文件> 或 inline prompt")
	}
	brief := ParseBrief(briefText)
	if strings.TrimSpace(prompt) == "" {
		prompt = buildAutonomousPrompt(brief, briefText)
	}
	if strings.TrimSpace(prompt) == "" {
		prompt = "Complete the brief."
		fmt.Fprintln(os.Stderr, "[autonomous][warn] Brief 缺少 ## Goal / ## Completion criteria / ## Verify 段落，建议按模板补充后获得更可靠的验收线。")
	}
	if !team.IsGitRepo(cfg.Cwd) {
		return nil, fmt.Errorf("--autonomous 需要 git 仓库工作区（用于隔离 worktree）：%s", cfg.Cwd)
	}
	runID := fmt.Sprintf("auto-%d-%d", os.Getpid(), time.Now().UnixNano()%1_000_000)
	wt, err := team.CreateWorktreeWithOptions(cfg.Cwd, cfg.DataDir, runID, team.WorktreeOptions{
		BaseDir: filepath.Join(cfg.DataDir, "worktrees", "autonomous"),
		Branch:  "forge/" + runID,
	})
	if err != nil {
		return nil, err
	}
	if wt == nil {
		return nil, fmt.Errorf("无法创建隔离 worktree（git 仓库尚无提交；请先执行 git commit）")
	}
	fmt.Fprintf(os.Stderr, "[autonomous] start id=%s branch=%s goal=%s\n", runID, wt.Branch, truncateForLog(brief.Goal, 120))
	if !opts.KeepWorktree {
		// Worktree is intentionally retained for next-day review/diff; only
		// callers can opt into cleanup via KeepWorktree=false? Keep default
		// preserved below by not cleaning up on success.
	}
	runDir := filepath.Join(cfg.DataDir, "autonomous", runID)
	decPath := filepath.Join(runDir, "decisions.jsonl")
	_ = os.MkdirAll(runDir, 0o700)
	var decisions []DecisionLogEntry
	appendDecision(decPath, &decisions, "run_start", fmt.Sprintf("id=%s branch=%s goal=%s", runID, wt.Branch, brief.Goal))

	wall := opts.WallTime
	if wall <= 0 {
		wall = 8 * time.Hour
	}
	runCtx, cancel := context.WithTimeout(ctx, wall)
	defer cancel()
	var stopMu sync.Mutex
	stopReason, stopDetail := "", ""
	stop := func(reason, detail string) {
		stopMu.Lock()
		if stopReason == "" {
			stopReason, stopDetail = reason, detail
			appendDecision(decPath, &decisions, "stop", reason+": "+detail)
		}
		stopMu.Unlock()
		cancel()
	}
	hooks := AutonomousHooks{
		Decision: func(kind, detail string) { appendDecision(decPath, &decisions, kind, detail) },
		Stop:     stop,
	}

	// Tamper baseline before the agent starts.
	beforeTests := snapshotProtectedTests(wt.Path)

	// Headless unattended approval: irreversible commands are caught by the
	// event hook and wall/currency/no-progress limits cancel the context.
	candCfg := cfg
	candCfg.Cwd = wt.Path
	candCfg.DataDir = filepath.Join(runDir, "data")
	candCfg.Approval = config.ApprovalNever
	candCfg.Interactive = false
	_ = os.MkdirAll(candCfg.DataDir, 0o700)

	noProgressLimit := opts.MaxNoProgress
	if noProgressLimit <= 0 {
		noProgressLimit = 3
	}
	var out *TurnOutput
	var runErr error
	if opts.Runner != nil {
		out, runErr = opts.Runner(runCtx, candCfg, prompt, hooks)
	} else {
		out, runErr = runAutonomousDefaultRunner(runCtx, candCfg, prompt, hooks, opts.Provider, noProgressLimit)
	}

	// Post-run tamper detection: changing/deleting existing protected tests or
	// module metadata is an immediate stop condition.
	tampered := detectTestTampering(wt.Path, beforeTests)
	if len(tampered) > 0 {
		stop("test-tampering", "受保护测试/配置被修改："+strings.Join(tampered, ", "))
	}
	stopMu.Lock()
	if stopReason == "" && runCtx.Err() == context.DeadlineExceeded {
		stopReason, stopDetail = "wall-clock", fmt.Sprintf("超过墙钟上限 %s", wall)
	}
	if stopReason == "" && runErr != nil {
		if strings.Contains(strings.ToLower(runErr.Error()), "成本预算") {
			stopReason, stopDetail = "budget-exceeded", runErr.Error()
		}
	}
	finalStopReason, finalStopDetail := stopReason, stopDetail
	stopMu.Unlock()

	changedFiles, diff := wt.CaptureChanges()
	if strings.TrimSpace(finalStopReason) == "" && runErr != nil {
		// Non-fuse runtime failure is reported as failed, not a safety stop.
	}

	// Deterministic completion-line verification.
	verifyCmds := resolveAutonomousVerifyCommands(brief, opts)
	if len(verifyCmds) == 0 {
		verifyCmds = defaultBestOfNVerifyCommands(wt.Path)
	}
	ver := bestOfNVerification{passed: true}
	if finalStopReason == "" && runErr == nil {
		fmt.Fprintf(os.Stderr, "[autonomous] verifying (%d cmds)...\n", len(verifyCmds))
		ver = runBestOfNVerification(runCtx, wt.Path, verifyCmds, 10*time.Minute)
		fmt.Fprintf(os.Stderr, "[autonomous] verify passed=%v\n", ver.passed)
	} else {
		ver.passed = false
		if finalStopReason != "" {
			ver.output = "stopped: " + finalStopReason + " " + finalStopDetail
		} else if runErr != nil {
			ver.output = "run error: " + runErr.Error()
		}
	}
	appendDecision(decPath, &decisions, "verify", fmt.Sprintf("passed=%v output=%s", ver.passed, truncateForLog(ver.output, 200)))

	// Failed-trajectory distillation gate: best-effort, reads this run's
	// traces from candCfg.DataDir (falling back to cfg.DataDir when the run
	// itself produced no traces/feedback) and keys any promoted memory to
	// primary cwd.
	distillDataDir := candCfg.DataDir
	if len(collectDistillCandidates(distillDataDir, "")) == 0 && len(collectDistillCandidates(cfg.DataDir, "")) > 0 {
		distillDataDir = cfg.DataDir
	}
	distillCtx, distillCancel := context.WithTimeout(context.Background(), 60*time.Second)
	distillReport, distillErr := DistillFailedTrajectories(distillCtx, distillDataDir, cfg.Cwd, DistillGateOptions{
		DryRun: !opts.ApplyDistill,
		Verify: opts.DistillVerify,
	})
	distillCancel()
	if distillErr != nil {
		appendDecision(decPath, &decisions, "distill_failed", truncateForLog(distillErr.Error(), 200))
	} else if distillReport != nil {
		appendDecision(decPath, &decisions, "distill", fmt.Sprintf("candidates=%d promoted=%d rejected=%d downweighted=%d",
			len(distillReport.Candidates), len(distillReport.Promoted), len(distillReport.Rejected), len(distillReport.Downweighted)))
	}

	status := "completed"
	if finalStopReason != "" {
		status = "stopped"
	} else if runErr != nil {
		status = "failed"
	} else if !ver.passed {
		status = "verify-failed"
	} else if len(brief.CompletionCriteria) > 0 && len(changedFiles) == 0 && len(verifyCmds) == 0 {
		status = "verify-failed"
	}

	// Deliverable package.
	deliverable := filepath.Join(runDir, "deliverable")
	_ = os.MkdirAll(deliverable, 0o700)
	diffPath := filepath.Join(deliverable, "diff.patch")
	if strings.TrimSpace(diff) != "" {
		_ = os.WriteFile(diffPath, []byte(diff), 0o600)
	}
	_ = os.WriteFile(filepath.Join(deliverable, "tests.txt"), []byte(ver.output+"\n"), 0o600)
	_ = os.WriteFile(filepath.Join(deliverable, "brief.md"), []byte(briefText), 0o600)
	if raw, rerr := os.ReadFile(decPath); rerr == nil {
		_ = os.WriteFile(filepath.Join(deliverable, "decisions.jsonl"), raw, 0o600)
	}
	// Copy changed image/screenshot artifacts as evidence when present.
	evidenceDir := filepath.Join(deliverable, "evidence")
	evidence := []string{}
	for _, rel := range changedFiles {
		low := strings.ToLower(rel)
		switch filepath.Ext(low) {
		case ".png", ".jpg", ".jpeg", ".webp", ".gif":
			src := filepath.Join(wt.Path, filepath.FromSlash(rel))
			if raw, rerr := os.ReadFile(src); rerr == nil {
				_ = os.MkdirAll(evidenceDir, 0o700)
				dst := filepath.Join(evidenceDir, filepath.Base(rel))
				_ = os.WriteFile(dst, raw, 0o600)
				evidence = append(evidence, filepath.ToSlash(filepath.Join("evidence", filepath.Base(rel))))
			}
		}
	}
	costUSD := 0.0
	if out != nil {
		costUSD = out.CostUSD
	}
	answer := ""
	if out != nil {
		answer = out.Answer
	}
	summary := fmt.Sprintf("# Autonomous delivery package\n\n- Run ID: `%s`\n- Status: **%s**\n- Stop reason: %s %s\n- Branch: `%s`\n- Worktree: `%s`\n- Tests passed: %v\n- Cost USD: %.4f\n\n## Goal\n%s\n\n## Completion criteria\n",
		runID, status, finalStopReason, finalStopDetail, wt.Branch, wt.Path, ver.passed, costUSD, brief.Goal)
	for _, c := range brief.CompletionCriteria {
		summary += "- " + c + "\n"
	}
	summary += "\n## Changed files\n"
	for _, f := range changedFiles {
		summary += "- `" + f + "`\n"
	}
	if len(tampered) > 0 {
		summary += "\n## Test tampering detected\n- " + strings.Join(tampered, "\n- ") + "\n"
	}
	if len(evidence) > 0 {
		summary += "\n## Screenshot/evidence files\n- " + strings.Join(evidence, "\n- ") + "\n"
	}
	summary += "\n## Tests\n```\n" + ver.output + "\n```\n"
	if answer != "" {
		summary += "\n## Agent answer\n" + answer + "\n"
	}
	summaryPath := filepath.Join(deliverable, "summary.md")
	_ = os.WriteFile(summaryPath, []byte(summary), 0o600)

	// Decision log into MissionRecord and Progress Ledger.
	briefJSON, _ := json.Marshal(brief)
	missionStatus := team.MissionReviewed
	if status != "completed" {
		missionStatus = team.MissionFailed
	} else if !ver.passed {
		missionStatus = team.MissionReviewFailed
	}
	var missionBrief *team.MissionBrief
	if parsedBrief, perr := team.ParseMissionBrief(briefText); perr == nil {
		missionBrief = parsedBrief
	} else {
		missionBrief = &team.MissionBrief{
			Goal:               brief.Goal,
			CompletionCriteria: append([]string(nil), brief.CompletionCriteria...),
			RequiredEvidence:   append([]string(nil), brief.RequiredEvidence...),
			KnownClues:         append([]string(nil), brief.Clues...),
			NonGoals:           append([]string(nil), brief.NonGoals...),
		}
	}
	rec := &team.MissionRecord{
		ID:           runID,
		Worker:       "autonomous",
		Role:         "coder",
		Goal:         brief.Goal,
		Task:         string(briefJSON),
		Brief:        missionBrief,
		Branch:       wt.Branch,
		WorktreePath: wt.Path,
		Status:       missionStatus,
		CostUSD:      costUSD,
		TestOutput:   truncateForLog(ver.output, 4000),
		ChangedFiles: changedFiles,
		Error:        strings.TrimSpace(finalStopReason + " " + finalStopDetail),
	}
	_ = team.NewMissionStore(cfg.DataDir).Save(rec)
	_, _ = team.GarbageCollectWorktrees(cfg.DataDir, 7*24*time.Hour)
	checklist := make([]session.ProgressChecklistItem, 0, len(brief.CompletionCriteria))
	criterionState := session.ProgressStateTodo
	if ver.passed && status == "completed" {
		criterionState = session.ProgressStateDone
	}
	for i, c := range brief.CompletionCriteria {
		checklist = append(checklist, session.ProgressChecklistItem{State: criterionState, ID: fmt.Sprintf("c%d", i+1), Text: c})
	}
	goal := brief.Goal
	_, _ = session.UpdateProgress(cfg.DataDir, cfg.Cwd, session.ProgressPatch{
		ActiveGoal:  &goal,
		Checklist:   checklist,
		AddFindings: []string{fmt.Sprintf("autonomous %s status=%s testsPassed=%v cost=$%.4f", runID, status, ver.passed, costUSD)},
		Trail:       fmt.Sprintf("autonomous run %s: %s %s", runID, status, finalStopReason),
	}, session.ProgressOptions{})

	res := &AutonomousResult{
		ID:             runID,
		Status:         status,
		StopReason:     finalStopReason,
		StopDetail:     finalStopDetail,
		WorktreePath:   wt.Path,
		Branch:         wt.Branch,
		DeliverableDir: deliverable,
		DiffPath:       diffPath,
		Brief:          brief,
		ChangedFiles:   changedFiles,
		TestsPassed:    ver.passed,
		TestOutput:     ver.output,
		Decisions:      decisions,
		CostUSD:        costUSD,
		TamperedFiles:  tampered,
	}
	_ = summaryPath
	if status == "completed" {
		return res, nil
	}
	if finalStopReason != "" {
		return res, fmt.Errorf("autonomous stopped: %s (%s)", finalStopReason, finalStopDetail)
	}
	if runErr != nil {
		return res, runErr
	}
	return res, fmt.Errorf("autonomous verification failed")
}

// RunAutonomousCLI is the CLI entry point for `forge run --autonomous --brief`.
func RunAutonomousCLI(ctx context.Context, cfg config.Config, briefPath, prompt string, wallSec int) int {
	opts := AutonomousOptions{}
	if wallSec > 0 {
		opts.WallTime = time.Duration(wallSec) * time.Second
	}
	res, err := RunAutonomous(ctx, cfg, briefPath, prompt, opts)
	if res != nil {
		fmt.Printf("deliverable: %s\n", res.DeliverableDir)
		fmt.Printf("status: %s testsPassed=%v changedFiles=%d branch=%s\n", res.Status, res.TestsPassed, len(res.ChangedFiles), res.Branch)
		if res.StopReason != "" {
			fmt.Printf("stop: %s %s\n", res.StopReason, res.StopDetail)
		}
		if res.DiffPath != "" {
			fmt.Printf("diff: %s\n", res.DiffPath)
		}
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "[autonomous] %v\n", err)
		return 1
	}
	return 0
}

var _ = autonomousDefaultRunner
