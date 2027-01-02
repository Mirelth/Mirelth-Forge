package tools

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/textutil"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func runSimpleTool(t *testing.T, tool *simpleTool, args map[string]any) *synth.ToolResult {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	res, err := tool.Execute(context.Background(), raw)
	if err != nil {
		t.Fatalf("%s: %v", tool.Name(), err)
	}
	return res
}

func TestGovernToolOutputLineAndTotalCaps(t *testing.T) {
	store := NewOutputStore(t.TempDir())

	long := strings.Repeat("x", 5000)
	out := store.GovernToolOutput("list_dir", "head\n"+long+"\ntail", toolOutputMaxChars, toolOutputMaxLineChars)
	if !strings.Contains(out, "单行超长") || !strings.Contains(out, `id="out-1"`) || !strings.Contains(out, "read_tool_output") {
		t.Fatalf("single long line must be offloaded with a handle:\n%s", out)
	}
	for _, line := range strings.Split(out, "\n") {
		if utf8.RuneCountInString(line) > toolOutputMaxLineChars+100 {
			t.Fatalf("line still too long (%d runes)", utf8.RuneCountInString(line))
		}
	}
	full, err := store.Read("out-1", 1, 3, "")
	if err != nil || !strings.Contains(full, long) {
		t.Fatalf("offloaded single long line not retrievable: err=%v", err)
	}

	var b strings.Builder
	for i := 0; i < 5000; i++ {
		b.WriteString("0123456789abcdefghij\n")
	}
	big := b.String()
	out = store.GovernToolOutput("web_search", big, toolOutputMaxChars, toolOutputMaxLineChars)
	if utf8.RuneCountInString(out) > toolOutputMaxChars+1000 {
		t.Fatalf("governed output still %d runes", utf8.RuneCountInString(out))
	}
	if !strings.Contains(out, "输出过长") || !strings.Contains(out, `id="out-2"`) || !strings.Contains(out, "read_tool_output") {
		t.Fatalf("missing offload pointer:\n%s", out)
	}
	stored, err := store.Read("out-2", 1, 3, "")
	if err != nil || !strings.Contains(stored, "0123456789abcdefghij") {
		t.Fatalf("stored output unreadable: %q err=%v", stored, err)
	}
}

func TestGuardedToolGovernanceExemptsPaginatedTools(t *testing.T) {
	cwd := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: cwd, DataDir: cwd, Mode: config.ModeBuild, Yes: true})
	guard := &Guard{
		Cfg:     &cfg,
		Policy:  security.NewPolicy(config.ApprovalNever),
		Locks:   synth.NewFileLockManager(),
		Outputs: NewOutputStore(t.TempDir()),
	}
	guard.ResetLastSnapshot()
	big := strings.Repeat("payload line with enough text to stay long\n", 2000)
	for _, tc := range []struct {
		name     string
		governed bool
	}{
		{"web_search", true},
		{"list_dir", true},
		{"read_file", false},
		{"read_tool_output", false},
	} {
		name := tc.name
		gt := &guardedTool{
			readOnly: true,
			guard:    guard,
			inner: &simpleTool{
				name:     name,
				readOnly: true,
				fn: func(context.Context, map[string]any) (*synth.ToolResult, error) {
					return synth.NewToolResult(big), nil
				},
			},
		}
		res, err := gt.Execute(context.Background(), json.RawMessage(`{}`))
		if err != nil || res == nil {
			t.Fatalf("%s: res=%v err=%v", name, res, err)
		}
		gotGoverned := strings.Contains(res.Content, "输出过长")
		if gotGoverned != tc.governed {
			t.Fatalf("%s: governed=%v want %v (len=%d)", name, gotGoverned, tc.governed, len(res.Content))
		}
	}
}

func TestReadFileMaxCharsAndLineCap(t *testing.T) {
	dir := t.TempDir()
	var lines []string
	for i := 0; i < 40; i++ {
		lines = append(lines, fmt.Sprintf("%s-%02d", strings.Repeat("a", 90), i))
	}
	if err := os.WriteFile(filepath.Join(dir, "big.txt"), []byte(strings.Join(lines, "\n")), 0o644); err != nil {
		t.Fatal(err)
	}
	tool := newReadFileTool(dir, nil)
	res := runSimpleTool(t, tool, map[string]any{"path": "big.txt", "limit": 40, "max_chars": 300})
	if res.IsError {
		t.Fatalf("read_file failed: %s", res.Content)
	}
	if n := utf8.RuneCountInString(res.Content); n > 450 {
		t.Fatalf("max_chars not honored, output %d runes:\n%s", n, res.Content)
	}
	idx := strings.Index(res.Content, "Next Read: offset=")
	if idx < 0 {
		t.Fatalf("missing Next Read hint:\n%s", res.Content)
	}
	var next int
	if _, err := fmt.Sscanf(res.Content[idx:], "Next Read: offset=%d", &next); err != nil || next <= 1 || next > 40 {
		t.Fatalf("unexpected Next Read offset=%d err=%v", next, err)
	}

	if err := os.WriteFile(filepath.Join(dir, "one.txt"), []byte(strings.Repeat("Z", 5000)), 0o644); err != nil {
		t.Fatal(err)
	}
	res = runSimpleTool(t, tool, map[string]any{"path": "one.txt"})
	if res.IsError || !strings.Contains(res.Content, "单行超长") {
		t.Fatalf("expected single-line truncation, got %+v", res)
	}
}

func TestReadFileRepeatedRangeLadder(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "r.txt"), []byte("alpha\nbeta\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	guard := &Guard{Files: NewFileReadTracker()}
	tool := newReadFileTool(dir, guard)
	for i := 1; i <= 12; i++ {
		res := runSimpleTool(t, tool, map[string]any{"path": "r.txt", "offset": 1, "limit": 2})
		switch i {
		case 1, 2, 4, 6, 7:
			if strings.Contains(res.Content, "重复读取警示") || res.IsError {
				t.Fatalf("call %d should pass quietly: %+v", i, res)
			}
		case 3:
			if !strings.Contains(res.Content, "重复读取警示 3/12") {
				t.Fatalf("call 3 missing step warning: %s", res.Content)
			}
		case 5:
			if !strings.Contains(res.Content, "重复读取警示 5/12") {
				t.Fatalf("call 5 missing step warning: %s", res.Content)
			}
		case 8:
			if !strings.Contains(res.Content, "重复读取警示 8/12") {
				t.Fatalf("call 8 missing step warning: %s", res.Content)
			}
		case 12:
			if !res.IsError || !strings.Contains(res.Content, "已阻止本次 read_file") {
				t.Fatalf("call 12 should be blocked, got %+v", res)
			}
		}
		if i < 12 && res.IsError {
			t.Fatalf("call %d unexpectedly blocked: %s", i, res.Content)
		}
	}
}

func TestReadFileStreamsHugeFile(t *testing.T) {
	if testing.Short() {
		t.Skip("writes a >16MB fixture")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "huge.log")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	bw := bufio.NewWriterSize(f, 1<<20)
	padding := strings.Repeat("p", 90)
	const totalLines = 200000
	for i := 1; i <= totalLines; i++ {
		if _, err := fmt.Fprintf(bw, "%09d %s\n", i, padding); err != nil {
			t.Fatal(err)
		}
	}
	if err := bw.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || info.Size() <= readFileStreamThreshold {
		t.Fatalf("fixture not large enough: %v err=%v", info, err)
	}

	guard := &Guard{Files: NewFileReadTracker()}
	tool := newReadFileTool(dir, guard)
	res := runSimpleTool(t, tool, map[string]any{"path": "huge.log", "offset": 199990, "limit": 5})
	if res.IsError {
		t.Fatalf("streamed read failed: %s", res.Content)
	}
	if !strings.Contains(res.Content, "199990 | 000199990") {
		t.Fatalf("streamed offset not applied:\n%s", res.Content)
	}
	if !strings.Contains(res.Content, "流式读取") || !strings.Contains(res.Content, "Next Read: offset=199995") {
		t.Fatalf("missing streamed Next Read hint:\n%s", res.Content)
	}
	if !guard.Files.Known(path) {
		t.Fatal("streamed read did not record a content hash")
	}
	if err := guard.Files.CheckNotStale(path); err != nil {
		t.Fatalf("streamed hash does not match file: %v", err)
	}
}

func TestWriteFileRequiresReadBeforeOverwrite(t *testing.T) {
	dir := t.TempDir()
	guard := &Guard{Files: NewFileReadTracker()}
	w := newWriteFileTool(dir, guard)

	res := runSimpleTool(t, w, map[string]any{"path": "new.txt", "content": "v1"})
	if res.IsError || !strings.Contains(res.Content, "已创建") {
		t.Fatalf("create failed: %+v", res)
	}
	res = runSimpleTool(t, w, map[string]any{"path": "new.txt", "content": "v2"})
	if res.IsError || !strings.Contains(res.Content, "已覆盖") {
		t.Fatalf("overwrite of session-written file failed: %+v", res)
	}

	legacy := filepath.Join(dir, "legacy.txt")
	if err := os.WriteFile(legacy, []byte("legacy"), 0o644); err != nil {
		t.Fatal(err)
	}
	res = runSimpleTool(t, w, map[string]any{"path": "legacy.txt", "content": "clobbered"})
	if !res.IsError || !strings.Contains(res.Content, "请先调用 read_file") {
		t.Fatalf("expected unread-overwrite refusal, got %+v", res)
	}
	if raw, _ := os.ReadFile(legacy); string(raw) != "legacy" {
		t.Fatalf("refused overwrite still changed the file: %q", raw)
	}

	r := newReadFileTool(dir, guard)
	if rr := runSimpleTool(t, r, map[string]any{"path": "legacy.txt"}); rr.IsError {
		t.Fatalf("read_file failed: %s", rr.Content)
	}
	res = runSimpleTool(t, w, map[string]any{"path": "legacy.txt", "content": "updated"})
	if res.IsError {
		t.Fatalf("overwrite after read_file failed: %s", res.Content)
	}
}

func TestEditFilePreservesLegacyEncodings(t *testing.T) {
	dir := t.TempDir()
	guard := &Guard{Files: NewFileReadTracker()}
	edit := newEditFileTool(dir, guard)

	u16raw, err := (textutil.TextFormat{Encoding: "utf-16le"}).Encode("第一行\r\n第二行\r\n")
	if err != nil {
		t.Fatal(err)
	}
	u16path := filepath.Join(dir, "u16.txt")
	if err := os.WriteFile(u16path, u16raw, 0o644); err != nil {
		t.Fatal(err)
	}
	guard.Files.Record(u16path, u16raw)
	if res := runSimpleTool(t, edit, map[string]any{"path": "u16.txt", "old_str": "第二行", "new_str": "换过了"}); res.IsError {
		t.Fatalf("utf-16 edit failed: %s", res.Content)
	}
	got, _ := os.ReadFile(u16path)
	if !textutil.HasUTF16BOM(got) {
		t.Fatal("UTF-16 BOM was not preserved")
	}
	if decoded := textutil.DecodeTextBytes(got).Text; decoded != "第一行\r\n换过了\r\n" {
		t.Fatalf("unexpected UTF-16 content: %q", decoded)
	}

	gbkRaw, err := (textutil.TextFormat{Encoding: "gbk"}).Encode("订单：100\n")
	if err != nil {
		t.Fatal(err)
	}
	gbkPath := filepath.Join(dir, "gbk.txt")
	if err := os.WriteFile(gbkPath, gbkRaw, 0o644); err != nil {
		t.Fatal(err)
	}
	guard.Files.Record(gbkPath, gbkRaw)
	if res := runSimpleTool(t, edit, map[string]any{"path": "gbk.txt", "old_str": "100", "new_str": "200"}); res.IsError {
		t.Fatalf("gbk edit failed: %s", res.Content)
	}
	got, _ = os.ReadFile(gbkPath)
	decoded := textutil.DecodeTextBytes(got)
	if decoded.Encoding != "gbk" || decoded.Text != "订单：200\n" {
		t.Fatalf("GBK encoding not preserved: encoding=%s text=%q", decoded.Encoding, decoded.Text)
	}
}

func TestWriteFilePreservesEncodingOnOverwrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "u16.txt")
	raw, err := (textutil.TextFormat{Encoding: "utf-16le"}).Encode("a\r\nb\r\n")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	guard := &Guard{Files: NewFileReadTracker()}
	if res := runSimpleTool(t, newReadFileTool(dir, guard), map[string]any{"path": "u16.txt"}); res.IsError {
		t.Fatalf("read_file failed: %s", res.Content)
	}
	res := runSimpleTool(t, newWriteFileTool(dir, guard), map[string]any{"path": "u16.txt", "content": "x\ny"})
	if res.IsError {
		t.Fatalf("write_file failed: %s", res.Content)
	}
	if !strings.Contains(res.Content, "保留 utf-16le 编码") {
		t.Fatalf("missing encoding note: %s", res.Content)
	}
	got, _ := os.ReadFile(path)
	if !textutil.HasUTF16BOM(got) {
		t.Fatal("UTF-16 BOM lost on write_file")
	}
	if decoded := textutil.DecodeTextBytes(got).Text; decoded != "x\r\ny" {
		t.Fatalf("newline style not preserved: %q", decoded)
	}
}

func TestApplyPatchStaleCheckAndRecord(t *testing.T) {
	dir := t.TempDir()
	guard := &Guard{Files: NewFileReadTracker()}
	ap := newApplyPatchTool(dir, guard)
	rf := newReadFileTool(dir, guard)
	keep := filepath.Join(dir, "keep.txt")
	if err := os.WriteFile(keep, []byte("one\ntwo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if res := runSimpleTool(t, rf, map[string]any{"path": "keep.txt"}); res.IsError {
		t.Fatal(res.Content)
	}
	if err := os.WriteFile(keep, []byte("one\nTWO\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	patch := strings.Join([]string{
		"*** Begin Patch",
		"*** Update File: keep.txt",
		"@@ -1,2 +1,2 @@",
		" one",
		"-two",
		"+TWO2",
		"*** End Patch",
	}, "\n")
	res := runSimpleTool(t, ap, map[string]any{"patch": patch})
	if !res.IsError || !strings.Contains(res.Content, "外部修改") {
		t.Fatalf("expected stale check to block apply_patch, got %+v", res)
	}

	if err := os.WriteFile(keep, []byte("one\ntwo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rr := runSimpleTool(t, rf, map[string]any{"path": "keep.txt"}); rr.IsError {
		t.Fatal(rr.Content)
	}
	if res := runSimpleTool(t, ap, map[string]any{"patch": patch}); res.IsError {
		t.Fatalf("apply_patch failed after refresh: %s", res.Content)
	}
	if err := guard.Files.CheckNotStale(keep); err != nil {
		t.Fatalf("apply_patch did not Record the updated file: %v", err)
	}

	drop := filepath.Join(dir, "drop.txt")
	if err := os.WriteFile(drop, []byte("bye\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if rr := runSimpleTool(t, rf, map[string]any{"path": "drop.txt"}); rr.IsError {
		t.Fatal(rr.Content)
	}
	if err := os.WriteFile(drop, []byte("changed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	delPatch := "*** Begin Patch\n*** Delete File: drop.txt\n*** End Patch"
	if res := runSimpleTool(t, ap, map[string]any{"patch": delPatch}); !res.IsError || !strings.Contains(res.Content, "外部修改") {
		t.Fatalf("expected stale check to block delete, got %+v", res)
	}
}

func TestGuardedToolOffloadsHugeSingleLineMCPResult(t *testing.T) {
	cwd := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: cwd, DataDir: cwd, Mode: config.ModeBuild, Yes: true})
	guard := &Guard{
		Cfg:     &cfg,
		Policy:  security.NewPolicy(config.ApprovalNever),
		Locks:   synth.NewFileLockManager(),
		Outputs: NewOutputStore(t.TempDir()),
	}
	guard.ResetLastSnapshot()
	for _, size := range []int{10_000, 100_000} {
		payload := strings.Repeat("Q", size)
		gt := &guardedTool{
			readOnly: true,
			guard:    guard,
			inner: &simpleTool{
				name:     "mcp__demo",
				readOnly: true,
				fn: func(context.Context, map[string]any) (*synth.ToolResult, error) {
					return synth.NewToolResult(payload), nil
				},
			},
		}
		res, err := gt.Execute(context.Background(), json.RawMessage(`{}`))
		if err != nil || res == nil {
			t.Fatalf("size %d: res=%v err=%v", size, res, err)
		}
		if !strings.Contains(res.Content, "read_tool_output") {
			t.Fatalf("size %d: missing offload handle:\n%.400s", size, res.Content)
		}
		id := ""
		if idx := strings.Index(res.Content, `id="`); idx >= 0 {
			rest := res.Content[idx+4:]
			if end := strings.Index(rest, `"`); end > 0 {
				id = rest[:end]
			}
		}
		if id == "" {
			t.Fatalf("size %d: no output id in reply", size)
		}
		full, rerr := guard.Outputs.Read(id, 1, 1000, "")
		if rerr != nil {
			t.Fatalf("size %d: read_tool_output failed: %v", size, rerr)
		}
		if !strings.Contains(full, payload) {
			t.Fatalf("size %d: offloaded text does not contain the original payload", size)
		}
	}
}

func TestWriteFileNormalizesLF(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "lf.txt")
	if err := os.WriteFile(path, []byte("a\nb\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	guard := &Guard{Files: NewFileReadTracker()}
	if res := runSimpleTool(t, newReadFileTool(dir, guard), map[string]any{"path": "lf.txt"}); res.IsError {
		t.Fatal(res.Content)
	}
	res := runSimpleTool(t, newWriteFileTool(dir, guard), map[string]any{"path": "lf.txt", "content": "x\r\ny\r\n"})
	if res.IsError {
		t.Fatalf("write_file failed: %s", res.Content)
	}
	got, _ := os.ReadFile(path)
	if strings.Contains(string(got), "\r") {
		t.Fatalf("LF file gained CRLF line endings: %q", got)
	}
	if string(got) != "x\ny\n" {
		t.Fatalf("unexpected LF content: %q", got)
	}
}

func TestRepeatReadCounterResetsWhenContentChanges(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "moving.txt")
	tool := newReadFileTool(dir, &Guard{Files: NewFileReadTracker()})
	for i := 1; i <= 14; i++ {
		if err := os.WriteFile(path, []byte(fmt.Sprintf("value-%02d\n", i)), 0o644); err != nil {
			t.Fatal(err)
		}
		res := runSimpleTool(t, tool, map[string]any{"path": "moving.txt", "offset": 1, "limit": 1})
		if res.IsError {
			t.Fatalf("read %d blocked: %s", i, res.Content)
		}
		if strings.Contains(res.Content, "重复读取警示") {
			t.Fatalf("read %d warned despite changed content: %s", i, res.Content)
		}
	}
}

func TestRepeatReadCounterResetsAfterWrite(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rw.txt")
	if err := os.WriteFile(path, []byte("alpha\nbeta\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	guard := &Guard{Files: NewFileReadTracker()}
	read := newReadFileTool(dir, guard)
	for i := 1; i <= 3; i++ {
		res := runSimpleTool(t, read, map[string]any{"path": "rw.txt", "offset": 1, "limit": 2})
		if i == 3 && !strings.Contains(res.Content, "重复读取警示 3/12") {
			t.Fatalf("third unchanged read should warn: %s", res.Content)
		}
		if i < 3 && strings.Contains(res.Content, "重复读取警示") {
			t.Fatalf("read %d warned too early", i)
		}
	}
	if res := runSimpleTool(t, newEditFileTool(dir, guard), map[string]any{"path": "rw.txt", "old_str": "beta", "new_str": "BETA"}); res.IsError {
		t.Fatalf("edit_file failed: %s", res.Content)
	}
	res := runSimpleTool(t, read, map[string]any{"path": "rw.txt", "offset": 1, "limit": 2})
	if res.IsError || strings.Contains(res.Content, "重复读取警示") {
		t.Fatalf("counter should reset after a write: %+v", res)
	}
}

func TestReadFileStreamedOffsetBeyondEOF(t *testing.T) {
	if testing.Short() {
		t.Skip("writes a >16MB fixture")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "huge.log")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	bw := bufio.NewWriterSize(f, 1<<20)
	const totalLines = 200000
	for i := 1; i <= totalLines; i++ {
		if _, err := fmt.Fprintf(bw, "%09d %s\n", i, strings.Repeat("q", 90)); err != nil {
			t.Fatal(err)
		}
	}
	if err := bw.Flush(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	res := runSimpleTool(t, newReadFileTool(dir, &Guard{Files: NewFileReadTracker()}), map[string]any{
		"path": "huge.log", "offset": totalLines + 50, "limit": 5,
	})
	if res.IsError {
		t.Fatalf("beyond-EOF read failed: %s", res.Content)
	}
	if !strings.Contains(res.Content, "之前已结束") || !strings.Contains(res.Content, fmt.Sprintf("共 %d 行", totalLines)) {
		t.Fatalf("missing explicit beyond-EOF hint:\n%s", res.Content)
	}
}

func TestReadFileLargeUTF16RecordsFingerprintBeforeRefusing(t *testing.T) {
	if testing.Short() {
		t.Skip("writes a >16MB fixture")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "wide16.txt")
	line := make([]byte, 0, 200)
	for _, r := range strings.Repeat("a", 99) + "\n" {
		line = append(line, byte(r), 0)
	}
	raw := append([]byte{0xFF, 0xFE}, bytes.Repeat(line, 100000)...)
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || info.Size() <= readFileStreamThreshold {
		t.Fatalf("fixture not large enough: %v err=%v", info, err)
	}
	guard := &Guard{Files: NewFileReadTracker()}
	res := runSimpleTool(t, newReadFileTool(dir, guard), map[string]any{"path": "wide16.txt"})
	if !res.IsError || !strings.Contains(res.Content, "UTF-16") {
		t.Fatalf("expected UTF-16 streaming refusal, got %+v", res)
	}
	if !strings.Contains(res.Content, "write_file") {
		t.Fatalf("refusal should suggest an actionable path: %s", res.Content)
	}
	if !guard.Files.Known(path) {
		t.Fatal("refused large UTF-16 read did not record a fingerprint")
	}
	wres := runSimpleTool(t, newWriteFileTool(dir, guard), map[string]any{"path": "wide16.txt", "content": "small"})
	if wres.IsError {
		t.Fatalf("write_file after refused read still blocked: %s", wres.Content)
	}
	if !strings.Contains(wres.Content, "超过 16MB") {
		t.Fatalf("large-file write should explain its UTF-8 fallback: %s", wres.Content)
	}
	if got, _ := os.ReadFile(path); string(got) != "small" {
		t.Fatalf("unexpected rewritten content: %q", got)
	}
}
