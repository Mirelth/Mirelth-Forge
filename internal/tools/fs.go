package tools

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/lsp"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/textutil"
	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

// FileReadTracker tracks SHA-256 hashes of files read or written during a session
// to detect external modifications before overwriting (stale-read conflict guard).
type FileReadTracker struct {
	mu     sync.Mutex
	hashes map[string][32]byte
}

func NewFileReadTracker() *FileReadTracker {
	return &FileReadTracker{hashes: map[string][32]byte{}}
}

func (ft *FileReadTracker) Record(abs string, data []byte) {
	if ft == nil || abs == "" {
		return
	}
	ft.mu.Lock()
	ft.hashes[filepath.Clean(abs)] = sha256.Sum256(data)
	ft.mu.Unlock()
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
	cur, err := os.ReadFile(abs)
	if err != nil {
		return nil
	}
	if sha256.Sum256(cur) != prev {
		return fmt.Errorf("文件 %s 在上次读取后已被外部修改（内容哈希不一致），请先重新调用 read_file 查看最新内容后再修改", filepath.Base(abs))
	}
	return nil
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

func newReadFileTool(cwd string, guard *Guard) *simpleTool {
	return &simpleTool{
		name:     "read_file",
		desc:     "读取文件内容（支持代码文本与 .ipynb Notebook），输出带行号。大文件可用 offset/limit 分段读取。",
		readOnly: true,
		params:   json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"offset":{"type":"integer"},"limit":{"type":"integer"}},"required":["path"]}`),
		fn: func(_ context.Context, args map[string]any) (*synth.ToolResult, error) {
			target, _ := strArg(args, "path")
			if target == "" {
				return synth.NewToolErrorResult("缺少 path 参数"), nil
			}
			abs, err := security.ResolveWithin(cwd, target)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			data, err := os.ReadFile(abs)
			if err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			if guard != nil && guard.Files != nil {
				guard.Files.Record(abs, data)
			}
			text := string(data)
			encodingNote := ""
			if strings.EqualFold(filepath.Ext(abs), ".ipynb") {
				if nbText, ok := renderNotebookText(data); ok {
					text = nbText
				}
			} else if textutil.HasUTF16BOM(data) {
				// UTF-16 text is common on Windows (PowerShell redirection,
				// registry exports); its NUL bytes look binary otherwise.
				decoded := textutil.DecodeTextBytes(data)
				text = decoded.Text
				encodingNote = "[decoded from " + decoded.Encoding + "]\n"
			} else if security.IsBinary(data) {
				return synth.NewToolErrorResult("二进制文件，无法按文本读取：" + target), nil
			} else if decoded := textutil.DecodeTextBytes(data); decoded.Encoding != "utf-8" {
				text = decoded.Text
				encodingNote = "[decoded from " + decoded.Encoding + "]\n"
			}
			lines := strings.Split(text, "\n")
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
			start := offset - 1
			if start > len(lines) {
				start = len(lines)
			}
			end := start + limit
			if end > len(lines) {
				end = len(lines)
			}
			var out []string
			for i := start; i < end; i++ {
				out = append(out, fmt.Sprintf("%4d | %s", i+1, lines[i]))
			}
			more := ""
			if end < len(lines) {
				more = fmt.Sprintf("\n… 共 %d 行，可用 offset=%d 继续读取", len(lines), end+1)
			}
			return synth.NewToolResult(encodingNote + security.RelativeDisplay(cwd, abs) + "\n" + strings.Join(out, "\n") + more), nil
		},
	}
}

func newWriteFileTool(cwd string, guard *Guard) *simpleTool {
	return &simpleTool{
		name:     "write_file",
		desc:     "创建或完整覆盖一个文件（自动创建父目录）。修改已有文件优先用 edit_file。",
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
			_, statErr := os.Stat(abs)
			existed := statErr == nil
			if existed && guard != nil && guard.Files != nil {
				if serr := guard.Files.CheckNotStale(abs); serr != nil {
					return synth.NewToolErrorResult(serr.Error()), nil
				}
			}
			if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			if err := os.WriteFile(abs, []byte(content), 0o644); err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			if guard != nil && guard.Files != nil {
				guard.Files.Record(abs, []byte(content))
			}
			verb := "已创建"
			if existed {
				verb = "已覆盖"
			}
			return synth.NewToolResult(fmt.Sprintf("%s %s（%d 字符，%d 行）", verb, security.RelativeDisplay(cwd, abs), len(content), strings.Count(content, "\n")+1)), nil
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
		desc:     "替换文件中的一段文本。精确失败时模糊匹配并检查歧义。",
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
			upd, note, errMsg := computeEditResult(string(raw), oldStr, newStr, boolArg(args, "replace_all"))
			if errMsg != "" {
				return synth.NewToolErrorResult(errMsg), nil
			}
			if err := os.WriteFile(abs, []byte(upd), 0o644); err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			if guard != nil && guard.Files != nil {
				guard.Files.Record(abs, []byte(upd))
			}
			return synth.NewToolResult(fmt.Sprintf("已修改 %s（%s）", security.RelativeDisplay(cwd, abs), note)), nil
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

func newApplyPatchTool(cwd string) *simpleTool {
	return &simpleTool{
		name:     "apply_patch",
		desc:     "按 unified diff 原子修改多个文件/多处位置；任一 hunk 落不了位则整体放弃。",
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

func grepWithRipgrep(ctx context.Context, cwd, start, pat, globPat string, limit int) ([]string, bool) {
	rgBin := lsp.ResolveOnPath("rg", cwd)
	if rgBin == "" {
		return nil, false
	}
	rgCtx, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	rgArgs := []string{
		"--line-number", "--no-heading", "--color=never", "--ignore-case",
		"--max-count", "50", "--max-filesize", "2M",
	}
	if globPat != "" {
		rgArgs = append(rgArgs, "-g", globPat)
	}
	relTarget, err := filepath.Rel(cwd, start)
	if err != nil || relTarget == "" {
		relTarget = "."
	}
	rgArgs = append(rgArgs, "--", pat, relTarget)
	cmd := exec.CommandContext(rgCtx, rgBin, rgArgs...)
	cmd.Dir = cwd
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err = cmd.Run()
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok && ee.ExitCode() == 1 {
			return nil, true
		}
		return nil, false
	}
	var hits []string
	for _, rawLine := range strings.Split(strings.TrimRight(stdout.String(), "\r\n"), "\n") {
		if rawLine == "" {
			continue
		}
		line := strings.ReplaceAll(rawLine, `\`, "/")
		line = strings.TrimPrefix(line, "./")
		if trunc, ok := textutil.TruncateRunes(line, 340); ok {
			line = trunc
		}
		hits = append(hits, line)
		if len(hits) >= limit {
			break
		}
	}
	return hits, true
}

func newGrepTool(cwd string, guard *Guard) *simpleTool {
	return &simpleTool{
		name:     "grep",
		desc:     "在文件中按正则表达式搜索内容（优先使用 ripgrep 并自动遵循 .gitignore），输出 路径:行号:内容。",
		readOnly: true,
		params:   json.RawMessage(`{"type":"object","properties":{"pattern":{"type":"string"},"path":{"type":"string"},"glob":{"type":"string"},"limit":{"type":"integer"}},"required":["pattern"]}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			pat, _ := strArg(args, "pattern")
			if pat == "" {
				return synth.NewToolErrorResult("缺少 pattern 参数"), nil
			}
			re, err := regexp.Compile("(?i)" + pat)
			if err != nil {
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
			globPat, _ := strArg(args, "glob")
			limit := intArg(args, "limit", 100)
			if limit < 1 {
				limit = 1
			} else if limit > 500 {
				limit = 500
			}

			hits, usedRG := grepWithRipgrep(ctx, cwd, start, pat, globPat, limit)
			if !usedRG {
				var filter *regexp.Regexp
				if globPat != "" {
					filter, _ = globToRe(globPat)
				}
				walkRepo(start, func(abs, rel string) {
					if len(hits) >= limit {
						return
					}
					if filter != nil && !filter.MatchString(rel) && !filter.MatchString(filepath.Base(abs)) {
						return
					}
					info, err := os.Stat(abs)
					if err != nil || info.Size() > 512*1024 {
						return
					}
					raw, err := os.ReadFile(abs)
					if err != nil || security.IsBinary(raw) {
						return
					}
					relCwd := security.RelativeDisplay(cwd, abs)
					for i, line := range strings.Split(string(raw), "\n") {
						if len(hits) >= limit {
							break
						}
						if re.MatchString(line) {
							txt := strings.TrimSpace(line)
							if trunc, ok := textutil.TruncateRunes(txt, 300); ok {
								txt = trunc
							}
							hits = append(hits, fmt.Sprintf("%s:%d: %s", relCwd, i+1, txt))
						}
					}
				})
			}
			if len(hits) == 0 {
				return synth.NewToolResult("没有匹配结果"), nil
			}
			joined := strings.Join(hits, "\n")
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
