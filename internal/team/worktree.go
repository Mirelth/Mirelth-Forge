package team

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// WorktreeHandle represents an isolated detached git worktree assigned to a
// writable subagent so concurrent coders never clobber the main workspace.
type WorktreeHandle struct {
	RepoRoot string
	Path     string
}

// IsGitRepo reports whether cwd resides inside a git working tree.
func IsGitRepo(cwd string) bool {
	c := exec.Command("git", "rev-parse", "--is-inside-work-tree")
	c.Dir = cwd
	out, err := c.Output()
	return err == nil && strings.TrimSpace(string(out)) == "true"
}

// CreateWorktree creates an isolated detached worktree at `<dataDir>/worktrees/<id>`.
// It returns (nil, nil) if cwd is not a git repo or HEAD does not exist yet.
func CreateWorktree(cwd, dataDir, id string) (*WorktreeHandle, error) {
	if !IsGitRepo(cwd) {
		return nil, nil
	}
	// Ensure HEAD exists (empty repo with no commits cannot spawn worktree)
	chk := exec.Command("git", "rev-parse", "--verify", "HEAD")
	chk.Dir = cwd
	if err := chk.Run(); err != nil {
		return nil, nil
	}

	rootCmd := exec.Command("git", "rev-parse", "--show-toplevel")
	rootCmd.Dir = cwd
	rootOut, err := rootCmd.Output()
	if err != nil {
		return nil, nil
	}
	repoRoot := strings.TrimSpace(string(rootOut))

	wtBase := filepath.Join(dataDir, "worktrees")
	if err := os.MkdirAll(wtBase, 0o700); err != nil {
		return nil, err
	}
	safeID := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			return r
		}
		return '-'
	}, id)
	wtPath := filepath.Join(wtBase, safeID)
	_ = os.RemoveAll(wtPath)

	add := exec.Command("git", "worktree", "add", "--detach", wtPath, "HEAD")
	add.Dir = repoRoot
	var stderr bytes.Buffer
	add.Stderr = &stderr
	if err := add.Run(); err != nil {
		return nil, fmt.Errorf("创建 git worktree 失败: %v (%s)", err, strings.TrimSpace(stderr.String()))
	}
	return &WorktreeHandle{RepoRoot: repoRoot, Path: wtPath}, nil
}

// CaptureChanges inspects tracked modifications and untracked new files inside
// the worktree and returns (changedFiles, unifiedDiff).
func (h *WorktreeHandle) CaptureChanges() ([]string, string) {
	if h == nil || h.Path == "" {
		return nil, ""
	}
	// Stage intent-to-add for untracked files so `git diff HEAD` captures everything cleanly
	// without modifying the parent repo's index.
	statusCmd := exec.Command("git", "status", "--porcelain", "-uall")
	statusCmd.Dir = h.Path
	statusOut, err := statusCmd.Output()
	if err != nil || len(bytes.TrimSpace(statusOut)) == 0 {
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

	diffCmd := exec.Command("git", "diff", "--no-color", "HEAD")
	diffCmd.Dir = h.Path
	diffOut, _ := diffCmd.Output()
	return files, string(diffOut)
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

// Cleanup removes the temporary git worktree cleanly.
func (h *WorktreeHandle) Cleanup() {
	if h == nil || h.Path == "" {
		return
	}
	rm := exec.Command("git", "worktree", "remove", "--force", h.Path)
	rm.Dir = h.RepoRoot
	_ = rm.Run()
	_ = os.RemoveAll(h.Path)
	prune := exec.Command("git", "worktree", "prune")
	prune.Dir = h.RepoRoot
	_ = prune.Run()
}
