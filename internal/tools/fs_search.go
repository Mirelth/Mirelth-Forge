package tools

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/lsp"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/textutil"
	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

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
