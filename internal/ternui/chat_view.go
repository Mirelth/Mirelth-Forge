package ternui

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/team"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
	"github.com/stencil-hq/tern/sdk/go/tern"
	"github.com/stencil-hq/tern/sdk/go/tern/ui"
)

func (a *chatApp) render() {
	if a.sf == nil {
		return
	}
	_ = a.sf.Render(a.view())
}

func (a *chatApp) view() tern.View {
	a.mu.Lock()
	defer a.mu.Unlock()

	var main tern.Nodes

	if a.progressResume != nil && a.eng != nil {
		main = append(main, a.progressBannerCard())
	}

	if len(a.messages) == 0 && len(a.tools) == 0 && !a.showTree {
		versionText := fmt.Sprintf("%s / %s", a.eng.Cfg.Provider, a.eng.Cfg.Model)
		if a.version != "" {
			versionText = fmt.Sprintf("%s · %s", a.version, versionText)
		}
		main = append(main,
			ui.Card{
				Common: ui.Common{Key: "welcome", Role: "omp.welcome"},
				Children: ui.Nodes(
					ui.Row{
						Common: ui.Common{Key: "lockup", Role: "omp.welcome.lockup"},
						Align:  ui.AlignCenter,
						Gap:    ui.GapMD,
						Children: ui.Nodes(
							ui.Image{
								Common:  ui.Common{Key: "logo", Role: "omp.welcome.logo"},
								Builtin: "forge",
								Alt:     "Forge",
								W:       52,
								H:       45,
							},
							ui.Col{
								Common: ui.Common{Key: "mark", Role: "omp.welcome.mark"},
								Children: ui.Nodes(
									ui.Text{
										Common: ui.Common{Key: "wordmark", Role: "omp.welcome.wordmark"},
										Spans:  []ui.Span{{T: "Forge", S: "strong"}},
										Wrap:   ui.WrapNone,
									},
									ui.Text{
										Common: ui.Common{Key: "version", Role: "omp.welcome.version"},
										Spans:  []ui.Span{{T: versionText, S: "dim"}},
										Wrap:   ui.WrapNone,
									},
								),
							},
						),
					},
					ui.Row{
						Common: ui.Common{Key: "tip", Role: "omp.welcome.tip"},
						Align:  ui.AlignStart,
						Gap:    ui.GapSM,
						Children: ui.Nodes(
							ui.Icon{
								Common: ui.Common{Key: "icon", Role: "omp.welcome.tip-icon"},
								Name:   ui.IconLightbulb,
							},
							ui.Text{
								Common: ui.Common{Key: "text", Role: "omp.welcome.tip-text"},
								Text:   "输入问题或 /help 开始；Ctrl+P 切换 Plan/Build，Ctrl+T 展开思考",
								Wrap:   ui.WrapWord,
							},
						),
					},
					ui.Suggestions{
						Common: ui.Common{
							Key: "starter",
							OnActivate: func(ev *tern.Activate) {
								if text := strings.TrimSpace(ev.Item); text != "" {
									a.handleSubmit(text)
								}
							},
						},
						Variant: ui.SuggestChips,
						Items: []ui.Suggestion{
							{ID: "解释当前项目结构", Text: "解释当前项目结构"},
							{ID: "检查 git 改动与风险", Text: "检查 git 改动与风险"},
							{ID: "运行测试并定位失败", Text: "运行测试并定位失败"},
						},
					},
				),
			},
		)
	}

	for _, m := range a.messages {
		if m.user {
			main = append(main, ui.Message{
				CommonWithoutActions: ui.CommonWithoutActions{Key: m.key},
				Side:                 ui.MessageEnd,
				Variant:              ui.MessageAuto,
				Children:             ui.Nodes(ui.Md{Text: m.text}),
			})
			continue
		}
		for _, t := range m.tools {
			main = append(main, a.renderToolCard(t))
		}
		var body []tern.Element
		if strings.TrimSpace(m.reasoning) != "" {
			open := a.showThinking
			lines := len(strings.Split(strings.TrimRight(m.reasoning, "\n"), "\n"))
			title := ui.T(fmt.Sprintf("思考过程（%d 行）", lines))
			body = append(body, ui.Trace{
				CommonWithoutTitle: ui.CommonWithoutTitle{
					Key: m.key + "-th",
					OnToggle: func(*tern.Toggle) {
						a.mu.Lock()
						a.showThinking = !a.showThinking
						a.mu.Unlock()
						a.render()
					},
				},
				Variant:  ui.TraceCard,
				Title:    title,
				Open:     &open,
				Children: ui.Nodes(ui.Md{Text: m.reasoning}),
			})
		}
		if m.text != "" || m.streaming {
			txt := m.text
			if txt == "" && m.streaming {
				txt = "…"
			}
			body = append(body, ui.Md{
				Text:   txt,
				Stream: m.streaming,
			})
		}
		if len(body) > 0 {
			main = append(main, ui.Message{
				CommonWithoutActions: ui.CommonWithoutActions{Key: m.key},
				Side:                 ui.MessageStart,
				Variant:              ui.MessageAuto,
				Author:               "Forge",
				Children:             body,
			})
		}
	}

	for _, t := range a.tools {
		main = append(main, a.renderToolCard(t))
	}

	for _, w := range a.agents {
		st := ui.AgentPending
		switch w.Status {
		case team.StatusRunning:
			st = ui.AgentRunning
		case team.StatusCompleted:
			st = ui.AgentDone
		case team.StatusFailed:
			st = ui.AgentFailed
		case team.StatusCancelled:
			st = ui.AgentAborted
		}
		row := ui.Agent{
			Common:   ui.Common{Key: "ag-" + w.ID},
			Name:     w.Name,
			Agent:    w.Role,
			Task:     ui.T(w.Task),
			Model:    w.Model,
			Thinking: w.Thinking,
			Status:   st,
			Badges:   agentBadges(w),
		}
		if stats := agentStats(w, st); stats != nil {
			row.Stats = stats
		}
		main = append(main, row)
	}

	if a.perm != nil {
		p := a.perm.prompt
		main = append(main, ui.Tool{
			CommonWithoutTitle: ui.CommonWithoutTitle{
				Key: "perm-card",
				OnAction: map[string]func(*tern.Action){
					"allow":  func(*tern.Action) { a.resolvePermission(tools.ChoiceYes) },
					"always": func(*tern.Action) { a.resolvePermission(tools.ChoiceAlways) },
					"deny":   func(*tern.Action) { a.resolvePermission(tools.ChoiceNo) },
				},
			},
			Name:    p.ToolName,
			Title:   ui.T("需要授权 · " + p.ToolName),
			Target:  ui.T(p.Detail),
			Status:  ui.Asking,
			Confirm: ui.ConfirmCard,
			Ask: &ui.ToolAsk{
				Text:   "允许执行此操作？（y 允许 / a 始终允许 / n 拒绝）",
				Allow:  "允许一次",
				Always: ui.AlwaysSays("始终允许"),
				Deny:   "拒绝",
			},
			Children: ui.Nodes(ui.Text{Text: p.Preview}),
		})
	}

	if len(a.todos) > 0 {
		items := make([]ui.Todo, 0, len(a.todos))
		for _, it := range a.todos {
			st := ui.TodoPending
			switch it.Status {
			case "in_progress":
				st = ui.TodoActive
			case "done":
				st = ui.TodoDone
			}
			items = append(items, ui.Todo{
				ID:     it.ID,
				Text:   ui.T(it.Content),
				Status: st,
			})
		}
		main = append(main, ui.Checklist{
			Common: ui.Common{Key: "todos"},
			Mode:   ui.ChecklistHUD,
			Phases: []ui.Phase{{
				ID:    "p1",
				Title: ui.T("任务清单"),
				Items: items,
			}},
		})
	}

	if a.ask != nil {
		q := a.ask.req
		choices := make([]ui.Choice, 0, len(q.Options))
		for _, opt := range q.Options {
			choices = append(choices, ui.Choice{
				Value:  opt.Label,
				Label:  opt.Label,
				Detail: opt.Description,
			})
		}
		answers := a.ask.answers
		main = append(main, ui.Questions{
			Common: ui.Common{
				Key: "ask-card",
				OnChange: func(ev *tern.Change) {
					val := strings.TrimSpace(fmt.Sprint(ev.Value))
					if val == "" {
						return
					}
					idx := -1
					for i, opt := range q.Options {
						if opt.Label == val {
							idx = i
							break
						}
					}
					a.resolveAsk(askUserReply{resp: tools.AskUserResponse{
						Answer:        val,
						SelectedIndex: idx,
						FreeText:      idx < 0,
					}})
				},
				OnAction: map[string]func(*tern.Action){
					"submit": func(ev *tern.Action) {
						val := ""
						if m, ok := ev.Value.(map[string]any); ok {
							if v, ok := m["q1"]; ok {
								val = strings.TrimSpace(fmt.Sprint(v))
							}
						} else if ev.Value != nil {
							val = strings.TrimSpace(fmt.Sprint(ev.Value))
						}
						if val == "" {
							return
						}
						idx := -1
						for i, opt := range q.Options {
							if opt.Label == val {
								idx = i
								break
							}
						}
						a.resolveAsk(askUserReply{resp: tools.AskUserResponse{
							Answer:        val,
							SelectedIndex: idx,
							FreeText:      idx < 0,
						}})
					},
				},
			},
			Variant: ui.QuestionsInline,
			Answers: answers,
			Items: []ui.Question{{
				ID:      "q1",
				Prompt:  q.Question,
				Choices: choices,
				Other:   &ui.Other{Placeholder: "输入自定义回答…"},
			}},
		})
	}

	if a.showTree && a.eng != nil && a.eng.Tree != nil {
		main = append(main, buildTreeCard(a.eng.Tree, a.selectedNode, func(id string) {
			a.mu.Lock()
			a.selectedNode = id
			a.mu.Unlock()
			a.render()
		}, func(id string) {
			if err := a.eng.Tree.Checkout(id); err == nil {
				a.loadMessagesFromTree()
				a.mu.Lock()
				a.showTree = false
				a.mu.Unlock()
				a.emitResume()
				a.render()
			}
		}))
	}

	if a.notice != "" {
		main = append(main, ui.Text{
			Common: ui.Common{Key: "notice", Tone: a.noticeTone},
			Text:   a.notice,
		})
	}

	cursor := len(utf16.Encode(a.draft[:a.cursor]))
	placeholder := "输入问题、@文件 或 /命令（Enter 发送，Ctrl+P 切模式，Ctrl+D 退出）"
	if a.busy {
		placeholder = "思考中… 输入内容按 Enter 可实时纠偏（Ctrl+C 中止）"
	} else if a.ask != nil {
		placeholder = "输入自定义回答后按 Enter（Esc 取消）"
	}
	var edProps map[string]any
	if a.holdEnabled {
		edProps = map[string]any{"hold": []string{"space"}}
	}
	editor := ui.Editor{
		Common: ui.Common{
			Key:   "ed",
			Props: edProps,
			OnEdit: func(ev *tern.Edit) {
				a.mu.Lock()
				a.pushUndoLocked()
				a.draft, a.cursor = applyUTF16Edit(a.draft, ev.From, ev.To, ev.Text, ev.Cursor)
				a.mu.Unlock()
				a.render()
			},
			OnUndo: func(*tern.Undo) {
				a.mu.Lock()
				if len(a.undoStack) > 0 {
					last := a.undoStack[len(a.undoStack)-1]
					a.undoStack = a.undoStack[:len(a.undoStack)-1]
					a.draft, a.cursor = last.text, last.cursor
				}
				a.mu.Unlock()
				a.render()
			},
			OnSend: func(s *tern.Send) {
				a.handleSubmit(s.Text)
			},
		},
		Field: ui.Field{
			Text:   string(a.draft),
			Cursor: &cursor,
			// Ghost is the dim completion of the draft's last /command or
			// @file token; Tab accepts it. The scan is bounded to one cwd
			// directory level, so it stays cheap inside the render lock.
			Ghost:       completionGhost(string(a.draft), a.completionCwd()),
			Sendable:    true,
			Placeholder: ui.T(placeholder),
			Prompt:      []ui.Span{{T: "❯ ", S: "accent"}},
		},
		MaxLines: 8,
	}

	st := a.eng.UsageSnapshot()
	branch := "main"
	if a.eng.Tree != nil {
		_, branch, _ = a.eng.Tree.SnapshotMeta()
	}
	segs := ui.Nodes(
		ui.Seg{
			Common: ui.Common{
				Key: "seg-model",
				OnClick: func(*tern.Action) {
					a.mu.Lock()
					if a.activePicker == "model" {
						a.activePicker = ""
					} else {
						a.activePicker = "model"
						a.pickerQuery = ""
					}
					a.mu.Unlock()
					a.render()
				},
			},
			Icon: ui.IconName("app-forge"),
			Text: fmt.Sprintf("%s · %s", a.eng.Cfg.Provider, a.eng.Cfg.Model),
		},
		ui.Seg{
			Common: ui.Common{
				Key: "seg-mode",
				OnClick: func(*tern.Action) {
					a.mu.Lock()
					if a.activePicker == "mode" {
						a.activePicker = ""
					} else {
						a.activePicker = "mode"
					}
					a.mu.Unlock()
					a.render()
				},
			},
			Text: formatModeLabel(a.eng.Cfg.Mode),
		},
		ui.Seg{
			Common: ui.Common{
				Key: "seg-effort",
				OnClick: func(*tern.Action) {
					a.cycleThinkingEffort()
				},
			},
			Children: ui.Nodes(ui.Effort{
				Common: ui.Common{Key: "effort"},
				Level:  mapThinkingToEffort(a.eng.Cfg.ThinkingEffort),
				Levels: []ui.EffortLevel{ui.EffortOff, ui.EffortLow, ui.EffortMedium, ui.EffortHigh},
			}),
		},
	)
	if !a.hostShowsCheckout {
		segs = append(segs, ui.Seg{Icon: ui.IconBranch, Text: branch})
	}
	if wt := strings.TrimSpace(a.worktreeBranch); wt != "" {
		segs = append(segs, ui.Seg{Text: wt})
	}
	segs = append(segs, ui.Seg{Side: ui.SideRight, Text: fmt.Sprintf("%d%% ctx · $%.4f", st.ContextPct, st.CostUSD)})
	bar := ui.Status{
		Common:   ui.Common{Key: "bar"},
		Children: segs,
	}

	var dock tern.Nodes
	if a.activePicker == "model" {
		q := a.pickerQuery
		items := a.modelPickerItems(q)
		dock = append(dock, ui.Picker{
			PickerCommon: ui.PickerCommon{
				Key: "picker-model",
				OnEdit: func(ev *tern.Edit) {
					a.mu.Lock()
					r, _ := applyUTF16Edit([]rune(a.pickerQuery), ev.From, ev.To, ev.Text, ev.Cursor)
					a.pickerQuery = string(r)
					a.mu.Unlock()
					a.render()
				},
				OnActivate: func(ev *tern.Activate) {
					modelID := strings.TrimSpace(ev.Item)
					a.mu.Lock()
					a.activePicker = ""
					a.pickerQuery = ""
					a.mu.Unlock()
					if modelID != "" {
						if err := a.eng.SetProviderAndModel("", modelID); err != nil {
							a.setNotice("切换模型失败: "+err.Error(), ui.ToneError)
						} else {
							a.setNotice("已切换模型至 "+a.eng.Cfg.Model, ui.ToneSuccess)
							a.emitStatus(StatusReport{State: StateIdle, Model: a.eng.Cfg.Model})
						}
					}
					a.render()
				},
			},
			Anchor:      ui.AnchorComposer,
			Title:       ui.T("切换模型"),
			Query:       &q,
			Placeholder: "输入关键词筛选模型…",
			Selected:    a.eng.Cfg.Model,
			Items:       items,
		})
	} else if a.activePicker == "mode" {
		dock = append(dock, ui.Picker{
			PickerCommon: ui.PickerCommon{
				Key: "picker-mode",
				OnActivate: func(ev *tern.Activate) {
					mode := config.Mode(strings.TrimSpace(ev.Item))
					a.mu.Lock()
					a.activePicker = ""
					a.mu.Unlock()
					a.switchMode(mode)
				},
			},
			Anchor:   ui.AnchorComposer,
			Title:    ui.T("切换模式"),
			Selected: string(a.eng.Cfg.Mode),
			Items: []ui.PickerItem{
				{ID: string(config.ModeBuild), Label: ui.T("build"), Detail: ui.T("默认编码模式，允许编辑与执行")},
				{ID: string(config.ModePlan), Label: ui.T("plan"), Detail: ui.T("只读规划模式，先设计后修改")},
				{ID: string(config.ModeAsk), Label: ui.T("ask"), Detail: ui.T("问答模式，不修改工作区")},
				{ID: string(config.ModeAuto), Label: ui.T("auto"), Detail: ui.T("自动批准模式，无需逐项确认")},
			},
		})
	}
	if len(a.attachments) > 0 {
		chips := make([]tern.Element, 0, len(a.attachments))
		for _, att := range a.attachments {
			id := att.id
			var sizePtr *int64
			if att.size > 0 {
				sz := att.size
				sizePtr = &sz
			}
			chips = append(chips, ui.Attachment{
				CommonWithoutActions: ui.CommonWithoutActions{
					Key: id,
					OnAction: map[string]func(*tern.Action){
						"remove": func(*tern.Action) { a.removeAttachment(id) },
					},
				},
				Name:      att.name,
				Variant:   ui.AttachmentChip,
				Mime:      att.mime,
				Size:      sizePtr,
				Blob:      att.blobID,
				Path:      att.path,
				Removable: true,
			})
		}
		dock = append(dock, ui.Row{Common: ui.Common{Key: "atts"}, Gap: ui.GapSM, Wrap: true, Children: chips})
	}
	dock = append(dock, editor, bar)

	return tern.View{
		Main: main,
		Dock: dock,
	}
}

func (a *chatApp) modelPickerItems(query string) []ui.PickerItem {
	provider := ""
	current := ""
	if a.eng != nil {
		provider = a.eng.Cfg.Provider
		current = a.eng.Cfg.Model
	}
	seen := map[string]bool{}
	var items []ui.PickerItem
	add := func(id, detail string) {
		if id == "" || seen[id] {
			return
		}
		if query != "" && !strings.Contains(strings.ToLower(id), strings.ToLower(query)) && !strings.Contains(strings.ToLower(detail), strings.ToLower(query)) {
			return
		}
		seen[id] = true
		items = append(items, ui.PickerItem{
			ID:     id,
			Label:  ui.T(id),
			Detail: ui.T(detail),
			Mono:   true,
		})
	}
	if current != "" {
		add(current, provider+" · 当前")
	}
	for _, m := range config.LocalCatalogModels(provider, current) {
		add(m.ID, m.Provider+" · 本地")
	}
	for _, m := range config.SearchCatalog(query, provider, 40) {
		add(m.ID, m.Provider)
	}
	return items
}

// completionCwd is the directory @file completion scans: the engine's working
// directory, falling back to the process directory.
func (a *chatApp) completionCwd() string {
	if a.eng != nil && strings.TrimSpace(a.eng.Cfg.Cwd) != "" {
		return a.eng.Cfg.Cwd
	}
	wd, err := os.Getwd()
	if err != nil {
		return ""
	}
	return wd
}

// slashCommands are the chat dock commands completion offers.
var slashCommands = []string{
	"/agents", "/allow", "/audit", "/checkout", "/clear", "/colony", "/compact",
	"/cost", "/debate", "/deny", "/diff", "/digest", "/distill", "/doctor",
	"/exit", "/export", "/feedback", "/fork", "/gc", "/goal", "/help", "/hooks",
	"/lsp", "/mcp", "/memory", "/mode", "/model", "/models", "/new", "/permissions",
	"/plugins", "/progress", "/provider", "/quit", "/resume", "/skills", "/tasks",
	"/team", "/telemetry", "/thinking", "/tools", "/trace", "/tree", "/undo", "/wasm",
}

// completionGhost returns the dim suffix completing draft's last token: a
// slash command or an @file path under cwd. Empty when nothing matches.
func completionGhost(draft, cwd string) string {
	token := draft
	if i := strings.LastIndexAny(draft, " \t"); i >= 0 {
		token = draft[i+1:]
	}
	switch {
	case strings.HasPrefix(token, "/"):
		match := ""
		for _, cmd := range slashCommands {
			if cmd != token && strings.HasPrefix(cmd, token) && (match == "" || len(cmd) < len(match)) {
				match = cmd
			}
		}
		if match != "" {
			return match[len(token):]
		}
	case strings.HasPrefix(token, "@"):
		return fileGhost(strings.TrimPrefix(token, "@"), cwd)
	}
	return ""
}

// fileGhost returns the suffix completing an @path fragment under cwd. It
// scans one directory level and skips hidden entries unless the fragment
// starts with a dot.
func fileGhost(fragment, cwd string) string {
	if fragment == "" || strings.Contains(fragment, "..") {
		return ""
	}
	dir, base := ".", fragment
	if i := strings.LastIndex(fragment, "/"); i >= 0 {
		dir, base = fragment[:i+1], fragment[i+1:]
	}
	if base == "" {
		return ""
	}
	entries, err := os.ReadDir(filepath.Join(cwd, dir))
	if err != nil {
		return ""
	}
	best := ""
	for _, e := range entries {
		name := e.Name()
		if !strings.HasPrefix(base, ".") && strings.HasPrefix(name, ".") {
			continue
		}
		if strings.HasPrefix(name, base) && (best == "" || name < best) {
			best = name
		}
	}
	if best == "" {
		return ""
	}
	return best[len(base):]
}

// agentStats reports a worker row's timer facts: age (ms since start) while
// running, frozen took (ms) once finished. nil when neither is known, so the
// row draws no timer. Per-worker token counts are not reported by the team
// board yet.
func agentStats(w team.WorkerState, st ui.AgentState) *ui.AgentStats {
	if st == ui.AgentRunning && !w.StartedAt.IsZero() {
		age := float64(time.Since(w.StartedAt).Milliseconds())
		if age < 0 {
			age = 0
		}
		return &ui.AgentStats{Age: &age}
	}
	var took float64
	switch {
	case w.Duration > 0:
		took = float64(w.Duration.Milliseconds())
	case !w.StartedAt.IsZero() && w.FinishedAt.After(w.StartedAt):
		took = float64(w.FinishedAt.Sub(w.StartedAt).Milliseconds())
	default:
		return nil
	}
	return &ui.AgentStats{Took: &took}
}

// agentBadges lists a worker row's branch, worktree, review and merge chips.
// The colony review/merge gate runs fully automatically inside the team
// coordinator (LLM-judged; runtime.EngineOptions exposes no human confirmation
// hook for it), so the dock surfaces these status chips rather than a
// confirmation bar — tool approvals stay the only inline human gate.
func agentBadges(w team.WorkerState) []ui.Chip {
	var badges []ui.Chip
	if w.Branch != "" {
		badges = append(badges, ui.Chip{Text: w.Branch})
	}
	if w.WorktreePath != "" {
		badges = append(badges, ui.Chip{Text: filepath.Base(w.WorktreePath), Title: w.WorktreePath})
	}
	if w.ReviewStatus != "" {
		badges = append(badges, ui.Chip{Text: "review " + w.ReviewStatus})
	}
	if w.MergeStatus != "" {
		badges = append(badges, ui.Chip{Text: "merge " + w.MergeStatus})
	}
	return badges
}

// looksLikeDiff reports whether tool output is a unified diff worth rendering
// with Tern's colored diff view: a git diff header, a file header pair, or a
// hunk marker.
func looksLikeDiff(s string) bool {
	trimmed := strings.TrimSpace(s)
	if strings.HasPrefix(trimmed, "diff --git") {
		return true
	}
	if strings.HasPrefix(trimmed, "--- ") && strings.Contains(trimmed, "\n+++ ") {
		return true
	}
	return strings.Contains(trimmed, "\n@@ ") || strings.HasPrefix(trimmed, "@@ ")
}

// toolBody renders a finished tool's output: unified diffs get Tern's colored
// diff view, everything else stays plain text.
func toolBody(output string) []tern.Element {
	if strings.TrimSpace(output) == "" {
		return nil
	}
	if looksLikeDiff(output) {
		return ui.Nodes(ui.Diff{Text: output, Mode: ui.DiffAuto})
	}
	return ui.Nodes(ui.Text{Text: output})
}

func (a *chatApp) renderToolCard(t chatTool) ui.Tool {
	var took *float64
	if t.took > 0 {
		ms := float64(t.took.Milliseconds())
		took = &ms
	}
	body := toolBody(t.output)
	collapsed := t.status == ui.Done
	if t.hasState {
		collapsed = !t.expanded
	}
	toolKey := t.key
	return ui.Tool{
		CommonWithoutTitle: ui.CommonWithoutTitle{
			Key: t.key,
			OnToggle: func(ev *tern.Toggle) {
				a.mu.Lock()
				for i := range a.messages {
					for j := range a.messages[i].tools {
						if a.messages[i].tools[j].key == toolKey {
							a.messages[i].tools[j].hasState = true
							a.messages[i].tools[j].expanded = ev.Open
						}
					}
				}
				for i := range a.tools {
					if a.tools[i].key == toolKey {
						a.tools[i].hasState = true
						a.tools[i].expanded = ev.Open
					}
				}
				a.mu.Unlock()
				a.render()
			},
		},
		Name:        t.name,
		Title:       ui.T(t.name),
		Target:      ui.T(t.target),
		Status:      t.status,
		Took:        took,
		Collapsible: len(body) > 0,
		Collapsed:   &collapsed,
		Children:    body,
	}
}

func (a *chatApp) findRunningToolLocked(name string) *chatTool {
	for i := len(a.messages) - 1; i >= 0; i-- {
		for j := len(a.messages[i].tools) - 1; j >= 0; j-- {
			t := &a.messages[i].tools[j]
			if t.status == ui.Running && (name == "" || t.name == name) {
				return t
			}
		}
	}
	for i := len(a.tools) - 1; i >= 0; i-- {
		t := &a.tools[i]
		if t.status == ui.Running && (name == "" || t.name == name) {
			return t
		}
	}
	return nil
}

func (a *chatApp) handleToolEventLocked(asstIdx int, asstKey, kind, detail string) {
	var list *[]chatTool
	if asstIdx >= 0 && asstIdx < len(a.messages) && a.messages[asstIdx].key == asstKey {
		list = &a.messages[asstIdx].tools
	} else {
		list = &a.tools
	}
	switch kind {
	case "call":
		a.seq++
		*list = append(*list, chatTool{
			key:    fmt.Sprintf("t%d", a.seq),
			name:   detail,
			status: ui.Running,
			start:  time.Now(),
		})
	case "result":
		// Native-loop parallel batches pre-emit all call cards and then emit
		// results in the original call order. Attach each result to the earliest
		// still-running card so card/result pairing stays in call order instead
		// of reversing onto the most recent card.
		for i := range *list {
			t := &(*list)[i]
			if t.status != ui.Running {
				continue
			}
			t.status = ui.Done
			t.took = time.Since(t.start)
			if t.output == "" && strings.TrimSpace(detail) != "" {
				out := detail
				if len(out) > 1200 {
					out = out[:1200] + "…"
				}
				t.output = out
			}
			break
		}
	case "progress":
		// Per-tool completion progress arrives before the ordered result batch;
		// the card stays Running until its matching result event lands.
	default:
		// Ignore unknown tool event kinds.
	}
}

func voiceCommand(ctx context.Context, goos, voiceCmd string) *exec.Cmd {
	if goos == "windows" {
		return exec.CommandContext(ctx, "cmd", "/C", voiceCmd)
	}
	return exec.CommandContext(ctx, "sh", "-c", voiceCmd)
}
