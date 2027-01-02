package team

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"strings"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/security"
)

// GateOptions configures the review/merge gate for isolated worker branches.
type GateOptions struct {
	// VerifyCommands run inside the rebased worktree; all must succeed before
	// the branch is fast-forward merged. Empty means DefaultVerifyCommands.
	VerifyCommands []string
	// Timeout bounds each verification command (default 5 minutes).
	Timeout time.Duration
	// AllowTestEdits permits the branch to modify existing test files or add
	// skip markers (used for explicitly authorized tester runs). By default the
	// merge gate blocks test tampering to prevent "make the tests green".
	AllowTestEdits bool
}

const gateOutputLimit = 6000

// ProtectedGateConfig is the repository-level verification config. It is always
// resolved from the primary checkout; a worker branch may not modify it.
const ProtectedGateConfig = ".forge/merge-verify"

// ResolveVerifyCommands returns override commands when provided, otherwise the
// safe defaults resolved from the primary checkout root.
func ResolveVerifyCommands(repoRoot string, override []string) []string {
	if len(override) > 0 {
		return append([]string(nil), override...)
	}
	return DefaultVerifyCommands(repoRoot)
}

// DefaultVerifyCommands returns the verification commands for the primary
// checkout root:
//  1. FORGE_MERGE_VERIFY (newline or ";;" separated), else
//  2. <repoRoot>/.forge/merge-verify (one command per line, # comments), else
//  3. `go test ./...` when go.mod exists, else `git diff --check`.
//
// The default stays cheap and safe so an unconfigured repo still gets a
// non-empty gate rather than silently merging everything.
func DefaultVerifyCommands(repoRoot string) []string {
	if env := strings.TrimSpace(os.Getenv("FORGE_MERGE_VERIFY")); env != "" {
		return splitVerifyCommands(env)
	}
	if raw, err := os.ReadFile(filepath.Join(repoRoot, ".forge", "merge-verify")); err == nil {
		if cmds := splitVerifyCommands(string(raw)); len(cmds) > 0 {
			return cmds
		}
	}
	if _, err := os.Stat(filepath.Join(repoRoot, "go.mod")); err == nil {
		return []string{"go test ./..."}
	}
	return []string{"git diff --check"}
}

func splitVerifyCommands(raw string) []string {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	raw = strings.ReplaceAll(raw, ";;", "\n")
	var out []string
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		out = append(out, line)
	}
	return out
}

func shellJoinGate(argv []string) string {
	parts := make([]string, 0, len(argv))
	for _, a := range argv {
		parts = append(parts, "'"+strings.ReplaceAll(a, "'", `'\''`)+"'")
	}
	return strings.Join(parts, " ")
}

func runShellCommand(ctx context.Context, dir, command string) (string, error) {
	argv := []string{"sh", "-c", command}
	if goruntime.GOOS == "windows" {
		argv = []string{"cmd", "/C", command}
	}
	var cmd *exec.Cmd
	plan := security.PlanSandbox(shellJoinGate(argv), security.SandboxOptions{
		Cwd:           dir,
		DataDir:       os.TempDir(),
		Network:       true,
		ExtraWritable: []string{os.TempDir()},
	})
	if plan.File != "" {
		cmd = exec.CommandContext(ctx, plan.File, plan.Args...)
	} else {
		cmd = exec.CommandContext(ctx, argv[0], argv[1:]...)
	}
	cmd.Dir = dir
	cmd.Env = security.SanitizeChildEnv(os.Environ())
	configureShellCmd(cmd)
	out, err := cmd.CombinedOutput()
	text := string(out)
	if len(text) > gateOutputLimit {
		text = "…(truncated)\n" + text[len(text)-gateOutputLimit:]
	}
	if err != nil {
		return text, fmt.Errorf("验证命令 `%s` 失败：%v\n%s", command, err, strings.TrimSpace(text))
	}
	return text, nil
}

// RunVerification executes opts commands inside dir sequentially and returns
// the combined transcript. The first failure stops the sequence.
func RunVerification(ctx context.Context, dir string, opts GateOptions) (string, error) {
	cmds := opts.VerifyCommands
	if len(cmds) == 0 {
		cmds = DefaultVerifyCommands(dir)
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 5 * time.Minute
	}
	var transcript strings.Builder
	for _, cmd := range cmds {
		cctx, cancel := context.WithTimeout(ctx, timeout)
		out, err := runShellCommand(cctx, dir, cmd)
		cancel()
		if strings.TrimSpace(out) != "" {
			fmt.Fprintf(&transcript, "$ %s\n%s\n", cmd, strings.TrimRight(out, "\n"))
		} else {
			fmt.Fprintf(&transcript, "$ %s\n(no output)\n", cmd)
		}
		if err != nil {
			return transcript.String(), err
		}
	}
	return transcript.String(), nil
}

// englishVerdictRe matches a standalone verdict line: the whole line (after
// stripping markdown decoration) must be "VERDICT: <keyword>" with a word
// boundary after the keyword. This rejects prose like "理应输出 VERDICT: PASS"
// or "VERDICT: password".
var englishVerdictRe = regexp.MustCompile(`(?i)^verdict\s*[:：]?\s*(pass|passed|approve|approved|lgtm|fail|failed|block|blocked|reject|rejected|changes\s+requested|changes\s+required|changes)(?:[.!。])?$`)

var reviewLineRe = regexp.MustCompile(`(?i)^review\s+(passed|failed|not\s+passed)(?:\b|$)`)

// chineseVerdictPrefix strips optional labels before a Chinese verdict phrase.
var chineseVerdictPrefixRe = regexp.MustCompile(`^(?:最终(?:审查)?|审查)?(?:结论|结果)?\s*[:：]?\s*`)

func isVerdictBoundary(rest string) bool {
	if rest == "" {
		return true
	}
	r := []rune(rest)[0]
	switch r {
	case ' ', '\t', '，', '。', ',', '.', '!', '！', ';', '；', ':', '：', ')', '）', ']', '】', '\n', '\r':
		return true
	}
	return false
}

func chineseVerdictLine(line string) string {
	s := chineseVerdictPrefixRe.ReplaceAllString(line, "")
	if s == "" {
		return ""
	}
	// Negation first: a negated pass ("尚未审查通过") is a failure, never a pass.
	for _, neg := range []string{"尚未审查通过", "未审查通过", "尚未通过", "未通过", "不通过", "没有通过", "无法通过", "审查未通过", "审查不通过", "审查失败", "审查结论未通过"} {
		if strings.HasPrefix(s, neg) && isVerdictBoundary(s[len(neg):]) {
			return ReviewFailed
		}
	}
	for _, pass := range []string{"审查通过", "通过审查", "审查结论通过", "通过"} {
		if strings.HasPrefix(s, pass) && isVerdictBoundary(s[len(pass):]) {
			return ReviewPassed
		}
	}
	return ""
}

// ParseReviewVerdict extracts the reviewer's explicit verdict from a line
// anchored to the start of a line (the last matching line wins). An unknown
// verdict is treated as not passed by the gate (fail-safe).
func ParseReviewVerdict(output string) string {
	lines := strings.Split(strings.ReplaceAll(output, "\r\n", "\n"), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		trimmed := strings.TrimSpace(lines[i])
		if trimmed == "" {
			continue
		}
		// Strip markdown decoration (bold/backticks/underscores) and wrapping
		// list markers before matching the whole line.
		clean := strings.NewReplacer("*", "", "`", "", "_", "").Replace(trimmed)
		clean = strings.TrimSpace(strings.TrimLeft(clean, ">-• "))
		if clean == "" {
			continue
		}
		if m := englishVerdictRe.FindStringSubmatch(clean); m != nil {
			switch strings.ToLower(m[1]) {
			case "pass", "passed", "approve", "approved", "lgtm":
				return ReviewPassed
			default:
				return ReviewFailed
			}
		}
		if m := reviewLineRe.FindStringSubmatch(clean); m != nil {
			if strings.HasPrefix(strings.ToLower(m[1]), "fail") || strings.Contains(strings.ToLower(m[1]), "not") {
				return ReviewFailed
			}
			return ReviewPassed
		}
		if v := chineseVerdictLine(clean); v != "" {
			return v
		}
	}
	return ReviewUnknown
}

// ParseStrictNormalizedVerdict accepts only a single-line "VERDICT: PASS" or
// "VERDICT: FAIL" answer (used for the optional second-opinion normalizer).
func ParseStrictNormalizedVerdict(output string) string {
	lines := strings.Split(strings.ReplaceAll(output, "\r\n", "\n"), "\n")
	var found string
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if found != "" {
			// More than one non-empty line is not a strict single-line verdict.
			return ReviewUnknown
		}
		found = trimmed
	}
	if found == "" {
		return ReviewUnknown
	}
	clean := strings.TrimSpace(strings.NewReplacer("*", "", "`", "").Replace(found))
	if !regexp.MustCompile(`(?i)^verdict\s*[:：]?\s*(pass|fail)[.!。]?$`).MatchString(clean) {
		return ReviewUnknown
	}
	if strings.Contains(strings.ToLower(clean), "pass") {
		return ReviewPassed
	}
	return ReviewFailed
}

// branchTouchesProtectedConfig reports whether the committed branch changes the
// repository-level gate config relative to target. A git failure is returned as
// an error so the gate fails closed instead of assuming the branch is clean.
func branchTouchesProtectedConfig(h *WorktreeHandle, target string) (bool, error) {
	out, err := runGit(h.Path, "diff", "--name-only", target+"...HEAD")
	if err != nil {
		return true, fmt.Errorf("检查受保护配置失败（%v）：%w", err, err)
	}
	for _, name := range strings.Split(strings.TrimRight(out, "\r\n"), "\n") {
		if protectedGateConfigPath(name) {
			return true, nil
		}
	}
	return false, nil
}

// caseInsensitiveFS reports platforms where the default filesystem is
// case-insensitive (Windows and macOS).
func caseInsensitiveFS() bool {
	return goruntime.GOOS == "windows" || goruntime.GOOS == "darwin"
}

func protectedGateConfigPath(name string) bool {
	name = filepath.ToSlash(strings.TrimSpace(name))
	if name == ProtectedGateConfig {
		return true
	}
	return caseInsensitiveFS() && strings.EqualFold(name, ProtectedGateConfig)
}

// isProtectedTestPath reports whether a repository-relative path is a test file
// whose weakening would let a worker fake a green gate.
func isProtectedTestPath(name string) bool {
	name = filepath.ToSlash(strings.TrimSpace(name))
	if name == "" {
		return false
	}
	base := pathBase(name)
	low := strings.ToLower(base)
	if strings.HasSuffix(low, "_test.go") {
		return true
	}
	if strings.HasPrefix(low, "test_") && strings.HasSuffix(low, ".py") {
		return true
	}
	if strings.HasSuffix(low, "_test.py") {
		return true
	}
	for _, suf := range []string{".test.js", ".test.ts", ".test.jsx", ".test.tsx", ".test.mjs", ".test.cjs", ".spec.js", ".spec.ts", ".spec.jsx", ".spec.tsx"} {
		if strings.HasSuffix(low, suf) {
			return true
		}
	}
	return false
}

func pathBase(name string) string {
	if idx := strings.LastIndex(name, "/"); idx >= 0 {
		return name[idx+1:]
	}
	return name
}

// branchTamperedTests returns a human-readable list of test tampering detected
// on the branch: modified/deleted/added test files, newly added skip markers, or
// focused-only markers. Paths are parsed from NUL-delimited name-status output
// so paths containing spaces are handled correctly.
func branchTamperedTests(h *WorktreeHandle, target string) ([]string, error) {
	out, err := runGit(h.Path, "diff", "--name-status", "-z", target+"...HEAD")
	if err != nil {
		return nil, fmt.Errorf("检查测试改动失败：%w", err)
	}
	var issues []string
	parts := strings.Split(out, "\x00")
	for i := 0; i < len(parts); {
		status := strings.TrimSpace(parts[i])
		if status == "" {
			i++
			continue
		}
		var name string
		if status[0] == 'R' || status[0] == 'C' {
			if i+2 >= len(parts) {
				break
			}
			name = parts[i+2]
			i += 3
		} else {
			if i+1 >= len(parts) {
				break
			}
			name = parts[i+1]
			i += 2
		}
		name = strings.TrimSpace(name)
		if !isProtectedTestPath(name) {
			continue
		}
		if strings.HasPrefix(status, "M") || strings.HasPrefix(status, "D") ||
			strings.HasPrefix(status, "R") || strings.HasPrefix(status, "A") ||
			strings.HasPrefix(status, "C") {
			issues = append(issues, fmt.Sprintf("%s %s", status, name))
		}
	}
	diff, derr := runGit(h.Path, "diff", "-U0", target+"...HEAD", "--", "*_test.go", "test_*.py", "*_test.py", "*.test.*", "*.spec.*")
	if derr != nil {
		return nil, fmt.Errorf("检查测试弱化标记失败：%w", derr)
	}
	weakenRe := []string{"t.skip(", "pytest.mark.skip", "it.skip(", "test.skip(", "describe.skip(", "xit(", "xdescribe(", ".only("}
	for _, line := range strings.Split(diff, "\n") {
		if !strings.HasPrefix(line, "+") || strings.HasPrefix(line, "+++") {
			continue
		}
		low := strings.ToLower(strings.TrimSpace(line[1:]))
		for _, marker := range weakenRe {
			if strings.Contains(low, marker) {
				issues = append(issues, "weakened test: "+strings.TrimSpace(line[1:]))
				break
			}
		}
	}
	return issues, nil
}

func currentBranch(repoRoot string) (string, error) {
	out, err := runGit(repoRoot, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return "", err
	}
	branch := strings.TrimSpace(out)
	if branch == "" || branch == "HEAD" {
		return "", fmt.Errorf("主仓库处于 detached HEAD，无法确定合并目标分支")
	}
	return branch, nil
}

// MergeGate rebases the worker branch onto the repository's current branch,
// runs the configured verification commands inside the worktree, and only then
// fast-forwards the target branch. Any failure leaves the branch (and the
// worktree) intact so the work can be inspected or fixed.
func MergeGate(ctx context.Context, h *WorktreeHandle, opts GateOptions) error {
	if h == nil || h.Path == "" || strings.TrimSpace(h.Branch) == "" {
		return fmt.Errorf("无效的 worktree 或分支")
	}
	target, err := currentBranch(h.RepoRoot)
	if err != nil {
		return err
	}
	if target == h.Branch {
		return fmt.Errorf("worker 分支 %s 与目标分支相同，拒绝合并", h.Branch)
	}
	if dirty := dirtyTrackedFiles(h.RepoRoot); len(dirty) > 0 {
		return fmt.Errorf("主工作区存在未提交改动（%s），合并门禁已阻止合并；请先提交或清理主工作区", summarizeFileList(dirty, 6))
	}
	if err := h.CommitAll("forge: " + h.ID + " worktree changes"); err != nil {
		return fmt.Errorf("提交 worktree 改动失败：%w", err)
	}
	touchesProtected, protectErr := branchTouchesProtectedConfig(h, target)
	if protectErr != nil {
		return fmt.Errorf("合并门禁无法确认受保护配置未被修改（fail-closed）：%w", protectErr)
	}
	if touchesProtected {
		return fmt.Errorf("分支 %s 修改了受保护的 %s；门禁验证配置只能来自主仓库根，已拒绝合并", h.Branch, ProtectedGateConfig)
	}
	if !opts.AllowTestEdits {
		tampered, tamperErr := branchTamperedTests(h, target)
		if tamperErr != nil {
			return fmt.Errorf("合并门禁无法确认测试未被篡改（fail-closed）：%w", tamperErr)
		}
		if len(tampered) > 0 {
			return fmt.Errorf("分支 %s 改动了受保护的测试（疑似改绿测试）：%s；如为授权 tester 任务请显式设置 AllowTestEdits", h.Branch, summarizeFileList(tampered, 6))
		}
	}

	verify := opts
	verify.VerifyCommands = ResolveVerifyCommands(h.RepoRoot, opts.VerifyCommands)

	if _, err := runGit(h.Path, "rebase", target); err != nil {
		_, _ = runGit(h.Path, "rebase", "--abort")
		return fmt.Errorf("rebase 到 %s 失败：%w", target, err)
	}

	if _, err := RunVerification(ctx, h.Path, verify); err != nil {
		return fmt.Errorf("合并门禁验证未通过：%w", err)
	}

	headBefore, _ := runGit(h.RepoRoot, "rev-parse", "HEAD")
	if _, err := runGit(h.RepoRoot, "merge", "--ff-only", h.Branch); err != nil {
		// A concurrent merge may have moved the target between rebase and merge:
		// retry once with a fresh rebase, then report.
		if _, rbErr := runGit(h.Path, "rebase", target); rbErr == nil {
			if _, vErr := RunVerification(ctx, h.Path, verify); vErr == nil {
				if _, retryErr := runGit(h.RepoRoot, "merge", "--ff-only", h.Branch); retryErr == nil {
					return nil
				}
			}
		}
		now, _ := runGit(h.RepoRoot, "rev-parse", "HEAD")
		if strings.TrimSpace(headBefore) != strings.TrimSpace(now) {
			return fmt.Errorf("合并时目标分支已被其他合并推进（%s → %s），已保留分支 %s", strings.TrimSpace(headBefore), strings.TrimSpace(now), h.Branch)
		}
		return fmt.Errorf("快进合并 %s 失败：%w", h.Branch, err)
	}
	return nil
}
