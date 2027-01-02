package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"unicode"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

// coreToolNames are always advertised, even in deferred mode: they cover
// reading / batch reading, editing, running commands, background task polling,
// progress tracking and tool discovery. invoke_tool is only registered in
// proxy mode, where it joins the static top-level surface alongside the 12
// core tools.
var coreToolNames = map[string]bool{
	"read_file": true, "write_file": true, "edit_file": true, "apply_patch": true,
	"glob": true, "grep": true, "repo_map": true, "batch_read": true, "bash": true,
	"todo_write": true, "task_output": true, "tool_search": true,
	"invoke_tool": true,
}

// CoreToolName reports whether a tool stays advertised when deferred tool
// loading is enabled.
func CoreToolName(name string) bool { return coreToolNames[name] }

// toolSearchAliases maps tool families and notable individual tools to
// built-in bilingual capability tags. Family keys end with "_" and match by
// prefix; exact keys match the full tool name. Each matching group scores
// independently, so a tool-specific tag outranks a shared family tag.
var toolSearchAliases = map[string][]string{
	"computer_": {
		"desktop", "gui", "screen", "window", "mouse", "keyboard", "click",
		"桌面", "截屏", "截图", "窗口", "点击", "输入",
	},
	"browser_": {
		"web", "page", "dom", "url", "scrape", "click",
		"浏览器", "网页", "页面", "抓取", "截图",
	},
	"lsp_": {
		"symbol", "definition", "references", "hover", "diag", "refactor",
		"符号", "跳转", "定义", "引用", "诊断", "重构",
	},
	"web_": {
		"search", "fetch", "http", "internet", "docs",
		"联网", "搜索", "网页", "文档", "抓取",
	},
	"memory_": {
		"recall", "remember", "preference", "history",
		"记忆", "回忆", "偏好", "历史",
	},
	"progress_note": {
		"progress", "ledger", "resume", "checkpoint", "notes",
		"进度", "笔记", "续接", "检查点", "待办",
	},
	"cron_": {
		"schedule", "timer", "background", "job",
		"定时", "后台", "任务", "轮询",
	},
	"task_": {
		"schedule", "timer", "background", "job",
		"定时", "后台", "任务", "轮询",
	},
	"run_code": {
		"ptc", "script", "batch", "aggregate", "javascript",
		"脚本", "批量", "聚合", "过滤",
	},
	"multi_edit": {
		"edit", "multi", "batch", "replace", "hunk", "refactor",
		"批量编辑", "多处修改", "重构",
	},

	// Tool-specific tags sharpen Top-1 accuracy inside a shared family.
	"computer_screenshot":  {"screenshot", "capture", "截屏", "截图"},
	"computer_click":       {"click", "点击"},
	"computer_type":        {"type", "输入"},
	"computer_windows":     {"windows", "window", "窗口"},
	"computer_focus":       {"focus", "窗口"},
	"computer_key":         {"key", "keyboard", "快捷键"},
	"computer_move":        {"mouse", "move", "鼠标"},
	"computer_scroll":      {"scroll", "滚轮"},
	"computer_ui_tree":     {"ui", "tree", "界面"},
	"lsp_definition":       {"definition", "跳转定义", "跳转", "定义"},
	"lsp_references":       {"references", "引用"},
	"lsp_hover":            {"hover", "悬停", "类型"},
	"lsp_symbols":          {"symbols", "symbol", "符号"},
	"lsp_workspace_symbol": {"workspace", "symbol", "search", "全局符号", "符号搜索"},
	"lsp_call_hierarchy":   {"call", "hierarchy", "caller", "callee", "调用链", "调用层次"},
	"lsp_implementation":   {"implementation", "impl", "实现"},
	"lsp_type_definition":  {"type", "definition", "类型定义"},
	"lsp_prepare_rename":   {"prepare", "rename", "重命名检查"},
	"lsp_rename":           {"rename", "refactor", "重命名", "重构"},
	"lsp_code_action":      {"code", "action", "fix", "import", "自动修复", "代码操作"},
	"diagnostics":          {"diagnostics", "diagnostic", "诊断", "检查"},
	"browser_open":         {"open", "navigate", "打开"},
	"browser_observe":      {"observe", "snapshot", "观察"},
	"browser_extract":      {"extract", "scrape", "提取", "抓取"},
	"browser_screenshot":   {"screenshot", "截图"},
	"browser_click":        {"click", "点击"},
	"browser_type":         {"type", "fill", "输入"},
	"web_search":           {"search", "docs", "搜索", "文档"},
	"web_fetch":            {"fetch", "抓取", "http"},
	"memory_read":          {"read", "recall", "读取"},
	"memory_save":          {"save", "remember", "保存"},
	"memory_search":        {"search", "recall", "回忆", "搜索"},
	"cron_create":          {"create", "new", "创建", "新增"},
	"cron_list":            {"list", "列表"},
	"cron_delete":          {"delete", "remove", "删除"},
	"task_output":          {"output", "background", "后台", "输出"},
	"kill_task":            {"kill", "cancel", "终止"},
	"generate_image":       {"image", "picture", "图片", "生成"},
	"edit_image":           {"image", "edit", "图片", "编辑"},
	"transcribe_audio":     {"audio", "transcribe", "音频", "转写"},
	"text_to_speech":       {"speech", "audio", "tts", "语音", "朗读"},
	"generate_video":       {"video", "视频"},
	"generate_music":       {"music", "音乐"},
	"images_understand":    {"image", "vision", "图片", "理解"},
	"audios_understand":    {"audio", "vision", "音频", "理解"},
	"videos_understand":    {"video", "vision", "视频", "理解"},
	"image_reverse_search": {"image", "reverse", "search", "以图搜图"},
}

// Scoring weights from the S1-4 spec.
const (
	toolSearchScoreExactName   = 10
	toolSearchScoreNameToken   = 5
	toolSearchScoreNamePrefix  = 3
	toolSearchScoreAlias       = 4
	toolSearchScoreDescription = 2
)

// toolSearchStopwords are ignored in English queries only.
var toolSearchStopwords = map[string]bool{
	"a": true, "an": true, "the": true, "for": true, "to": true, "of": true,
	"in": true, "on": true, "and": true, "or": true, "with": true, "please": true,
	"how": true, "can": true, "do": true, "i": true,
}

type toolSearchEntry struct {
	name        string
	desc        string
	params      json.RawMessage
	nameLower   string
	nameTokens  []string
	descTokens  []string
	aliasGroups [][]string
}

type toolSearchHit struct {
	name   string
	desc   string
	params json.RawMessage
	score  int
}

func toolSearchModeFor(cfg *config.Config) string {
	if cfg != nil && config.NormalizeToolSearchMode(cfg.ToolSearchMode) == config.ToolSearchModeProxy {
		return config.ToolSearchModeProxy
	}
	return config.ToolSearchModeNative
}

func newToolSearchEntry(name, desc string, params json.RawMessage) toolSearchEntry {
	return toolSearchEntry{
		name:        name,
		desc:        desc,
		params:      params,
		nameLower:   strings.ToLower(strings.TrimSpace(name)),
		nameTokens:  uniqueTokens(toolSearchTokenize(name)),
		descTokens:  uniqueTokens(toolSearchTokenize(desc)),
		aliasGroups: toolAliasGroups(name),
	}
}

// toolAliasGroups returns the normalized alias term groups that apply to name:
// every matching family key, a matching exact tool key, and dynamically
// extracted MCP server/tool tokens for mcp__* tools.
func toolAliasGroups(name string) [][]string {
	lower := strings.ToLower(strings.TrimSpace(name))
	keys := make([]string, 0, len(toolSearchAliases))
	for key := range toolSearchAliases {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var groups [][]string
	for _, key := range keys {
		terms, ok := toolSearchAliases[key]
		if !ok || len(terms) == 0 {
			continue
		}
		if strings.HasSuffix(key, "_") {
			if !strings.HasPrefix(lower, key) {
				continue
			}
		} else if lower != key {
			continue
		}
		groups = append(groups, normalizeAliasTerms(terms))
	}
	if strings.HasPrefix(lower, "mcp__") {
		rest := strings.TrimPrefix(lower, "mcp__")
		parts := strings.SplitN(rest, "__", 2)
		terms := []string{"mcp"}
		terms = append(terms, parts[0])
		terms = append(terms, toolSearchTokenize(parts[0])...)
		if len(parts) == 2 {
			terms = append(terms, parts[1])
			terms = append(terms, toolSearchTokenize(parts[1])...)
		}
		groups = append(groups, normalizeAliasTerms(terms))
	}
	return groups
}

func normalizeAliasTerms(terms []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(terms))
	add := func(raw string) {
		s := strings.ToLower(strings.TrimSpace(raw))
		if s == "" || seen[s] {
			return
		}
		seen[s] = true
		out = append(out, s)
	}
	for _, term := range terms {
		add(term)
		for _, tok := range toolSearchTokenize(term) {
			add(tok)
		}
	}
	return out
}

// toolSearchTokenize splits English on whitespace/punctuation/underscore and
// camelCase boundaries, and Chinese runs into 2-grams (1-gram when a run has a
// single character). All tokens are lowercased.
func toolSearchTokenize(s string) []string {
	var tokens []string
	var ascii []rune
	var cjk []rune
	flushASCII := func() {
		if len(ascii) == 0 {
			return
		}
		for _, seg := range splitCamelSegment(string(ascii)) {
			if seg = strings.ToLower(strings.TrimSpace(seg)); seg != "" {
				tokens = append(tokens, seg)
			}
		}
		ascii = ascii[:0]
	}
	flushCJK := func() {
		if len(cjk) == 0 {
			return
		}
		if len(cjk) == 1 {
			tokens = append(tokens, string(cjk))
		} else {
			for i := 0; i+1 < len(cjk); i++ {
				tokens = append(tokens, string(cjk[i:i+2]))
			}
		}
		cjk = cjk[:0]
	}
	for _, r := range s {
		switch {
		case unicode.Is(unicode.Han, r):
			flushASCII()
			cjk = append(cjk, r)
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			flushCJK()
			ascii = append(ascii, r)
		default:
			flushASCII()
			flushCJK()
		}
	}
	flushASCII()
	flushCJK()
	return tokens
}

func splitCamelSegment(seg string) []string {
	runes := []rune(seg)
	if len(runes) == 0 {
		return nil
	}
	out := make([]string, 0, 2)
	start := 0
	for i := 1; i < len(runes); i++ {
		prev, cur := runes[i-1], runes[i]
		boundary := false
		if unicode.IsUpper(cur) {
			if unicode.IsLower(prev) || unicode.IsDigit(prev) {
				boundary = true
			} else if unicode.IsUpper(prev) && i+1 < len(runes) && unicode.IsLower(runes[i+1]) {
				boundary = true
			}
		}
		if boundary {
			out = append(out, string(runes[start:i]))
			start = i
		}
	}
	out = append(out, string(runes[start:]))
	return out
}

func uniqueTokens(tokens []string) []string {
	seen := make(map[string]bool, len(tokens))
	out := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		tok = strings.TrimSpace(tok)
		if tok == "" || seen[tok] {
			continue
		}
		seen[tok] = true
		out = append(out, tok)
	}
	return out
}

func toolSearchQueryTokens(query string) []string {
	raw := toolSearchTokenize(query)
	out := make([]string, 0, len(raw))
	for _, tok := range uniqueTokens(raw) {
		if !containsCJK(tok) && toolSearchStopwords[tok] {
			continue
		}
		out = append(out, tok)
	}
	return out
}

func containsCJK(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

func runeLen(s string) int { return len([]rune(s)) }

func containsToken(list []string, tok string) bool {
	for _, item := range list {
		if item == tok {
			return true
		}
	}
	return false
}

func aliasGroupMatches(group []string, tok string) bool {
	cjk := containsCJK(tok)
	for _, term := range group {
		if term == tok {
			return true
		}
		if cjk {
			if containsCJK(term) && strings.Contains(term, tok) {
				return true
			}
			continue
		}
		if runeLen(tok) >= 3 && runeLen(term) >= 3 &&
			(strings.HasPrefix(term, tok) || strings.HasPrefix(tok, term)) {
			return true
		}
	}
	return false
}

func nameTokenMatch(nameTokens []string, tok string) int {
	best := 0
	for _, nt := range nameTokens {
		if nt == tok {
			return toolSearchScoreNameToken
		}
		if best == 0 && runeLen(tok) >= 2 && strings.HasPrefix(nt, tok) {
			best = toolSearchScoreNamePrefix
		}
	}
	return best
}

func descTokenMatch(descTokens []string, tok string) bool {
	cjk := containsCJK(tok)
	for _, dt := range descTokens {
		if dt == tok {
			return true
		}
		if !cjk && runeLen(tok) >= 3 && strings.HasPrefix(dt, tok) {
			return true
		}
	}
	return false
}

// scoreToolSearchEntry applies the weighted multi-dimensional scoring rules:
// exact tool name +10, name token +5 (prefix +3), alias/tag hit +4 per matching
// group, description token +2.
func scoreToolSearchEntry(entry toolSearchEntry, query string, queryTokens []string) int {
	score := 0
	qNorm := strings.ToLower(strings.TrimSpace(query))
	if qNorm != "" && qNorm == entry.nameLower {
		score += toolSearchScoreExactName
	}
	for _, tok := range queryTokens {
		score += nameTokenMatch(entry.nameTokens, tok)
		for _, group := range entry.aliasGroups {
			if aliasGroupMatches(group, tok) {
				score += toolSearchScoreAlias
			}
		}
		if descTokenMatch(entry.descTokens, tok) {
			score += toolSearchScoreDescription
		}
	}
	return score
}

// rankToolSearch ranks entries by descending weighted score with deterministic
// name tie-breaking and returns the top limit hits.
func rankToolSearch(entries []toolSearchEntry, query string, limit int) []toolSearchHit {
	if limit < 1 {
		limit = 1
	}
	qTokens := toolSearchQueryTokens(query)
	if len(qTokens) == 0 {
		return nil
	}
	hits := make([]toolSearchHit, 0, len(entries))
	for _, entry := range entries {
		score := scoreToolSearchEntry(entry, query, qTokens)
		if score <= 0 {
			continue
		}
		hits = append(hits, toolSearchHit{
			name:   entry.name,
			desc:   entry.desc,
			params: entry.params,
			score:  score,
		})
	}
	sort.SliceStable(hits, func(i, j int) bool {
		if hits[i].score != hits[j].score {
			return hits[i].score > hits[j].score
		}
		return hits[i].name < hits[j].name
	})
	if len(hits) > limit {
		hits = hits[:limit]
	}
	return hits
}

func toolSearchRegistryEntries(reg *synth.ToolRegistry) []toolSearchEntry {
	if reg == nil {
		return nil
	}
	names := reg.List()
	sort.Strings(names)
	entries := make([]toolSearchEntry, 0, len(names))
	for _, name := range names {
		if CoreToolName(name) || name == "tool_search" || name == "invoke_tool" {
			continue
		}
		tool, ok := reg.Get(name)
		if !ok || tool == nil {
			continue
		}
		entries = append(entries, newToolSearchEntry(name, tool.Description(), tool.Parameters()))
	}
	return entries
}

// compactToolSignature renders the required field names and types of a JSON
// schema, e.g. "path:string, line:integer".
func compactToolSignature(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var schema struct {
		Properties map[string]map[string]any `json:"properties"`
		Required   []string                  `json:"required"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil || len(schema.Required) == 0 {
		return ""
	}
	seen := map[string]bool{}
	parts := make([]string, 0, len(schema.Required))
	for _, field := range schema.Required {
		if field == "" || seen[field] {
			continue
		}
		seen[field] = true
		typ := "any"
		if prop, ok := schema.Properties[field]; ok {
			if t, ok := prop["type"].(string); ok && t != "" {
				typ = t
			}
		}
		parts = append(parts, field+":"+typ)
	}
	return strings.Join(parts, ", ")
}

// compactToolSchemaJSON minifies a tool parameter schema for proxy mode by
// keeping structural keys and dropping prose annotations.
func compactToolSchemaJSON(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return `{"type":"object"}`
	}
	var decoded any
	if err := json.Unmarshal([]byte(trimmed), &decoded); err != nil {
		return trimmed
	}
	if m, ok := decoded.(map[string]any); ok {
		decoded = compactSchemaNode(m)
	}
	b, err := json.Marshal(decoded)
	if err != nil {
		return trimmed
	}
	return string(b)
}

func compactSchemaNode(node map[string]any) map[string]any {
	out := make(map[string]any, len(node))
	for k, v := range node {
		switch k {
		case "description", "title", "$comment", "examples":
			// Strip prose annotations; structural constraints stay.
		case "type", "enum", "required", "minimum", "maximum", "minItems", "maxItems",
			"format", "pattern", "default", "nullable", "const", "$ref":
			out[k] = v
		case "additionalProperties":
			if m, ok := v.(map[string]any); ok {
				out[k] = compactSchemaNode(m)
			} else {
				out[k] = v
			}
		case "properties":
			if props, ok := v.(map[string]any); ok {
				cp := make(map[string]any, len(props))
				for pk, pv := range props {
					if pm, ok := pv.(map[string]any); ok {
						cp[pk] = compactSchemaNode(pm)
					} else {
						cp[pk] = pv
					}
				}
				out[k] = cp
			}
		case "$defs", "definitions":
			if defs, ok := v.(map[string]any); ok {
				cp := make(map[string]any, len(defs))
				for dk, dv := range defs {
					if dm, ok := dv.(map[string]any); ok {
						cp[dk] = compactSchemaNode(dm)
					} else {
						cp[dk] = dv
					}
				}
				out[k] = cp
			} else {
				out[k] = v
			}
		case "items":
			switch iv := v.(type) {
			case map[string]any:
				out[k] = compactSchemaNode(iv)
			case []any:
				cp := make([]any, 0, len(iv))
				for _, item := range iv {
					if im, ok := item.(map[string]any); ok {
						cp = append(cp, compactSchemaNode(im))
					} else {
						cp = append(cp, item)
					}
				}
				out[k] = cp
			default:
				out[k] = v
			}
		case "oneOf", "anyOf", "allOf":
			if arr, ok := v.([]any); ok {
				cp := make([]any, 0, len(arr))
				for _, item := range arr {
					if im, ok := item.(map[string]any); ok {
						cp = append(cp, compactSchemaNode(im))
					} else {
						cp = append(cp, item)
					}
				}
				out[k] = cp
			}
		}
	}
	return out
}

// newToolSearchTool discovers on-demand tools by keyword and reveals them
// immediately. It keeps large optional tool families (LSP, browser, desktop
// control, media) out of the per-request schema until they are needed. In
// proxy mode it also registers invoke_tool and returns compact JSON schemas
// instead of revealing tools into the top-level list.
func newToolSearchTool(reg *synth.ToolRegistry, guard *Guard) *simpleTool {
	var cfg *config.Config
	if guard != nil {
		cfg = guard.Cfg
	}
	proxy := toolSearchModeFor(cfg) == config.ToolSearchModeProxy
	desc := "Search hidden optional tools by keyword (English, camelCase, snake_case or Chinese; e.g. lsp, browser, computer, media, memory, web) and enable matches immediately for the rest of this turn. Returns compact required parameter signatures. Only needed in deferred-tools mode."
	if proxy {
		desc = "Search hidden optional tools by keyword (English, camelCase, snake_case or Chinese; e.g. lsp, browser, computer, media, memory, web) and get compact JSON Schemas for this turn. Proxy mode keeps top-level tools static: call invoke_tool with a matched tool name and arguments. Only needed in deferred-tools mode."
		registerInvokeTool(reg, guard)
	}
	return &simpleTool{
		name:     "tool_search",
		desc:     desc,
		readOnly: true,
		params: json.RawMessage(`{
			"type":"object",
			"properties":{
				"query":{"type":"string","description":"工具名或能力关键词，支持中英文、驼峰/下划线拆词与多词乱序，例如 lsp、browser、screenshot、截屏、跳转定义、定时任务"},
				"limit":{"type":"integer","description":"最多返回数量，默认 12"}
			},
			"required":["query"]
		}`),
		fn: func(_ context.Context, args map[string]any) (*synth.ToolResult, error) {
			query, _ := strArg(args, "query")
			query = strings.TrimSpace(query)
			if query == "" {
				return synth.NewToolErrorResult("缺少 query 参数"), nil
			}
			limit := intArg(args, "limit", 12)
			if limit < 1 {
				limit = 1
			} else if limit > 20 {
				limit = 20
			}
			hits := rankToolSearch(toolSearchRegistryEntries(reg), query, limit)
			if len(hits) == 0 {
				return synth.NewToolResult("未找到匹配的可选工具：" + query), nil
			}
			modeCfg := cfg
			if guard != nil {
				modeCfg = guard.Cfg
			}
			mode := toolSearchModeFor(modeCfg)
			var sb strings.Builder
			if mode == config.ToolSearchModeProxy {
				sb.WriteString("已匹配以下可选工具（proxy 模式：顶层 tools 保持静态，本回合请通过 invoke_tool 调用）：\n")
				for _, h := range hits {
					fmt.Fprintf(&sb, "- %s：%s\n", h.name, h.desc)
					fmt.Fprintf(&sb, "  schema: %s\n", compactToolSchemaJSON(h.params))
				}
			} else {
				sb.WriteString("已启用以下可选工具（本回合后续请求即可直接调用）：\n")
				for _, h := range hits {
					if guard != nil {
						guard.RevealTool(h.name)
					}
					sig := compactToolSignature(h.params)
					if sig == "" {
						fmt.Fprintf(&sb, "- %s()：%s\n", h.name, h.desc)
					} else {
						fmt.Fprintf(&sb, "- %s(%s)：%s\n", h.name, sig, h.desc)
					}
				}
			}
			return synth.NewToolResult(strings.TrimRight(sb.String(), "\n")), nil
		},
	}
}
