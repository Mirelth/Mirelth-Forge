package runtime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
)

const (
	progressResumeSummaryBytes  = 900
	progressCheckpointLineBytes = 240
	progressCheckpointMaxLines  = 8
)

// ProgressResumeInfo is the lightweight view of an unarchived active workspace
// progress ledger shown by the TUI banner and /progress command.
type ProgressResumeInfo struct {
	Summary    string
	Path       string
	MirrorPath string
	Goal       string
	TodoCount  int
	DoneCount  int
}

func (e *Engine) progressAutoEnabled() bool {
	if e == nil || e.Guard == nil || e.Cfg.DataDir == "" || e.Cfg.Cwd == "" {
		return false
	}
	return session.ProgressAutoEnabled(e.Cfg.Interactive)
}

func (e *Engine) progressOptions() session.ProgressOptions {
	if e == nil {
		return session.ProgressOptions{}
	}
	return tools.ProgressWriteOptions(&e.Cfg)
}

func (e *Engine) progressSessionID() string {
	if e != nil && e.Tree != nil && strings.TrimSpace(e.Tree.ID) != "" {
		return strings.TrimSpace(e.Tree.ID)
	}
	return "session"
}

// initWorkspaceProgress detects an unarchived active progress ledger for a
// brand-new session (not /resume), arms the lightweight resume hint, and
// restores the Active Goal / todo checklist into session state.
func (e *Engine) initWorkspaceProgress() {
	if e == nil || !e.progressAutoEnabled() {
		return
	}
	if strings.TrimSpace(e.Cfg.ResumeSession) != "" {
		return
	}
	if e.Tree != nil && len(e.Tree.Nodes) > 0 {
		return
	}
	ledger, err := session.LoadProgress(e.Cfg.DataDir, e.Cfg.Cwd)
	if err != nil || ledger == nil {
		return
	}
	if strings.EqualFold(strings.TrimSpace(ledger.Status), session.ProgressStatusArchived) {
		return
	}
	summary := session.ProgressSummary(e.Cfg.DataDir, e.Cfg.Cwd, progressResumeSummaryBytes)
	if strings.TrimSpace(summary) == "" {
		return
	}
	if redacted, _ := security.RedactSecrets(summary); redacted != "" {
		summary = redacted
	}
	active, mirror := session.ProgressPaths(e.Cfg.DataDir, e.Cfg.Cwd)
	e.progressMu.Lock()
	e.progressResume = summary
	e.progressResumePath = active
	e.progressResumeMirror = mirror
	e.progressResumePending = true
	e.progressBannerVisible = true
	e.progressMu.Unlock()
	e.restoreProgressState(ledger)
}

func (e *Engine) restoreProgressState(l *session.ProgressLedger) {
	if l == nil {
		return
	}
	if e.Guard != nil && strings.TrimSpace(e.Guard.Goal()) == "" && len(l.ActiveGoal) > 0 {
		if goal := strings.TrimSpace(strings.Join(l.ActiveGoal, " ")); goal != "" {
			e.Guard.SetGoal(goal)
			e.progressRestoredGoal = goal
		}
	}
	if e.Todos != nil && len(e.Todos.List()) == 0 && len(l.Checklist) > 0 {
		items := progressChecklistToTodos(l.Checklist)
		if len(items) > 0 {
			e.Todos.Set(items)
			e.progressRestoredTodos = true
		}
	}
}

func progressChecklistToTodos(items []session.ProgressChecklistItem) []tools.TodoItem {
	out := make([]tools.TodoItem, 0, len(items))
	for _, it := range items {
		status := "pending"
		switch it.State {
		case session.ProgressStateDone:
			status = "done"
		case session.ProgressStateDoing:
			status = "in_progress"
		}
		if strings.TrimSpace(it.Text) == "" {
			continue
		}
		out = append(out, tools.TodoItem{ID: it.ID, Content: it.Text, Status: status})
	}
	return out
}

func progressTodosToChecklist(items []tools.TodoItem) []session.ProgressChecklistItem {
	out := make([]session.ProgressChecklistItem, 0, len(items))
	for _, it := range items {
		state := session.ProgressStateTodo
		switch it.Status {
		case "done":
			state = session.ProgressStateDone
		case "in_progress":
			state = session.ProgressStateDoing
		}
		if strings.TrimSpace(it.Content) == "" {
			continue
		}
		out = append(out, session.ProgressChecklistItem{State: state, ID: it.ID, Text: it.Content})
	}
	return out
}

// ProgressResumeInfo returns the TUI banner payload while the resume banner is
// still visible for this session.
func (e *Engine) ProgressResumeInfo() (ProgressResumeInfo, bool) {
	if e == nil {
		return ProgressResumeInfo{}, false
	}
	e.progressMu.Lock()
	visible := e.progressBannerVisible
	pending := e.progressResumePending
	summary := e.progressResume
	path := e.progressResumePath
	mirror := e.progressResumeMirror
	e.progressMu.Unlock()
	if !visible || !pending || strings.TrimSpace(summary) == "" {
		return ProgressResumeInfo{}, false
	}
	if !session.ProgressExists(e.Cfg.DataDir, e.Cfg.Cwd) {
		return ProgressResumeInfo{}, false
	}
	info := ProgressResumeInfo{Summary: summary, Path: path, MirrorPath: mirror}
	if e.Guard != nil {
		info.Goal = e.Guard.Goal()
	}
	if e.Todos != nil {
		for _, it := range e.Todos.List() {
			info.TodoCount++
			if it.Status == "done" {
				info.DoneCount++
			}
		}
	}
	return info, true
}

// takeProgressResumeHint consumes the one-time resume hint for the first turn.
func (e *Engine) takeProgressResumeHint() string {
	if e == nil {
		return ""
	}
	e.progressMu.Lock()
	pending := e.progressResumePending
	summary := e.progressResume
	path := e.progressResumePath
	if pending {
		e.progressResumePending = false
		e.progressBannerVisible = false
	}
	e.progressMu.Unlock()
	if !pending || strings.TrimSpace(summary) == "" {
		return ""
	}
	if !session.ProgressExists(e.Cfg.DataDir, e.Cfg.Cwd) {
		return ""
	}
	if e.Guard != nil && config.NormalizeToolSearchMode(e.Cfg.ToolSearchMode) != config.ToolSearchModeProxy {
		e.Guard.RevealTool(tools.ProgressNoteToolName)
	}
	return buildWorkspaceProgressResumeBlock(path, summary)
}

func buildWorkspaceProgressResumeBlock(path, summary string) string {
	summary = strings.TrimSpace(summary)
	if redacted, _ := security.RedactSecrets(summary); redacted != "" {
		summary = strings.TrimSpace(redacted)
	}
	var sb strings.Builder
	sb.WriteString("<workspace-progress-resume>\n")
	sb.WriteString("检测到上次会话未归档的工作区进度账本。以下仅注入轻量摘要与路径（完整账本请调用 progress_note(action=\"read\") 或直接读取路径）：\n")
	if path != "" && !strings.Contains(summary, path) {
		fmt.Fprintf(&sb, "Path: %s\n", path)
	}
	sb.WriteString(summary)
	if !strings.HasSuffix(summary, "\n") {
		sb.WriteByte('\n')
	}
	sb.WriteString("请先确认是否从上次断点继续，避免重复已完成的工作；若当前任务与上次无关，请说明并忽略该提示。\n")
	sb.WriteString("</workspace-progress-resume>")
	return sb.String()
}

// AcceptProgressResume hides the top banner while keeping the resume hint armed
// for the next user message (user chose "继续").
func (e *Engine) AcceptProgressResume() string {
	if e == nil {
		return ""
	}
	e.progressMu.Lock()
	defer e.progressMu.Unlock()
	e.progressBannerVisible = false
	if strings.TrimSpace(e.progressResume) != "" && session.ProgressExists(e.Cfg.DataDir, e.Cfg.Cwd) {
		e.progressResumePending = true
	} else {
		e.progressResumePending = false
	}
	return e.progressResume
}

// IgnoreProgressResume dismisses the resume banner and suppresses the first-turn
// hint for this session without touching the ledger file (user chose "忽略").
func (e *Engine) IgnoreProgressResume() {
	if e == nil {
		return
	}
	e.progressMu.Lock()
	e.progressBannerVisible = false
	e.progressResumePending = false
	e.progressMu.Unlock()
	e.clearRestoredProgressState()
}

func (e *Engine) clearRestoredProgressState() {
	if e == nil {
		return
	}
	if e.Guard != nil && e.progressRestoredGoal != "" && e.Guard.Goal() == e.progressRestoredGoal {
		e.Guard.SetGoal("")
	}
	if e.progressRestoredTodos && e.Todos != nil {
		e.Todos.Set(nil)
	}
	e.progressRestoredGoal = ""
	e.progressRestoredTodos = false
}

func (e *Engine) clearProgressResumeMarks() {
	if e == nil {
		return
	}
	e.progressMu.Lock()
	e.progressBannerVisible = false
	e.progressResumePending = false
	e.progressResume = ""
	e.progressMu.Unlock()
}

// ArchiveWorkspaceProgress atomically archives the active ledger (and removes
// the active file plus mirror) and clears resume state for this session.
func (e *Engine) ArchiveWorkspaceProgress() (string, error) {
	if e == nil {
		return "", errors.New("当前没有活跃引擎")
	}
	archivePath, err := session.ArchiveProgress(e.Cfg.DataDir, e.Cfg.Cwd, e.progressOptions())
	if err != nil {
		return "", err
	}
	e.clearProgressResumeMarks()
	e.clearRestoredProgressState()
	return archivePath, nil
}

// CompleteWorkspaceProgress marks the ledger done, appends a trail entry, then
// atomically archives it (/progress done).
func (e *Engine) CompleteWorkspaceProgress() (string, error) {
	if e == nil {
		return "", errors.New("当前没有活跃引擎")
	}
	if !session.ProgressExists(e.Cfg.DataDir, e.Cfg.Cwd) {
		return "", session.ErrProgressNotFound
	}
	if _, err := session.UpdateProgress(e.Cfg.DataDir, e.Cfg.Cwd, session.ProgressPatch{
		Status:  session.ProgressStatusDone,
		Session: e.progressSessionID(),
		Trail:   "用户确认任务完成",
	}, e.progressOptions()); err != nil {
		return "", err
	}
	return e.ArchiveWorkspaceProgress()
}

// WorkspaceProgressText returns the active ledger content (redacted) with its
// path and an existing mirror path when present.
func (e *Engine) WorkspaceProgressText() (string, error) {
	if e == nil {
		return "", errors.New("当前没有活跃引擎")
	}
	active, mirror := session.ProgressPaths(e.Cfg.DataDir, e.Cfg.Cwd)
	if active == "" {
		return "", errors.New("未设置数据目录或工作目录")
	}
	raw, err := os.ReadFile(active)
	if err != nil {
		if os.IsNotExist(err) {
			return "", session.ErrProgressNotFound
		}
		return "", err
	}
	text := string(raw)
	if redacted, _ := security.RedactSecrets(text); redacted != "" {
		text = redacted
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "Path: %s\n", active)
	if mirror != "" {
		if info, merr := os.Stat(mirror); merr == nil && info.Mode().IsRegular() {
			fmt.Fprintf(&sb, "Mirror: %s\n", mirror)
		}
	}
	sb.WriteString(strings.TrimRight(text, "\n"))
	return sb.String(), nil
}

// EnsureWorkspaceProgressForEdit creates an empty active ledger when missing and
// returns its path for /progress edit.
func (e *Engine) EnsureWorkspaceProgressForEdit() (string, error) {
	if e == nil {
		return "", errors.New("当前没有活跃引擎")
	}
	active, _ := session.ProgressPaths(e.Cfg.DataDir, e.Cfg.Cwd)
	if active == "" {
		return "", errors.New("未设置数据目录或工作目录")
	}
	if !session.ProgressExists(e.Cfg.DataDir, e.Cfg.Cwd) {
		if _, err := session.UpdateProgress(e.Cfg.DataDir, e.Cfg.Cwd, session.ProgressPatch{Status: session.ProgressStatusActive}, e.progressOptions()); err != nil {
			return "", err
		}
	}
	return active, nil
}

// SyncWorkspaceProgressGoal mirrors /goal into the active ledger.
func (e *Engine) SyncWorkspaceProgressGoal(goal string, clear bool) {
	if e == nil || e.Guard == nil || !e.progressAutoEnabled() {
		return
	}
	tools.SyncGoalProgress(&e.Cfg, goal, clear)
}

func (e *Engine) syncProgressGoalFromGuard() {
	if e == nil || e.Guard == nil || !e.progressAutoEnabled() {
		return
	}
	goal := strings.TrimSpace(e.Guard.Goal())
	if goal == "" {
		return
	}
	if ledger, err := session.LoadProgress(e.Cfg.DataDir, e.Cfg.Cwd); err == nil && ledger != nil {
		if strings.TrimSpace(strings.Join(ledger.ActiveGoal, " ")) == goal {
			return
		}
	}
	tools.SyncGoalProgress(&e.Cfg, goal, false)
}

// ProgressEditLauncher opens a progress ledger path in an external editor.
// launched=false reports that no editor was invoked and the caller should show
// the path hint instead.
type ProgressEditLauncher func(ctx context.Context, path string) (launched bool, err error)

// SetProgressEditLauncher installs the /progress edit hook for the active
// surface. Line-mode CLI registers $VISUAL/$EDITOR launching; surfaces that
// own the raw terminal (Tern/TUI) leave it nil so /progress edit returns a
// clear manual-open path hint.
func (e *Engine) SetProgressEditLauncher(fn ProgressEditLauncher) {
	if e == nil {
		return
	}
	e.progressMu.Lock()
	e.progressEditLauncher = fn
	e.progressMu.Unlock()
}

func (e *Engine) launchProgressEdit(ctx context.Context, path string) (bool, error) {
	e.progressMu.Lock()
	fn := e.progressEditLauncher
	e.progressMu.Unlock()
	if fn == nil {
		return false, nil
	}
	return fn(ctx, path)
}

// progressEditorInteractive is overridable in tests.
var progressEditorInteractive = InteractiveStdin

// resolveProgressEditor returns the configured external editor command
// ($VISUAL wins over $EDITOR), or "" when neither is set.
func resolveProgressEditor() string {
	if ed := strings.TrimSpace(os.Getenv("VISUAL")); ed != "" {
		return ed
	}
	return strings.TrimSpace(os.Getenv("EDITOR"))
}

// launchProgressEditor runs the user's $VISUAL/$EDITOR on path with inherited
// terminal streams. It declines when no editor is configured or stdin is not
// an interactive terminal, letting callers fall back to a path hint.
func launchProgressEditor(ctx context.Context, path string) (bool, error) {
	editor := resolveProgressEditor()
	if editor == "" || path == "" || !progressEditorInteractive() {
		return false, nil
	}
	parts := strings.Fields(editor)
	if len(parts) == 0 {
		return false, nil
	}
	args := append(append([]string(nil), parts[1:]...), path)
	cmd := exec.CommandContext(ctx, parts[0], args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return true, err
	}
	return true, nil
}

// HandleProgressSlash implements /progress [show|edit|done|archive].
func (e *Engine) HandleProgressSlash(ctx context.Context, arg string) (string, error) {
	if e == nil {
		return "", errors.New("当前没有活跃引擎")
	}
	fields := strings.Fields(strings.TrimSpace(arg))
	sub := "show"
	if len(fields) > 0 {
		sub = strings.ToLower(fields[0])
	}
	switch sub {
	case "", "show", "status":
		text, err := e.WorkspaceProgressText()
		if errors.Is(err, session.ErrProgressNotFound) {
			return i18n.T("当前没有活跃工作区进度账本（可用 progress_note(action=\"update\") 或 /goal 创建）。"), nil
		}
		if err != nil {
			return "", err
		}
		return text, nil
	case "edit":
		path, err := e.EnsureWorkspaceProgressForEdit()
		if err != nil {
			return "", err
		}
		launched, lerr := e.launchProgressEdit(ctx, path)
		if lerr != nil {
			return fmt.Sprintf(i18n.T("打开外部编辑器失败：%v\n请手动编辑工作区进度账本：%s"), lerr, path), nil
		}
		if launched {
			return fmt.Sprintf(i18n.T("✓ 已通过 $VISUAL/$EDITOR 编辑工作区进度账本：%s"), path), nil
		}
		return fmt.Sprintf(i18n.T("请手动编辑工作区进度账本：%s（行模式 /progress edit 会调用 $VISUAL/$EDITOR；当前界面或环境未唤起外部编辑器）"), path), nil
	case "done":
		archivePath, err := e.CompleteWorkspaceProgress()
		if errors.Is(err, session.ErrProgressNotFound) {
			return i18n.T("当前没有活跃工作区进度账本可归档。"), nil
		}
		if err != nil {
			return "", err
		}
		return fmt.Sprintf(i18n.T("✓ 已标记完成并原子归档工作区进度账本：%s"), archivePath), nil
	case "archive":
		archivePath, err := e.ArchiveWorkspaceProgress()
		if errors.Is(err, session.ErrProgressNotFound) {
			return i18n.T("当前没有活跃工作区进度账本可归档。"), nil
		}
		if err != nil {
			return "", err
		}
		return fmt.Sprintf(i18n.T("✓ 已归档并移除活跃工作区进度账本：%s"), archivePath), nil
	default:
		return i18n.T("用法：/progress [show|edit|done|archive]"), nil
	}
}

type progressMDPSection struct {
	title string
	lines []string
}

func parseProgressMarkdownSections(text string) []progressMDPSection {
	var secs []progressMDPSection
	cur := -1
	for _, raw := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "## ") {
			secs = append(secs, progressMDPSection{title: strings.TrimSpace(strings.TrimPrefix(line, "## "))})
			cur = len(secs) - 1
			continue
		}
		if cur < 0 || line == "" || strings.HasPrefix(line, "# ") {
			continue
		}
		cleaned := strings.TrimSpace(strings.TrimPrefix(line, "-"))
		if cleaned == "" || isProgressPlaceholderLine(cleaned) {
			continue
		}
		secs[cur].lines = append(secs[cur].lines, cleaned)
	}
	return secs
}

func isProgressPlaceholderLine(line string) bool {
	line = strings.TrimSpace(line)
	if line == "" {
		return true
	}
	return strings.HasPrefix(line, "（") || strings.HasPrefix(line, "(无")
}

func progressSectionLines(secs []progressMDPSection, keywords ...string) []string {
	var out []string
	for _, sec := range secs {
		title := strings.ToLower(sec.title)
		matched := false
		for _, kw := range keywords {
			if strings.Contains(title, strings.ToLower(kw)) {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		out = append(out, sec.lines...)
	}
	return out
}

func progressCompactJoin(lines []string, maxItems, maxBytes int) string {
	if len(lines) == 0 {
		return ""
	}
	if maxItems > 0 && len(lines) > maxItems {
		lines = lines[:maxItems]
	}
	var parts []string
	for _, line := range lines {
		line = oneLine(line, 120)
		if line != "" {
			parts = append(parts, line)
		}
	}
	joined := strings.Join(parts, "; ")
	return handoffTruncateBytes(joined, maxBytes)
}

func normalizeProgressCompare(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	for _, prefix := range []string{"决策:", "已验证:", "已改文件:", "事实:", "下一步:", "待办:"} {
		if strings.HasPrefix(s, prefix) {
			s = strings.TrimSpace(strings.TrimPrefix(s, prefix))
			break
		}
	}
	return s
}

func progressNewUniqueLines(existing, candidates []string, limit int) []string {
	seen := map[string]bool{}
	for _, line := range existing {
		if key := normalizeProgressCompare(line); key != "" {
			seen[key] = true
		}
	}
	out := make([]string, 0, len(candidates))
	for _, line := range candidates {
		line = oneLine(strings.TrimSpace(line), progressCheckpointLineBytes)
		if line == "" {
			continue
		}
		if redacted, _ := security.RedactSecrets(line); redacted != "" {
			line = redacted
		}
		key := normalizeProgressCompare(line)
		if key == "" || seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, line)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out
}

func (e *Engine) progressGoalForCheckpoint(ledger *session.ProgressLedger) string {
	if ledger != nil && len(ledger.ActiveGoal) > 0 {
		return ""
	}
	if e != nil && e.Guard != nil {
		if goal := strings.TrimSpace(e.Guard.Goal()); goal != "" {
			return goal
		}
	}
	return ""
}

func (e *Engine) progressChecklistForCheckpoint(ledger *session.ProgressLedger) []session.ProgressChecklistItem {
	if ledger != nil && len(ledger.Checklist) > 0 {
		return nil
	}
	if e == nil || e.Todos == nil {
		return nil
	}
	items := progressTodosToChecklist(e.Todos.List())
	if len(items) == 0 {
		return nil
	}
	return items
}

// checkpointProgressFromCompact deposits changed files, decisions, verified
// results and remaining steps into the ledger when Compact runs.
func (e *Engine) checkpointProgressFromCompact(summary, focus string, compactedNodes, savedTokens int) {
	if e == nil || !e.progressAutoEnabled() || strings.TrimSpace(summary) == "" {
		return
	}
	ledger, err := session.LoadProgress(e.Cfg.DataDir, e.Cfg.Cwd)
	if err != nil {
		ledger = nil
	}
	secs := parseProgressMarkdownSections(summary)
	files := progressSectionLines(secs, "已修改文件", "files")
	decisions := progressSectionLines(secs, "架构决策", "决策", "decision")
	verified := progressSectionLines(secs, "已验证", "测试结果", "verified", "test")
	steps := progressSectionLines(secs, "未完成", "阻塞", "下一步", "todo", "blocker", "next")

	var candFindings []string
	if joined := progressCompactJoin(files, 4, 300); joined != "" {
		candFindings = append(candFindings, "已改文件: "+joined)
	}
	for _, line := range decisions {
		candFindings = append(candFindings, "决策: "+line)
	}
	for _, line := range verified {
		candFindings = append(candFindings, "已验证: "+line)
	}
	var candBlockers []string
	for _, line := range steps {
		candBlockers = append(candBlockers, "下一步: "+line)
	}
	if e.Todos != nil {
		for _, it := range e.Todos.List() {
			if it.Status == "done" || it.Status == "completed" {
				continue
			}
			if strings.TrimSpace(it.Content) != "" {
				candBlockers = append(candBlockers, "待办: "+it.Content)
			}
		}
	}
	var existingFindings, existingBlockers []string
	if ledger != nil {
		existingFindings = ledger.Findings
		existingBlockers = ledger.Blockers
	}
	findings := progressNewUniqueLines(existingFindings, candFindings, progressCheckpointMaxLines)
	blockers := progressNewUniqueLines(existingBlockers, candBlockers, progressCheckpointMaxLines)

	cp := session.ProgressCheckpoint{
		Session:     e.progressSessionID(),
		Summary:     fmt.Sprintf("compact: 压缩 %d 条消息，释放约 %d tokens", compactedNodes, savedTokens),
		AddFindings: findings,
		AddBlockers: blockers,
	}
	if focus = strings.TrimSpace(focus); focus != "" {
		cp.Summary += "（重点：" + oneLine(focus, 80) + "）"
	}
	if goal := e.progressGoalForCheckpoint(ledger); goal != "" {
		cp.ActiveGoal = &goal
	}
	cp.Checklist = e.progressChecklistForCheckpoint(ledger)
	_, _ = session.CheckpointProgress(e.Cfg.DataDir, e.Cfg.Cwd, cp, e.progressOptions())
}

// checkpointProgressFromTurnFiles appends newly touched files to an already
// active workspace progress ledger at turn end with zero LLM cost.
func (e *Engine) checkpointProgressFromTurnFiles(files []string) {
	if e == nil || !e.progressAutoEnabled() || len(files) == 0 {
		return
	}
	if !session.ProgressExists(e.Cfg.DataDir, e.Cfg.Cwd) {
		return
	}
	ledger, err := session.LoadProgress(e.Cfg.DataDir, e.Cfg.Cwd)
	if err != nil || ledger == nil {
		return
	}
	joined := progressCompactJoin(files, 6, 300)
	if joined == "" {
		return
	}
	findings := progressNewUniqueLines(ledger.Findings, []string{"已改文件: " + joined}, 1)
	if len(findings) == 0 {
		return
	}
	_, _ = session.CheckpointProgress(e.Cfg.DataDir, e.Cfg.Cwd, session.ProgressCheckpoint{
		Session:     e.progressSessionID(),
		Summary:     fmt.Sprintf("turn: 修改 %d 个文件", len(files)),
		AddFindings: findings,
	}, e.progressOptions())
}

func (e *Engine) checkpointProgressFromTurnHandoff(hs *turnHandoffState) {
	if e == nil || hs == nil || !e.progressAutoEnabled() {
		return
	}
	obs, _ := hs.snapshotObservations()
	cwd := strings.TrimSpace(e.Cfg.Cwd)
	var files []string
	seen := map[string]bool{}
	for _, o := range obs {
		if !o.Completed || o.IsError || !handoffCanMutateWorkspace(o.Name) {
			continue
		}
		for _, target := range handoffModifiedTargetsIn(cwd, o.Name, o.Args) {
			if target == "" || seen[target] {
				continue
			}
			seen[target] = true
			files = append(files, target)
		}
	}
	e.checkpointProgressFromTurnFiles(files)
}

// checkpointProgressFromHandoff deposits the structured handoff checkpoint into
// the ledger when applyTurnHandoff runs.
func (e *Engine) checkpointProgressFromHandoff(summary string, handoffIndex int) {
	if e == nil || !e.progressAutoEnabled() || strings.TrimSpace(summary) == "" {
		return
	}
	ledger, err := session.LoadProgress(e.Cfg.DataDir, e.Cfg.Cwd)
	if err != nil {
		ledger = nil
	}
	secs := parseProgressMarkdownSections(summary)
	goals := progressSectionLines(secs, "原始目标", "当前目标", "目标", "goal")
	files := progressSectionLines(secs, "已修改文件", "files")
	facts := progressSectionLines(secs, "已确认事实", "已验证", "事实", "facts")
	steps := progressSectionLines(secs, "剩余步骤", "下一步", "未完成", "blocker", "next")

	var candFindings []string
	if joined := progressCompactJoin(files, 4, 300); joined != "" {
		candFindings = append(candFindings, "已改文件: "+joined)
	}
	for _, line := range facts {
		candFindings = append(candFindings, "事实: "+line)
	}
	var candBlockers []string
	for _, line := range steps {
		candBlockers = append(candBlockers, "下一步: "+line)
	}
	if e.Todos != nil {
		for _, it := range e.Todos.List() {
			if it.Status == "done" || it.Status == "completed" {
				continue
			}
			if strings.TrimSpace(it.Content) != "" && !strings.HasPrefix(strings.TrimSpace(it.Content), "继续完成原始目标") {
				candBlockers = append(candBlockers, "待办: "+it.Content)
			}
		}
	}
	var existingFindings, existingBlockers []string
	if ledger != nil {
		existingFindings = ledger.Findings
		existingBlockers = ledger.Blockers
	}
	findings := progressNewUniqueLines(existingFindings, candFindings, progressCheckpointMaxLines)
	blockers := progressNewUniqueLines(existingBlockers, candBlockers, progressCheckpointMaxLines)

	cp := session.ProgressCheckpoint{
		Session:     e.progressSessionID(),
		Summary:     fmt.Sprintf("handoff #%d: 上下文检查点交接", handoffIndex),
		AddFindings: findings,
		AddBlockers: blockers,
	}
	if goal := e.progressGoalForCheckpoint(ledger); goal != "" {
		cp.ActiveGoal = &goal
	} else if ledger == nil && len(goals) > 0 {
		if goal := strings.TrimSpace(goals[0]); goal != "" {
			cp.ActiveGoal = &goal
		}
	}
	cp.Checklist = e.progressChecklistForCheckpoint(ledger)
	_, _ = session.CheckpointProgress(e.Cfg.DataDir, e.Cfg.Cwd, cp, e.progressOptions())
}
