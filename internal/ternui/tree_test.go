package ternui

import (
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/session"
	"github.com/stencil-hq/tern/sdk/go/tern"
	"github.com/stencil-hq/tern/sdk/go/tern/ui"
)

func newTestTree(t *testing.T) *session.Tree {
	t.Helper()
	tr := session.NewTree(t.TempDir())
	tr.Append("user", "hello", "", 0)
	tr.Append("assistant", "world", "", 0)
	tr.Append("user", "again", "", 0)
	return tr
}

func TestStepTreeNode(t *testing.T) {
	tr := newTestTree(t)
	if len(tr.Order) != 3 {
		t.Fatalf("test tree has %d nodes, want 3", len(tr.Order))
	}
	ids := []string{tr.Order[0], tr.Order[1], tr.Order[2]}
	if got := stepTreeNode(tr, ids[1], -1); got != ids[0] {
		t.Fatalf("up from middle = %q, want %q", got, ids[0])
	}
	if got := stepTreeNode(tr, ids[0], -1); got != ids[0] {
		t.Fatal("up past top did not clamp to first node")
	}
	if got := stepTreeNode(tr, ids[2], 1); got != ids[2] {
		t.Fatal("down past bottom did not clamp to last node")
	}
	if got := stepTreeNode(tr, ids[0], 1); got != ids[1] {
		t.Fatalf("down from first = %q, want %q", got, ids[1])
	}
	if got := stepTreeNode(session.NewTree(t.TempDir()), "x", 1); got != "" {
		t.Fatalf("empty tree step = %q, want empty", got)
	}
}

func cellText(t *testing.T, row ui.TableRow, col string) string {
	t.Helper()
	cell, ok := row.Cells[col]
	if !ok {
		t.Fatalf("row %q missing cell %q", row.ID, col)
	}
	switch c := cell.(type) {
	case ui.Rich:
		return c.String()
	case ui.BadgeCell:
		return c.Text
	default:
		t.Fatalf("cell %q of row %q has unsupported type %T", col, row.ID, cell)
		return ""
	}
}

func TestBuildTreeCard(t *testing.T) {
	tr := newTestTree(t)
	first := tr.Order[0]
	if err := tr.Fork("feat-x", first); err != nil {
		t.Fatalf("fork: %v", err)
	}
	long := strings.Repeat("甲", 100)
	nLong := tr.Append("assistant", long, "", 0)

	var selectedID, activatedID string
	card := buildTreeCard(tr, nLong.ID,
		func(id string) { selectedID = id },
		func(id string) { activatedID = id },
	)
	if card.Head.String() != "分支节点" {
		t.Fatalf("card head = %q", card.Head.String())
	}
	meta := card.Meta.String()
	if !strings.Contains(meta, "当前分支 feat-x") || !strings.Contains(meta, "共 4 个节点") {
		t.Fatalf("card meta = %q", meta)
	}

	table := findFirstIn[ui.Table](card.Children)
	if table == nil {
		t.Fatal("card has no node table")
	}
	if len(table.Rows) != len(tr.Order) || table.Selected != nLong.ID || !table.Selectable {
		t.Fatalf("table state wrong: rows=%d selected=%q selectable=%v", len(table.Rows), table.Selected, table.Selectable)
	}

	rowsByID := map[string]ui.TableRow{}
	for _, r := range table.Rows {
		rowsByID[r.ID] = r
	}
	// The forked branch shows up as a tag on its anchor node.
	if got := cellText(t, rowsByID[first], "branch"); got != "main" {
		t.Fatalf("anchor node branch tag = %q, want main", got)
	}
	// The head node carries the branch tag plus the HEAD marker.
	headRow, ok := rowsByID[tr.HeadID]
	if !ok {
		t.Fatalf("head node %q missing from table", tr.HeadID)
	}
	if got := cellText(t, headRow, "branch"); !strings.Contains(got, "feat-x") || !strings.Contains(got, "← HEAD") {
		t.Fatalf("head node branch tag = %q, want feat-x + HEAD marker", got)
	}
	// Long content previews are truncated to 64 runes plus an ellipsis.
	preview := cellText(t, rowsByID[nLong.ID], "preview")
	if runes := []rune(preview); len(runes) != 65 || runes[64] != '…' {
		t.Fatalf("preview = %q (%d runes), want 64 runes + …", preview, len([]rune(preview)))
	}

	// Selecting the chosen node renders its full content as markdown detail.
	md := findFirstIn[ui.Md](card.Children)
	if md == nil || !strings.Contains(md.Text, nLong.Content) || !strings.Contains(md.Text, nLong.ID) {
		t.Fatalf("detail markdown missing: %+v", md)
	}

	// Row select/activate events route to the card callbacks.
	table.Common.OnSelect(&tern.Select{Item: first})
	if selectedID != first {
		t.Fatalf("onSelect got %q, want %q", selectedID, first)
	}
	table.Common.OnActivate(&tern.Activate{Item: first})
	if activatedID != first {
		t.Fatalf("onActivate got %q, want %q", activatedID, first)
	}
}

func TestBuildTreeCardEmptySession(t *testing.T) {
	tr := session.NewTree(t.TempDir())
	card := buildTreeCard(tr, "", nil, nil)
	table := findFirstIn[ui.Table](card.Children)
	if table == nil {
		t.Fatal("empty session card has no table")
	}
	if len(table.Rows) != 0 {
		t.Fatalf("empty session table has %d rows", len(table.Rows))
	}
	if findFirstIn[ui.Md](card.Children) != nil {
		t.Fatal("empty session should not render a node detail")
	}
}

func TestCheckoutTreeNode(t *testing.T) {
	dir := t.TempDir()
	tr := session.NewTree(dir)
	n1 := tr.Append("user", "first", "", 0)
	tr.Append("assistant", "second", "", 0)

	if notice := checkoutTreeNode(tr, dir, "n999"); notice.tone != ui.ToneError {
		t.Fatalf("unknown target notice = %+v, want error", notice)
	}
	if notice := checkoutTreeNode(tr, dir, "   "); notice.tone != ui.ToneWarning {
		t.Fatalf("blank target notice = %+v, want warning", notice)
	}

	notice := checkoutTreeNode(tr, dir, n1.ID)
	if notice.tone != ui.ToneSuccess || !strings.Contains(notice.msg, n1.ID) {
		t.Fatalf("checkout notice = %+v, want success mentioning %s", notice, n1.ID)
	}
	if tr.HeadID != n1.ID {
		t.Fatalf("head = %q, want %q", tr.HeadID, n1.ID)
	}
	saved, err := session.Load(dir, tr.ID)
	if err != nil {
		t.Fatalf("reload after checkout: %v", err)
	}
	if saved.HeadID != n1.ID {
		t.Fatalf("checkout not persisted: head %q", saved.HeadID)
	}

	if notice := checkoutTreeNode(tr, dir, n1.ID); notice.tone != ui.ToneInfo {
		t.Fatalf("checkout of current head = %+v, want info no-op", notice)
	}
}

func TestForkTreeNode(t *testing.T) {
	dir := t.TempDir()
	tr := session.NewTree(dir)
	n1 := tr.Append("user", "first", "", 0)
	tr.Append("assistant", "second", "", 0)

	notice := forkTreeNode(tr, dir, "feat-x", n1.ID)
	if notice.tone != ui.ToneSuccess || !strings.Contains(notice.msg, "feat-x") {
		t.Fatalf("fork notice = %+v, want success mentioning feat-x", notice)
	}
	if tr.CurrentBranch != "feat-x" || tr.HeadID != n1.ID {
		t.Fatalf("after fork branch=%q head=%q, want feat-x/%q", tr.CurrentBranch, tr.HeadID, n1.ID)
	}
	saved, err := session.Load(dir, tr.ID)
	if err != nil {
		t.Fatalf("reload after fork: %v", err)
	}
	if _, ok := saved.Branches["feat-x"]; !ok {
		t.Fatalf("fork not persisted: branches %v", saved.Branches)
	}

	if notice := forkTreeNode(tr, dir, "feat-x", n1.ID); notice.tone != ui.ToneError {
		t.Fatalf("duplicate fork notice = %+v, want error", notice)
	}

	notice = forkTreeNode(tr, dir, "", n1.ID)
	if notice.tone != ui.ToneSuccess || !strings.Contains(notice.msg, "branch-") {
		t.Fatalf("auto-name fork notice = %+v, want success with branch-<n>", notice)
	}
}
