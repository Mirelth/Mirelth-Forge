package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
	"sync"

	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/textutil"
	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

const (
	batchReadMaxRequests   = 24
	batchReadDefaultBudget = 24000
	batchReadMaxBudget     = 60000
	batchReadDefaultLimit  = 120
	batchReadMaxLimit      = 500
	batchReadMaxMatches    = 50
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
	type hit struct {
		line int
		text string
		ctx  bool
	}
	var hits []hit
	matched := 0
	for i, line := range lines {
		if !re.MatchString(strings.TrimSuffix(line, "\r")) {
			continue
		}
		matched++
		if matched > batchReadMaxMatches {
			break
		}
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
	if len(hits) == 0 {
		return fmt.Sprintf("=== %s ===\n（未匹配 %q）", req.path, req.pattern)
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "=== %s（匹配 %q，共 %d 处%s）===\n", req.path, req.pattern, matched, map[bool]string{true: "+", false: ""}[matched > batchReadMaxMatches])
	used := 0
	for _, h := range hits {
		rendered := renderReadLine(h.line, h.text)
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

func renderBatchReadItem(cwd string, req batchReadRequest, maxChars int) string {
	abs, err := security.ResolveWithin(cwd, req.path)
	if err != nil {
		return fmt.Sprintf("=== %s ===\n[error] %s", req.path, err.Error())
	}
	info, err := os.Stat(abs)
	if err != nil {
		return fmt.Sprintf("=== %s ===\n[error] %s", req.path, err.Error())
	}
	if info.IsDir() {
		return fmt.Sprintf("=== %s ===\n[error] 这是一个目录，无法按文件读取", req.path)
	}
	disp := security.RelativeDisplay(cwd, abs)
	head := fmt.Sprintf("=== %s ===", disp)

	if info.Size() > readFileStreamThreshold {
		if req.pattern != "" {
			return fmt.Sprintf("%s\n[error] 文件超过 %d MB，请缩小范围或改用 grep", head, readFileStreamThreshold>>20)
		}
		page, serr := readFileStreamed(abs, req.offset, req.limit, maxChars)
		if serr != nil {
			return fmt.Sprintf("%s\n[error] %s", head, serr.Error())
		}
		suffix := ""
		if page.hasMore {
			suffix = fmt.Sprintf("\n… Next Read: offset=%d, limit=%d", page.line+1, req.limit)
		}
		return fmt.Sprintf("%s lines %d-%d\n%s%s", head, req.offset, page.line, page.body, suffix)
	}

	raw, err := os.ReadFile(abs)
	if err != nil {
		return fmt.Sprintf("%s\n[error] %s", head, err.Error())
	}
	text, note, derr := decodeReadableText(abs, raw)
	if derr != "" {
		return fmt.Sprintf("%s\n[error] %s", head, derr)
	}
	if req.pattern != "" {
		return note + renderBatchReadPattern(cwd, req, text, maxChars)
	}
	body, lastLine, totalLines, hasMore := pageReadLines(text, req.offset, req.limit, maxChars)
	suffix := ""
	if hasMore {
		suffix = fmt.Sprintf("\n… 共 %d 行，已显示到第 %d 行；Next Read: offset=%d, limit=%d", totalLines, lastLine, lastLine+1, req.limit)
	} else if totalLines > 0 {
		suffix = fmt.Sprintf("\n… 共 %d 行", totalLines)
	}
	return fmt.Sprintf("%s lines %d-%d\n%s%s%s", head, req.offset, lastLine, note, body, suffix)
}

func newBatchReadTool(cwd string, _ *Guard) *simpleTool {
	return &simpleTool{
		name:     "batch_read",
		desc:     "一次并发读取多个文件片段或定位（只读）。requests 数组每项：path（必填）、offset/limit（读取片段，默认 offset=1、limit=120，上限 500）、pattern/query（在该文件内按正则定位匹配行，可选 context 前后行）。最多 24 项并发执行，按请求顺序返回并共享 max_chars 预算（默认 24,000，上限 60,000）。适合大仓一轮内批量拉取多个候选文件片段，减少多轮 read_file。",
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
			"max_chars":{"type":"integer","description":"所有请求共享的总字符预算，默认 24000，上限 60000"}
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
			perReq := budget / len(reqs)
			if perReq < 500 {
				perReq = 500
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
							results[idx] = fmt.Sprintf("=== %s ===\n[error] 请求已取消：%v", reqs[idx].path, ctx.Err())
							continue
						}
						results[idx] = renderBatchReadItem(cwd, reqs[idx], perReq)
					}
				}()
			}
			wg.Wait()
			out := strings.Join(results, "\n\n")
			if trunc, ok := textutil.TruncateBytes(out, budget+4096); ok {
				out = trunc + "\n… [batch_read 输出已达总字符预算，请缩小请求范围]"
			}
			return synth.NewToolResult(out), nil
		},
	}
}
