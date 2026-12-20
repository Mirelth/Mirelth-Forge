package team

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// WorktreeHandle represents an isolated git worktree assigned to a writable
// subagent so concurrent coders never clobber the main workspace. Each handle
// is backed by a named branch (forge/<id> by default) so the result survives
// worktree cleanup and can be reviewed and merged through the gate.
type WorktreeHandle struct {
	RepoRoot string
	Path     string
	Branch   string
	ID       string
	BaseRef  string
}

// WorktreeOptions controls worktree creation and reuse.
type WorktreeOptions struct {
	// BaseDir overrides the default <dataDir>/worktrees location.
	BaseDir string
	// Branch overrides the default forge/<id> branch name.
	Branch string
	// IncludeFile overrides the default <repoRoot>/.worktreeinclude file.
	IncludeFile string
	// ReuseDirty reuses a dirty worktree instead of refusing. Off by default:
	// silently discarding uncommitted work is exactly what this gate prevents.
	ReuseDirty bool
}

// WorktreeInfo describes a registered git worktree.
type WorktreeInfo struct {
	Path     string `json:"path"`
	Branch   string `json:"branch,omitempty"`
	Head     string `json:"head,omitempty"`
	Detached bool   `json:"detached,omitempty"`
	Bare     bool   `json:"bare,omitempty"`
}

// IsGitRepo reports whether cwd resides inside a git working tree.
func IsGitRepo(cwd string) bool {
	c := exec.Command("git", "rev-parse", "--is-inside-work-tree")
	c.Dir = cwd
	out, err := c.Output()
	return err == nil && strings.TrimSpace(string(out)) == "true"
}

func runGit(dir string, args ...string) (string, error) {
	c := exec.Command("git", args...)
	c.Dir = dir
	var stderr bytes.Buffer
	c.Stderr = &stderr
	out, err := c.Output()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg == "" {
			msg = strings.TrimSpace(string(out))
		}
		if msg != "" {
			return string(out), fmt.Errorf("git %s: %v (%s)", strings.Join(args, " "), err, msg)
		}
		return string(out), fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return string(out), nil
}

func sanitizeWorktreeID(id string) string {
	safe := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.' {
			return r
		}
		return '-'
	}, id)
	safe = strings.Trim(safe, ".-")
	if safe == "" {
		safe = fmt.Sprintf("wt-%d", os.Getpid())
	}
	return safe
}

// DefaultBranchFor returns the conventional named branch for a worktree id.
func DefaultBranchFor(id string) string {
	return "forge/" + sanitizeWorktreeID(id)
}

// RepoRoot resolves the primary worktree root for cwd. Inside a linked
// worktree `git rev-parse --show-toplevel` returns that worktree, so resolve the
// main checkout via `git worktree list` (whose first entry is the primary one).
func RepoRoot(cwd string) (string, error) {
	if !IsGitRepo(cwd) {
		return "", fmt.Errorf("当前目录不是 git 仓库：%s", cwd)
	}
	if out, err := runGit(cwd, "worktree", "list", "--porcelain"); err == nil {
		for _, line := range strings.Split(out, "\n") {
			line = strings.TrimRight(line, "\r")
			if strings.HasPrefix(line, "worktree ") {
				root := strings.TrimSpace(strings.TrimPrefix(line, "worktree "))
				if root != "" {
					return filepath.FromSlash(root), nil
				}
			}
		}
	}
	out, err := runGit(cwd, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	root := strings.TrimSpace(out)
	if root == "" {
		return "", fmt.Errorf("无法解析 git 仓库根目录")
	}
	return root, nil
}

// CreateWorktree creates (or safely reuses) an isolated worktree at
// <dataDir>/worktrees/<id> checked out on a named branch (forge/<id>).
// It returns (nil, nil) if cwd is not a git repo or HEAD does not exist yet.
func CreateWorktree(cwd, dataDir, id string) (*WorktreeHandle, error) {
	return CreateWorktreeWithOptions(cwd, dataDir, id, WorktreeOptions{})
}

// CreateWorktreeWithOptions is CreateWorktree with explicit naming/base options.
//
// Reuse semantics: if the target path is already a registered worktree of this
// repo and it is clean (on the expected branch), it is reused. A dirty or
// mismatched worktree is never deleted or reset; the call returns an error that
// lists the offending files so the caller can decide what to do.
func CreateWorktreeWithOptions(cwd, dataDir, id string, opts WorktreeOptions) (*WorktreeHandle, error) {
	if !IsGitRepo(cwd) {
		return nil, nil
	}
	// Ensure HEAD exists (empty repo with no commits cannot spawn worktree)
	if _, err := runGit(cwd, "rev-parse", "--verify", "HEAD"); err != nil {
		return nil, nil
	}
	repoRoot, err := RepoRoot(cwd)
	if err != nil {
		return nil, nil
	}

	safeID := sanitizeWorktreeID(id)
	branch := strings.TrimSpace(opts.Branch)
	if branch == "" {
		branch = DefaultBranchFor(safeID)
	}
	if err := validateBranchName(repoRoot, branch); err != nil {
		return nil, err
	}
	// The primary checkout cannot serve as an isolated worktree. If it already
	// has the requested branch checked out, fail safely instead of returning the
	// main workspace as if it were isolated.
	if worktreeBranch(repoRoot) == branch {
		return nil, fmt.Errorf("分支 %s 已在主 checkout 检出，无法创建隔离 worktree；请先把主 checkout 切换到其他分支，或使用不同的 worktree 名称", branch)
	}

	wtBase := strings.TrimSpace(opts.BaseDir)
	if wtBase == "" {
		wtBase = filepath.Join(dataDir, "worktrees")
	}
	if err := os.MkdirAll(wtBase, 0o700); err != nil {
		return nil, err
	}
	wtPath := filepath.Join(wtBase, safeID)

	// The branch is the durable identity. If a worktree already has this branch
	// checked out (for example created earlier through another entry point with a
	// different id rule), reuse that path instead of failing with
	// "already checked out".
	if existing, lerr := registeredWorktreeByBranch(repoRoot, branch); lerr == nil && existing != "" && normalizePathForCompare(existing) != normalizePathForCompare(wtPath) {
		wtPath = existing
	}

	headRef, err := runGit(repoRoot, "rev-parse", "HEAD")
	if err != nil {
		return nil, fmt.Errorf("读取 HEAD 失败：%w", err)
	}
	baseRef := strings.TrimSpace(headRef)

	if st, statErr := os.Stat(wtPath); statErr == nil && st.IsDir() {
		registered, regErr := isRegisteredWorktree(repoRoot, wtPath)
		if regErr != nil {
			return nil, regErr
		}
		if !registered {
			return nil, fmt.Errorf("worktree 路径 %s 已存在但不是本仓库注册的 worktree；为避免覆盖本地文件已拒绝自动清理，请手动移走该目录", wtPath)
		}
		currentBranch := worktreeBranch(wtPath)
		dirty := dirtyWorktreeFiles(wtPath)
		if len(dirty) > 0 && !opts.ReuseDirty {
			return nil, fmt.Errorf("worktree %s 存在未提交改动（%s），已拒绝自动清理；请先提交、撤销改动，或使用 /worktree 面板手动清理", wtPath, summarizeFileList(dirty, 6))
		}
		if currentBranch == "" {
			return nil, fmt.Errorf("worktree %s 处于 detached HEAD，无法确认它属于分支 %s；已拒绝复用以免提交游离，请手动清理或先切换到命名分支", wtPath, branch)
		}
		if currentBranch != branch {
			return nil, fmt.Errorf("worktree %s 当前位于分支 %s，与期望的 %s 不一致；为避免破坏已有工作已拒绝复用", wtPath, currentBranch, branch)
		}
		if mb, mbErr := runGit(repoRoot, "merge-base", "HEAD", branch); mbErr == nil {
			if s := strings.TrimSpace(mb); s != "" {
				baseRef = s
			}
		}
		if err := CopyWorktreeIncludes(repoRoot, wtPath, opts.IncludeFile); err != nil {
			return nil, err
		}
		return &WorktreeHandle{RepoRoot: repoRoot, Path: wtPath, Branch: branch, ID: safeID, BaseRef: baseRef}, nil
	}

	// Flip a leftover registration for this path before re-adding.
	if registered, _ := isRegisteredWorktree(repoRoot, wtPath); registered {
		_, _ = runGit(repoRoot, "worktree", "remove", "--force", wtPath)
	}

	if branchExists(repoRoot, branch) {
		if _, err := runGit(repoRoot, "worktree", "add", wtPath, branch); err != nil {
			return nil, fmt.Errorf("创建 git worktree 失败：%w", err)
		}
		if mb, mbErr := runGit(repoRoot, "merge-base", "HEAD", branch); mbErr == nil {
			if s := strings.TrimSpace(mb); s != "" {
				baseRef = s
			}
		}
	} else {
		if _, err := runGit(repoRoot, "worktree", "add", "-b", branch, wtPath, baseRef); err != nil {
			return nil, fmt.Errorf("创建 git worktree 失败：%w", err)
		}
	}

	if err := CopyWorktreeIncludes(repoRoot, wtPath, opts.IncludeFile); err != nil {
		// A failed include copy should not leave a half-initialized worktree behind.
		_, _ = runGit(repoRoot, "worktree", "remove", "--force", wtPath)
		return nil, err
	}
	return &WorktreeHandle{RepoRoot: repoRoot, Path: wtPath, Branch: branch, ID: safeID, BaseRef: baseRef}, nil
}

func validateBranchName(repoRoot, branch string) error {
	if strings.ContainsAny(branch, " \t\r\n~^:?*[\\") || strings.HasPrefix(branch, "-") || strings.HasSuffix(branch, "/") || strings.HasSuffix(branch, ".") || strings.Contains(branch, "..") || strings.Contains(branch, "//") {
		return fmt.Errorf("非法分支名：%s", branch)
	}
	if _, err := runGit(repoRoot, "check-ref-format", "--branch", branch); err != nil {
		return fmt.Errorf("非法分支名 %s：%w", branch, err)
	}
	return nil
}

func branchExists(repoRoot, branch string) bool {
	_, err := runGit(repoRoot, "rev-parse", "--verify", "refs/heads/"+branch)
	return err == nil
}

func worktreeBranch(path string) string {
	out, err := runGit(path, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return ""
	}
	b := strings.TrimSpace(out)
	if b == "HEAD" {
		return ""
	}
	return b
}

func dirtyWorktreeFiles(path string) []string {
	out, err := runGit(path, "status", "--porcelain", "-uall")
	if err != nil {
		return []string{"<status unavailable>"}
	}
	return parseStatusFiles(out)
}

// dirtyTrackedFiles reports staged/unstaged changes only, so unrelated untracked
// scratch files do not block a merge into the main checkout.
func dirtyTrackedFiles(path string) []string {
	out, err := runGit(path, "status", "--porcelain", "--untracked-files=no")
	if err != nil {
		return []string{"<status unavailable>"}
	}
	return parseStatusFiles(out)
}

func parseStatusFiles(out string) []string {
	var files []string
	for _, line := range strings.Split(strings.TrimRight(out, "\r\n"), "\n") {
		if len(line) < 4 {
			continue
		}
		rel := strings.TrimSpace(line[3:])
		if idx := strings.Index(rel, " -> "); idx >= 0 {
			rel = rel[idx+4:]
		}
		rel = strings.Trim(rel, `"`)
		if rel != "" {
			files = append(files, filepath.ToSlash(rel))
		}
	}
	return files
}

func summarizeFileList(files []string, max int) string {
	if len(files) <= max {
		return strings.Join(files, ", ")
	}
	return strings.Join(files[:max], ", ") + fmt.Sprintf(" …(+%d)", len(files)-max)
}

func resolvePathBestEffort(p string) string {
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return resolved
	}
	ancestor := filepath.Dir(p)
	rest := []string{filepath.Base(p)}
	for {
		if realAnc, err := filepath.EvalSymlinks(ancestor); err == nil {
			return filepath.Join(append([]string{realAnc}, rest...)...)
		}
		parent := filepath.Dir(ancestor)
		if parent == ancestor {
			return p
		}
		rest = append([]string{filepath.Base(ancestor)}, rest...)
		ancestor = parent
	}
}

func normalizePathForCompare(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	p = filepath.Clean(resolvePathBestEffort(p))
	if os.PathSeparator == '\\' {
		p = strings.ToLower(p)
	}
	return p
}

func isRegisteredWorktree(repoRoot, path string) (bool, error) {
	list, err := ListWorktrees(repoRoot)
	if err != nil {
		return false, err
	}
	target := normalizePathForCompare(path)
	for _, wt := range list {
		if normalizePathForCompare(wt.Path) == target {
			return true, nil
		}
	}
	return false, nil
}

// registeredWorktreeByBranch returns the path of a registered, non-detached
// linked worktree that has branch checked out. The primary checkout is skipped:
// it is never a valid isolated worktree.
func registeredWorktreeByBranch(repoRoot, branch string) (string, error) {
	list, err := ListWorktrees(repoRoot)
	if err != nil {
		return "", err
	}
	root := normalizePathForCompare(repoRoot)
	for _, wt := range list {
		if wt.Detached || normalizePathForCompare(wt.Path) == root {
			continue
		}
		if wt.Branch == branch {
			return wt.Path, nil
		}
	}
	return "", nil
}

// ListWorktrees parses `git worktree list --porcelain` for repoRoot.
func ListWorktrees(repoRoot string) ([]WorktreeInfo, error) {
	out, err := runGit(repoRoot, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	var list []WorktreeInfo
	var cur WorktreeInfo
	flush := func() {
		if cur.Path != "" {
			list = append(list, cur)
		}
		cur = WorktreeInfo{}
	}
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimRight(line, "\r")
		switch {
		case line == "":
			flush()
		case strings.HasPrefix(line, "worktree "):
			flush()
			cur.Path = strings.TrimSpace(strings.TrimPrefix(line, "worktree "))
		case strings.HasPrefix(line, "HEAD "):
			cur.Head = strings.TrimSpace(strings.TrimPrefix(line, "HEAD "))
		case strings.HasPrefix(line, "branch "):
			b := strings.TrimSpace(strings.TrimPrefix(line, "branch "))
			cur.Branch = strings.TrimPrefix(b, "refs/heads/")
		case line == "detached":
			cur.Detached = true
		case line == "bare":
			cur.Bare = true
		}
	}
	flush()
	sort.Slice(list, func(i, j int) bool { return list[i].Path < list[j].Path })
	return list, nil
}

// ManagedWorktrees lists registered worktrees located under baseDir.
func ManagedWorktrees(repoRoot, baseDir string) ([]WorktreeInfo, error) {
	all, err := ListWorktrees(repoRoot)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(baseDir) == "" {
		return all, nil
	}
	base := normalizePathForCompare(baseDir)
	var out []WorktreeInfo
	for _, wt := range all {
		p := normalizePathForCompare(wt.Path)
		if p == base || strings.HasPrefix(p, base+string(os.PathSeparator)) {
			out = append(out, wt)
		}
	}
	return out, nil
}

// IsManagedWorktree reports whether path belongs to a registered worktree under baseDir.
func IsManagedWorktree(repoRoot, baseDir, path string) bool {
	list, err := ManagedWorktrees(repoRoot, baseDir)
	if err != nil {
		return false
	}
	target := normalizePathForCompare(path)
	for _, wt := range list {
		if normalizePathForCompare(wt.Path) == target {
			return true
		}
	}
	return false
}

// CopyWorktreeIncludes copies files/directories listed in .worktreeinclude from
// repoRoot into wtPath. Existing destination files are never overwritten, which
// keeps a reused worktree's local edits intact.
func CopyWorktreeIncludes(repoRoot, wtPath, includeFile string) error {
	includePath := strings.TrimSpace(includeFile)
	if includePath == "" {
		includePath = filepath.Join(repoRoot, ".worktreeinclude")
	} else if !filepath.IsAbs(includePath) {
		includePath = filepath.Join(repoRoot, includePath)
	}
	raw, err := os.ReadFile(includePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("读取 .worktreeinclude 失败：%w", err)
	}
	rootClean := filepath.Clean(repoRoot)
	for _, line := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
		pattern := strings.TrimSpace(line)
		if pattern == "" || strings.HasPrefix(pattern, "#") {
			continue
		}
		if err := copyIncludePattern(rootClean, wtPath, pattern); err != nil {
			return err
		}
	}
	return nil
}

func copyIncludePattern(repoRoot, wtPath, pattern string) error {
	pattern = filepath.ToSlash(pattern)
	matches, err := filepath.Glob(filepath.Join(repoRoot, filepath.FromSlash(pattern)))
	if err != nil {
		return fmt.Errorf(".worktreeinclude 规则无效 %q：%w", pattern, err)
	}
	if len(matches) == 0 {
		if !strings.ContainsAny(pattern, "*?[") {
			direct := filepath.Join(repoRoot, filepath.FromSlash(pattern))
			if _, statErr := os.Stat(direct); statErr == nil {
				matches = []string{direct}
			} else {
				return nil
			}
		} else {
			return nil
		}
	}
	for _, src := range matches {
		rel, rerr := filepath.Rel(repoRoot, src)
		if rerr != nil || strings.HasPrefix(rel, "..") {
			continue
		}
		if err := copyIncludeEntry(src, filepath.Join(wtPath, rel)); err != nil {
			return err
		}
	}
	return nil
}

func copyIncludeEntry(src, dst string) error {
	st, err := os.Stat(src)
	if err != nil {
		return nil
	}
	if st.IsDir() {
		return filepath.WalkDir(src, func(path string, d os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				return nil
			}
			rel, rerr := filepath.Rel(src, path)
			if rerr != nil {
				return nil
			}
			return copyIncludeFile(path, filepath.Join(dst, rel))
		})
	}
	return copyIncludeFile(src, dst)
}

func copyIncludeFile(src, dst string) error {
	if _, err := os.Stat(dst); err == nil {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("复制 .worktreeinclude 文件 %s 失败：%w", src, err)
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	mode := os.FileMode(0o600)
	if st, serr := in.Stat(); serr == nil {
		mode = st.Mode().Perm()
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return fmt.Errorf("创建 .worktreeinclude 目标 %s 失败：%w", dst, err)
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return fmt.Errorf("写入 .worktreeinclude 目标 %s 失败：%w", dst, err)
	}
	return out.Close()
}

// CaptureChanges inspects tracked modifications, committed branch work and
// untracked new files inside the worktree and returns (changedFiles, unifiedDiff).
func (h *WorktreeHandle) CaptureChanges() ([]string, string) {
	if h == nil || h.Path == "" {
		return nil, ""
	}
	base := strings.TrimSpace(h.BaseRef)
	if base == "" {
		base = "HEAD"
	}
	// Stage intent-to-add for untracked files so `git diff <base>` captures everything
	// cleanly without modifying the parent repo's index.
	statusCmd := exec.Command("git", "status", "--porcelain", "-uall")
	statusCmd.Dir = h.Path
	statusOut, err := statusCmd.Output()
	if err != nil || len(bytes.TrimSpace(statusOut)) == 0 {
		// A coder may have committed everything inside the worktree; compare the
		// named branch to its base so committed work is still captured.
		committed, cerr := runGit(h.Path, "rev-list", "--count", base+"..HEAD")
		if cerr == nil && strings.TrimSpace(committed) != "0" && strings.TrimSpace(committed) != "" {
			namesOut, _ := runGit(h.Path, "diff", "--name-only", base, "HEAD")
			var files []string
			for _, name := range strings.Split(strings.TrimRight(namesOut, "\r\n"), "\n") {
				if name = strings.TrimSpace(name); name != "" {
					files = append(files, filepath.ToSlash(name))
				}
			}
			sort.Strings(files)
			diffOut, _ := runGit(h.Path, "diff", "--no-color", base, "HEAD")
			return files, diffOut
		}
		return nil, ""
	}

	var files []string
	var untracked []string
	for _, line := range strings.Split(strings.TrimRight(string(statusOut), "\r\n"), "\n") {
		if len(line) < 4 {
			continue
		}
		code := line[:2]
		rel := strings.TrimSpace(line[3:])
		if idx := strings.Index(rel, " -> "); idx >= 0 {
			rel = rel[idx+4:]
		}
		rel = strings.Trim(rel, `"`)
		if rel == "" {
			continue
		}
		files = append(files, filepath.ToSlash(rel))
		if code == "??" {
			untracked = append(untracked, rel)
		}
	}
	sort.Strings(files)

	if len(untracked) > 0 {
		args := append([]string{"add", "-N", "--"}, untracked...)
		addN := exec.Command("git", args...)
		addN.Dir = h.Path
		_ = addN.Run()
	}

	diffCmd := exec.Command("git", "diff", "--no-color", base)
	diffCmd.Dir = h.Path
	diffOut, _ := diffCmd.Output()
	return files, string(diffOut)
}

// CaptureDiff returns the branch diff without touching the index (used by the
// reviewer path when files were already captured).
func (h *WorktreeHandle) CaptureDiff() string {
	if h == nil || h.Path == "" {
		return ""
	}
	base := strings.TrimSpace(h.BaseRef)
	if base == "" {
		base = "HEAD"
	}
	out, _ := runGit(h.Path, "diff", "--no-color", base)
	return out
}

// CommitAll commits any pending changes on the worktree branch so the branch can
// be rebased and merged through the gate. It is a no-op when the tree is clean.
func (h *WorktreeHandle) CommitAll(message string) error {
	if h == nil || h.Path == "" {
		return fmt.Errorf("无效的 worktree")
	}
	status, err := runGit(h.Path, "status", "--porcelain")
	if err != nil {
		return err
	}
	if strings.TrimSpace(status) == "" {
		return nil
	}
	if strings.TrimSpace(message) == "" {
		message = "forge: worktree changes"
	}
	if _, err := runGit(h.Path, "add", "-A"); err != nil {
		return err
	}
	if _, err := runGit(h.Path, "commit", "-m", message); err == nil {
		return nil
	}
	// Repos without a configured identity still need a deterministic commit.
	_, err = runGit(h.Path, "-c", "user.name=Mirelth Forge", "-c", "user.email=forge@localhost", "commit", "-m", message)
	return err
}

// ApplyPatchToMain applies a captured unified diff patch cleanly onto repoRoot
// using `git apply --check` followed by `git apply`, with a 3-way merge fallback.
func ApplyPatchToMain(repoRoot, patchText string) error {
	if strings.TrimSpace(patchText) == "" {
		return fmt.Errorf("该子代理没有可合并的代码改动")
	}
	check := exec.Command("git", "apply", "--check", "-")
	check.Dir = repoRoot
	check.Stdin = strings.NewReader(patchText)
	var errBuf bytes.Buffer
	check.Stderr = &errBuf
	if err := check.Run(); err == nil {
		apply := exec.Command("git", "apply", "-")
		apply.Dir = repoRoot
		apply.Stdin = strings.NewReader(patchText)
		errBuf.Reset()
		apply.Stderr = &errBuf
		if err := apply.Run(); err != nil {
			return fmt.Errorf("应用补丁失败：%s", strings.TrimSpace(errBuf.String()))
		}
		return nil
	}
	// Fallback: attempt 3-way merge without leaving unmerged conflict markers if check fails
	check3 := exec.Command("git", "apply", "--3way", "--check", "-")
	check3.Dir = repoRoot
	check3.Stdin = strings.NewReader(patchText)
	var err3 bytes.Buffer
	check3.Stderr = &err3
	if err := check3.Run(); err == nil {
		apply3 := exec.Command("git", "apply", "--3way", "-")
		apply3.Dir = repoRoot
		apply3.Stdin = strings.NewReader(patchText)
		err3.Reset()
		apply3.Stderr = &err3
		if err := apply3.Run(); err == nil {
			return nil
		}
	}
	return fmt.Errorf("补丁冲突或校验失败：%s", strings.TrimSpace(errBuf.String()))
}

// Cleanup removes the temporary git worktree cleanly, keeping its named branch.
func (h *WorktreeHandle) Cleanup() {
	_ = h.CleanupWorktree(false)
}

// CleanupWorktree removes the worktree and optionally deletes its branch.
func (h *WorktreeHandle) CleanupWorktree(deleteBranch bool) error {
	if h == nil || h.Path == "" {
		return nil
	}
	if _, err := os.Stat(h.Path); err == nil {
		if _, rmErr := runGit(h.RepoRoot, "worktree", "remove", "--force", h.Path); rmErr != nil {
			// Fall back to a direct removal only for directories git no longer tracks.
			if registered, _ := isRegisteredWorktree(h.RepoRoot, h.Path); !registered {
				_ = os.RemoveAll(h.Path)
			} else {
				return rmErr
			}
		}
	}
	_, _ = runGit(h.RepoRoot, "worktree", "prune")
	if deleteBranch && strings.TrimSpace(h.Branch) != "" {
		_, _ = runGit(h.RepoRoot, "branch", "-D", h.Branch)
	}
	return nil
}
