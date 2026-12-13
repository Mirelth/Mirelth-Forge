package tools

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/Mirelth/Mirelth-Forge/internal/lsp"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/textutil"
	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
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
		desc:     "读取文件内容（支持代码文本与 .ipynb Notebook），输出带行号；单行超过 2,000 字符会截断。大文件用 offset/limit 分页，max_chars 控制单次返回的字符预算（默认/上限 100,000），结果末尾给出 Next Read 续读参数。",
		readOnly: true,
		params:   json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"offset":{"type":"integer"},"limit":{"type":"integer"},"max_chars":{"type":"integer"}},"required":["path"]}`),
		fn: func(_ context.Context, args map[string]any) (*synth.ToolResult, error) {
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
			disp := security.RelativeDisplay(cwd, abs)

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

			note, body := "", ""
			lastLine, totalLines := 0, 0
			hasMore, beyond := false, false
			if info.Size() > readFileStreamThreshold {
				page, serr := readFileStreamed(abs, offset, limit, maxChars)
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
				body, lastLine, totalLines, hasMore = pageReadLines(text, offset, limit, maxChars)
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
// minified file cannot monopolize the context window.
func renderReadLine(no int, line string) string {
	line = strings.TrimSuffix(line, "\r")
	if n := utf8.RuneCountInString(line); n > readFileMaxLineChars {
		head, _ := textutil.TruncateRunes(line, readFileMaxLineChars)
		return fmt.Sprintf("%4d | %s …[单行超长，已省略 %d 字符]", no, head, n-readFileMaxLineChars)
	}
	return fmt.Sprintf("%4d | %s", no, line)
}

// pageReadLines renders at most limit lines starting at offset, stopping once
// the maxChars rune budget is exhausted. It always returns at least one line.
func pageReadLines(text string, offset, limit, maxChars int) (body string, lastLine, totalLines int, hasMore bool) {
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
		rendered := renderReadLine(i+1, lines[i])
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
func readFileStreamed(abs string, offset, limit, maxChars int) (streamPage, error) {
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
		if truncated || utf8.RuneCountInString(line) > readFileMaxLineChars {
			head, _ := textutil.TruncateRunes(line, readFileMaxLineChars)
			line = head + " …[单行超长，已截断]"
		}
		rendered := fmt.Sprintf("%4d | %s", lineNo, line)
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

func newWriteFileTool(cwd string, guard *Guard) *simpleTool {
	return &simpleTool{
		name:     "write_file",
		desc:     "创建或完整覆盖一个文件（自动创建父目录）。覆盖已存在的文件前必须先 read_file；写回会保留原文件编码（UTF-16/GBK 等）与 CRLF/LF 换行风格。修改已有文件优先用 edit_file。",
		readOnly: false,
		params:   json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"content":{"type":"string"}},"required":["path","content"]}`),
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
			if err := os.WriteFile(abs, data, 0o644); err != nil {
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

type fuzzyHit struct {
	start int
	end   int
	line  int
}

func normalizeLine(line string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(line)), " ")
}

func lineStarts(s string) []int {
	starts := []int{0}
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			starts = append(starts, i+1)
		}
	}
	return starts
}

func findAllExact(content, needle string) []int {
	var hits []int
	idx := 0
	for {
		pos := strings.Index(content[idx:], needle)
		if pos < 0 {
			break
		}
		abs := idx + pos
		hits = append(hits, abs)
		step := len(needle)
		if step < 1 {
			step = 1
		}
		idx = abs + step
	}
	return hits
}

func findAllFuzzy(content, needle string) []fuzzyHit {
	rawNeedle := strings.Split(needle, "\n")
	var needleLines []string
	for i, l := range rawNeedle {
		norm := normalizeLine(l)
		if norm == "" && i == len(rawNeedle)-1 {
			continue
		}
		needleLines = append(needleLines, norm)
	}
	if len(needleLines) == 0 {
		return nil
	}
	contentLines := strings.Split(content, "\n")
	normContent := make([]string, len(contentLines))
	for i, l := range contentLines {
		normContent[i] = normalizeLine(l)
	}
	starts := lineStarts(content)
	var hits []fuzzyHit
	for i := 0; i+len(needleLines) <= len(normContent); i++ {
		matched := true
		for j := 0; j < len(needleLines); j++ {
			if normContent[i+j] != needleLines[j] {
				matched = false
				break
			}
		}
		if !matched {
			continue
		}
		startOff := starts[i]
		endLine := i + len(needleLines) - 1
		endOff := len(content)
		if endLine+1 < len(starts) {
			endOff = starts[endLine+1] - 1
		}
		hits = append(hits, fuzzyHit{start: startOff, end: endOff, line: i + 1})
		i += len(needleLines) - 1
	}
	return hits
}

func computeEditResult(original, oldStr, newStr string, replaceAll bool) (updated string, note string, errMsg string) {
	if oldStr == "" {
		return "", "", "old_str 不能为空"
	}
	exact := findAllExact(original, oldStr)
	if len(exact) == 1 || (len(exact) > 1 && replaceAll) {
		if replaceAll {
			return strings.ReplaceAll(original, oldStr, newStr), fmt.Sprintf("替换 %d 处", len(exact)), ""
		}
		return original[:exact[0]] + newStr + original[exact[0]+len(oldStr):], "替换 1 处", ""
	}
	crlfCount := strings.Count(original, "\r\n")
	pureCrlf := crlfCount > 0 && crlfCount == strings.Count(original, "\n")
	if len(exact) == 0 && pureCrlf && !strings.Contains(oldStr, "\r\n") {
		lfOrig := strings.ReplaceAll(original, "\r\n", "\n")
		lfExact := findAllExact(lfOrig, oldStr)
		if len(lfExact) == 1 || (len(lfExact) > 1 && replaceAll) {
			var lfUpd string
			if replaceAll {
				lfUpd = strings.ReplaceAll(lfOrig, oldStr, newStr)
			} else {
				lfUpd = lfOrig[:lfExact[0]] + newStr + lfOrig[lfExact[0]+len(oldStr):]
			}
			return strings.ReplaceAll(lfUpd, "\n", "\r\n"), fmt.Sprintf("替换 %d 处，保留 CRLF", len(lfExact)), ""
		}
		if len(lfExact) > 1 {
			return "", "", fmt.Sprintf("old_str 在文件里出现 %d 次，请写得更具体或设置 replace_all=true", len(lfExact))
		}
	}
	if len(exact) > 1 {
		return "", "", fmt.Sprintf("old_str 在文件里出现 %d 次，请写得更具体或设置 replace_all=true", len(exact))
	}
	fuzzy := findAllFuzzy(original, oldStr)
	if len(fuzzy) == 0 {
		return "", "", "未找到 old_str（精确与模糊匹配均未命中）"
	}
	if len(fuzzy) > 1 && !replaceAll {
		var locs []string
		for i := 0; i < len(fuzzy) && i < 5; i++ {
			locs = append(locs, fmt.Sprintf("第 %d 行", fuzzy[i].line))
		}
		return "", "", fmt.Sprintf("old_str 在模糊匹配下出现 %d 次（%s），请写得更具体或设置 replace_all=true", len(fuzzy), strings.Join(locs, ", "))
	}
	upd := original
	for i := len(fuzzy) - 1; i >= 0; i-- {
		h := fuzzy[i]
		upd = upd[:h.start] + newStr + upd[h.end:]
	}
	if pureCrlf && !strings.Contains(newStr, "\r\n") {
		upd = strings.ReplaceAll(strings.ReplaceAll(upd, "\r\n", "\n"), "\n", "\r\n")
	}
	if len(fuzzy) > 1 {
		return upd, fmt.Sprintf("模糊匹配替换 %d 处", len(fuzzy)), ""
	}
	return upd, fmt.Sprintf("模糊匹配第 %d 行", fuzzy[0].line), ""
}

func newEditFileTool(cwd string, guard *Guard) *simpleTool {
	return &simpleTool{
		name:     "edit_file",
		desc:     "替换文件中的一段文本。精确失败时模糊匹配并检查歧义。支持 UTF-16/GBK 等非 UTF-8 文件，写回保留原编码、BOM 与换行风格。",
		readOnly: false,
		params:   json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"old_str":{"type":"string"},"new_str":{"type":"string"},"replace_all":{"type":"boolean"}},"required":["path","old_str","new_str"]}`),
		fn: func(_ context.Context, args map[string]any) (*synth.ToolResult, error) {
			target, _ := strArg(args, "path")
			if target == "" {
				return synth.NewToolErrorResult("缺少 path 参数"), nil
			}
			oldStr, _ := strArg(args, "old_str")
			newStr, hasNew := strArg(args, "new_str")
			if !hasNew {
				return synth.NewToolErrorResult("缺少 new_str 参数，未改动任何文件。"), nil
			}
			abs, err := security.ResolveWithin(cwd, target)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			if guard != nil && guard.Files != nil {
				if serr := guard.Files.CheckNotStale(abs); serr != nil {
					return synth.NewToolErrorResult(serr.Error()), nil
				}
			}
			raw, err := os.ReadFile(abs)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			format := textutil.DetectTextFormat(raw)
			if format.Encoding == "latin1" {
				// Unknown legacy bytes: keep the raw byte view so untouched
				// content is preserved exactly.
				format.Encoding = ""
			}
			original := format.Decode(raw)
			if format.Encoding == "" {
				original = string(raw)
			}
			upd, note, errMsg := computeEditResult(original, oldStr, newStr, boolArg(args, "replace_all"))
			if errMsg != "" {
				return synth.NewToolErrorResult(errMsg), nil
			}
			if format.CRLF {
				upd = textutil.NormalizeNewlines(upd, true)
			} else if !strings.Contains(original, "\r") {
				upd = textutil.NormalizeNewlines(upd, false)
			}
			out := []byte(upd)
			encNote := ""
			if format.Encoding != "" {
				encoded, encErr := format.Encode(upd)
				if encErr != nil {
					return synth.NewToolErrorResult(encErr.Error()), nil
				}
				out = encoded
				if format.Encoding != "utf-8" {
					encNote = "，" + format.Encoding + " 编码已保留"
				}
			}
			if err := os.WriteFile(abs, out, 0o644); err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			if guard != nil && guard.Files != nil {
				guard.Files.Record(abs, out)
			}
			return synth.NewToolResult(fmt.Sprintf("已修改 %s（%s%s）", security.RelativeDisplay(cwd, abs), note, encNote)), nil
		},
	}
}

type patchHunk struct {
	oldLines []string
	newLines []string
	oldStart int
}

type filePatch struct {
	path  string
	kind  string // update | add | delete
	hunks []patchHunk
	lines []string
}

func parseUnifiedDiff(patch string) []filePatch {
	lines := strings.Split(strings.ReplaceAll(patch, "\r\n", "\n"), "\n")
	var files []filePatch
	var cur *filePatch
	var hunk *patchHunk
	oldRem, newRem := 0, 0
	flushHunk := func() {
		if cur != nil && hunk != nil {
			cur.hunks = append(cur.hunks, *hunk)
		}
		hunk = nil
	}
	flushFile := func() {
		flushHunk()
		if cur != nil {
			files = append(files, *cur)
		}
		cur = nil
	}
	hunkRe := regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)
	for _, line := range lines {
		switch {
		case strings.HasPrefix(line, "*** Update File:"):
			flushFile()
			p := strings.TrimSpace(strings.TrimPrefix(line, "*** Update File:"))
			cur = &filePatch{path: p, kind: "update"}
		case strings.HasPrefix(line, "*** Add File:"):
			flushFile()
			p := strings.TrimSpace(strings.TrimPrefix(line, "*** Add File:"))
			cur = &filePatch{path: p, kind: "add"}
		case strings.HasPrefix(line, "*** Delete File:"):
			flushFile()
			p := strings.TrimSpace(strings.TrimPrefix(line, "*** Delete File:"))
			cur = &filePatch{path: p, kind: "delete"}
		case strings.HasPrefix(line, "*** Begin Patch") || strings.HasPrefix(line, "*** End Patch"):
			continue
		case strings.HasPrefix(line, "--- "):
			flushFile()
			p := strings.TrimSpace(strings.TrimPrefix(line, "--- "))
			p = strings.TrimPrefix(strings.TrimPrefix(p, "a/"), "b/")
			cur = &filePatch{path: p, kind: "update"}
		case strings.HasPrefix(line, "+++ "):
			if cur != nil {
				p := strings.TrimSpace(strings.TrimPrefix(line, "+++ "))
				p = strings.TrimPrefix(strings.TrimPrefix(p, "a/"), "b/")
				cur.path = p
			}
		default:
			if m := hunkRe.FindStringSubmatch(line); m != nil {
				flushHunk()
				start, _ := strconv.Atoi(m[1])
				oldRem = 1
				if m[2] != "" {
					oldRem, _ = strconv.Atoi(m[2])
				}
				newRem = 1
				if m[4] != "" {
					newRem, _ = strconv.Atoi(m[4])
				}
				hunk = &patchHunk{oldStart: start}
				continue
			}
			if cur == nil {
				continue
			}
			if cur.kind == "add" {
				if strings.HasPrefix(line, "+") || strings.HasPrefix(line, " ") {
					cur.lines = append(cur.lines, line[1:])
				}
				continue
			}
			if hunk == nil {
				continue
			}
			if oldRem <= 0 && newRem <= 0 && strings.TrimSpace(line) == "" {
				continue
			}
			if strings.HasPrefix(line, `\`) {
				continue
			}
			if line == "" {
				hunk.oldLines = append(hunk.oldLines, "")
				hunk.newLines = append(hunk.newLines, "")
				continue
			}
			switch line[0] {
			case ' ':
				hunk.oldLines = append(hunk.oldLines, line[1:])
				hunk.newLines = append(hunk.newLines, line[1:])
				oldRem--
				newRem--
			case '-':
				hunk.oldLines = append(hunk.oldLines, line[1:])
				oldRem--
			case '+':
				hunk.newLines = append(hunk.newLines, line[1:])
				newRem--
			}
		}
	}
	flushFile()
	var out []filePatch
	for _, f := range files {
		if f.kind != "update" || len(f.hunks) > 0 {
			out = append(out, f)
		}
	}
	return out
}

func applyHunks(content string, hunks []patchHunk) (string, error) {
	crlfCount := strings.Count(content, "\r\n")
	pureCrlf := crlfCount > 0 && crlfCount == strings.Count(content, "\n")
	norm := content
	if pureCrlf {
		norm = strings.ReplaceAll(content, "\r\n", "\n")
	}
	fileLines := strings.Split(norm, "\n")
	matchAt := func(idx int, block []string, fuzzy bool) bool {
		if idx+len(block) > len(fileLines) {
			return false
		}
		for j, b := range block {
			if fuzzy {
				if normalizeLine(fileLines[idx+j]) != normalizeLine(b) {
					return false
				}
			} else if fileLines[idx+j] != b {
				return false
			}
		}
		return true
	}
	for hi, h := range hunks {
		hint := h.oldStart - 1
		if hint < 0 {
			hint = 0
		}
		found := -1
		if len(h.oldLines) == 0 {
			found = min(hint, len(fileLines))
		} else {
			start := max(0, hint-3)
			for _, fuzzy := range []bool{false, true} {
				for _, from := range []int{start, 0} {
					for i := from; i+len(h.oldLines) <= len(fileLines); i++ {
						if matchAt(i, h.oldLines, fuzzy) {
							found = i
							break
						}
					}
					if found >= 0 {
						break
					}
				}
				if found >= 0 {
					break
				}
			}
		}
		if found < 0 {
			return "", fmt.Errorf("第 %d 个 hunk 找不到落点（期望第 %d 行附近）", hi+1, h.oldStart)
		}
		updated := make([]string, 0, len(fileLines)-len(h.oldLines)+len(h.newLines))
		updated = append(updated, fileLines[:found]...)
		updated = append(updated, h.newLines...)
		updated = append(updated, fileLines[found+len(h.oldLines):]...)
		fileLines = updated
	}
	out := strings.Join(fileLines, "\n")
	if pureCrlf {
		out = strings.ReplaceAll(out, "\n", "\r\n")
	}
	return out, nil
}

func newApplyPatchTool(cwd string, guard *Guard) *simpleTool {
	return &simpleTool{
		name:     "apply_patch",
		desc:     "按 unified diff 原子修改多个文件/多处位置；任一 hunk 落不了位则整体放弃。改动前会校验目标文件未被外部修改。",
		readOnly: false,
		params:   json.RawMessage(`{"type":"object","properties":{"patch":{"type":"string"}},"required":["patch"]}`),
		fn: func(_ context.Context, args map[string]any) (*synth.ToolResult, error) {
			patchText, _ := strArg(args, "patch")
			if strings.TrimSpace(patchText) == "" {
				return synth.NewToolErrorResult("缺少 patch 参数"), nil
			}
			files := parseUnifiedDiff(patchText)
			if len(files) == 0 {
				return synth.NewToolErrorResult("未从 patch 解析出任何改动"), nil
			}
			type staged struct {
				abs     string
				rel     string
				del     bool
				content string
			}
			var plan []staged
			for _, f := range files {
				abs, err := security.ResolveWithin(cwd, f.path)
				if err != nil {
					return synth.NewToolErrorResult(err.Error()), nil
				}
				rel := security.RelativeDisplay(cwd, abs)
				if (f.kind == "update" || f.kind == "delete") && guard != nil && guard.Files != nil {
					if serr := guard.Files.CheckNotStale(abs); serr != nil {
						return synth.NewToolErrorResult(fmt.Sprintf("%s：%v（未写入任何文件）", rel, serr)), nil
					}
				}
				switch f.kind {
				case "delete":
					plan = append(plan, staged{abs: abs, rel: rel, del: true})
				case "add":
					plan = append(plan, staged{abs: abs, rel: rel, content: strings.Join(f.lines, "\n")})
				default:
					raw, err := os.ReadFile(abs)
					if err != nil {
						return synth.NewToolErrorResult("文件不存在，未写入：" + rel), nil
					}
					upd, err := applyHunks(string(raw), f.hunks)
					if err != nil {
						return synth.NewToolErrorResult(fmt.Sprintf("%s: %v（未写入任何文件）", rel, err)), nil
					}
					plan = append(plan, staged{abs: abs, rel: rel, content: upd})
				}
			}
			type backup struct {
				abs     string
				existed bool
				data    []byte
			}
			var backups []backup
			seen := map[string]bool{}
			rollback := func() {
				for i := len(backups) - 1; i >= 0; i-- {
					b := backups[i]
					if !b.existed {
						_ = os.Remove(b.abs)
					} else {
						_ = os.MkdirAll(filepath.Dir(b.abs), 0o755)
						_ = os.WriteFile(b.abs, b.data, 0o644)
					}
				}
			}
			var summary []string
			for _, item := range plan {
				if !seen[item.abs] {
					seen[item.abs] = true
					data, err := os.ReadFile(item.abs)
					backups = append(backups, backup{abs: item.abs, existed: err == nil, data: data})
				}
				if item.del {
					if err := os.Remove(item.abs); err != nil && !os.IsNotExist(err) {
						rollback()
						return synth.NewToolErrorResult("写入中途失败，已回滚：" + err.Error()), nil
					}
					summary = append(summary, "删除 "+item.rel)
					continue
				}
				if err := os.MkdirAll(filepath.Dir(item.abs), 0o755); err != nil {
					rollback()
					return synth.NewToolErrorResult("写入中途失败，已回滚：" + err.Error()), nil
				}
				if err := os.WriteFile(item.abs, []byte(item.content), 0o644); err != nil {
					rollback()
					return synth.NewToolErrorResult("写入中途失败，已回滚：" + err.Error()), nil
				}
				summary = append(summary, "写入 "+item.rel)
			}
			if guard != nil && guard.Files != nil {
				for _, item := range plan {
					if item.del {
						continue
					}
					guard.Files.Record(item.abs, []byte(item.content))
				}
			}
			return synth.NewToolResult(strings.Join(summary, "\n")), nil
		},
	}
}

func newListDirTool(cwd string) *simpleTool {
	return &simpleTool{
		name:     "list_dir",
		desc:     "列出目录内容。",
		readOnly: true,
		params:   json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}}}`),
		fn: func(_ context.Context, args map[string]any) (*synth.ToolResult, error) {
			target, _ := strArg(args, "path")
			if target == "" {
				target = "."
			}
			abs, err := security.ResolveWithin(cwd, target)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			entries, err := os.ReadDir(abs)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			sort.Slice(entries, func(i, j int) bool {
				if entries[i].IsDir() != entries[j].IsDir() {
					return entries[i].IsDir()
				}
				return entries[i].Name() < entries[j].Name()
			})
			var lines []string
			for i, e := range entries {
				if i >= 300 {
					lines = append(lines, fmt.Sprintf("… 还有 %d 项", len(entries)-300))
					break
				}
				n := e.Name()
				if e.IsDir() {
					n += "/"
				}
				lines = append(lines, n)
			}
			return synth.NewToolResult(security.RelativeDisplay(cwd, abs) + "/\n" + strings.Join(lines, "\n")), nil
		},
	}
}

var skipWalkDirs = map[string]bool{
	"node_modules": true, ".git": true, ".forge": true, ".svn": true, ".hg": true,
	"vendor": true, "__pycache__": true, ".venv": true, "dist": true, "build": true, "target": true,
}

func globToRe(pat string) (*regexp.Regexp, error) {
	var out strings.Builder
	out.WriteByte('^')
	for i := 0; i < len(pat); i++ {
		c := pat[i]
		switch c {
		case '*':
			if i+1 < len(pat) && pat[i+1] == '*' {
				if i+2 < len(pat) && pat[i+2] == '/' {
					out.WriteString("(?:.*/)?")
					i += 2
				} else {
					out.WriteString(".*")
					i++
				}
			} else {
				out.WriteString(`[^/]*`)
			}
		case '?':
			out.WriteString(`[^/]`)
		default:
			if strings.ContainsRune(`.+^${}()|[]\`, rune(c)) {
				out.WriteByte('\\')
			}
			out.WriteByte(c)
		}
	}
	out.WriteByte('$')
	return regexp.Compile(out.String())
}

func walkRepo(start string, fn func(abs, rel string)) {
	ig := newGitIgnoreMatcher(start)
	count := 0
	_ = filepath.WalkDir(start, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		rel, rerr := filepath.Rel(start, p)
		if rerr != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		if d.IsDir() {
			if p != start {
				if skipWalkDirs[d.Name()] || ig.Match(relSlash, true) {
					return filepath.SkipDir
				}
				ig.LoadDir(p)
			}
			return nil
		}
		if ig.Match(relSlash, false) {
			return nil
		}
		if count >= 100000 {
			return filepath.SkipAll
		}
		count++
		fn(p, relSlash)
		return nil
	})
}

func newGlobTool(cwd string) *simpleTool {
	return &simpleTool{
		name:     "glob",
		desc:     "按 glob 模式查找文件（支持 * ? **）。",
		readOnly: true,
		params:   json.RawMessage(`{"type":"object","properties":{"pattern":{"type":"string"},"path":{"type":"string"}},"required":["pattern"]}`),
		fn: func(_ context.Context, args map[string]any) (*synth.ToolResult, error) {
			pat, _ := strArg(args, "pattern")
			if pat == "" {
				return synth.NewToolErrorResult("缺少 pattern 参数"), nil
			}
			re, err := globToRe(pat)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			base, _ := strArg(args, "path")
			if base == "" {
				base = "."
			}
			start, err := security.ResolveWithin(cwd, base)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			var hits []string
			walkRepo(start, func(abs, _ string) {
				rel := security.RelativeDisplay(cwd, abs)
				if re.MatchString(rel) || re.MatchString(filepath.Base(abs)) {
					hits = append(hits, rel)
				}
			})
			sort.Strings(hits)
			if len(hits) == 0 {
				return synth.NewToolResult("没有匹配的文件"), nil
			}
			if len(hits) > 300 {
				hits = append(hits[:300], fmt.Sprintf("… 还有 %d 项", len(hits)-300))
			}
			return synth.NewToolResult(strings.Join(hits, "\n")), nil
		},
	}
}

const grepMaxRecords = 20000

type grepOptions struct {
	pattern       string
	glob          string
	outputMode    string // files_with_matches | content | count
	caseSensitive bool
	context       int
	multiline     bool
	offset        int
	headLimit     int
}

type grepHit struct {
	path    string
	line    int
	text    string
	context bool
}

type grepCount struct {
	path  string
	count int
}

type grepResult struct {
	hits   []grepHit
	files  []string
	counts []grepCount
}

// rgEvent is one line of ripgrep --json output.
type rgEvent struct {
	Type string `json:"type"`
	Data struct {
		Path struct {
			Text string `json:"text"`
		} `json:"path"`
		Lines struct {
			Text string `json:"text"`
		} `json:"lines"`
		LineNumber *int `json:"line_number"`
	} `json:"data"`
}

func normalizeGrepPath(p string) string {
	p = strings.ReplaceAll(strings.TrimSpace(p), `\`, "/")
	return strings.TrimPrefix(p, "./")
}

func firstLine(s string) string {
	if nl := strings.IndexByte(s, '\n'); nl >= 0 {
		return s[:nl]
	}
	return s
}

func parseGrepCountLine(s string) (string, int, bool) {
	idx := strings.LastIndexByte(s, ':')
	if idx <= 0 {
		return "", 0, false
	}
	n, err := strconv.Atoi(strings.TrimSpace(s[idx+1:]))
	if err != nil {
		return "", 0, false
	}
	return s[:idx], n, true
}

// buildRGArgs assembles the ripgrep invocation for one grep request.
func buildRGArgs(opts grepOptions, relTarget string) []string {
	args := []string{"--color=never", "--max-filesize", "2M"}
	if !opts.caseSensitive {
		args = append(args, "--ignore-case")
	}
	if opts.multiline {
		args = append(args, "--multiline")
	}
	switch opts.outputMode {
	case "files_with_matches":
		args = append(args, "--files-with-matches")
	case "count":
		args = append(args, "--count-matches")
	default:
		// --json gives unambiguous path/line fields; plain output cannot be
		// parsed reliably when paths or match text contain ':' or '-'.
		args = append(args, "--json")
		if opts.context > 0 {
			args = append(args, "-C", strconv.Itoa(opts.context))
		}
	}
	if opts.glob != "" {
		args = append(args, "-g", opts.glob)
	}
	return append(args, "--", opts.pattern, relTarget)
}

func grepWithRipgrep(ctx context.Context, cwd, start string, opts grepOptions) (grepResult, bool) {
	rgBin := lsp.ResolveOnPath("rg", cwd)
	if rgBin == "" {
		return grepResult{}, false
	}
	relTarget, err := filepath.Rel(cwd, start)
	if err != nil || relTarget == "" {
		relTarget = "."
	}
	rgCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	cmd := exec.CommandContext(rgCtx, rgBin, buildRGArgs(opts, relTarget)...)
	cmd.Dir = cwd
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return grepResult{}, false
	}
	if err := cmd.Start(); err != nil {
		return grepResult{}, false
	}
	var res grepResult
	records := 0
	capped := false
	// Stream ripgrep's stdout line by line and stop at grepMaxRecords instead
	// of buffering an unbounded result set in memory.
	br := bufio.NewReaderSize(stdout, 64<<10)
	for {
		line, rerr := br.ReadString('\n')
		line = strings.TrimRight(line, "\r\n")
		if line != "" {
			switch opts.outputMode {
			case "files_with_matches":
				if p := normalizeGrepPath(line); p != "" {
					res.files = append(res.files, p)
					records++
				}
			case "count":
				if p, n, ok := parseGrepCountLine(line); ok {
					res.counts = append(res.counts, grepCount{path: normalizeGrepPath(p), count: n})
					records++
				}
			default:
				var ev rgEvent
				if json.Unmarshal([]byte(line), &ev) == nil && (ev.Type == "match" || ev.Type == "context") && ev.Data.LineNumber != nil {
					text := strings.TrimSuffix(ev.Data.Lines.Text, "\n")
					text = strings.TrimSuffix(text, "\r")
					res.hits = append(res.hits, grepHit{
						path:    normalizeGrepPath(ev.Data.Path.Text),
						line:    *ev.Data.LineNumber,
						text:    strings.TrimSpace(firstLine(text)),
						context: ev.Type == "context",
					})
					records++
				}
			}
		}
		if records >= grepMaxRecords {
			capped = true
			cancel()
			break
		}
		if rerr != nil {
			break
		}
	}
	werr := cmd.Wait()
	if capped {
		return res, true
	}
	if werr != nil {
		if ee, ok := werr.(*exec.ExitError); ok && ee.ExitCode() == 1 {
			return grepResult{}, true
		}
		return grepResult{}, false
	}
	return res, true
}

// grepWithGo is the pure-Go fallback used when ripgrep is unavailable; it must
// match the ripgrep backend's filtering, ordering and pagination semantics.
func grepWithGo(ctx context.Context, cwd, start string, opts grepOptions) grepResult {
	var filter *regexp.Regexp
	if opts.glob != "" {
		filter, _ = globToRe(opts.glob)
	}
	prefix := ""
	if !opts.caseSensitive {
		prefix = "(?i)"
	}
	re, err := regexp.Compile(prefix + opts.pattern)
	if err != nil {
		return grepResult{}
	}
	var res grepResult
	walkRepo(start, func(abs, rel string) {
		if ctx.Err() != nil || len(res.hits) >= grepMaxRecords || len(res.files) >= grepMaxRecords || len(res.counts) >= grepMaxRecords {
			return
		}
		if filter != nil && !filter.MatchString(rel) && !filter.MatchString(filepath.Base(abs)) {
			return
		}
		info, err := os.Stat(abs)
		if err != nil || info.Size() > 2*1024*1024 {
			return
		}
		raw, err := os.ReadFile(abs)
		if err != nil || security.IsBinary(raw) {
			return
		}
		text := textutil.DecodeTextBytes(raw).Text
		relCwd := security.RelativeDisplay(cwd, abs)
		switch opts.outputMode {
		case "files_with_matches":
			if re.MatchString(text) {
				res.files = append(res.files, relCwd)
			}
			return
		case "count":
			if n := len(re.FindAllString(text, -1)); n > 0 {
				res.counts = append(res.counts, grepCount{path: relCwd, count: n})
			}
			return
		}
		lines := strings.Split(text, "\n")
		if opts.multiline {
			for _, m := range re.FindAllStringIndex(text, -1) {
				line := 1 + strings.Count(text[:m[0]], "\n")
				res.hits = append(res.hits, grepHit{path: relCwd, line: line, text: strings.TrimSpace(firstLine(text[m[0]:m[1]]))})
				if len(res.hits) >= grepMaxRecords {
					return
				}
			}
			return
		}
		for i, l := range lines {
			if !re.MatchString(l) {
				continue
			}
			if opts.context > 0 {
				from := max(0, i-opts.context)
				to := min(len(lines)-1, i+opts.context)
				for j := from; j <= to; j++ {
					res.hits = append(res.hits, grepHit{path: relCwd, line: j + 1, text: strings.TrimSpace(lines[j]), context: j != i})
				}
			} else {
				res.hits = append(res.hits, grepHit{path: relCwd, line: i + 1, text: strings.TrimSpace(l)})
			}
			if len(res.hits) >= grepMaxRecords {
				return
			}
		}
	})
	return res
}

func paginateGrep[T any](items []T, offset, limit int) []T {
	if offset < 0 {
		offset = 0
	}
	if offset >= len(items) {
		return nil
	}
	items = items[offset:]
	if limit > 0 && len(items) > limit {
		items = items[:limit]
	}
	return items
}

func renderGrepResult(cwd string, opts grepOptions, res grepResult) (string, bool) {
	var lines []string
	var total int
	switch opts.outputMode {
	case "files_with_matches":
		total = len(res.files)
		if total == 0 {
			return "", false
		}
		mtimes := make(map[string]time.Time, len(res.files))
		for _, f := range res.files {
			if info, err := os.Stat(filepath.Join(cwd, filepath.FromSlash(f))); err == nil {
				mtimes[f] = info.ModTime()
			}
		}
		sort.SliceStable(res.files, func(i, j int) bool {
			a, b := mtimes[res.files[i]], mtimes[res.files[j]]
			if a.Equal(b) {
				return res.files[i] < res.files[j]
			}
			return a.After(b)
		})
		for _, f := range paginateGrep(res.files, opts.offset, opts.headLimit) {
			lines = append(lines, f)
		}
	case "count":
		total = len(res.counts)
		if total == 0 {
			return "", false
		}
		sort.SliceStable(res.counts, func(i, j int) bool { return res.counts[i].path < res.counts[j].path })
		for _, c := range paginateGrep(res.counts, opts.offset, opts.headLimit) {
			lines = append(lines, fmt.Sprintf("%s:%d", c.path, c.count))
		}
	default:
		// Dedupe by (path, line): a line can show up as context in one match
		// block and as a match itself in another, and the match must win.
		index := map[string]int{}
		hits := make([]grepHit, 0, len(res.hits))
		for _, h := range res.hits {
			key := fmt.Sprintf("%s\x00%d", h.path, h.line)
			if at, ok := index[key]; ok {
				if hits[at].context && !h.context {
					hits[at] = h
				}
				continue
			}
			index[key] = len(hits)
			hits = append(hits, h)
		}
		total = len(hits)
		if total == 0 {
			return "", false
		}
		sort.SliceStable(hits, func(i, j int) bool {
			if hits[i].path != hits[j].path {
				return hits[i].path < hits[j].path
			}
			return hits[i].line < hits[j].line
		})
		for _, h := range paginateGrep(hits, opts.offset, opts.headLimit) {
			txt := h.text
			if trunc, ok := textutil.TruncateRunes(txt, 340); ok {
				txt = trunc
			}
			if h.context {
				lines = append(lines, fmt.Sprintf("%s-%d- %s", h.path, h.line, txt))
			} else {
				lines = append(lines, fmt.Sprintf("%s:%d: %s", h.path, h.line, txt))
			}
		}
	}
	if len(lines) == 0 {
		return fmt.Sprintf("offset=%d 超出结果总数 %d，没有更多结果", opts.offset, total), true
	}
	out := strings.Join(lines, "\n")
	shown := len(lines)
	if total > opts.offset+shown {
		out += fmt.Sprintf("\n… 还有 %d 项，可用 offset=%d 继续（head_limit=%d）", total-opts.offset-shown, opts.offset+shown, opts.headLimit)
	}
	return out, true
}

func newGrepTool(cwd string, guard *Guard) *simpleTool {
	return &simpleTool{
		name:     "grep",
		desc:     "按正则表达式搜索文件内容（优先用 ripgrep 并遵循 .gitignore）。output_mode：content（默认，返回 路径:行号:内容）、files_with_matches（仅路径，按修改时间排序）、count（每文件匹配数）；支持 case_sensitive/context/multiline/offset/head_limit。",
		readOnly: true,
		params: json.RawMessage(`{"type":"object","properties":{
			"pattern":{"type":"string"},
			"path":{"type":"string"},
			"glob":{"type":"string"},
			"output_mode":{"type":"string","enum":["content","files_with_matches","count"]},
			"case_sensitive":{"type":"boolean"},
			"context":{"type":"integer"},
			"multiline":{"type":"boolean"},
			"offset":{"type":"integer"},
			"head_limit":{"type":"integer"},
			"limit":{"type":"integer"}
		},"required":["pattern"]}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			pat, _ := strArg(args, "pattern")
			if pat == "" {
				return synth.NewToolErrorResult("缺少 pattern 参数"), nil
			}
			globPat, _ := strArg(args, "glob")
			mode, _ := strArg(args, "output_mode")
			if mode == "" {
				mode = "content"
			}
			switch mode {
			case "content", "files_with_matches", "count":
			default:
				return synth.NewToolErrorResult("output_mode 必须是 content、files_with_matches 或 count"), nil
			}
			opts := grepOptions{
				pattern:       pat,
				glob:          globPat,
				outputMode:    mode,
				caseSensitive: boolArg(args, "case_sensitive"),
				context:       intArg(args, "context", 0),
				multiline:     boolArg(args, "multiline"),
				offset:        intArg(args, "offset", 0),
			}
			if opts.context < 0 {
				opts.context = 0
			} else if opts.context > 20 {
				opts.context = 20
			}
			if opts.offset < 0 {
				opts.offset = 0
			}
			headLimit := intArg(args, "head_limit", 0)
			if headLimit <= 0 {
				headLimit = intArg(args, "limit", 100)
			}
			if headLimit < 1 {
				headLimit = 1
			} else if headLimit > 500 {
				headLimit = 500
			}
			opts.headLimit = headLimit
			prefix := ""
			if !opts.caseSensitive {
				prefix = "(?i)"
			}
			if _, err := regexp.Compile(prefix + pat); err != nil {
				return synth.NewToolErrorResult("无效正则：" + err.Error()), nil
			}
			base, _ := strArg(args, "path")
			if base == "" {
				base = "."
			}
			start, err := security.ResolveWithin(cwd, base)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}

			res, usedRG := grepWithRipgrep(ctx, cwd, start, opts)
			if !usedRG {
				res = grepWithGo(ctx, cwd, start, opts)
			}
			joined, found := renderGrepResult(cwd, opts, res)
			if !found {
				return synth.NewToolResult("没有匹配结果"), nil
			}
			if guard != nil && guard.Outputs != nil {
				joined = guard.Outputs.FormatOffloaded("grep", joined, 32000)
			}
			return synth.NewToolResult(joined), nil
		},
	}
}

var symbolRe = regexp.MustCompile(`^\s*(?:export\s+)?(?:default\s+)?(?:async\s+)?(?:function|class|interface|type|enum|const|let|var|def|fn|struct|trait|impl|func)\s+([A-Za-z_$][\w$]*)`)

func newRepoMapTool(cwd string) *simpleTool {
	return &simpleTool{
		name:     "repo_map",
		desc:     "按顶层目录列出仓库结构与顶层声明，快速掌握仓库全貌。",
		readOnly: true,
		params:   json.RawMessage(`{"type":"object","properties":{"limit":{"type":"integer"}}}`),
		fn: func(_ context.Context, args map[string]any) (*synth.ToolResult, error) {
			limit := intArg(args, "limit", 600)
			if limit < 1 {
				limit = 1
			} else if limit > 2000 {
				limit = 2000
			}
			groups := map[string][]string{}
			scanned := 0
			walkRepo(cwd, func(abs, rel string) {
				if scanned >= limit {
					return
				}
				info, err := os.Stat(abs)
				if err != nil || info.Size() > 256*1024 {
					return
				}
				raw, err := os.ReadFile(abs)
				if err != nil || security.IsBinary(raw) {
					return
				}
				scanned++
				var syms []string
				seen := map[string]bool{}
				for _, line := range strings.Split(string(raw), "\n") {
					if m := symbolRe.FindStringSubmatch(line); m != nil && !seen[m[1]] {
						seen[m[1]] = true
						syms = append(syms, m[1])
						if len(syms) >= 12 {
							break
						}
					}
				}
				top := "."
				if idx := strings.IndexByte(rel, '/'); idx >= 0 {
					top = rel[:idx]
				}
				entry := rel
				if len(syms) > 0 {
					entry = rel + ": " + strings.Join(syms, ", ")
				}
				groups[top] = append(groups[top], entry)
			})
			var dirs []string
			for d := range groups {
				dirs = append(dirs, d)
			}
			sort.Strings(dirs)
			var lines []string
			for _, d := range dirs {
				if len(lines) >= 200 {
					break
				}
				lines = append(lines, d+"/")
				for _, e := range groups[d] {
					if len(lines) >= 200 {
						break
					}
					lines = append(lines, "  "+e)
				}
			}
			if len(lines) == 0 {
				return synth.NewToolResult("没有可扫描的文件"), nil
			}
			return synth.NewToolResult(strings.Join(lines, "\n") + fmt.Sprintf("\n\n扫描 %d 个文件", scanned)), nil
		},
	}
}
