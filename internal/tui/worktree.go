package tui

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
	"github.com/Mirelth/Mirelth-Forge/internal/runtime"
	"github.com/Mirelth/Mirelth-Forge/internal/team"
)

// worktreeBaseDir is the default managed worktree root used by forge -w.
func worktreeBaseDir(eng *runtime.Engine) string {
	return filepath.Join(eng.Cfg.DataDir, "worktrees")
}

func sanitizeTUIWorktreeName(raw string) string {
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

func samePath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	aa, aerr := filepath.Abs(a)
	bb, berr := filepath.Abs(b)
	if aerr != nil || berr != nil {
		return filepath.Clean(a) == filepath.Clean(b)
	}
	if st1, err1 := os.Stat(aa); err1 == nil {
		if st2, err2 := os.Stat(bb); err2 == nil {
			return os.SameFile(st1, st2)
		}
	}
	return strings.EqualFold(filepath.Clean(aa), filepath.Clean(bb))
}

func repoWorktrees(eng *runtime.Engine) (root string, list []team.WorktreeInfo, err error) {
	root, err = team.RepoRoot(eng.Cfg.Cwd)
	if err != nil {
		return "", nil, err
	}
	all, lerr := team.ListWorktrees(root)
	if lerr != nil {
		return root, nil, lerr
	}
	for _, wt := range all {
		if samePath(wt.Path, root) {
			continue
		}
		list = append(list, wt)
	}
	return root, list, nil
}

// currentWorktree returns the registered worktree whose path is the active cwd.
func currentWorktree(eng *runtime.Engine) (team.WorktreeInfo, bool) {
	_, list, err := repoWorktrees(eng)
	if err != nil {
		return team.WorktreeInfo{}, false
	}
	for _, wt := range list {
		if samePath(wt.Path, eng.Cfg.Cwd) {
			return wt, true
		}
	}
	return team.WorktreeInfo{}, false
}

// switchActiveWorktree moves the session (cwd, tool sandbox, agent registry)
// into path. It is used both by the panel and by cleanup when returning to root.
func switchActiveWorktree(eng *runtime.Engine, path string) error {
	if wt, ok := currentWorktree(eng); ok && samePath(path, wt.Path) {
		return nil
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	st, err := os.Stat(abs)
	if err != nil || !st.IsDir() {
		return fmt.Errorf(i18n.T("worktree 目录不存在：%s"), path)
	}
	old := eng.Cfg.Cwd
	if err := os.Chdir(abs); err != nil {
		return fmt.Errorf(i18n.T("进入 worktree 失败：%w"), err)
	}
	eng.Cfg.Cwd = abs
	if err := eng.RebuildAgent(); err != nil {
		_ = os.Chdir(old)
		eng.Cfg.Cwd = old
		_ = eng.RebuildAgent()
		return fmt.Errorf(i18n.T("切换 worktree 后重建工具注册失败：%w"), err)
	}
	return nil
}

func buildWorktreePicker(eng *runtime.Engine) *PickerState {
	p := &PickerState{
		Kind:  "worktree",
		Title: i18n.T("Worktree 管理"),
		Hint:  i18n.T("↑/↓ 选择 · Enter 切换/执行 · 新建时先输入名称 · Esc 关闭"),
	}
	root, list, err := repoWorktrees(eng)
	if err != nil {
		p.Items = append(p.Items, PickerItem{ID: "__list_error__", Label: i18n.T("无法读取 worktree 列表"), Detail: err.Error()})
	}
	if root != "" {
		mainLabel := i18n.T("主 checkout")
		if samePath(root, eng.Cfg.Cwd) {
			mainLabel += i18n.T(" · 当前")
		}
		p.Items = append(p.Items, PickerItem{ID: root, Label: mainLabel, Detail: root})
	}
	for _, wt := range list {
		label := wt.Branch
		if label == "" {
			label = i18n.T("(detached)")
		}
		if samePath(wt.Path, eng.Cfg.Cwd) {
			label += i18n.T(" · 当前")
		}
		p.Items = append(p.Items, PickerItem{ID: wt.Path, Label: label, Detail: wt.Path})
	}
	if len(list) == 0 {
		p.Items = append(p.Items, PickerItem{ID: "__empty__", Label: i18n.T("(尚无 linked worktree)"), Detail: ""})
	}
	p.Items = append(p.Items,
		PickerItem{ID: "__new__", Label: i18n.T("＋ 新建 worktree"), Detail: i18n.T("在下方输入名称后 Enter（留空 = default）")},
		PickerItem{ID: "__cleanup__", Label: i18n.T("🧹 清理当前 worktree"), Detail: i18n.T("删除当前 worktree 目录，保留分支")},
	)
	return p
}

func buildExitWorktreePicker(eng *runtime.Engine, wt team.WorktreeInfo) *PickerState {
	return &PickerState{
		Kind:  "exit_worktree",
		Title: i18n.T("退出前处理当前 worktree"),
		Hint:  i18n.T("↑/↓ 选择 · Enter 确认 · Esc 取消退出"),
		Items: []PickerItem{
			{ID: "keep", Label: i18n.T("保留 worktree 与分支（推荐）"), Detail: wt.Branch + " · " + wt.Path},
			{ID: "remove", Label: i18n.T("删除 worktree 目录（保留分支）"), Detail: wt.Path},
			{ID: "remove-branch", Label: i18n.T("删除 worktree 与分支（未合并内容会丢失）"), Detail: wt.Branch},
		},
	}
}

// handleWorktreeSelection applies a chosen panel action. quit reports that the
// TUI should exit after the action (only used by the exit prompt).
func handleWorktreeSelection(ctx context.Context, eng *runtime.Engine, m *Model, id, filter string) (quit bool) {
	switch id {
	case "__empty__", "__list_error__":
		return false
	case "__new__":
		name := sanitizeTUIWorktreeName(filter)
		wt, err := team.CreateWorktreeWithOptions(eng.Cfg.Cwd, eng.Cfg.DataDir, name, team.WorktreeOptions{
			BaseDir: worktreeBaseDir(eng),
			Branch:  "forge/" + name,
		})
		if err != nil {
			m.AppendEntry(RoleError, "", i18n.T("创建 worktree 失败：")+err.Error())
			return false
		}
		if wt == nil {
			m.AppendEntry(RoleError, "", i18n.T("当前目录不是 git 仓库或尚无提交，无法创建 worktree"))
			return false
		}
		if err := switchActiveWorktree(eng, wt.Path); err != nil {
			m.AppendEntry(RoleError, "", err.Error())
			return false
		}
		m.StatusNote = fmt.Sprintf(i18n.T("已进入 worktree %s（分支 %s）"), wt.Path, wt.Branch)
		m.AppendEntry(RoleNotice, "", m.StatusNote)
		return false
	case "__cleanup__":
		wt, ok := currentWorktree(eng)
		if !ok {
			m.AppendEntry(RoleNotice, "", i18n.T("当前不在 worktree 中，无需清理"))
			return false
		}
		root, err := team.RepoRoot(eng.Cfg.Cwd)
		if err != nil {
			m.AppendEntry(RoleError, "", i18n.T("解析仓库根目录失败：")+err.Error())
			return false
		}
		if err := switchActiveWorktree(eng, root); err != nil {
			m.AppendEntry(RoleError, "", err.Error())
			return false
		}
		h := &team.WorktreeHandle{RepoRoot: root, Path: wt.Path, Branch: wt.Branch}
		if err := h.CleanupWorktree(false); err != nil {
			m.AppendEntry(RoleError, "", i18n.T("清理 worktree 失败：")+err.Error())
			return false
		}
		m.StatusNote = fmt.Sprintf(i18n.T("已清理 worktree %s（分支 %s 保留）"), wt.Path, wt.Branch)
		m.AppendEntry(RoleNotice, "", m.StatusNote)
		return false
	case "keep", "remove", "remove-branch":
		wt, ok := currentWorktree(eng)
		if !ok {
			return true
		}
		root, _ := team.RepoRoot(wt.Path)
		if id != "keep" {
			if root == "" {
				root = eng.Cfg.Cwd
			}
			if err := switchActiveWorktree(eng, root); err != nil {
				m.AppendEntry(RoleError, "", err.Error())
				return false
			}
			h := &team.WorktreeHandle{RepoRoot: root, Path: wt.Path, Branch: wt.Branch}
			if err := h.CleanupWorktree(id == "remove-branch"); err != nil {
				m.AppendEntry(RoleError, "", i18n.T("清理 worktree 失败：")+err.Error())
				return false
			}
			if id == "remove-branch" {
				m.StatusNote = i18n.T("已删除 worktree 与分支：") + wt.Branch
			} else {
				m.StatusNote = i18n.T("已删除 worktree（分支保留）：") + wt.Branch
			}
			m.AppendEntry(RoleNotice, "", m.StatusNote)
		}
		_ = eng.Tree.Save(eng.Cfg.DataDir)
		return true
	default:
		// A registered worktree path: switch the session into it.
		if err := switchActiveWorktree(eng, id); err != nil {
			m.AppendEntry(RoleError, "", err.Error())
			return false
		}
		m.StatusNote = i18n.T("已切换到 worktree：") + id
		m.AppendEntry(RoleNotice, "", m.StatusNote)
		return false
	}
}

func renderWorktreeList(eng *runtime.Engine) string {
	root, list, err := repoWorktrees(eng)
	if err != nil {
		return i18n.T("无法读取 worktree 列表：") + err.Error()
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, i18n.T("Git worktree（仓库 %s）\n"), root)
	if samePath(root, eng.Cfg.Cwd) {
		fmt.Fprintf(&sb, "▸ %-28s %s\n", i18n.T("主 checkout"), root)
	} else {
		fmt.Fprintf(&sb, "  %-28s %s\n", i18n.T("主 checkout"), root)
	}
	if len(list) == 0 {
		sb.WriteString(i18n.T("  (尚无 linked worktree；使用 /worktree 面板或 forge -w 创建)"))
		return strings.TrimRight(sb.String(), "\n")
	}
	for _, wt := range list {
		marker := "  "
		if samePath(wt.Path, eng.Cfg.Cwd) {
			marker = "▸ "
		}
		branch := wt.Branch
		if branch == "" {
			branch = "(detached)"
		}
		fmt.Fprintf(&sb, "%s%-28s %s\n", marker, branch, wt.Path)
	}
	return strings.TrimRight(sb.String(), "\n")
}

// requestQuit returns true when the TUI may exit immediately. When the session
// is running inside a worktree, it opens the keep/delete prompt first.
func requestQuit(eng *runtime.Engine, m *Model) bool {
	if wt, ok := currentWorktree(eng); ok {
		m.Picker = buildExitWorktreePicker(eng, wt)
		m.StatusNote = i18n.T("退出前请选择当前 worktree 的处理方式")
		return false
	}
	_ = eng.Tree.Save(eng.Cfg.DataDir)
	return true
}
