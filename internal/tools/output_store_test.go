package tools

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
)

func extractOutputID(t *testing.T, text string) string {
	t.Helper()
	idx := strings.Index(text, `id="`)
	if idx < 0 {
		t.Fatalf("missing output id in preview:\n%s", text)
	}
	rest := text[idx+4:]
	end := strings.Index(rest, `"`)
	if end <= 0 {
		t.Fatalf("malformed output id in preview:\n%s", text)
	}
	return rest[:end]
}

func TestFormatOffloadedKeepsHeadTailAndSpillsFullText(t *testing.T) {
	store := NewOutputStore(t.TempDir())

	small := "plain small output"
	if got := store.FormatOffloaded("bash", small, 16000); got != small {
		t.Fatalf("small output must pass through unchanged, got %q", got)
	}

	var b strings.Builder
	b.WriteString("src/head.go:1:5: HEAD_COMPILE_ERROR: undefined: foo\n")
	for i := 0; i < 1200; i++ {
		fmt.Fprintf(&b, "MIDDLE_%04d_padding-line-0123456789abcdefghijklmnopqrstuvwxyz\n", i)
	}
	b.WriteString("--- FAIL: TestTailError (0.01s)\n")
	b.WriteString("FAIL_TAIL_SUMMARY_MARKER\n")
	full := b.String()

	preview := store.FormatOffloaded("bash", full, 16000)
	if !strings.Contains(preview, "HEAD_COMPILE_ERROR") {
		t.Fatalf("head error not preserved:\n%.500s", preview)
	}
	if !strings.Contains(preview, "FAIL_TAIL_SUMMARY_MARKER") {
		t.Fatalf("tail test summary not preserved:\n%.500s", preview[len(preview)-500:])
	}
	if !strings.Contains(preview, "已省略中间部分") || !strings.Contains(preview, "已保留头部与尾部") {
		t.Fatalf("missing omission marker:\n%.500s", preview)
	}
	if strings.Contains(preview, "MIDDLE_0600_") {
		t.Fatal("middle padding leaked into the inline preview")
	}
	id := extractOutputID(t, preview)
	if id != "out-1" {
		t.Fatalf("id = %q, want out-1", id)
	}
	if _, err := os.Stat(filepath.Join(store.dir, "out-1-bash.log")); err != nil {
		t.Fatalf("spilled file missing: %v", err)
	}

	firstPage, err := store.Read(id, 1, 1000, "")
	if err != nil {
		t.Fatalf("Read spilled output: %v", err)
	}
	for _, want := range []string{"HEAD_COMPILE_ERROR", "MIDDLE_0600_"} {
		if !strings.Contains(firstPage, want) {
			t.Fatalf("first spilled page missing %q", want)
		}
	}
	tailPage, err := store.Read(id, 1195, 50, "")
	if err != nil {
		t.Fatalf("Read spilled output tail: %v", err)
	}
	if !strings.Contains(tailPage, "FAIL_TAIL_SUMMARY_MARKER") {
		t.Fatalf("spilled tail page missing failure marker:\n%s", tailPage)
	}
	grepPage, err := store.Read(id, 1, 0, "FAIL_TAIL_SUMMARY_MARKER")
	if err != nil || !strings.Contains(grepPage, "FAIL_TAIL_SUMMARY_MARKER") {
		t.Fatalf("grep on spilled output failed: err=%v page=%q", err, grepPage)
	}
}

func TestFormatOffloadedUTF8HeadBoundary(t *testing.T) {
	store := NewOutputStore(t.TempDir())
	var b strings.Builder
	for i := 0; i < 800; i++ {
		b.WriteString("错误行-编译输出-中文内容-0123456789\n")
	}
	preview := store.FormatOffloaded("bash", b.String(), 1000)
	if !utf8.ValidString(preview) {
		t.Fatal("preview contains invalid UTF-8 after byte-budget truncation")
	}
	_ = store
}

func TestGovernToolOutputKeepsTailError(t *testing.T) {
	store := NewOutputStore(t.TempDir())
	var b strings.Builder
	b.WriteString("HEAD_BUILD_STEP\n")
	for i := 0; i < 4000; i++ {
		b.WriteString("0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ\n")
	}
	b.WriteString("TAIL_TEST_SUMMARY_FAILED\n")
	out := store.GovernToolOutput("bash", b.String(), toolOutputMaxChars, toolOutputMaxLineChars)
	if !strings.Contains(out, "HEAD_BUILD_STEP") || !strings.Contains(out, "TAIL_TEST_SUMMARY_FAILED") {
		t.Fatalf("governed output lost head or tail marker:\n%.400s\n...\n%.400s", out, out[max(0, len(out)-400):])
	}
	if !strings.Contains(out, "read_tool_output") {
		t.Fatalf("governed output missing read_tool_output handle:\n%s", out)
	}
}

func TestEnsureSavedReusesVerifiedInlineIDAndSavesNew(t *testing.T) {
	store := NewOutputStore(t.TempDir())
	if got := InlineOutputID("plain output"); got != "" {
		t.Fatalf("InlineOutputID on plain text = %q, want empty", got)
	}
	// Incidental id="out-..." literals in arbitrary output are not markers.
	literal := `{"node": "out-999"}` + ` id="out-999"` + `
full output body with literal out-999`
	if got := InlineOutputID(literal); got != "" {
		t.Fatalf("InlineOutputID on literal id text = %q, want empty", got)
	}
	id := store.EnsureSaved("bash", literal)
	if id == "" || id == "out-999" || id != "out-1" {
		t.Fatalf("EnsureSaved literal output id = %q, want fresh out-1", id)
	}
	page, err := store.Read(id, 1, 10, "")
	if err != nil || !strings.Contains(page, "full output body with literal out-999") {
		t.Fatalf("saved literal output not readable: err=%v page=%q", err, page)
	}
	// A governance marker referencing an id that is not in this store must not
	// be reused; the text is spilled under a fresh id instead.
	foreign := `[提示：完整输出已落盘 id="out-7"]`
	if got := InlineOutputID(foreign); got != "out-7" {
		t.Fatalf("InlineOutputID(foreign marker) = %q, want out-7", got)
	}
	fresh := store.EnsureSaved("bash", foreign)
	if fresh == "out-7" || fresh == "" || fresh == id {
		t.Fatalf("EnsureSaved foreign marker id = %q, want fresh id", fresh)
	}
	if page, err := store.Read(fresh, 1, 10, ""); err != nil || !strings.Contains(page, foreign) {
		t.Fatalf("foreign marker text not readable: err=%v page=%q", err, page)
	}
	// A governance marker referencing an id present in this store is reused.
	before := len(store.SnapshotFiles())
	realSpill := `[提示：完整输出已落盘 id="` + id + `"；可调用 read_tool_output(id="` + id + `")]`
	if got := store.EnsureSaved("bash", realSpill); got != id {
		t.Fatalf("EnsureSaved existing marker id = %q, want %q", got, id)
	}
	if got := InlineOutputID(`read_tool_output(id="` + id + `", offset=1, limit=200)`); got != id {
		t.Fatalf("InlineOutputID read_tool_output marker = %q, want %q", got, id)
	}
	if got := InlineOutputID(`完整输出已落盘 id=` + id + `]`); got != id {
		t.Fatalf("InlineOutputID unquoted spill marker = %q, want %q", got, id)
	}
	if after := len(store.SnapshotFiles()); after != before {
		t.Fatalf("EnsureSaved spilled again for existing id: files %d -> %d", before, after)
	}
	// Repeated Save of identical content deduplicates to the existing id.
	if again, _, err := store.Save("other", literal); err != nil || again != id {
		t.Fatalf("Save dedupe = (%q, %v), want %q", again, err, id)
	}
	// A nil store never returns an inline marker id.
	var nilStore *OutputStore
	if got := nilStore.EnsureSaved("bash", foreign); got != "" {
		t.Fatalf("nil store EnsureSaved = %q, want empty", got)
	}
}

func TestEnsureSavedIgnoresIncidentalTrailingMarkerText(t *testing.T) {
	store := NewOutputStore(t.TempDir())
	original := "ORIGINAL_FULL_LOG_OUTPUT\n"
	id, _, err := store.Save("bash", original)
	if err != nil || id == "" {
		t.Fatalf("seed Save = (%q, %v)", id, err)
	}
	marker := `完整输出已落盘 id="` + id + `"`
	readMarker := `read_tool_output(id="` + id + `", offset=1, limit=200)`
	incidental := []string{
		// Marker-shaped literal inside output body, with trailing body afterward.
		"log line one\n[提示：" + marker + "；可调用 " + readMarker + "]\nmore trailing log line\n",
		// Marker literal embeds an existing id but is not a trailing governance footer.
		`{"notice":"` + marker + `"}` + "\n",
		"function fixture() {\n  return `[提示：" + marker + "]`\n}\n",
		// Bare spill marker without the bracketed trailing footer.
		marker,
		"echo " + readMarker + " && echo done\n",
	}
	for i, text := range incidental {
		if got := InlineOutputID(text); got != "" {
			t.Fatalf("case %d: InlineOutputID(literal) = %q, want empty", i, got)
		}
		got := store.EnsureSaved("bash", text)
		if got == "" || got == id {
			t.Fatalf("case %d: EnsureSaved(literal) = %q, want fresh id (existing %q)", i, got, id)
		}
		page, err := store.Read(got, 1, 10, "")
		if err != nil || !strings.Contains(page, "log line one") && !strings.Contains(page, "fixture") && !strings.Contains(page, "notice") && !strings.Contains(page, marker) && !strings.Contains(page, readMarker) {
			t.Fatalf("case %d: saved literal output not readable: err=%v page=%q", i, err, page)
		}
	}

	// The real governance footer produced by offloading reuses the stored id.
	var b strings.Builder
	b.WriteString("HEAD_LINE\n")
	for i := 0; i < 3000; i++ {
		b.WriteString("padding-line-0123456789abcdefghijklmnopqrstuvwxyz\n")
	}
	b.WriteString("TAIL_LINE\n")
	governed := store.GovernToolOutput("bash", b.String(), toolOutputMaxChars, toolOutputMaxLineChars)
	governedID := extractOutputID(t, governed)
	filesBefore := len(store.SnapshotFiles())
	if got := store.EnsureSaved("bash", governed); got != governedID {
		t.Fatalf("EnsureSaved(governed footer) = %q, want %q", got, governedID)
	}
	if got := len(store.SnapshotFiles()); got != filesBefore {
		t.Fatalf("EnsureSaved(governed footer) spilled again: files %d -> %d", filesBefore, got)
	}

	// A footer whose spill/read markers disagree is not trusted.
	conflicting := `[提示：完整输出已落盘 id="` + id + `"；可调用 read_tool_output(id="out-999")]`
	if got := InlineOutputID(conflicting); got != "" {
		t.Fatalf("InlineOutputID(conflicting markers) = %q, want empty", got)
	}
}

func bigBashOutputCommand() string {
	const padding = "0123456789012345678901234567890123456789"
	switch currentShell().Kind {
	case "cmd":
		return "echo HEAD_BUILD_ERROR & for /L %i in (1,1,400) do @echo line-%i-" + padding + " & echo FAIL_TAIL_TEST_SUMMARY"
	case "pwsh":
		return "Write-Output 'HEAD_BUILD_ERROR'; 1..400 | ForEach-Object { \"line-$_-" + padding + "\" }; Write-Output 'FAIL_TAIL_TEST_SUMMARY'"
	default:
		return "echo HEAD_BUILD_ERROR; i=1; while [ $i -le 400 ]; do echo \"line-$i-" + padding + "\"; i=$((i+1)); done; echo FAIL_TAIL_TEST_SUMMARY"
	}
}

func TestBashLargeOutputSpillsHeadTailAndIsReadable(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: dir, DataDir: t.TempDir(), Mode: config.ModeBuild, Yes: true})
	store := NewOutputStore(t.TempDir())
	guard := &Guard{Cfg: &cfg, Outputs: store}
	tool := newBashTool(&cfg, guard)

	res := runSimpleTool(t, tool, map[string]any{"command": bigBashOutputCommand()})
	if res.IsError {
		t.Fatalf("bash command failed: %s", res.Content)
	}
	if !strings.Contains(res.Content, "HEAD_BUILD_ERROR") {
		t.Fatalf("bash result lost head marker:\n%.400s", res.Content)
	}
	if !strings.Contains(res.Content, "FAIL_TAIL_TEST_SUMMARY") {
		t.Fatalf("bash result lost tail failure marker:\n%.400s", res.Content[max(0, len(res.Content)-400):])
	}
	if !strings.Contains(res.Content, "read_tool_output") {
		t.Fatalf("bash result missing read_tool_output hint:\n%.400s", res.Content)
	}
	id := extractOutputID(t, res.Content)

	readTool := newReadToolOutputTool(store)
	grepRes := runSimpleTool(t, readTool, map[string]any{"id": id, "grep": "FAIL_TAIL_TEST_SUMMARY"})
	if grepRes.IsError || !strings.Contains(grepRes.Content, "FAIL_TAIL_TEST_SUMMARY") {
		t.Fatalf("read_tool_output grep failed: %+v", grepRes)
	}

	page := runSimpleTool(t, readTool, map[string]any{"id": id, "offset": 200, "limit": 3})
	if page.IsError {
		t.Fatalf("read_tool_output pagination failed: %+v", page)
	}
	// Line 1 is HEAD_BUILD_ERROR, so loop line-i sits on output line i+1.
	for i := 199; i <= 201; i++ {
		want := "line-" + itoa(i) + "-"
		if !strings.Contains(page.Content, want) {
			t.Fatalf("page missing %q:\n%s", want, page.Content)
		}
	}
	if !strings.Contains(page.Content, "offset=203") {
		t.Fatalf("page missing continuation hint:\n%s", page.Content)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
