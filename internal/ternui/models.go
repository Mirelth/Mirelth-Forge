package ternui

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode/utf16"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
	"github.com/stencil-hq/tern/sdk/go/tern"
	"github.com/stencil-hq/tern/sdk/go/tern/ui"
)

// RunModels displays the offline models.dev catalog in a native Tern Screen
// surface with live filtering, priority-ranked columns, and a detail card.
// Providers the snapshot does not cover (demo, mock, custom gateways) fall
// back to a locally configured placeholder row sourced like the ACP model
// options. Returns (false, 0) when TSP is unavailable.
func RunModels(ctx context.Context, query, provider string, limit int, version string) (ran bool, exitCode int) {
	sess, err := Connect(ctx, version, tern.FeatureEdit, tern.FeatureUndo)
	if err != nil {
		if errors.Is(err, tern.ErrUnsupported) {
			return false, 0
		}
		return false, 0
	}
	defer sess.Close()
	return true, runModelsSession(ctx, sess, query, provider, limit)
}

type modelsState struct {
	providers int
	total     int
	updatedAt string
	provider  string
	limit     int
	query     []rune
	cursor    int
	undoStack []draftSnap
	selected  string
	matches   []config.CatalogModel
	plain     bool
	// local holds placeholder rows for providers the models.dev snapshot does
	// not cover (demo, mock, custom gateways); notice explains their origin.
	local  []config.CatalogModel
	notice string
	render func()
}

func newModelsState(query, provider string, limit int) *modelsState {
	p, m, updatedAt, _ := config.CatalogStats()
	st := &modelsState{
		providers: p,
		total:     m,
		updatedAt: updatedAt,
		provider:  provider,
		limit:     limit,
		query:     []rune(query),
		cursor:    len([]rune(query)),
	}
	if name := strings.TrimSpace(provider); name != "" && !config.ProviderInCatalog(name) {
		st.attachLocalModels(name)
	}
	st.refresh()
	return st
}

// attachLocalModels installs placeholder rows for a provider missing from the
// models.dev snapshot, reusing the same source as the ACP model options: the
// effective cfg.Model from config.Load/Overrides plus the provider preset
// defaults (demo/mock → synth-demo). Pricing and context stay unknown.
func (s *modelsState) attachLocalModels(provider string) {
	cfg := config.Load(config.Overrides{Provider: provider})
	s.local = config.LocalCatalogModels(provider, cfg.Model)
	s.notice = i18n.T("服务商 %s 未收录于 models.dev 离线目录，展示本地配置的模型。", strings.TrimSpace(provider))
}

func (s *modelsState) refresh() {
	s.matches = config.SearchCatalog(string(s.query), s.provider, s.limit)
	for _, m := range s.local {
		if m.MatchesQuery(string(s.query)) {
			s.matches = append(s.matches, m)
		}
	}
	if len(s.matches) == 0 {
		s.selected = ""
		return
	}
	for _, m := range s.matches {
		if modelKey(m) == s.selected {
			return
		}
	}
	s.selected = modelKey(s.matches[0])
}

func modelKey(m config.CatalogModel) string {
	return m.Provider + "/" + m.ID
}

func (s *modelsState) move(delta int) {
	if len(s.matches) == 0 {
		return
	}
	idx := 0
	for i, m := range s.matches {
		if modelKey(m) == s.selected {
			idx = i
			break
		}
	}
	idx = max(0, min(len(s.matches)-1, idx+delta))
	s.selected = modelKey(s.matches[idx])
}

func (s *modelsState) view() tern.View {
	meta := i18n.T("models.dev 离线快照 · %d providers / %d models", s.providers, s.total)
	if s.updatedAt != "" {
		meta += " · " + s.updatedAt
	}
	head := ui.Row{
		Gap: ui.GapSM,
		Children: ui.Nodes(
			ui.Text{Spans: []ui.Span{{T: i18n.T("Forge 模型目录"), S: "title"}}},
			ui.Text{Common: ui.Common{Tone: ui.ToneMuted, Grow: 1}, Text: meta},
		),
	}

	provSet := map[string]struct{}{}
	for _, m := range s.matches {
		provSet[m.Provider] = struct{}{}
	}
	stats := ui.Stats{
		Items: []ui.Stat{
			{Label: ui.T(i18n.T("全部模型")), Value: ui.T(fmt.Sprintf("%d", s.total))},
			{Label: ui.T(i18n.T("服务商")), Value: ui.T(fmt.Sprintf("%d", s.providers))},
			{Label: ui.T(i18n.T("当前命中")), Value: ui.T(fmt.Sprintf("%d", len(s.matches))), Sub: ui.T(i18n.T("%d 个服务商", len(provSet))), Tone: ui.ToneAccent},
		},
	}

	cursor := len(utf16.Encode(s.query[:s.cursor]))
	filter := ui.Input{
		Common: ui.Common{
			Key: "filter",
			OnEdit: func(ev *tern.Edit) {
				s.pushUndo()
				s.query, s.cursor = applyUTF16Edit(s.query, ev.From, ev.To, ev.Text, ev.Cursor)
				s.refresh()
				if s.render != nil {
					s.render()
				}
			},
			OnUndo: func(*tern.Undo) {
				if len(s.undoStack) == 0 {
					return
				}
				last := s.undoStack[len(s.undoStack)-1]
				s.undoStack = s.undoStack[:len(s.undoStack)-1]
				s.query, s.cursor = last.text, last.cursor
				s.refresh()
				if s.render != nil {
					s.render()
				}
			},
		},
		Field: ui.Field{
			Text:        string(s.query),
			Cursor:      &cursor,
			Placeholder: ui.T(i18n.T("输入关键词筛选模型或服务商（↑/↓ 选择，Esc/q 退出）")),
		},
		Icon:  ui.IconSearch,
		Clear: true,
	}

	rows := make([]ui.TableRow, 0, len(s.matches))
	var chosen *config.CatalogModel
	for i := range s.matches {
		m := &s.matches[i]
		id := modelKey(*m)
		if id == s.selected {
			chosen = m
		}
		cells := map[string]ui.Cell{}
		if m.Local {
			// The snapshot has no pricing/context for local providers; show
			// placeholders instead of fabricating numbers.
			cells["provider"] = ui.T(m.Provider)
			cells["model"] = ui.T(m.ID)
			cells["ctx"] = ui.T("—")
			cells["in"] = ui.T("—")
			cells["out"] = ui.T("—")
			cells["caps"] = ui.BadgeCell{Text: i18n.T("本地")}
		} else {
			caps := []string{}
			if m.ToolCall {
				caps = append(caps, "tools")
			}
			if m.Reasoning {
				caps = append(caps, "thinking")
			}
			if m.Vision {
				caps = append(caps, "vision")
			}
			cells["provider"] = ui.T(m.Provider)
			cells["model"] = ui.T(m.ID)
			cells["ctx"] = ui.T(config.FormatContextLength(m.Context))
			cells["in"] = ui.T(fmt.Sprintf("$%.2f", m.Input))
			cells["out"] = ui.T(fmt.Sprintf("$%.2f", m.OutputCost))
			cells["caps"] = ui.BadgeCell{Text: strings.Join(caps, " · ")}
		}
		rows = append(rows, ui.TableRow{ID: id, Cells: cells})
	}

	table := ui.Table{
		Common: ui.Common{
			Key:  "models",
			Grow: 1,
			OnSelect: func(ev *tern.Select) {
				s.selected = ev.Item
			},
		},
		Cols: []ui.Column{
			{ID: "provider", Head: ui.T(i18n.T("服务商")), Priority: 3},
			{ID: "model", Head: ui.T(i18n.T("模型 ID")), Grow: 1, Priority: 5, Mono: true},
			{ID: "ctx", Head: ui.T(i18n.T("上下文")), Align: ui.AlignEnd, Mono: true, Priority: 4},
			{ID: "in", Head: ui.T(i18n.T("输入")), Align: ui.AlignEnd, Mono: true, Priority: 2},
			{ID: "out", Head: ui.T(i18n.T("输出")), Align: ui.AlignEnd, Mono: true, Priority: 1},
			{ID: "caps", Head: ui.T(i18n.T("能力")), Priority: 0},
		},
		Rows:       rows,
		Selectable: true,
		Selected:   s.selected,
		Empty:      ui.T(i18n.T("没有匹配的模型，请调整筛选关键词。")),
	}

	var detail tern.Element
	if chosen != nil {
		if chosen.Local {
			detail = ui.Card{
				Common: ui.Common{
					Key: "detail",
					Min: &ui.Bounds{W: ui.Ch(38)},
					Max: &ui.Bounds{W: ui.Ch(52)},
				},
				Head: ui.T(chosen.Name),
				Meta: ui.T(chosen.Provider),
				Children: ui.Nodes(
					ui.KV{Items: []ui.Pair{
						{K: ui.T("Model ID"), V: ui.T(chosen.ID)},
						{K: ui.T(i18n.T("上下文窗口")), V: ui.T(i18n.T("未提供"))},
						{K: ui.T(i18n.T("最大输出")), V: ui.T(i18n.T("未提供"))},
						{K: ui.T(i18n.T("输入单价 / 1M")), V: ui.T(i18n.T("未提供"))},
						{K: ui.T(i18n.T("输出单价 / 1M")), V: ui.T(i18n.T("未提供"))},
						{K: ui.T(i18n.T("缓存读取 / 1M")), V: ui.T(i18n.T("未提供"))},
						{K: ui.T(i18n.T("目录来源")), V: ui.T(i18n.T("本地配置 · models.dev 未收录"))},
					}},
					ui.Text{
						Common: ui.Common{Tone: ui.ToneMuted},
						Text:   i18n.T("启动示例：forge --provider %s --model %s", chosen.Provider, chosen.ID),
					},
				),
			}
		} else {
			caps := []string{}
			if chosen.ToolCall {
				caps = append(caps, i18n.T("工具调用"))
			}
			if chosen.Reasoning {
				caps = append(caps, i18n.T("思考推理"))
			}
			if chosen.Vision {
				caps = append(caps, i18n.T("视觉多模态"))
			}
			sort.Strings(caps)
			capText := strings.Join(caps, " · ")
			if capText == "" {
				capText = i18n.T("纯文本")
			}
			detail = ui.Card{
				Common: ui.Common{
					Key: "detail",
					Min: &ui.Bounds{W: ui.Ch(38)},
					Max: &ui.Bounds{W: ui.Ch(52)},
				},
				Head: ui.T(chosen.Name),
				Meta: ui.T(chosen.Provider),
				Children: ui.Nodes(
					ui.KV{Items: []ui.Pair{
						{K: ui.T("Model ID"), V: ui.T(chosen.ID)},
						{K: ui.T(i18n.T("上下文窗口")), V: ui.T(config.FormatContextLength(chosen.Context))},
						{K: ui.T(i18n.T("最大输出")), V: ui.T(config.FormatContextLength(chosen.Output))},
						{K: ui.T(i18n.T("输入单价 / 1M")), V: ui.T(fmt.Sprintf("$%.2f", chosen.Input))},
						{K: ui.T(i18n.T("输出单价 / 1M")), V: ui.T(fmt.Sprintf("$%.2f", chosen.OutputCost))},
						{K: ui.T(i18n.T("缓存读取 / 1M")), V: ui.T(fmt.Sprintf("$%.2f", chosen.CacheRead))},
						{K: ui.T(i18n.T("支持能力")), V: ui.T(capText)},
					}},
					ui.Text{
						Common: ui.Common{Tone: ui.ToneMuted},
						Text:   i18n.T("启动示例：forge --provider %s --model %s", chosen.Provider, chosen.ID),
					},
				),
			}
		}
	}

	var body tern.Element
	if s.plain || detail == nil {
		els := ui.Nodes(table)
		if detail != nil {
			els = append(els, detail)
		}
		body = ui.Col{Gap: ui.GapMD, Children: els}
	} else {
		body = ui.Row{Gap: ui.GapMD, Align: ui.AlignStart, Children: ui.Nodes(table, detail)}
	}

	mains := ui.Nodes(head, stats, filter)
	if s.notice != "" {
		mains = append(mains, ui.Text{Common: ui.Common{Tone: ui.ToneMuted}, Text: s.notice})
	}
	mains = append(mains, body)

	return tern.View{
		Main: mains,
		Dock: ui.Nodes(ui.Status{
			Children: ui.Nodes(
				ui.Seg{Icon: ui.IconName("app-forge"), Text: "forge models"},
				ui.Seg{Side: ui.SideRight, Text: i18n.T("↑/↓ 选择 · esc/q 退出")},
			),
		}),
	}
}

func (s *modelsState) pushUndo() {
	cp := append([]rune(nil), s.query...)
	s.undoStack = append(s.undoStack, draftSnap{text: cp, cursor: s.cursor})
	if len(s.undoStack) > maxUndoSnapshots {
		s.undoStack = s.undoStack[len(s.undoStack)-maxUndoSnapshots:]
	}
}

func runModelsSession(ctx context.Context, sess *tern.Session, query, provider string, limit int) int {
	sf, err := sess.Open(tern.SurfaceOptions{
		Mode:  tern.Screen,
		Title: "Forge Models",
		Font:  tern.FontSans,
	})
	if err != nil {
		return 1
	}
	st := newModelsState(query, provider, limit)
	st.render = func() { _ = sf.Render(st.view()) }
	_ = sf.Render(st.view())
	_ = sf.Focus("main.filter")
	err = sess.Run(ctx, func(in tern.Input) error {
		k, ok := in.(tern.Key)
		if !ok {
			return sf.Render(st.view())
		}
		switch {
		case k.Is("escape"), k.Is("ctrl+c"), k.Is("ctrl+d"):
			return tern.ErrStop
		case k.Text == "q" && len(st.query) == 0 && !k.Ctrl && !k.Alt && !k.Meta:
			return tern.ErrStop
		case k.Is("up"), k.Is("k") && k.Ctrl:
			st.move(-1)
		case k.Is("down"), k.Is("j") && k.Ctrl:
			st.move(1)
		case k.Is("backspace"):
			if st.cursor > 0 {
				st.query = append(st.query[:st.cursor-1], st.query[st.cursor:]...)
				st.cursor--
				st.refresh()
			}
		case k.Is("delete"):
			if st.cursor < len(st.query) {
				st.query = append(st.query[:st.cursor], st.query[st.cursor+1:]...)
				st.refresh()
			}
		case k.Is("left"):
			st.cursor = max(st.cursor-1, 0)
		case k.Is("right"):
			st.cursor = min(st.cursor+1, len(st.query))
		case k.Name == "paste" || k.Text != "" && !k.Ctrl && !k.Alt && !k.Meta:
			r := []rune(k.Text)
			st.query = append(st.query[:st.cursor], append(r, st.query[st.cursor:]...)...)
			st.cursor += len(r)
			st.refresh()
		}
		return sf.Render(st.view())
	})
	if err != nil && !errors.Is(err, context.Canceled) {
		return 1
	}
	return 0
}
