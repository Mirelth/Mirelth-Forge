package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/team"
)

// normalizeWorktreeName keeps user-facing names usable as git branch suffixes.
func normalizeWorktreeName(raw string) string {
	raw = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), "forge/"))
	var b strings.Builder
	for _, r := range raw {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' || r == '.':
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	name := strings.Trim(b.String(), ".-")
	if name == "" {
		name = "default"
	}
	return name
}

// applyCLIWorktree implements `forge -w [name]`: it creates or safely reuses a
// named worktree on branch forge/<name>, then switches the process into it.
func applyCLIWorktree(cfg *config.Config, opts cliOptions) (*team.WorktreeHandle, error) {
	name := normalizeWorktreeName(opts.worktreeName)
	wt, err := team.CreateWorktreeWithOptions(cfg.Cwd, cfg.DataDir, "cli-"+name, team.WorktreeOptions{
		BaseDir: opts.worktreeBase,
		Branch:  "forge/" + name,
	})
	if err != nil {
		return nil, err
	}
	if wt == nil {
		return nil, fmt.Errorf("当前目录不是 git 仓库或尚无提交，无法创建 worktree：%s", cfg.Cwd)
	}
	if err := os.Chdir(wt.Path); err != nil {
		return nil, fmt.Errorf("进入 worktree 失败：%w", err)
	}
	cfg.Cwd = wt.Path
	fmt.Fprintf(os.Stderr, "[worktree] 分支 %s · 路径 %s（退出后保留，可再次 forge -w %s 复用）\n", wt.Branch, wt.Path, name)
	return wt, nil
}
