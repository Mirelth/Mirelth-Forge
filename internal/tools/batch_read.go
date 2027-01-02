package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/textutil"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

const (
	batchReadMaxRequests   = 24
	batchReadDefaultBudget = 24000
	batchReadMaxBudget     = toolOutputMaxChars
	batchReadDefaultLimit  = 120
	batchReadMaxLimit      = 500
	batchReadMaxMatches    = 50
	// Fragment requests above this size stream the requested window instead of
	// loading whole files across up to 16 concurrent workers.
	batchReadStreamThreshold = 2 << 20
)

type batchReadRequest struct {
	path    string
	offset  int
	limit   int
	pattern string
	context int
}

func parseBatchReadRequests(args map[string]any) ([]batchReadRequest, string) {
	rawList, ok := args["requests"]
	if !ok {
		return nil, "缺少 requests 参数（数组，每项含 path 及可选 offset/limit/pattern）"
	}
	items, ok := rawList.([]any)
	if !ok {
		return nil, "requests 必须是对象数组"
	}
	if len(items) == 0 {
		return nil, "requests 不能为空"
	}
	if len(items) > batchReadMaxRequests {
		return nil, fmt.Sprintf("requests 最多 %d 项，当前 %d 项", batchReadMaxRequests, len(items))
	}
	out := make([]batchReadRequest, 0, len(items))
	for i, item := range items {
		obj, ok := item.(map[string]any)
		if !ok {
			return nil, fmt.Sprintf("requests[%d] 必须是对象", i)
		}
		path, _ := strArg(obj, "path")
		path = strings.TrimSpace(path)
		if path == "" {
			return nil, fmt.Sprintf("requests[%d] 缺少 path 参数", i)
		}
		req := batchReadRequest{
			path:    path,
			offset:  intArg(obj, "offset", 1),
			limit:   intArg(obj, "limit", batchReadDefaultLimit),
			context: intArg(obj, "context", 0),
		}
		if req.offset < 1 {
			req.offset = 1
		}
		if req.limit < 1 {
			req.limit = 1
		} else if req.limit > batchReadMaxLimit {
			req.limit = batchReadMaxLimit
		}
		if req.context < 0 {
			req.context = 0
		} else if req.context > 5 {
			req.context = 5
		}
		if p, _ := strArg(obj, "pattern"); strings.TrimSpace(p) != "" {
			req.pattern = p
		} else if q, _ := strArg(obj, "query"); strings.TrimSpace(q) != "" {
			req.pattern = q
		}
		out = append(out, req)
	}
	return out, ""
}

func renderBatchReadPattern(cwd string, req batchReadRequest, text string, maxChars int) string {
	prefix := "(?i)"
	re, err := regexp.Compile(prefix + req.pattern)
	if err != nil {
		return fmt.Sprintf("=== %s ===\n[error] 无效正则：%s", req.path, err.Error())
	}
	lines := strings.Split(text, "\n")
	matches := make([]int, 0, 8)
	for i, line := range lines {
		if re.MatchString(strings.TrimSuffix(line, "\r")) {
			matches = append(matches, i)
		}
	}
	if len(matches) == 0 {
		return fmt.Sprintf("=== %s ===\n（未匹配 %q）", req.path, req.pattern)
	}
	shown := matches
	clipped := false
	if len(shown) > batchReadMaxMatches {
		shown = shown[:batchReadMaxMatches]
		clipped = true
	}
	type hit struct {
		line int
		text string
		ctx  bool
	}
	var hits []hit
	for _, i := range shown {
		from := i - req.context
		if from < 0 {
			from = 0
		}
		to := i + req.context
		if to >= len(lines) {
			to = len(lines) - 1
		}
		for j := from; j <= to; j++ {
			hits = append(hits, hit{line: j + 1, text: strings.TrimSuffix(lines[j], "\r"), ctx: j != i})
		}
	}
	var sb strings.Builder
	if clipped {
		fmt.Fprintf(&sb, "=== %s（匹配 %q，共 %d 处，仅显示前 %d 处）===\n", req.path, req.pattern, len(matches), batchReadMaxMatches)
	} else {
		fmt.Fprintf(&sb, "=== %s（匹配 %q，共 %d 处）===\n", req.path, req.pattern, len(matches))
	}
	used := 0
	for _, h := range hits {
		rendered := renderReadLine(h.line, h.text, false)
		if h.ctx {
			rendered = strings.Replace(rendered, "|", "-", 1)
		}
		if used+len(rendered)+1 > maxChars && used > 0 {
			sb.WriteString("… [已达该请求字符预算]")
			break
		}
		if used > 0 {
			sb.WriteByte('\n')
		}
		sb.WriteString(rendered)
		used += len(rendered) + 1
	}
	return sb.String()
}

// clipRunesStrict returns s truncated to at most maxRunes Unicode code points,
// appending an ellipsis inside the budget when truncation happens.
func clipRunesStrict(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	count := 0
	for i := range s {
		if count == maxRunes {
			if maxRunes == 1 {
				return "…"
			}
			head, _ := textutil.TruncateRunes(s, maxRunes-1)
			return head + "…"
		}
		_ = i
		count++
	}
	return s
}

func clipBatchReadLines(s string, maxLineRunes int) string {
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		if utf8.RuneCountInString(line) > maxLineRunes {
			lines[i] = clipRunesStrict(line, maxLineRunes)
		}
	}
	return strings.Join(lines, "\n")
}

func renderBatchReadItem(guard *Guard, cwd string, req batchReadRequest, maxChars int) string {
	body, guardNote := renderBatchReadItemRaw(guard, cwd, req, maxChars)
	if guardNote != "" {
		noteLen := utf8.RuneCountInString(guardNote)
		bodyBudget := maxChars - noteLen
		if bodyBudget < 0 {
			bodyBudget = 0
		}
		body = clipRunesStrict(body, bodyBudget)
		out := body + guardNote
		if utf8.RuneCountInString(out) > maxChars {
			out = clipRunesStrict(out, maxChars)
		}
		return clipBatchReadLines(out, toolOutputMaxLineChars)
	}
	out := clipRunesStrict(body, maxChars)
	return clipBatchReadLines(out, toolOutputMaxLineChars)
}

func batchReadGuard(guard *Guard, abs, disp, head string, req batchReadRequest) (blockMsg, note string) {
	if guard == nil || guard.Files == nil {
		return "", ""
	}
	var n int
	scope := ""
	if req.pattern != "" {
		n = guard.Files.NotePatternRead(abs, req.pattern)
		scope = fmt.Sprintf("pattern=%q", req.pattern)
	} else {
		n = guard.Files.NoteReadRange(abs, req.offset, req.limit)
		scope = fmt.Sprintf("offset=%d, limit=%d", req.offset, req.limit)
	}
	if n >= repeatedReadBlockAt {
		return fmt.Sprintf("%s\n[error] 已阻止本次 batch_read：本会话已 %d 次读取 %s 的同一内容（%s）。上文已返回相同内容，请直接复用；若要查看别处请修改 offset/limit 或更换 pattern。", head, n, disp, scope), ""
	}
	for _, step := range repeatedReadWarnSteps {
		if n == step {
			return "", fmt.Sprintf("\n[重复读取警示 %d/%d] 本会话已第 %d 次读取该文件同一内容（%s，%s）。请复用上文内容；达到 %d 次将被直接拦截。",
				n, repeatedReadBlockAt, n, disp, scope, repeatedReadBlockAt)
		}
	}
	return "", ""
}

func renderBatchReadItemRaw(guard *Guard, cwd string, req batchReadRequest, maxChars int) (string, string) {
	abs, err := security.ResolveWithin(cwd, req.path)
	if err != nil {
		return fmt.Sprintf("=== %s ===\n[error] %s", req.path, err.Error()), ""
	}
	info, err := os.Stat(abs)
	if err != nil {
		return fmt.Sprintf("=== %s ===\n[error] %s", req.path, err.Error()), ""
	}
	if info.IsDir() {
		return fmt.Sprintf("=== %s ===\n[error] 这是一个目录，无法按文件读取", req.path), ""
	}
	disp := security.RelativeDisplay(cwd, abs)
	head := fmt.Sprintf("=== %s ===", disp)

	if info.Size() > batchReadStreamThreshold {
		if req.pattern != "" {
			return fmt.Sprintf("%s\n[error] 文件超过 %d MB，请缩小范围或改用 grep", head, batchReadStreamThreshold>>20), ""
		}
		// 2-16 MB UTF-16 files keep the in-memory decode path (matching
		// read_file); larger or non-UTF-16 files stream only the window.
		if info.Size() > readFileStreamThreshold || !textutil.HasUTF16BOM(readFileHead(abs, 512)) {
			block, guardNote := batchReadGuard(guard, abs, disp, head, req)
			if block != "" {
				return block, ""
			}
			page, serr := readFileStreamed(abs, req.offset, req.limit, maxChars)
			if guard != nil && guard.Files != nil && page.sumValid {
				guard.Files.RecordSum(abs, page.sum)
			}
			if serr != nil {
				return fmt.Sprintf("%s\n[error] %s", head, serr.Error()), ""
			}
			if page.beyond {
				return fmt.Sprintf("%s\n… 文件在 offset=%d 之前已结束（共 %d 行），没有更多内容", head, req.offset, page.total), guardNote
			}
			suffix := ""
			if page.hasMore {
				suffix = fmt.Sprintf("\n… Next Read: offset=%d, limit=%d", page.line+1, req.limit)
			}
			return fmt.Sprintf("%s lines %d-%d\n%s%s", head, req.offset, page.line, page.body, suffix), guardNote
		}
	}

	block, guardNote := batchReadGuard(guard, abs, disp, head, req)
	if block != "" {
		return block, ""
	}
	raw, err := os.ReadFile(abs)
	if err != nil {
		return fmt.Sprintf("%s\n[error] %s", head, err.Error()), ""
	}
	text, note, derr := decodeReadableText(abs, raw)
	if derr != "" {
		return fmt.Sprintf("%s\n[error] %s", head, derr), ""
	}
	if guard != nil && guard.Files != nil {
		guard.Files.MarkRead(abs, raw)
	}
	if req.pattern != "" {
		return note + renderBatchReadPattern(cwd, req, text, maxChars), guardNote
	}
	body, lastLine, totalLines, hasMore := pageReadLines(text, req.offset, req.limit, maxChars)
	if req.offset > totalLines {
		return fmt.Sprintf("%s\n… 文件在 offset=%d 之前已结束（共 %d 行），没有更多内容", head, req.offset, totalLines), guardNote
	}
	suffix := ""
	if hasMore {
		suffix = fmt.Sprintf("\n… 共 %d 行，已显示到第 %d 行；Next Read: offset=%d, limit=%d", totalLines, lastLine, lastLine+1, req.limit)
	} else if totalLines > 0 {
		suffix = fmt.Sprintf("\n… 共 %d 行", totalLines)
	}
	return fmt.Sprintf("%s lines %d-%d\n%s%s%s", head, req.offset, lastLine, note, body, suffix), guardNote
}

func newBatchReadTool(cwd string, guard *Guard) *simpleTool {
	return &simpleTool{
		name:     "batch_read",
		desc:     "Concurrently read up to 24 file slices or regex matches (read-only), sharing max_chars (default 24000, max 50000) in request order. Each request takes path plus offset/limit (default 1/120, max 500; streams >2 MB files) or pattern/query (<=2 MB files; use grep for larger files) with optional context; updates file-read tracking.",
		readOnly: true,
		params: json.RawMessage(`{"type":"object","properties":{
			"requests":{"type":"array","description":"并发读取请求列表（1-24 项）","items":{"type":"object","properties":{
				"path":{"type":"string","description":"文件路径（相对或绝对，须在工作区内）"},
				"offset":{"type":"integer","description":"起始行号（从 1 开始）"},
				"limit":{"type":"integer","description":"读取行数，默认 120，上限 500"},
				"pattern":{"type":"string","description":"在该文件内按正则定位匹配行（大小写不敏感）"},
				"query":{"type":"string","description":"pattern 的别名"},
				"context":{"type":"integer","description":"pattern 匹配行的前后上下文行数（0-5）"}
			},"required":["path"]}},
			"max_chars":{"type":"integer","description":"所有请求严格共享的总字符预算，默认 24000，上限 50000（会话治理上限）"}
		},"required":["requests"]}`),
		fn: func(ctx context.Context, args map[string]any) (*synth.ToolResult, error) {
			reqs, errMsg := parseBatchReadRequests(args)
			if errMsg != "" {
				return synth.NewToolErrorResult(errMsg), nil
			}
			budget := intArg(args, "max_chars", batchReadDefaultBudget)
			if budget < 1 {
				budget = 1
			} else if budget > batchReadMaxBudget {
				budget = batchReadMaxBudget
			}
			// Strictly divide the shared rune budget across requests and
			// separators; the final clip guarantees total output <= budget.
			separators := 2 * (len(reqs) - 1)
			avail := budget - separators
			if avail < len(reqs) {
				avail = len(reqs)
			}
			perReq := avail / len(reqs)
			if perReq < 1 {
				perReq = 1
			}
			results := make([]string, len(reqs))
			workers := len(reqs)
			if workers > 16 {
				workers = 16
			}
			jobs := make(chan int, len(reqs))
			for i := range reqs {
				jobs <- i
			}
			close(jobs)
			var wg sync.WaitGroup
			for w := 0; w < workers; w++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					for idx := range jobs {
						if ctx.Err() != nil {
							results[idx] = clipRunesStrict(fmt.Sprintf("=== %s ===\n[error] 请求已取消：%v", reqs[idx].path, ctx.Err()), perReq)
							continue
						}
						results[idx] = renderBatchReadItem(guard, cwd, reqs[idx], perReq)
					}
				}()
			}
			wg.Wait()
			out := strings.Join(results, "\n\n")
			if utf8.RuneCountInString(out) > budget {
				out = clipRunesStrict(out, budget)
			}
			return synth.NewToolResult(out), nil
		},
	}
}
