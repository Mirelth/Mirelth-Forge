package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func TestToolSearchAnnouncesSameTurnAvailability(t *testing.T) {
	root := t.TempDir()
	cfg := config.Load(config.Overrides{
		Provider: "demo", Cwd: root, DataDir: root, Mode: config.ModeBuild, Yes: true,
	})
	guard := &Guard{Cfg: &cfg, Policy: security.NewPolicy(cfg.Approval), Locks: synth.NewFileLockManager()}
	reg, err := RegisterAll(&cfg, guard, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	search, ok := reg.Get("tool_search")
	if !ok {
		t.Fatal("tool_search not registered")
	}
	if strings.Contains(search.Description(), "next turn") || strings.Contains(search.Description(), "下一回合") {
		t.Fatalf("tool_search description still promises next-turn availability: %q", search.Description())
	}
	if !strings.Contains(search.Description(), "this turn") {
		t.Fatalf("tool_search description should promise same-turn availability: %q", search.Description())
	}

	raw, _ := json.Marshal(map[string]any{"query": "lsp"})
	res, err := search.Execute(context.Background(), raw)
	if err != nil || res == nil || res.IsError {
		t.Fatalf("tool_search failed: %v %+v", err, res)
	}
	if strings.Contains(res.Content, "下一回合") {
		t.Fatalf("tool_search result still announces next-turn availability: %s", res.Content)
	}
	if !strings.Contains(res.Content, "本回合") {
		t.Fatalf("tool_search result should announce same-turn availability: %s", res.Content)
	}
	if !strings.Contains(res.Content, "lsp_symbols") {
		t.Fatalf("unexpected search result: %s", res.Content)
	}
	if !strings.Contains(res.Content, "lsp_symbols(path:string)") {
		t.Fatalf("tool_search should include compact required signature, got: %s", res.Content)
	}
	if _, ok := reg.Get("invoke_tool"); ok {
		t.Fatal("invoke_tool must not be registered in native mode")
	}
}

func TestToolSearchTokenizeCamelSnakeAndCJK(t *testing.T) {
	cases := []struct {
		in   string
		want []string
	}{
		{"browserScreenshot", []string{"browser", "screenshot"}},
		{"HTTPServer", []string{"http", "server"}},
		{"lsp_definition", []string{"lsp", "definition"}},
		{"mcp__github__list_issues", []string{"mcp", "github", "list", "issues"}},
		{"截屏", []string{"截屏"}},
		{"跳转定义", []string{"跳转", "转定", "定义"}},
		{"定时任务", []string{"定时", "时任", "任务"}},
		{"search web docs", []string{"search", "web", "docs"}},
	}
	for _, tc := range cases {
		got := toolSearchTokenize(tc.in)
		if strings.Join(got, "|") != strings.Join(tc.want, "|") {
			t.Fatalf("tokenize(%q) = %v, want %v", tc.in, got, tc.want)
		}
	}
}

func testSearchRegistry(t *testing.T) *synth.ToolRegistry {
	t.Helper()
	reg := synth.NewToolRegistry()
	add := func(name, desc, params string) {
		tool := &simpleTool{
			name:     name,
			desc:     desc,
			readOnly: true,
			params:   json.RawMessage(params),
			fn: func(context.Context, map[string]any) (*synth.ToolResult, error) {
				return synth.NewToolResult("ok"), nil
			},
		}
		if err := reg.Register(tool); err != nil {
			t.Fatal(err)
		}
	}
	add("computer_screenshot", "Capture the primary display as PNG and return pixel dimensions, scale, and path.", `{"type":"object","properties":{"path":{"type":"string"}}}`)
	add("computer_act", "Execute a sequence of desktop steps (click/move/drag/type/key/scroll/focus/wait/diff/screenshot/ui_tree) in one call.", `{"type":"object","properties":{"steps":{"type":"array"}},"required":["steps"]}`)
	add("computer_click", "Click at screenshot pixel coordinates (x, y) with button.", `{"type":"object","properties":{"x":{"type":"integer"},"y":{"type":"integer"}},"required":["x","y"]}`)
	add("lsp_definition", "Jump to symbol definition via persistent LSP (1-based line, character).", `{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`)
	add("lsp_references", "Find workspace references to a symbol via persistent LSP.", `{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`)
	add("lsp_hover", "Get type signature and documentation for a symbol via persistent LSP.", `{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`)
	add("lsp_symbols", "List symbol outline (functions, types, methods, constants) in a file via persistent LSP.", `{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`)
	add("cron_create", "Schedule a cron prompt using a 5-field local expression.", `{"type":"object","properties":{"schedule":{"type":"string"}},"required":["schedule"]}`)
	add("cron_list", "List scheduled cron tasks for this session.", `{"type":"object","properties":{}}`)
	add("cron_delete", "Delete a scheduled cron task by ID.", `{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}`)
	add("web_search", "Search web documentation and technical references via DuckDuckGo/SearXNG.", `{"type":"object","properties":{"query":{"type":"string"}},"required":["query"]}`)
	add("web_fetch", "Fetch an http/https URL as plain text.", `{"type":"object","properties":{"url":{"type":"string"}},"required":["url"]}`)
	add("browser_open", "Open a public http/https URL in the headless browser and return its title and visible text.", `{"type":"object","properties":{"url":{"type":"string"}},"required":["url"]}`)
	add("browser_screenshot", "Capture the current browser viewport to the Forge data dir.", `{"type":"object","properties":{}}`)
	add("memory_read", "Read durable cross-session memory (global and current project).", `{"type":"object","properties":{}}`)
	add("memory_save", "Save a durable project convention or user preference to memory.", `{"type":"object","properties":{"content":{"type":"string"}},"required":["content"]}`)
	add("memory_search", "Search durable cross-session memory via SQLite FTS5.", `{"type":"object","properties":{"query":{"type":"string"}},"required":["query"]}`)
	add("run_code", "Run a script to batch aggregate and filter data.", `{"type":"object","properties":{"code":{"type":"string"}},"required":["code"]}`)
	add("progress_note", "Read or update the workspace progress ledger checkpoint.", `{"type":"object","properties":{"action":{"type":"string"}},"required":["action"]}`)
	add("mcp__github__list_issues", "List repository issues for a GitHub repository.", `{"type":"object","properties":{"repo":{"type":"string"}},"required":["repo"]}`)
	add("mcp__github__create_issue", "Create a new issue in a GitHub repository.", `{"type":"object","properties":{"repo":{"type":"string"},"title":{"type":"string"}},"required":["repo","title"]}`)
	add("mcp__slack__post_message", "Post a message to a Slack channel.", `{"type":"object","properties":{"channel":{"type":"string"},"text":{"type":"string"}},"required":["channel","text"]}`)
	return reg
}

func topSearchNames(t *testing.T, reg *synth.ToolRegistry, query string, limit int) []string {
	t.Helper()
	hits := rankToolSearch(toolSearchRegistryEntries(reg), query, limit)
	names := make([]string, len(hits))
	for i, h := range hits {
		names[i] = h.name
	}
	return names
}

func TestToolSearchRankingChineseEnglishAndMCP(t *testing.T) {
	reg := testSearchRegistry(t)

	cases := []struct {
		query  string
		top1   string
		inTop3 []string
	}{
		{"截屏", "computer_screenshot", []string{"computer_screenshot"}},
		{"跳转定义", "lsp_definition", []string{"lsp_definition"}},
		{"定时任务", "cron_create", []string{"cron_create", "cron_list", "cron_delete"}},
		{"search web docs", "web_search", []string{"web_search", "web_fetch"}},
		{"github issues", "mcp__github__list_issues", []string{"mcp__github__list_issues"}},
		{"slack", "mcp__slack__post_message", []string{"mcp__slack__post_message"}},
		{"progress ledger", "progress_note", []string{"progress_note"}},
		{"batch script", "run_code", []string{"run_code"}},
		{"browser screenshot", "browser_screenshot", []string{"browser_screenshot", "browser_open", "computer_screenshot"}},
	}
	for _, tc := range cases {
		names := topSearchNames(t, reg, tc.query, 3)
		if len(names) == 0 {
			t.Fatalf("query %q returned no hits", tc.query)
		}
		if names[0] != tc.top1 {
			t.Fatalf("query %q top1 = %q, want %q (top3=%v)", tc.query, names[0], tc.top1, names)
		}
		for _, want := range tc.inTop3 {
			found := false
			for _, name := range names {
				if name == want {
					found = true
					break
				}
			}
			if !found {
				t.Fatalf("query %q top3 = %v, missing %q", tc.query, names, want)
			}
		}
	}

	// Exact tool name outranks any partial match with the +10 bonus.
	hits := rankToolSearch(toolSearchRegistryEntries(reg), "lsp_symbols", 3)
	if len(hits) == 0 || hits[0].name != "lsp_symbols" || hits[0].score <= toolSearchScoreExactName {
		t.Fatalf("exact name scoring mismatch: %+v", hits)
	}
	if len(hits) > 1 && hits[0].score <= hits[1].score {
		t.Fatalf("exact name must outrank partial matches: %+v", hits)
	}
	if compactToolSignature(json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"},"line":{"type":"integer"}},"required":["path","line"]}`)) != "path:string, line:integer" {
		t.Fatalf("compact signature rendering mismatch")
	}

	// Weight check: exact name (+10) > name token (+5) > prefix (+3) > alias (+4) > description (+2).
	entries := []toolSearchEntry{
		newToolSearchEntry("lsp_definition", "Jump to symbol definition via persistent LSP.", nil),
		newToolSearchEntry("lsp_other", "unrelated", nil),
		newToolSearchEntry("diagnostics", "Check compiler/type diagnostics using persistent LSP.", nil),
	}
	ranked := rankToolSearch(entries, "lsp_definition", 3)
	if len(ranked) != 3 || ranked[0].name != "lsp_definition" || ranked[1].name != "lsp_other" || ranked[2].name != "diagnostics" {
		t.Fatalf("weighted order mismatch: %+v", ranked)
	}
	if ranked[0].score <= ranked[1].score || ranked[1].score <= ranked[2].score {
		t.Fatalf("expected strictly descending scores, got %+v", ranked)
	}
}

func TestToolSearchProxyStaticToolsAndCompactSchema(t *testing.T) {
	root := t.TempDir()
	cfg := config.Load(config.Overrides{
		Provider: "demo", Cwd: root, DataDir: root, Mode: config.ModeBuild, Yes: true,
		ToolSearchMode: config.ToolSearchModeProxy,
	})
	guard := &Guard{
		Cfg:    &cfg,
		Policy: security.NewPolicy(cfg.Approval),
		Locks:  synth.NewFileLockManager(),
		Tasks:  NewTaskManager(),
		Todos:  NewTodoStore(),
		Audit:  security.NewAuditLogger(root),
	}
	reg, err := RegisterAll(&cfg, guard, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reg.Get("invoke_tool"); !ok {
		t.Fatal("proxy mode must register invoke_tool")
	}
	githubExecuted := 0
	mcpList := &simpleTool{
		name:     "mcp__github__list_issues",
		desc:     "List repository issues for a GitHub repository.",
		readOnly: true,
		params:   json.RawMessage(`{"type":"object","properties":{"repo":{"type":"string","description":"repo owner/name"}},"required":["repo"]}`),
		fn: func(context.Context, map[string]any) (*synth.ToolResult, error) {
			githubExecuted++
			return synth.NewToolResult("issues: []"), nil
		},
	}
	if err := reg.Register(&guardedTool{inner: mcpList, readOnly: true, guard: guard}); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(&guardedTool{
		inner:    &simpleTool{name: "browser_screenshot", desc: "Capture browser viewport", readOnly: true, params: json.RawMessage(`{"type":"object","properties":{}}`)},
		readOnly: true,
		guard:    guard,
	}); err != nil {
		t.Fatal(err)
	}

	hashTools := func() (string, []string) {
		names := EffectiveToolNames(&cfg, reg)
		allowed := map[string]bool{}
		for _, n := range names {
			allowed[n] = true
		}
		defs := make([]map[string]any, 0, len(names))
		for _, def := range reg.Definitions() {
			fn, _ := def["function"].(map[string]any)
			name, _ := fn["name"].(string)
			if allowed[name] {
				defs = append(defs, def)
			}
		}
		typed := config.ToolDefinitionsFromRegistry(SortToolDefinitionMaps(defs))
		raw, err := json.Marshal(typed)
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(raw)
		return hex.EncodeToString(sum[:]), names
	}

	beforeHash, beforeNames := hashTools()
	for _, name := range []string{"mcp__github__list_issues", "browser_screenshot", "lsp_symbols"} {
		for _, exposed := range beforeNames {
			if exposed == name {
				t.Fatalf("proxy mode exposed optional tool %s before discovery: %v", name, beforeNames)
			}
		}
	}
	foundInvoke := false
	for _, name := range beforeNames {
		if name == "invoke_tool" {
			foundInvoke = true
		}
		if !CoreToolName(name) {
			t.Fatalf("proxy mode exposed non-core tool before discovery: %v", beforeNames)
		}
	}
	if !foundInvoke {
		t.Fatalf("proxy mode top-level tools missing invoke_tool: %v", beforeNames)
	}

	search, _ := reg.Get("tool_search")
	raw, _ := json.Marshal(map[string]any{"query": "github issues"})
	res, err := search.Execute(context.Background(), raw)
	if err != nil || res == nil || res.IsError {
		t.Fatalf("proxy tool_search failed: %v %+v", err, res)
	}
	if !strings.Contains(res.Content, "mcp__github__list_issues") {
		t.Fatalf("proxy search missed MCP tool: %s", res.Content)
	}
	if !strings.Contains(res.Content, `"required":["repo"]`) {
		t.Fatalf("proxy search missing compact JSON schema: %s", res.Content)
	}
	if strings.Contains(res.Content, "repo owner/name") {
		t.Fatalf("proxy schema should strip prose descriptions: %s", res.Content)
	}
	if revealed := guard.RevealedTools(); len(revealed) != 0 {
		t.Fatalf("proxy tool_search must not reveal tools, got %v", revealed)
	}

	invoke, _ := reg.Get("invoke_tool")
	invokeRaw, _ := json.Marshal(map[string]any{
		"name":      "mcp__github__list_issues",
		"arguments": map[string]any{"repo": "mirelth/forge"},
	})
	invokeRes, err := invoke.Execute(context.Background(), invokeRaw)
	if err != nil || invokeRes == nil || invokeRes.IsError {
		t.Fatalf("invoke_tool failed: %v %+v", err, invokeRes)
	}
	if githubExecuted != 1 {
		t.Fatalf("target MCP tool executed %d times, want 1", githubExecuted)
	}

	afterHash, afterNames := hashTools()
	if beforeHash != afterHash {
		t.Fatalf("proxy top-level tools bytes changed: %s != %s", beforeHash, afterHash)
	}
	if strings.Join(beforeNames, ",") != strings.Join(afterNames, ",") {
		t.Fatalf("proxy top-level tool names changed: %v -> %v", beforeNames, afterNames)
	}
	if revealed := guard.RevealedTools(); len(revealed) != 0 {
		t.Fatalf("invoke_tool must not reveal tools in proxy mode, got %v", revealed)
	}
}

func TestCompactToolSchemaPreservesMCPRefsAndConstraints(t *testing.T) {
	raw := json.RawMessage(`{
		"type":"object",
		"description":"top-level prose should be stripped",
		"$defs":{
			"Filter":{
				"type":"object",
				"description":"def prose should be stripped",
				"properties":{
					"field":{"type":"string","description":"field prose"},
					"value":{"type":"string","format":"uri"}
				},
				"required":["field"],
				"additionalProperties":{
					"type":"object",
					"description":"nested prose should be stripped",
					"properties":{
						"nested":{"type":"string","pattern":"^[a-z]+$"}
					}
				}
			}
		},
		"definitions":{
			"Legacy":{"type":"string","const":"legacy","default":"legacy"}
		},
		"properties":{
			"repo":{"type":"string","description":"repo owner/name"},
			"filter":{"$ref":"#/$defs/Filter","description":"filter ref prose"},
			"options":{
				"type":"object",
				"nullable":true,
				"additionalProperties":{"type":"string","default":"auto"}
			}
		},
		"required":["repo"]
	}`)
	out := compactToolSchemaJSON(raw)
	for _, want := range []string{
		`"$ref":"#/$defs/Filter"`,
		`"$defs"`,
		`"definitions"`,
		`"Legacy"`,
		`"format":"uri"`,
		`"pattern":"^[a-z]+$"`,
		`"default":"auto"`,
		`"default":"legacy"`,
		`"const":"legacy"`,
		`"nullable":true`,
		`"nested"`,
		`"required":["repo"]`,
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("compacted schema lost %s: %s", want, out)
		}
	}
	for _, unwanted := range []string{
		"prose should be stripped", "repo owner/name", "filter ref prose", "field prose",
	} {
		if strings.Contains(out, unwanted) {
			t.Fatalf("compacted schema retained prose %q: %s", unwanted, out)
		}
	}
	var decoded map[string]any
	if err := json.Unmarshal([]byte(out), &decoded); err != nil {
		t.Fatalf("compacted schema is not valid JSON: %v", err)
	}
}
