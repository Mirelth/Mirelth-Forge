package ternui

import (
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/stencil-hq/tern/sdk/go/tern"
	"github.com/stencil-hq/tern/sdk/go/tern/ui"
)

// findFirst walks a view subtree and returns the first element of type T.
func findFirst[T any](el tern.Element) *T {
	if el == nil {
		return nil
	}
	if v, ok := el.(T); ok {
		return &v
	}
	return findFirstIn[T](el.Node().Children)
}

// findFirstIn walks a list of sibling elements and returns the first of type T.
func findFirstIn[T any](els []tern.Element) *T {
	for _, el := range els {
		if found := findFirst[T](el); found != nil {
			return found
		}
	}
	return nil
}

// findAll walks a view subtree and collects every element of type T.
func findAll[T any](el tern.Element, out *[]T) {
	if el == nil {
		return
	}
	if v, ok := el.(T); ok {
		*out = append(*out, v)
	}
	for _, c := range el.Node().Children {
		findAll[T](c, out)
	}
}

func TestModelsStateFiltering(t *testing.T) {
	all := config.SearchCatalog("", "", 0)
	if len(all) == 0 {
		t.Skip("embedded models catalog is empty")
	}
	st := newModelsState("", "", 0)
	if len(st.matches) != len(all) {
		t.Fatalf("unfiltered matches = %d, want %d", len(st.matches), len(all))
	}
	if st.selected != modelKey(all[0]) {
		t.Fatalf("initial selection = %q, want first match %q", st.selected, modelKey(all[0]))
	}
	if wantP, wantM, _, _ := config.CatalogStats(); st.providers != wantP || st.total != wantM {
		t.Fatalf("catalog stats = %d providers / %d models, want %d / %d", st.providers, st.total, wantP, wantM)
	}

	provider := all[0].Provider
	pst := newModelsState("", provider, 0)
	if len(pst.matches) == 0 {
		t.Fatalf("provider filter %q matched nothing", provider)
	}
	for _, m := range pst.matches {
		if m.Provider != provider {
			t.Fatalf("provider filter leaked model from %q", m.Provider)
		}
	}

	want := config.SearchCatalog(all[0].ID, "", 0)
	qst := newModelsState(all[0].ID, "", 0)
	if len(qst.matches) != len(want) {
		t.Fatalf("query matches = %d, want %d", len(qst.matches), len(want))
	}
	for i := range want {
		if modelKey(qst.matches[i]) != modelKey(want[i]) {
			t.Fatalf("match %d = %q, want %q", i, modelKey(qst.matches[i]), modelKey(want[i]))
		}
	}

	limited := newModelsState("", "", 2)
	if len(limited.matches) != 2 {
		t.Fatalf("limit not applied: %d matches, want 2", len(limited.matches))
	}
}

func TestModelsStateMoveAndRefresh(t *testing.T) {
	st := newModelsState("", "", 3)
	if len(st.matches) < 2 {
		t.Skip("catalog too small for movement test")
	}
	first := st.selected
	st.move(-1)
	if st.selected != first {
		t.Fatalf("move past top changed selection to %q", st.selected)
	}
	st.move(1)
	if st.selected != modelKey(st.matches[1]) {
		t.Fatalf("move down selected %q, want %q", st.selected, modelKey(st.matches[1]))
	}
	st.move(100)
	if st.selected != modelKey(st.matches[len(st.matches)-1]) {
		t.Fatal("move past bottom did not clamp to last match")
	}

	// A selection whose model still matches the new filter stays selected.
	var keep config.CatalogModel
	for _, m := range st.matches {
		if modelKey(m) == st.selected {
			keep = m
			break
		}
	}
	st.query = []rune(keep.ID)
	st.provider = keep.Provider
	st.refresh()
	if st.selected != modelKey(keep) {
		t.Fatalf("refresh dropped still-matching selection %q -> %q", modelKey(keep), st.selected)
	}

	// An empty result clears the selection.
	st.query = []rune("zzz-no-such-model-9x8y7z")
	st.provider = ""
	st.refresh()
	if len(st.matches) != 0 || st.selected != "" {
		t.Fatalf("empty result should clear selection, got %d matches / %q", len(st.matches), st.selected)
	}

	// Re-populating picks the first match again.
	st.query = nil
	st.refresh()
	if len(st.matches) == 0 || st.selected != modelKey(st.matches[0]) {
		t.Fatalf("refresh after clearing query did not select first match: %q", st.selected)
	}
}

func TestModelsViewShape(t *testing.T) {
	st := newModelsState("", "", 5)
	if len(st.matches) == 0 {
		t.Skip("embedded models catalog is empty")
	}
	selectedKey := st.selected
	v := st.view()

	table := findFirst[ui.Table](v.Main)
	if table == nil {
		t.Fatal("view has no table")
	}
	if len(table.Rows) != len(st.matches) {
		t.Fatalf("table rows = %d, want %d", len(table.Rows), len(st.matches))
	}
	if !table.Selectable || table.Selected != selectedKey {
		t.Fatalf("table selection = %q (selectable %v), want %q", table.Selected, table.Selectable, selectedKey)
	}
	seen := map[string]bool{}
	for i, row := range table.Rows {
		if row.ID != modelKey(st.matches[i]) {
			t.Fatalf("row %d id = %q, want %q", i, row.ID, modelKey(st.matches[i]))
		}
		if seen[row.ID] {
			t.Fatalf("duplicate row id %q", row.ID)
		}
		seen[row.ID] = true
		for _, col := range []string{"provider", "model", "ctx", "in", "out", "caps"} {
			if _, ok := row.Cells[col]; !ok {
				t.Fatalf("row %q missing cell %q", row.ID, col)
			}
		}
	}

	card := findFirst[ui.Card](v.Main)
	if card == nil {
		t.Fatal("view has no detail card")
	}
	if card.Common.Key != "detail" {
		t.Fatalf("detail card key = %q", card.Common.Key)
	}
	var chosen config.CatalogModel
	for _, m := range st.matches {
		if modelKey(m) == selectedKey {
			chosen = m
			break
		}
	}
	if card.Head.String() != chosen.Name {
		t.Fatalf("detail head = %q, want %q", card.Head.String(), chosen.Name)
	}
	kv := findFirstIn[ui.KV](card.Children)
	if kv == nil || len(kv.Items) < 6 {
		t.Fatalf("detail card missing pricing/context KV items: %+v", kv)
	}
	hint := findFirstIn[ui.Text](card.Children)
	if hint == nil || !strings.Contains(hint.Text, "forge --provider "+chosen.Provider+" --model "+chosen.ID) {
		t.Fatal("detail card missing launch hint")
	}

	// Clicking a row updates the selection.
	target := modelKey(st.matches[len(st.matches)-1])
	table.Common.OnSelect(&tern.Select{Item: target})
	if st.selected != target {
		t.Fatalf("OnSelect left selection at %q, want %q", st.selected, target)
	}
}

// isolateForgeConfig points config.Load at an empty data dir and clears the
// model environment so local-provider tests stay deterministic.
func isolateForgeConfig(t *testing.T) {
	t.Helper()
	t.Setenv("FORGE_HOME", t.TempDir())
	t.Setenv("FORGE_MODEL", "")
	t.Setenv("SYNTH_LLM_MODEL", "")
}

func TestModelsStateDemoProviderShowsLocalModel(t *testing.T) {
	isolateForgeConfig(t)
	for _, provider := range []string{"demo", "mock"} {
		st := newModelsState("", provider, 0)
		if len(st.matches) != 1 {
			t.Fatalf("provider %s: matches = %d, want 1 local row", provider, len(st.matches))
		}
		m := st.matches[0]
		if m.Provider != provider || m.ID != "synth-demo" || !m.Local {
			t.Fatalf("provider %s: match = %+v, want local %s/synth-demo", provider, m, provider)
		}
		if st.selected != modelKey(m) {
			t.Fatalf("provider %s: selection = %q, want %q", provider, st.selected, modelKey(m))
		}
		if !strings.Contains(st.notice, "未收录") {
			t.Fatalf("provider %s: notice = %q, want a not-in-catalog explanation", provider, st.notice)
		}
	}
}

func TestModelsStateUnknownProviderUsesEffectiveModel(t *testing.T) {
	isolateForgeConfig(t)
	const provider = "acme-internal-gateway"
	st := newModelsState("", provider, 0)
	if len(st.matches) != 1 {
		t.Fatalf("matches = %d, want 1 local row", len(st.matches))
	}
	m := st.matches[0]
	if m.Provider != provider || !m.Local || m.ID == "" {
		t.Fatalf("match = %+v, want a local %s row with an effective model", m, provider)
	}

	// The row mirrors config.Load's effective model — the same source the ACP
	// model options use — including environment overrides.
	t.Setenv("FORGE_MODEL", "acme-large")
	st = newModelsState("", provider, 0)
	if len(st.matches) != 1 || st.matches[0].ID != "acme-large" {
		t.Fatalf("FORGE_MODEL override not honored: %+v", st.matches)
	}
}

func TestModelsStateLocalFilteringAndEmptyNotice(t *testing.T) {
	isolateForgeConfig(t)
	st := newModelsState("", "demo", 0)

	// A query matching the local model keeps it selected.
	st.query = []rune("synth")
	st.cursor = len(st.query)
	st.refresh()
	if len(st.matches) != 1 || st.selected != modelKey(st.matches[0]) {
		t.Fatalf("query 'synth': %d matches, selected %q, want 1 / %q", len(st.matches), st.selected, modelKey(st.matches[0]))
	}

	// A query filtering the local model out empties the table but keeps the
	// notice, and the view renders both.
	st.query = []rune("zzz-no-such-model-9x8y7z")
	st.refresh()
	if len(st.matches) != 0 || st.selected != "" {
		t.Fatalf("filtered query: %d matches / selected %q, want 0 / empty", len(st.matches), st.selected)
	}
	v := st.view()
	table := findFirst[ui.Table](v.Main)
	if table == nil {
		t.Fatal("view has no table")
	}
	if len(table.Rows) != 0 {
		t.Fatalf("table rows = %d, want 0", len(table.Rows))
	}
	if !strings.Contains(table.Empty.String(), "没有匹配") {
		t.Fatalf("empty message = %q", table.Empty.String())
	}
	var texts []ui.Text
	findAll[ui.Text](v.Main, &texts)
	found := false
	for _, tx := range texts {
		if strings.Contains(tx.Text, "未收录") {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("view missing the provider-not-in-catalog notice")
	}
}

func TestModelsViewShapeLocalProvider(t *testing.T) {
	isolateForgeConfig(t)
	st := newModelsState("", "demo", 0)
	v := st.view()

	table := findFirst[ui.Table](v.Main)
	if table == nil || len(table.Rows) != 1 {
		t.Fatalf("view table rows missing or wrong count")
	}
	row := table.Rows[0]
	if row.ID != "demo/synth-demo" {
		t.Fatalf("row id = %q, want demo/synth-demo", row.ID)
	}
	for _, col := range []string{"provider", "model", "ctx", "in", "out", "caps"} {
		cell, ok := row.Cells[col]
		if !ok {
			t.Fatalf("row missing cell %q", col)
		}
		if text, ok := cell.(ui.Rich); ok && strings.Contains(text.String(), "$0.00") {
			t.Fatalf("cell %q fabricated pricing: %q", col, text.String())
		}
	}
	for _, col := range []string{"ctx", "in", "out"} {
		if text, ok := row.Cells[col].(ui.Rich); !ok || text.String() != "—" {
			t.Fatalf("cell %q = %#v, want an em-dash placeholder", col, row.Cells[col])
		}
	}
	if badge, ok := row.Cells["caps"].(ui.BadgeCell); !ok || badge.Text != "本地" {
		t.Fatalf("caps cell = %#v, want a 本地 badge", row.Cells["caps"])
	}

	card := findFirst[ui.Card](v.Main)
	if card == nil {
		t.Fatal("view has no detail card")
	}
	kv := findFirstIn[ui.KV](card.Children)
	if kv == nil || len(kv.Items) < 6 {
		t.Fatalf("detail card missing KV items: %+v", kv)
	}
	hint := findFirstIn[ui.Text](card.Children)
	if hint == nil || !strings.Contains(hint.Text, "forge --provider demo --model synth-demo") {
		t.Fatal("detail card missing launch hint")
	}
}

func TestModelsShortHeadersAndNativeEdit(t *testing.T) {
	isolateForgeConfig(t)
	st := newModelsState("", "demo", 0)
	v := st.view()
	table := findFirst[ui.Table](v.Main)
	if table == nil {
		t.Fatal("view has no table")
	}
	for _, col := range table.Cols {
		if col.ID == "in" && col.Head.String() != "输入" {
			t.Fatalf("in header = %q, want 输入", col.Head.String())
		}
		if col.ID == "out" && col.Head.String() != "输出" {
			t.Fatalf("out header = %q, want 输出", col.Head.String())
		}
	}
	filter := findFirst[ui.Input](v.Main)
	if filter == nil || filter.Common.OnEdit == nil || filter.Common.OnUndo == nil {
		t.Fatal("filter input missing OnEdit/OnUndo handlers")
	}
	filter.Common.OnEdit(&tern.Edit{From: 0, To: 0, Text: "synth", Cursor: 5})
	if string(st.query) != "synth" || st.cursor != 5 {
		t.Fatalf("OnEdit query = (%q, %d), want (synth, 5)", string(st.query), st.cursor)
	}
	filter.Common.OnUndo(&tern.Undo{})
	if string(st.query) != "" || st.cursor != 0 {
		t.Fatalf("OnUndo query = (%q, %d), want ('', 0)", string(st.query), st.cursor)
	}
}
