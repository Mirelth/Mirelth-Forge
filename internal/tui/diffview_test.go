package tui

import (
	"strings"
	"testing"
)

func TestClassifyDiffLine(t *testing.T) {
	cases := []struct {
		line string
		want diffLineKind
	}{
		{"diff --git a/x b/x", diffMeta},
		{"--- a/x.go", diffMeta},
		{"+++ b/x.go", diffMeta},
		{"@@ -1,3 +1,4 @@ func main()", diffHunk},
		{"+added line", diffAdd},
		{"-removed line", diffDel},
		{" context line", diffContext},
		{"\\ No newline at end of file", diffNoNewline},
		{"index 83db48f..bf269f4 100644", diffMeta},
	}
	for _, tc := range cases {
		if got := ClassifyDiffLine(tc.line); got != tc.want {
			t.Errorf("ClassifyDiffLine(%q) = %v, want %v", tc.line, got, tc.want)
		}
	}
}

func TestLooksLikeDiffRequiresHunkAndChanges(t *testing.T) {
	diff := "--- a/x.go\n+++ b/x.go\n@@ -1,2 +1,2 @@\n-old\n+new\n same\n"
	if !LooksLikeDiff(diff) {
		t.Fatal("unified diff with hunk and changes must be detected")
	}
	// A Markdown bullet list is not a diff even though lines start with "-".
	if LooksLikeDiff("- first item\n- second item\n") {
		t.Fatal("markdown bullets must not be treated as a diff")
	}
	// A diff header without hunk or change lines is not enough.
	if LooksLikeDiff("--- a/x\n+++ b/x\n") {
		t.Fatal("bare file headers must not trigger the diff view")
	}
}

func TestLooksLikeDiffPreview(t *testing.T) {
	if !LooksLikeDiffPreview("+new line\n-old line") {
		t.Fatal("bare +/- preview must be recognized")
	}
	if !LooksLikeDiffPreview("@@ -1 +1 @@\n-a\n+b\n") {
		t.Fatal("hunk preview must be recognized")
	}
	if LooksLikeDiffPreview("Rewrite the engine\n- then test it") {
		t.Fatal("prose preview must not be colorized as a diff")
	}
	if LooksLikeDiffPreview("") {
		t.Fatal("empty preview must not be a diff")
	}
}

func TestRenderDiffLineWideVsNarrow(t *testing.T) {
	wideAdd := RenderDiffLine("+added", 80)
	if !strings.Contains(wideAdd, "48;2;22;46;28") || !strings.Contains(wideAdd, "+added") {
		t.Fatalf("wide add line missing background tint: %q", wideAdd)
	}
	narrowAdd := RenderDiffLine("+added", 30)
	if strings.Contains(narrowAdd, "48;2;") {
		t.Fatalf("narrow terminals must drop the background tint: %q", narrowAdd)
	}
	if !strings.Contains(narrowAdd, "\x1b[32m+added") {
		t.Fatalf("narrow add line must keep the green marker: %q", narrowAdd)
	}
	narrowDel := RenderDiffLine("-removed", 30)
	if strings.Contains(narrowDel, "48;2;") || !strings.Contains(narrowDel, "\x1b[31m-removed") {
		t.Fatalf("narrow delete line must stay plain red: %q", narrowDel)
	}
	hunk := RenderDiffLine("@@ -1 +1 @@", 30)
	if strings.Contains(hunk, "48;2;") || !strings.Contains(hunk, "@@ -1 +1 @@") {
		t.Fatalf("narrow hunk header must stay plain: %q", hunk)
	}
}

func TestRenderDiffViewFoldsAndExpands(t *testing.T) {
	var b strings.Builder
	b.WriteString("--- a/x.go\n+++ b/x.go\n")
	b.WriteString("@@ -1,30 +1,30 @@\n")
	for i := 0; i < 30; i++ {
		b.WriteString("+added line ")
		b.WriteString(strings.Repeat("x", 2))
		b.WriteString("\n")
	}
	body := b.String()

	folded := RenderDiffView(body, 80, false)
	plainFolded := StripANSI(strings.Join(folded, "\n"))
	if !strings.Contains(plainFolded, "已折叠") {
		t.Fatalf("long diff must fold by default:\n%s", plainFolded)
	}
	if strings.Contains(plainFolded, "added line xx") && strings.Count(plainFolded, "added line xx") > 10 {
		t.Fatalf("folded diff leaked the whole body:\n%s", plainFolded)
	}

	expanded := RenderDiffView(body, 80, true)
	plainExpanded := StripANSI(strings.Join(expanded, "\n"))
	if strings.Contains(plainExpanded, "已折叠") {
		t.Fatalf("expanded diff must not show the fold marker:\n%s", plainExpanded)
	}
	if got := strings.Count(plainExpanded, "added line xx"); got != 30 {
		t.Fatalf("expanded diff should show 30 additions, got %d", got)
	}
}

func TestRenderDiffViewGutterInlineAndGapSeparator(t *testing.T) {
	body := strings.Join([]string{
		"--- a/settings.html",
		"+++ b/settings.html",
		"@@ -10,3 +10,3 @@",
		" keep line",
		"-use Electron engine",
		"+use WebView2 engine",
		"@@ -25,1 +25,1 @@",
		"-old",
		"+new",
	}, "\n")

	lines := RenderDiffView(body, 90, true)
	joined := strings.Join(lines, "\n")
	plain := StripANSI(joined)
	if !strings.Contains(plain, " 10 ") || !strings.Contains(plain, " 11 ") || !strings.Contains(plain, " 25 ") {
		t.Fatalf("expected real line-number gutter, got:\n%s", plain)
	}
	if !strings.Contains(joined, "48;2;125;38;42mElectron") || !strings.Contains(joined, "48;2;38;105;52mWebView2") {
		t.Fatalf("expected inline diff highlight for Electron -> WebView2, got:\n%q", joined)
	}
	// First hunk covers old lines 10..11 (2 lines), next hunk starts at 25 -> 13 unchanged lines.
	if !strings.Contains(plain, "⋯ 13 行未更改") {
		t.Fatalf("expected gap separator between non-contiguous hunks, got:\n%s", plain)
	}
}
