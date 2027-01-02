package tools

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/textutil"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

// FileReadTracker tracks SHA-256 hashes of files read or written during a session
// to detect external modifications before overwriting (stale-read conflict guard),
// remembers which files the agent has actually seen, and counts repeated reads of
// the same file range so read_file can escalate warnings and finally break loops.
type FileReadTracker struct {
	mu     sync.Mutex
	hashes map[string][32]byte
	reads  map[string]bool
	ranges map[string]int
}

func NewFileReadTracker() *FileReadTracker {
	return &FileReadTracker{
		hashes: map[string][32]byte{},
		reads:  map[string]bool{},
		ranges: map[string]int{},
	}
}

func (ft *FileReadTracker) Record(abs string, data []byte) {
	ft.RecordSum(abs, sha256.Sum256(data))
}

// RecordSum stores a precomputed content hash, used after streaming reads that
// hash the file without keeping it in memory. A changed hash resets the
// repeated-read counters for that file.
func (ft *FileReadTracker) RecordSum(abs string, sum [32]byte) {
	if ft == nil || abs == "" {
		return
	}
	key := filepath.Clean(abs)
	ft.mu.Lock()
	prev, tracked := ft.hashes[key]
	ft.hashes[key] = sum
	if tracked && prev != sum {
		ft.clearRangesLocked(key)
	}
	ft.mu.Unlock()
}

// MarkRead records the content hash and marks abs as read this session.
func (ft *FileReadTracker) MarkRead(abs string, data []byte) {
	if ft == nil || abs == "" {
		return
	}
	key := filepath.Clean(abs)
	sum := sha256.Sum256(data)
	ft.mu.Lock()
	prev, tracked := ft.hashes[key]
	ft.hashes[key] = sum
	if ft.reads == nil {
		ft.reads = map[string]bool{}
	}
	ft.reads[key] = true
	if tracked && prev != sum {
		ft.clearRangesLocked(key)
	}
	ft.mu.Unlock()
}

// clearRangesLocked forgets repeated-read counters for one file. It runs
// whenever the content hash changes so only consecutive reads of unchanged
// content accumulate toward the loop guard.
func (ft *FileReadTracker) clearRangesLocked(key string) {
	if len(ft.ranges) == 0 {
		return
	}
	prefix := key + "\x00"
	for k := range ft.ranges {
		if strings.HasPrefix(k, prefix) {
			delete(ft.ranges, k)
		}
	}
}

// Known reports whether this session has read or written abs, so its content
// may be overwritten without a fresh read.
func (ft *FileReadTracker) Known(abs string) bool {
	if ft == nil || abs == "" {
		return false
	}
	key := filepath.Clean(abs)
	ft.mu.Lock()
	_, tracked := ft.hashes[key]
	read := ft.reads[key]
	ft.mu.Unlock()
	return tracked || read
}

// Forget removes all tracking for abs after it is deleted, so later writes to
// the same path are not misclassified as stale edits of a vanished file.
func (ft *FileReadTracker) Forget(abs string) {
	if ft == nil || abs == "" {
		return
	}
	key := filepath.Clean(abs)
	ft.mu.Lock()
	delete(ft.hashes, key)
	delete(ft.reads, key)
	ft.clearRangesLocked(key)
	ft.mu.Unlock()
}

// NotePatternRead counts repeated pattern-location reads for one file; each
// distinct pattern gets its own bucket so different searches do not collide.
func (ft *FileReadTracker) NotePatternRead(abs, pattern string) int {
	if ft == nil || abs == "" {
		return 0
	}
	key := fmt.Sprintf("%s\x00pattern\x00%s", filepath.Clean(abs), pattern)
	ft.mu.Lock()
	if ft.ranges == nil {
		ft.ranges = map[string]int{}
	}
	ft.ranges[key]++
	n := ft.ranges[key]
	ft.mu.Unlock()
	return n
}

// NoteReadRange counts how many times this session has read the same file
// range. The counter never resets so a loop cannot dodge it by interleaving
// reads of other ranges.
func (ft *FileReadTracker) NoteReadRange(abs string, offset, limit int) int {
	if ft == nil || abs == "" {
		return 0
	}
	key := fmt.Sprintf("%s\x00%d\x00%d", filepath.Clean(abs), offset, limit)
	ft.mu.Lock()
	if ft.ranges == nil {
		ft.ranges = map[string]int{}
	}
	ft.ranges[key]++
	n := ft.ranges[key]
	ft.mu.Unlock()
	return n
}

func (ft *FileReadTracker) CheckNotStale(abs string) error {
	if ft == nil || abs == "" {
		return nil
	}
	key := filepath.Clean(abs)
	ft.mu.Lock()
	prev, tracked := ft.hashes[key]
	ft.mu.Unlock()
	if !tracked {
		return nil
	}
	cur, err := hashFileAbs(abs)
	if err != nil {
		return nil
	}
	if cur != prev {
		return fmt.Errorf("文件 %s 在上次读取后已被外部修改（内容哈希不一致），请先重新调用 read_file 查看最新内容后再修改", filepath.Base(abs))
	}
	return nil
}

// hashFileAbs streams a file through SHA-256 so stale checks on multi-GB files
// never load them into memory.
func hashFileAbs(abs string) ([32]byte, error) {
	var sum [32]byte
	f, err := os.Open(abs)
	if err != nil {
		return sum, err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return sum, err
	}
	copy(sum[:], h.Sum(nil))
	return sum, nil
}

// readFileHead reads at most maxBytes from the start of a file, used to sniff
// the encoding of oversized files without loading them.
func readFileHead(abs string, maxBytes int) []byte {
	f, err := os.Open(abs)
	if err != nil {
		return nil
	}
	defer f.Close()
	head := make([]byte, maxBytes)
	n, _ := io.ReadFull(f, head)
	return head[:n]
}

func renderNotebookText(data []byte) (string, bool) {
	var nb struct {
		Cells []struct {
			CellType string `json:"cell_type"`
			Source   any    `json:"source"`
		} `json:"cells"`
	}
	if json.Unmarshal(data, &nb) != nil || len(nb.Cells) == 0 {
		return "", false
	}
	var sb strings.Builder
	for i, c := range nb.Cells {
		fmt.Fprintf(&sb, "### Cell %d (%s)\n", i+1, c.CellType)
		switch src := c.Source.(type) {
		case string:
			sb.WriteString(src)
		case []any:
			for _, item := range src {
				if line, ok := item.(string); ok {
					sb.WriteString(line)
				}
			}
		}
		if !strings.HasSuffix(sb.String(), "\n") {
			sb.WriteByte('\n')
		}
		sb.WriteByte('\n')
	}
	return strings.TrimRight(sb.String(), "\n"), true
}

type simpleTool struct {
	name     string
	desc     string
	params   json.RawMessage
	readOnly bool
	fn       func(ctx context.Context, args map[string]any) (*synth.ToolResult, error)
}

func (t *simpleTool) Name() string                { return t.name }
func (t *simpleTool) Description() string         { return t.desc }
func (t *simpleTool) Parameters() json.RawMessage { return t.params }
func (t *simpleTool) Execute(ctx context.Context, raw json.RawMessage) (*synth.ToolResult, error) {
	args := map[string]any{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &args); err != nil {
			return synth.NewToolErrorResult("工具参数 JSON 解析失败：" + err.Error()), nil
		}
	}
	return t.fn(ctx, args)
}

func strArg(args map[string]any, key string) (string, bool) {
	v, ok := args[key]
	if !ok {
		return "", false
	}
	s, ok := v.(string)
	return s, ok
}

func intArg(args map[string]any, key string, def int) int {
	v, ok := args[key]
	if !ok {
		return def
	}
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	}
	return def
}

func boolArg(args map[string]any, key string) bool {
	v, ok := args[key].(bool)
	return ok && v
}

// ---- read_file / write_file / edit_file / apply_patch / list_dir / glob / grep / repo_map ----

const (
	readFileDefaultMaxChars = 100_000
	readFileMaxCharsLimit   = 100_000
	readFileMaxLineChars    = 2_000
	// Files above this size are streamed line-by-line instead of being loaded
	// whole, so a multi-GB file can never balloon the agent's memory.
	readFileStreamThreshold = 16 << 20

	repeatedReadBlockAt = 12
)

var repeatedReadWarnSteps = []int{3, 5, 8}

func newReadFileTool(cwd string, guard *Guard) *simpleTool {
	return &simpleTool{
		name:     "read_file",
		desc:     "Read a file (text, .ipynb, or png/jpg/gif/webp image) with line numbers; images attach directly for vision models or fall back to AnalyzeImage. Use offset/limit for large files and max_chars (default/max 100000) to cap output; lines >2000 chars are truncated.",
		readOnly: true,
		params:   json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"offset":{"type":"integer"},"limit":{"type":"integer"},"max_chars":{"type":"integer"},"hashlines":{"type":"boolean","description":"若为 true，每行附带 #3位内容哈希 锚点（供 edit_file/multi_edit start_anchor/end_anchor 精确编辑）"},"question":{"type":"string","description":"读取图片时为多模态分析提供的问题"}},"required":["path"],"additionalProperties":false}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			target, _ := strArg(args, "path")
			if target == "" {
				return synth.NewToolErrorResult("缺少 path 参数"), nil
			}
			abs, err := security.ResolveWithin(cwd, target)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			info, err := os.Stat(abs)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			if info.IsDir() {
				return synth.NewToolErrorResult("这是一个目录，无法按文件读取：" + target), nil
			}
			disp := security.RelativeDisplay(cwd, abs)
			if isImageFilePath(abs) || (info.Size() <= toolImageInputMaxBytes && isImageBytes(readFileHead(abs, 512))) {
				return readFileImageResult(ctx, guard, abs, disp, args)
			}
			offset := intArg(args, "offset", 1)
			if offset < 1 {
				offset = 1
			}
			limit := intArg(args, "limit", 2000)
			if limit < 1 {
				limit = 1
			} else if limit > 5000 {
				limit = 5000
			}
			maxChars := intArg(args, "max_chars", readFileDefaultMaxChars)
			if maxChars < 1 {
				maxChars = 1
			} else if maxChars > readFileMaxCharsLimit {
				maxChars = readFileMaxCharsLimit
			}

			var repeatNote string
			if guard != nil && guard.Files != nil {
				n := guard.Files.NoteReadRange(abs, offset, limit)
				if n >= repeatedReadBlockAt {
					return synth.NewToolErrorResult(fmt.Sprintf(
						"已阻止本次 read_file：本会话已 %d 次读取 %s 的同一区间（offset=%d, limit=%d）。上文已返回相同内容，请直接复用；若要查看别处请修改 offset/limit，或改用 grep 定位。",
						n, disp, offset, limit)), nil
				}
				for _, step := range repeatedReadWarnSteps {
					if n == step {
						repeatNote = fmt.Sprintf("\n\n[重复读取警示 %d/%d] 本会话已第 %d 次读取该文件同一区间（%s，offset=%d, limit=%d）。请复用上文内容；达到 12 次将被直接拦截。",
							n, repeatedReadBlockAt, n, disp, offset, limit)
						break
					}
				}
			}

			useHash := hashlineEnvEnabled()
			if rawHash, ok := args["hashlines"].(bool); ok {
				useHash = rawHash
			}

			note, body := "", ""
			lastLine, totalLines := 0, 0
			hasMore, beyond := false, false
			if info.Size() > readFileStreamThreshold {
				page, serr := readFileStreamed(abs, offset, limit, maxChars, useHash)
				if guard != nil && guard.Files != nil && page.sumValid {
					guard.Files.RecordSum(abs, page.sum)
				}
				if serr != nil {
					return synth.NewToolErrorResult(serr.Error()), nil
				}
				body, lastLine, hasMore = page.body, page.line, page.hasMore
				totalLines, beyond = page.total, page.beyond
			} else {
				data, rerr := os.ReadFile(abs)
				if rerr != nil {
					return synth.NewToolErrorResult(rerr.Error()), nil
				}
				text, encNote, derr := decodeReadableText(abs, data)
				if derr != "" {
					return synth.NewToolErrorResult(derr), nil
				}
				if guard != nil && guard.Files != nil {
					guard.Files.MarkRead(abs, data)
				}
				note = encNote
				body, lastLine, totalLines, hasMore = pageReadLines(text, offset, limit, maxChars, useHash)
			}

			hint := ""
			switch {
			case beyond:
				hint = fmt.Sprintf("\n… 文件在 offset=%d 之前已结束（共 %d 行），没有更多内容", offset, totalLines)
			case body == "" && totalLines > 0:
				hint = fmt.Sprintf("\n… 文件共 %d 行，offset=%d 超出末尾", totalLines, offset)
			case body == "":
				hint = fmt.Sprintf("\n… offset=%d 处没有可显示的内容（文件可能为空）", offset)
			case hasMore && totalLines > 0:
				hint = fmt.Sprintf("\n… 共 %d 行，已显示到第 %d 行；Next Read: offset=%d, limit=%d", totalLines, lastLine, lastLine+1, limit)
			case hasMore:
				hint = fmt.Sprintf("\n… 已显示到第 %d 行（文件较大，流式读取）；Next Read: offset=%d, limit=%d", lastLine, lastLine+1, limit)
			}
			return synth.NewToolResult(note + disp + "\n" + body + hint + repeatNote), nil
		},
	}
}

// decodeReadableText turns on-disk bytes into UTF-8 text for display, reporting
// the legacy encoding it had to decode.
func decodeReadableText(abs string, data []byte) (text, note, errMsg string) {
	if strings.EqualFold(filepath.Ext(abs), ".ipynb") {
		if nbText, ok := renderNotebookText(data); ok {
			return nbText, "", ""
		}
	}
	if textutil.HasUTF16BOM(data) {
		// UTF-16 text is common on Windows (PowerShell redirection,
		// registry exports); its NUL bytes look binary otherwise.
		decoded := textutil.DecodeTextBytes(data)
		return decoded.Text, "[decoded from " + decoded.Encoding + "]\n", ""
	}
	if security.IsBinary(data) {
		return "", "", "二进制文件，无法按文本读取：" + filepath.Base(abs)
	}
	decoded := textutil.DecodeTextBytes(data)
	if decoded.Encoding != "utf-8" {
		return decoded.Text, "[decoded from " + decoded.Encoding + "]\n", ""
	}
	return decoded.Text, "", ""
}

// renderReadLine formats one numbered line, truncating over-long lines so a
// minified file cannot monopolize the context window. When useHash is true, the
// line carries a #xxx content hash derived from the untruncated line.
func renderReadLine(no int, line string, useHash bool) string {
	line = strings.TrimSuffix(line, "\r")
	hash := ""
	if useHash {
		hash = lineHash(line)
	}
	if n := utf8.RuneCountInString(line); n > readFileMaxLineChars {
		head, _ := textutil.TruncateRunes(line, readFileMaxLineChars)
		if useHash {
			return fmt.Sprintf("%4d#%s | %s …[单行超长，已省略 %d 字符]", no, hash, head, n-readFileMaxLineChars)
		}
		return fmt.Sprintf("%4d | %s …[单行超长，已省略 %d 字符]", no, head, n-readFileMaxLineChars)
	}
	if useHash {
		return fmt.Sprintf("%4d#%s | %s", no, hash, line)
	}
	return formatLineWithHash(no, line, false)
}

// pageReadLines renders at most limit lines starting at offset, stopping once
// the maxChars rune budget is exhausted. It always returns at least one line.
func pageReadLines(text string, offset, limit, maxChars int, useHash ...bool) (body string, lastLine, totalLines int, hasMore bool) {
	hashEnabled := len(useHash) > 0 && useHash[0]
	lines := strings.Split(text, "\n")
	totalLines = len(lines)
	start := offset - 1
	if start > totalLines {
		start = totalLines
	}
	end := start + limit
	if end > totalLines {
		end = totalLines
	}
	var sb strings.Builder
	used := 0
	lastLine = start
	for i := start; i < end; i++ {
		rendered := renderReadLine(i+1, lines[i], hashEnabled)
		cost := utf8.RuneCountInString(rendered) + 1
		if used+cost > maxChars {
			if lastLine == start {
				head, _ := textutil.TruncateRunes(rendered, maxChars)
				sb.WriteString(head)
				sb.WriteString(" …[已达 max_chars 上限]")
				lastLine = i + 1
			}
			break
		}
		if lastLine > start {
			sb.WriteByte('\n')
		}
		sb.WriteString(rendered)
		used += cost
		lastLine = i + 1
	}
	return sb.String(), lastLine, totalLines, lastLine < totalLines
}

// readLineBounded reads one newline-terminated line, keeping at most maxBytes
// of it. truncated reports that content was dropped. It returns io.EOF only
// when the stream ends, with any trailing unterminated line still returned.
func readLineBounded(br *bufio.Reader, maxBytes int) ([]byte, bool, error) {
	var out []byte
	truncated := false
	for {
		chunk, err := br.ReadSlice('\n')
		if len(out) < maxBytes {
			keep := chunk
			if len(out)+len(keep) > maxBytes {
				keep = keep[:maxBytes-len(out)]
				truncated = true
			}
			out = append(out, keep...)
		} else if len(chunk) > 0 {
			truncated = true
		}
		switch err {
		case nil:
			return out, truncated, nil
		case bufio.ErrBufferFull:
			continue
		case io.EOF:
			return out, truncated, io.EOF
		default:
			return out, truncated, err
		}
	}
}

// streamPage is one page of a streamed read, plus enough state for the caller
// to render continuation and end-of-file hints.
type streamPage struct {
	sum      [32]byte
	sumValid bool
	body     string
	line     int  // last line number rendered (0 = nothing)
	total    int  // known line count when offset ran past EOF
	hasMore  bool // more lines remain after the page
	beyond   bool // offset was past the end of the file
}

// readFileStreamed pages a very large text file without loading it whole. It
// hashes the file first so a fingerprint is available even when the encoding is
// unsupported and the caller must bail out.
func readFileStreamed(abs string, offset, limit, maxChars int, useHash ...bool) (streamPage, error) {
	hashEnabled := len(useHash) > 0 && useHash[0]
	var page streamPage
	f, oerr := os.Open(abs)
	if oerr != nil {
		return page, oerr
	}
	defer f.Close()

	h := sha256.New()
	if _, herr := io.Copy(h, f); herr != nil {
		return page, herr
	}
	copy(page.sum[:], h.Sum(nil))
	page.sumValid = true

	if _, serr := f.Seek(0, io.SeekStart); serr != nil {
		return page, serr
	}
	sniff := make([]byte, 8192)
	n, _ := io.ReadFull(f, sniff)
	sniff = sniff[:n]
	if textutil.HasUTF16BOM(sniff) {
		return page, fmt.Errorf("文件超过 %d MB 且为 UTF-16 编码，暂不支持流式读取；已记录该文件指纹，可直接用 write_file 重写，或拆分/grep 定位后再按小文件读取", readFileStreamThreshold>>20)
	}
	if security.IsBinary(sniff) {
		return page, fmt.Errorf("二进制文件，无法按文本读取：%s", filepath.Base(abs))
	}
	if _, serr := f.Seek(0, io.SeekStart); serr != nil {
		return page, serr
	}
	br := bufio.NewReaderSize(f, 64<<10)
	lineNo := 1
	for lineNo < offset {
		raw, _, lerr := readLineBounded(br, 0)
		if lerr == io.EOF {
			if len(raw) > 0 {
				lineNo++
			}
			page.beyond = true
			page.total = lineNo - 1
			return page, nil
		} else if lerr != nil {
			return page, lerr
		}
		lineNo++
	}

	var sb strings.Builder
	used := 0
	page.line = lineNo - 1
	emitted := false
	atEOF := false
	for count := 0; count < limit; count++ {
		raw, truncated, lerr := readLineBounded(br, readFileMaxLineChars*4)
		if lerr != nil && lerr != io.EOF {
			return page, lerr
		}
		if lerr == io.EOF && len(raw) == 0 {
			atEOF = true
			break
		}
		line := strings.TrimSuffix(string(raw), "\r")
		rawHash := ""
		if hashEnabled {
			rawHash = lineHash(line)
		}
		if truncated || utf8.RuneCountInString(line) > readFileMaxLineChars {
			head, _ := textutil.TruncateRunes(line, readFileMaxLineChars)
			line = head + " …[单行超长，已截断]"
		}
		rendered := formatLineWithHash(lineNo, line, false)
		if hashEnabled {
			rendered = fmt.Sprintf("%4d#%s | %s", lineNo, rawHash, line)
		}
		cost := utf8.RuneCountInString(rendered) + 1
		if used+cost > maxChars {
			if !emitted {
				head, _ := textutil.TruncateRunes(rendered, maxChars)
				sb.WriteString(head)
				sb.WriteString(" …[已达 max_chars 上限]")
				page.line = lineNo
				emitted = true
			}
			break
		}
		if emitted {
			sb.WriteByte('\n')
		}
		sb.WriteString(rendered)
		used += cost
		page.line = lineNo
		emitted = true
		lineNo++
		if lerr == io.EOF {
			atEOF = true
			break
		}
	}
	if !atEOF && emitted {
		if _, _, perr := readLineBounded(br, 0); perr == io.EOF {
			atEOF = true
		}
	}
	if atEOF && !emitted {
		// Offset landed on or past the end of the file; report it explicitly
		// instead of returning an empty page.
		page.beyond = true
		page.total = page.line
	}
	page.body = sb.String()
	page.hasMore = !atEOF
	return page, nil
}

// writeFilePreserveModeAtomic writes data to abs via a same-directory temp file
// and os.Rename, refusing to overwrite a symlink and preserving existing file
// permission bits (e.g. +x scripts).
func writeFilePreserveModeAtomic(abs string, data []byte, defaultPerm os.FileMode) error {
	perm := defaultPerm
	if info, err := os.Lstat(abs); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("拒绝通过符号链接写入文件：%s", abs)
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("目标不是常规文件：%s", abs)
		}
		if p := info.Mode().Perm(); p != 0 {
			perm = p
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	dir := filepath.Dir(abs)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.CreateTemp(dir, ".forge-write-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	cleanup := func() {
		_ = f.Close()
		_ = os.Remove(tmp)
	}
	if err := f.Chmod(perm); err != nil {
		cleanup()
		return err
	}
	if _, err := f.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := f.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, abs); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

func newWriteFileTool(cwd string, guard *Guard) *simpleTool {
	return &simpleTool{
		name:     "write_file",
		desc:     "Create or overwrite a file (auto-creating parent dirs); read existing files first, and preserve original encoding and CRLF/LF endings. Prefer edit_file for modifying existing files.",
		readOnly: false,
		params:   json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"content":{"type":"string"}},"required":["path","content"],"additionalProperties":false}`),
		fn: func(_ context.Context, args map[string]any) (*synth.ToolResult, error) {
			target, _ := strArg(args, "path")
			if target == "" {
				return synth.NewToolErrorResult("缺少 path 参数"), nil
			}
			content, hasContent := strArg(args, "content")
			if !hasContent {
				return synth.NewToolErrorResult("缺少 content 参数，未写入任何文件。"), nil
			}
			abs, err := security.ResolveWithin(cwd, target)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			disp := security.RelativeDisplay(cwd, abs)
			var raw []byte
			existed, largeExisting := false, false
			if info, statErr := os.Stat(abs); statErr == nil {
				existed = true
				if info.Size() > readFileStreamThreshold {
					largeExisting = true
					raw = readFileHead(abs, 8192)
				} else if data, rerr := os.ReadFile(abs); rerr == nil {
					raw = data
				}
			}
			if existed && guard != nil && guard.Files != nil {
				if !guard.Files.Known(abs) {
					return synth.NewToolErrorResult("文件已存在且本会话从未读取过：" + disp + "。请先调用 read_file 查看当前内容后再覆盖（新建文件不受此限）。"), nil
				}
				if serr := guard.Files.CheckNotStale(abs); serr != nil {
					return synth.NewToolErrorResult(serr.Error()), nil
				}
			}
			data := []byte(content)
			formatNote := ""
			if existed {
				format := textutil.DetectTextFormat(raw)
				if format.CRLF {
					content = textutil.NormalizeNewlines(content, true)
				} else {
					content = textutil.NormalizeNewlines(content, false)
				}
				switch {
				case largeExisting:
					data = []byte(content)
					formatNote = fmt.Sprintf("（既有文件超过 %dMB，仅读取头部探测编码，已按 UTF-8 写入）", readFileStreamThreshold>>20)
				case format.Encoding == "latin1":
					data = []byte(content)
					formatNote = "（原文件编码无法识别，已按 UTF-8 写入）"
				default:
					encoded, encErr := format.Encode(content)
					if encErr != nil {
						return synth.NewToolErrorResult(encErr.Error()), nil
					}
					data = encoded
					if format.Encoding != "utf-8" {
						formatNote = fmt.Sprintf("（保留 %s 编码）", format.Encoding)
					}
				}
			}
			if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			if err := writeFilePreserveModeAtomic(abs, data, 0o644); err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			if guard != nil && guard.Files != nil {
				guard.Files.Record(abs, data)
			}
			verb := "已创建"
			if existed {
				verb = "已覆盖"
			}
			return synth.NewToolResult(fmt.Sprintf("%s %s（%d 字符，%d 行）%s", verb, disp, len(content), strings.Count(content, "\n")+1, formatNote)), nil
		},
	}
}
