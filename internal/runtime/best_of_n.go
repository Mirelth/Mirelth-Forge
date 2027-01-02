package runtime

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/team"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

// BestOfNCandidate is one isolated worktree attempt.
type BestOfNCandidate struct {
	Index        int      `json:"index"`
	Path         string   `json:"path"`
	Branch       string   `json:"branch"`
	Passed       bool     `json:"passed"`
	Answer       string   `json:"answer,omitempty"`
	VerifyOut    string   `json:"verifyOutput,omitempty"`
	Error        string   `json:"error,omitempty"`
	ChangedFiles []string `json:"changedFiles,omitempty"`
	DiffLines    int      `json:"diffLines"`
	CostUSD      float64  `json:"costUsd"`
}

// BestOfNOptions configures the candidate fan-out and deterministic verifier.
type BestOfNOptions struct {
	Count          int
	VerifyCommands []string
	VerifyTimeout  time.Duration
	KeepWorktrees  bool
	// Runner executes one candidate turn inside a fresh isolated worktree.
	// Nil uses the standard headless engine runner.
	Runner func(ctx context.Context, cfg config.Config, prompt string, images []string) (*TurnOutput, error)
	// Reranker optionally overrides the clean-context minimal-change ranking of
	// multiple passing candidates. It returns an index into candidates.
	Reranker func(ctx context.Context, cfg config.Config, candidates []BestOfNCandidate) (int, error)
}

// BestOfNResult reports all candidates and the selected/merged winner.
type BestOfNResult struct {
	RunID      string             `json:"runId"`
	Candidates []BestOfNCandidate `json:"candidates"`
	Selected   int                `json:"selected"`
	Applied    bool               `json:"applied"`
	Files      []string           `json:"files,omitempty"`
}

type bestOfNVerification struct {
	passed  bool
	output  string
	errText string
}

func bestOfNVerifyCommand(cmd string) (string, []string) {
	if runtime.GOOS == "windows" {
		return "cmd", []string{"/C", cmd}
	}
	return "/bin/sh", []string{"-c", cmd}
}

func defaultBestOfNVerifyCommands(cwd string) []string {
	if _, err := os.Stat(filepath.Join(cwd, "go.mod")); err == nil {
		return []string{"go test ./..."}
	}
	if _, err := os.Stat(filepath.Join(cwd, "Cargo.toml")); err == nil {
		return []string{"cargo test"}
	}
	if _, err := os.Stat(filepath.Join(cwd, "pyproject.toml")); err == nil {
		return []string{"pytest"}
	}
	if _, err := os.Stat(filepath.Join(cwd, "pytest.ini")); err == nil {
		return []string{"pytest"}
	}
	if _, err := os.Stat(filepath.Join(cwd, "tests")); err == nil {
		if _, perr := os.Stat(filepath.Join(cwd, "setup.py")); perr == nil {
			return []string{"python3 -m unittest discover -s tests"}
		}
	}
	if raw, err := os.ReadFile(filepath.Join(cwd, "package.json")); err == nil {
		if strings.Contains(string(raw), `"test"`) {
			return []string{"npm test"}
		}
	}
	return nil
}

func runBestOfNVerification(ctx context.Context, cwd string, commands []string, timeout time.Duration) bestOfNVerification {
	if len(commands) == 0 {
		return bestOfNVerification{passed: true}
	}
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	var sb strings.Builder
	for _, cmdline := range commands {
		cmdline = strings.TrimSpace(cmdline)
		if cmdline == "" {
			continue
		}
		runCtx, cancel := context.WithTimeout(ctx, timeout)
		exe, args := bestOfNVerifyCommand(cmdline)
		cmd := exec.CommandContext(runCtx, exe, args...)
		cmd.Dir = cwd
		out, err := cmd.CombinedOutput()
		cancel()
		chunk := strings.TrimSpace(string(out))
		if len(chunk) > 4000 {
			chunk = chunk[:4000] + "…"
		}
		if chunk != "" {
			sb.WriteString("$ " + cmdline + "\n" + chunk + "\n")
		}
		if err != nil {
			msg := err.Error()
			if runCtx.Err() == context.DeadlineExceeded {
				msg = fmt.Sprintf("timed out after %s", timeout)
			}
			return bestOfNVerification{passed: false, output: strings.TrimSpace(sb.String()), errText: msg}
		}
	}
	return bestOfNVerification{passed: true, output: strings.TrimSpace(sb.String())}
}

func bestOfNDiffLines(diff string) int {
	lines := 0
	for _, line := range strings.Split(diff, "\n") {
		if strings.HasPrefix(line, "+++") || strings.HasPrefix(line, "---") || strings.HasPrefix(line, "@@") {
			continue
		}
		if strings.HasPrefix(line, "+") || strings.HasPrefix(line, "-") {
			lines++
		}
	}
	return lines
}

// rankBestOfNCandidates implements the clean-context deterministic verifier
// rerank: among passing candidates prefer minimal change (fewest changed diff
// lines, then fewest files), zero extra side effects, then lower cost. Ties
// keep the lower candidate index for determinism.
func rankBestOfNCandidates(candidates []BestOfNCandidate) int {
	return rankBestOfNCandidatesWithVerify(candidates, true)
}

func rankBestOfNCandidatesWithVerify(candidates []BestOfNCandidate, hadVerify bool) int {
	passed := make([]int, 0, len(candidates))
	for i, c := range candidates {
		if c.Passed {
			passed = append(passed, i)
		}
	}
	if len(passed) == 0 {
		return -1
	}
	sort.SliceStable(passed, func(a, b int) bool {
		ca, cb := candidates[passed[a]], candidates[passed[b]]
		// When no automated verification command was available, prefer
		// candidates that actually made edits over 0-diff no-ops.
		if !hadVerify && (ca.DiffLines > 0) != (cb.DiffLines > 0) {
			return ca.DiffLines > cb.DiffLines
		}
		if ca.DiffLines != cb.DiffLines {
			return ca.DiffLines < cb.DiffLines
		}
		if len(ca.ChangedFiles) != len(cb.ChangedFiles) {
			return len(ca.ChangedFiles) < len(cb.ChangedFiles)
		}
		if ca.CostUSD != cb.CostUSD {
			return ca.CostUSD < cb.CostUSD
		}
		return ca.Index < cb.Index
	})
	return passed[0]
}

// cleanVerifierBestOfNReranker asks a clean-context verifier model to pick the
// best passing candidate (minimal change, zero unintended side effects),
// falling back deterministically to rankBestOfNCandidates on non-LLM providers
// or invalid responses.
func cleanVerifierBestOfNReranker(ctx context.Context, cfg config.Config, candidates []BestOfNCandidate) (int, error) {
	if cfg.Provider == "" || cfg.Provider == "demo" || cfg.Provider == "mock" {
		return rankBestOfNCandidates(candidates), nil
	}
	prov, err := config.BuildProvider(cfg)
	if err != nil || prov == nil {
		return rankBestOfNCandidates(candidates), nil
	}
	var sb strings.Builder
	sb.WriteString("You are a clean-context verifier ranking passing candidate patches. Pick the single best candidate preferring minimal surgical change, correctness, and zero unintended side effects. Respond with ONLY the integer candidate index.\n\n")
	for _, c := range candidates {
		if !c.Passed {
			continue
		}
		fmt.Fprintf(&sb, "Candidate %d: files=%v diff_lines=%d cost_usd=%.4f\n", c.Index, c.ChangedFiles, c.DiffLines, c.CostUSD)
		if strings.TrimSpace(c.Answer) != "" {
			ans := c.Answer
			if len(ans) > 600 {
				ans = ans[:600]
			}
			sb.WriteString("Summary: " + ans + "\n")
		}
	}
	rCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	resp, cerr := prov.Complete(rCtx, &synth.CompletionRequest{
		Model: cfg.Model,
		Messages: []synth.ChatMessage{
			{Role: "system", Content: "Output only the winning candidate index number."},
			{Role: "user", Content: sb.String()},
		},
	})
	if cerr != nil || resp == nil {
		return rankBestOfNCandidates(candidates), nil
	}
	var picked int
	if _, serr := fmt.Sscanf(strings.TrimSpace(resp.Content), "%d", &picked); serr != nil {
		return rankBestOfNCandidates(candidates), nil
	}
	if picked < 0 || picked >= len(candidates) || !candidates[picked].Passed {
		return rankBestOfNCandidates(candidates), nil
	}
	return picked, nil
}

func defaultBestOfNRunner(ctx context.Context, cfg config.Config, prompt string, images []string) (*TurnOutput, error) {
	cfg.Interactive = false
	eng, err := NewEngine(ctx, cfg, EngineOptions{
		Confirm: func(req tools.ApprovalPrompt) tools.ApprovalChoice {
			// Best-of-N candidates run inside isolated throwaway git worktrees:
			// allow routine edits/commands unless explicitly flagged irreversible.
			if req.RiskLevel == "irreversible" {
				fmt.Fprintf(os.Stderr, "[best-of-n][stop] 拒绝不可逆操作：%s %s\n", req.ToolName, req.Detail)
				return tools.ChoiceNo
			}
			return tools.ChoiceYes
		},
	})
	if err != nil {
		return nil, err
	}
	defer eng.Close()
	return eng.RunTurn(ctx, prompt, images, nil, nil, nil)
}

// RunBestOfNOptions launches count isolated worktree candidates in parallel,
// filters them with deterministic verification commands, reranks multiple
// survivors by minimal change and applies the selected candidate's diff back to
// the primary working tree (without committing).
func RunBestOfNOptions(ctx context.Context, cfg config.Config, prompt string, images []string, opts BestOfNOptions) (*BestOfNResult, error) {
	count := opts.Count
	if count < 2 {
		return nil, fmt.Errorf("best-of-n 需要 N >= 2（当前 %d）", count)
	}
	if count > 8 {
		return nil, fmt.Errorf("best-of-n 最多支持 8 个候选（当前 %d）", count)
	}
	if !team.IsGitRepo(cfg.Cwd) {
		return nil, fmt.Errorf("best-of-n 需要 git 仓库工作区：%s", cfg.Cwd)
	}
	repoRoot, err := team.RepoRoot(cfg.Cwd)
	if err != nil {
		return nil, err
	}
	runID := fmt.Sprintf("bon-%d-%d", os.Getpid(), time.Now().UnixNano()%1_000_000)
	base := filepath.Join(cfg.DataDir, "worktrees", "best-of-n")
	if strings.TrimSpace(cfg.DataDir) == "" {
		base = filepath.Join(os.TempDir(), "forge-best-of-n")
	}
	runBase := filepath.Join(base, runID)

	handles := make([]*team.WorktreeHandle, count)
	candidates := make([]BestOfNCandidate, count)
	var setupErr error
	for i := 0; i < count; i++ {
		id := fmt.Sprintf("cand-%d", i)
		wt, werr := team.CreateWorktreeWithOptions(cfg.Cwd, cfg.DataDir, id, team.WorktreeOptions{
			BaseDir: runBase,
			Branch:  fmt.Sprintf("forge/%s-%s", runID, id),
		})
		if werr != nil || wt == nil {
			if werr == nil {
				werr = fmt.Errorf("无法创建隔离 worktree（当前目录不是 git 仓库或尚无提交）")
			}
			setupErr = fmt.Errorf("创建候选 worktree %d 失败：%w", i, werr)
			break
		}
		handles[i] = wt
		candidates[i] = BestOfNCandidate{Index: i, Path: wt.Path, Branch: wt.Branch}
	}
	cleanup := func() {
		if opts.KeepWorktrees {
			return
		}
		for _, h := range handles {
			if h != nil {
				_ = h.CleanupWorktree(true)
			}
		}
	}
	if setupErr != nil {
		cleanup()
		return nil, setupErr
	}
	defer cleanup()

	runner := opts.Runner
	if runner == nil {
		runner = defaultBestOfNRunner
	}
	verifyCmds := append([]string(nil), opts.VerifyCommands...)
	explicitVerify := len(verifyCmds) > 0
	verifyTimeout := opts.VerifyTimeout

	var wg sync.WaitGroup
	for i := 0; i < count; i++ {
		i := i
		wg.Add(1)
		go func() {
			defer wg.Done()
			wt := handles[i]
			candCfg := cfg
			candCfg.Cwd = wt.Path
			candCfg.DataDir = filepath.Join(runBase, fmt.Sprintf("data-%d", i))
			candCfg.Interactive = false
			_ = os.MkdirAll(candCfg.DataDir, 0o700)

			out, runErr := runner(ctx, candCfg, prompt, images)
			if out != nil {
				candidates[i].Answer = out.Answer
				candidates[i].CostUSD = out.CostUSD
			}
			if runErr != nil {
				candidates[i].Error = runErr.Error()
			}
			changes, diff := wt.CaptureChanges()
			candidates[i].ChangedFiles = changes
			candidates[i].DiffLines = bestOfNDiffLines(diff)
			candsVerify := verifyCmds
			if !explicitVerify {
				candsVerify = defaultBestOfNVerifyCommands(wt.Path)
			}
			ver := bestOfNVerification{passed: true}
			if runErr == nil {
				fmt.Fprintf(os.Stderr, "[best-of-n] candidate #%d/%d verifying...\n", i+1, count)
				ver = runBestOfNVerification(ctx, wt.Path, candsVerify, verifyTimeout)
			}
			candidates[i].VerifyOut = ver.output
			if ver.errText != "" {
				if candidates[i].Error == "" {
					candidates[i].Error = "verify: " + ver.errText
				} else {
					candidates[i].Error += "; verify: " + ver.errText
				}
			}
			candidates[i].Passed = runErr == nil && ver.passed
			fmt.Fprintf(os.Stderr, "[best-of-n] candidate #%d/%d done passed=%v diff=%d lines\n",
				i+1, count, candidates[i].Passed, candidates[i].DiffLines)
		}()
	}
	wg.Wait()

	result := &BestOfNResult{RunID: runID, Candidates: candidates, Selected: -1}
	passedCount := 0
	for _, c := range candidates {
		if c.Passed {
			passedCount++
		}
	}
	if passedCount == 0 {
		return result, fmt.Errorf("best-of-n：%d 个候选均未通过确定性验证", count)
	}
	hadAnyVerify := explicitVerify
	if !hadAnyVerify {
		for _, c := range candidates {
			if strings.TrimSpace(c.VerifyOut) != "" {
				hadAnyVerify = true
				break
			}
		}
	}
	selected := -1
	reranker := opts.Reranker
	if reranker == nil && passedCount > 1 && hadAnyVerify {
		reranker = cleanVerifierBestOfNReranker
	}
	if reranker != nil && passedCount > 1 {
		selected, err = reranker(ctx, cfg, candidates)
		if err != nil {
			return result, fmt.Errorf("best-of-n 重排失败：%w", err)
		}
		if selected < 0 || selected >= len(candidates) || !candidates[selected].Passed {
			return result, fmt.Errorf("best-of-n 重排返回无效候选 %d", selected)
		}
	} else {
		selected = rankBestOfNCandidatesWithVerify(candidates, hadAnyVerify)
	}
	if selected < 0 {
		return result, fmt.Errorf("best-of-n：没有可合入的通过候选")
	}
	result.Selected = selected
	changes, diff := handles[selected].CaptureChanges()
	result.Files = changes
	if strings.TrimSpace(diff) != "" {
		if err := team.ApplyPatchToMain(repoRoot, diff); err != nil {
			return result, fmt.Errorf("best-of-n 合入选中候选 #%d 失败：%w", selected, err)
		}
		result.Applied = true
	}
	return result, nil
}

// RunBestOfN is the CLI entry point for `forge run --best-of-n N`.
func RunBestOfN(ctx context.Context, cfg config.Config, prompt string, images []string, count int) int {
	res, err := RunBestOfNOptions(ctx, cfg, prompt, images, BestOfNOptions{Count: count})
	if res != nil {
		for _, c := range res.Candidates {
			status := "FAIL"
			if c.Passed {
				status = "PASS"
			}
			fmt.Fprintf(os.Stderr, "[best-of-n %d/%d] %s diff=%d lines files=%d branch=%s\n",
				c.Index+1, len(res.Candidates), status, c.DiffLines, len(c.ChangedFiles), c.Branch)
			if c.Error != "" {
				fmt.Fprintf(os.Stderr, "  error: %s\n", c.Error)
			}
		}
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "[best-of-n] %v\n", err)
		return 1
	}
	winner := res.Candidates[res.Selected]
	fmt.Printf("%s\n", strings.TrimSpace(winner.Answer))
	fmt.Fprintf(os.Stderr, "[best-of-n] 选中候选 #%d（branch=%s, diff=%d lines, applied=%v files=%s）\n",
		winner.Index+1, winner.Branch, winner.DiffLines, res.Applied, strings.Join(res.Files, ", "))
	return 0
}
