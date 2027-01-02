package ternui

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
	"github.com/stencil-hq/tern/sdk/go/tern"
	"github.com/stencil-hq/tern/sdk/go/tern/ui"
)

// RunTree opens an interactive native Tern Screen view over a session's
// nonlinear branch tree (`forge tree [sessionID]`). Returns (false, 0) when
// TSP is unavailable so the caller prints the plain-text tree instead.
func RunTree(ctx context.Context, cfg config.Config, sessionID, version string) (ran bool, exitCode int) {
	var tree *session.Tree
	var err error
	if strings.TrimSpace(sessionID) != "" {
		tree, err = session.Load(cfg.DataDir, strings.TrimSpace(sessionID))
	} else {
		tree, err = session.LatestSession(cfg.DataDir, cfg.Cwd)
	}
	if err != nil {
		return false, 0
	}
	sess, serr := Connect(ctx, version)
	if serr != nil {
		if errors.Is(serr, tern.ErrUnsupported) {
			return false, 0
		}
		return false, 0
	}
	defer sess.Close()
	return true, runTreeSession(ctx, sess, tree, cfg.DataDir)
}

// treeNotice is a tree surface mutation outcome shown under the node table.
type treeNotice struct {
	msg  string
	tone ui.Tone
}

// checkoutTreeNode switches the session tree to target (a node or branch id)
// and persists it, returning the notice for the surface.
func checkoutTreeNode(tree *session.Tree, dataDir, target string) treeNotice {
	target = strings.TrimSpace(target)
	if target == "" {
		return treeNotice{msg: i18n.T("请先选择一个节点"), tone: ui.ToneWarning}
	}
	if target == tree.HeadID {
		return treeNotice{msg: i18n.T("已在当前节点 ") + target, tone: ui.ToneInfo}
	}
	if err := tree.Checkout(target); err != nil {
		return treeNotice{msg: i18n.T("切换失败: ") + err.Error(), tone: ui.ToneError}
	}
	if err := tree.Save(dataDir); err != nil {
		return treeNotice{msg: i18n.T("已切换但保存失败: ") + err.Error(), tone: ui.ToneError}
	}
	return treeNotice{msg: i18n.T("已切换至 ") + target, tone: ui.ToneSuccess}
}

// forkTreeNode creates a branch from fromNodeID (head when blank), switches
// to it, and persists the tree. A blank name auto-generates branch-<n>.
func forkTreeNode(tree *session.Tree, dataDir, name, fromNodeID string) treeNotice {
	name = strings.TrimSpace(name)
	if name == "" {
		name = fmt.Sprintf("branch-%d", time.Now().Unix()%10000)
	}
	if err := tree.Fork(name, strings.TrimSpace(fromNodeID)); err != nil {
		return treeNotice{msg: i18n.T("创建分支失败: ") + err.Error(), tone: ui.ToneError}
	}
	if err := tree.Save(dataDir); err != nil {
		return treeNotice{msg: i18n.T("分支已创建但保存失败: ") + err.Error(), tone: ui.ToneError}
	}
	return treeNotice{msg: i18n.T("已创建并切换分支: ") + name, tone: ui.ToneSuccess}
}

func runTreeSession(ctx context.Context, sess *tern.Session, tree *session.Tree, dataDir string) int {
	sf, err := sess.Open(tern.SurfaceOptions{
		Mode:  tern.Screen,
		Title: "Forge Tree · " + tree.ID,
		Font:  tern.FontSans,
	})
	if err != nil {
		return 1
	}
	selected := tree.HeadID
	var notice treeNotice
	var buildView func() tern.View
	applyCheckout := func(id string) {
		notice = checkoutTreeNode(tree, dataDir, id)
		if notice.tone == ui.ToneSuccess {
			selected = tree.HeadID
		}
		_ = sf.Render(buildView())
	}
	buildView = func() tern.View {
		main := ui.Nodes(
			ui.Row{
				Gap: ui.GapSM,
				Children: ui.Nodes(
					ui.Text{Spans: []ui.Span{{T: i18n.T("Forge 会话分支树"), S: "title"}}},
					ui.Text{Common: ui.Common{Tone: ui.ToneMuted, Grow: 1}, Text: fmt.Sprintf("%s · %s", tree.ID, tree.Title)},
				),
			},
			buildTreeCard(tree, selected, func(id string) {
				selected = id
				_ = sf.Render(buildView())
			}, applyCheckout),
		)
		if notice.msg != "" {
			main = append(main, ui.Text{
				Common: ui.Common{Key: "tree-notice", Tone: notice.tone},
				Text:   notice.msg,
			})
		}
		return tern.View{
			Main: main,
			Dock: ui.Nodes(ui.Status{
				Children: ui.Nodes(
					ui.Seg{Icon: ui.IconBranch, Text: tree.CurrentBranch},
					ui.Seg{Text: i18n.T("↑/↓ 选择 · enter/c 切换节点 · f 从选中节点分叉 · esc/q 退出")},
					ui.Seg{Side: ui.SideRight, Text: i18n.T("恢复命令: forge --resume %s", tree.ID)},
				),
			}),
		}
	}
	_ = sf.Render(buildView())
	err = sess.Run(ctx, func(in tern.Input) error {
		k, ok := in.(tern.Key)
		if !ok {
			return nil
		}
		switch {
		case k.Is("escape"), k.Is("q"), k.Is("ctrl+c"), k.Is("ctrl+d"):
			return tern.ErrStop
		case k.Is("up"), k.Is("k"):
			selected = stepTreeNode(tree, selected, -1)
		case k.Is("down"), k.Is("j"):
			selected = stepTreeNode(tree, selected, 1)
		case k.Is("enter"), k.Is("c"):
			applyCheckout(selected)
			return nil
		case k.Is("f"):
			notice = forkTreeNode(tree, dataDir, "", selected)
			if notice.tone == ui.ToneSuccess {
				selected = tree.HeadID
			}
		}
		return sf.Render(buildView())
	})
	if err != nil && !errors.Is(err, context.Canceled) {
		return 1
	}
	return 0
}

func stepTreeNode(tree *session.Tree, current string, delta int) string {
	if len(tree.Order) == 0 {
		return ""
	}
	idx := 0
	for i, id := range tree.Order {
		if id == current {
			idx = i
			break
		}
	}
	idx = max(0, min(len(tree.Order)-1, idx+delta))
	return tree.Order[idx]
}

func buildTreeCard(tree *session.Tree, selected string, onSelect func(string), onActivate func(string)) ui.Card {
	branchAt := map[string][]string{}
	for b, nid := range tree.Branches {
		branchAt[nid] = append(branchAt[nid], b)
	}
	for k := range branchAt {
		sort.Strings(branchAt[k])
	}
	rows := make([]ui.TableRow, 0, len(tree.Order))
	var chosen *session.Node
	for _, id := range tree.Order {
		n := tree.Nodes[id]
		if n == nil {
			continue
		}
		if id == selected {
			chosen = n
		}
		preview := strings.Join(strings.Fields(n.Content), " ")
		if r := []rune(preview); len(r) > 64 {
			preview = string(r[:64]) + "…"
		}
		tag := n.Branch
		if bs := branchAt[id]; len(bs) > 0 {
			tag = strings.Join(bs, ",")
		}
		if id == tree.HeadID {
			tag += " ← HEAD"
		}
		rows = append(rows, ui.TableRow{
			ID: id,
			Cells: map[string]ui.Cell{
				"id":      ui.T(id),
				"role":    ui.BadgeCell{Text: n.Role},
				"branch":  ui.T(tag),
				"preview": ui.T(preview),
			},
		})
	}
	children := ui.Nodes(ui.Table{
		Common: ui.Common{
			Key: "tree-nodes",
			OnSelect: func(ev *tern.Select) {
				if onSelect != nil {
					onSelect(ev.Item)
				}
			},
			OnActivate: func(ev *tern.Activate) {
				if onActivate != nil {
					onActivate(ev.Item)
				}
			},
		},
		Cols: []ui.Column{
			{ID: "id", Head: ui.T(i18n.T("节点")), Mono: true, Priority: 4},
			{ID: "role", Head: ui.T(i18n.T("角色")), Priority: 3},
			{ID: "branch", Head: ui.T(i18n.T("分支")), Priority: 2},
			{ID: "preview", Head: ui.T(i18n.T("内容预览")), Grow: 1, Priority: 5},
		},
		Rows:       rows,
		Selectable: true,
		Selected:   selected,
		Empty:      ui.T(i18n.T("空会话，尚无节点。")),
	})
	if chosen != nil {
		children = append(children, ui.Md{
			Common: ui.Common{Key: "tree-detail"},
			Text:   fmt.Sprintf("**%s** (`%s` · `%s`)\n\n%s", chosen.ID, chosen.Role, chosen.Branch, chosen.Content),
		})
	}
	return ui.Card{
		Common:   ui.Common{Key: "tree-card"},
		Head:     ui.T(i18n.T("分支节点")),
		Meta:     ui.T(i18n.T("当前分支 %s · 共 %d 个节点", tree.CurrentBranch, len(rows))),
		Children: children,
	}
}
