package tools

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/browser"
	"github.com/Mirelth/Mirelth-Forge/internal/computeruse"
	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/team"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func profileTestGuard(cfg *config.Config, root string) *Guard {
	return &Guard{
		Cfg:              cfg,
		Policy:           security.NewPolicy(cfg.Approval),
		Locks:            synth.NewFileLockManager(),
		Tasks:            NewTaskManager(),
		Outputs:          NewOutputStore(root),
		Todos:            NewTodoStore(),
		TeamBoard:        &team.Board{},
		SubagentDispatch: func(context.Context, []team.SubagentTask) ([]team.SubagentResult, error) { return nil, nil },
		AnalyzeImage:     func(context.Context, string, string) (string, error) { return "", nil },
		Browser:          &browser.Session{},
		Computer:         computeruse.NewWithBackend(root, &fakeComputerBackend{width: 1920, height: 1080, scale: 1}),
	}
}

func registerProfileTools(t *testing.T, profile string, printMode bool) (*config.Config, *synth.ToolRegistry) {
	t.Helper()
	root := t.TempDir()
	cfg := config.Load(config.Overrides{
		Provider: "demo", Cwd: root, DataDir: root, Mode: config.ModeBuild, Yes: true,
		ToolProfile: profile, PrintMode: printMode,
	})
	guard := profileTestGuard(&cfg, root)
	reg, err := RegisterAll(&cfg, guard, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	return &cfg, reg
}

func registryNames(reg *synth.ToolRegistry) map[string]bool {
	out := map[string]bool{}
	for _, name := range reg.List() {
		out[name] = true
	}
	return out
}

func TestToolProfileFiltering(t *testing.T) {
	prev := lspBackendAvailable
	t.Cleanup(func() { lspBackendAvailable = prev })
	lspBackendAvailable = func(string) bool { return false }

	_, fullReg := registerProfileTools(t, config.ToolProfileFull, false)
	full := registryNames(fullReg)
	for _, name := range []string{
		"read_file", "write_file", "edit_file", "bash", "cron_create", "team_board",
		"mcp_add_server", "ask_user", "browser_open", "computer_screenshot", "lsp_symbols",
		"tool_search", "web_fetch", "memory_search", "task_output",
	} {
		if !full[name] {
			t.Fatalf("full profile missing %s", name)
		}
	}

	_, headlessReg := registerProfileTools(t, config.ToolProfileHeadless, false)
	headless := registryNames(headlessReg)
	for _, name := range []string{
		"read_file", "write_file", "edit_file", "apply_patch", "list_dir", "glob", "grep",
		"repo_map", "batch_read", "web_fetch", "web_search", "use_skill", "diagnostics", "bash",
		"tool_search", "todo_write", "task_output", "spawn_agent",
	} {
		if !headless[name] {
			t.Fatalf("headless profile missing coding tool %s", name)
		}
	}
	for name := range headless {
		if strings.HasPrefix(name, "cron_") || strings.HasPrefix(name, "browser_") ||
			strings.HasPrefix(name, "computer_") || strings.HasPrefix(name, "lsp_") ||
			name == "team_board" || name == "mcp_add_server" || name == "ask_user" {
			t.Fatalf("headless profile exposed hidden tool %s", name)
		}
	}

	headlessCfg, _ := registerProfileTools(t, config.ToolProfileHeadless, false)
	readOnly := ReadOnlyTools(headlessCfg, profileTestGuard(headlessCfg, headlessCfg.Cwd))
	for _, tool := range readOnly {
		if strings.HasPrefix(tool.Name(), "lsp_") {
			t.Fatalf("headless ReadOnlyTools exposed %s without an LSP backend", tool.Name())
		}
	}

	lspBackendAvailable = func(string) bool { return true }
	_, headlessLSPReg := registerProfileTools(t, config.ToolProfileHeadless, false)
	if !registryNames(headlessLSPReg)["lsp_symbols"] {
		t.Fatal("headless profile should expose lsp_* when a backend is available")
	}
	readOnlyWithLSP := ReadOnlyTools(headlessCfg, profileTestGuard(headlessCfg, headlessCfg.Cwd))
	foundLSP := false
	for _, tool := range readOnlyWithLSP {
		if strings.HasPrefix(tool.Name(), "lsp_") {
			foundLSP = true
		}
	}
	if !foundLSP {
		t.Fatal("headless ReadOnlyTools should expose lsp_* when an LSP backend is available")
	}

	_, desktopReg := registerProfileTools(t, config.ToolProfileDesktop, false)
	desktop := registryNames(desktopReg)
	for _, name := range []string{
		"read_file", "write_file", "edit_file", "bash", "browser_open",
		"computer_screenshot", "ask_user", "lsp_symbols", "tool_search",
	} {
		if !desktop[name] {
			t.Fatalf("desktop profile missing %s", name)
		}
	}
	for name := range desktop {
		if strings.HasPrefix(name, "cron_") || name == "team_board" || name == "mcp_add_server" {
			t.Fatalf("desktop profile exposed hidden tool %s", name)
		}
	}

	_, codingReg := registerProfileTools(t, config.ToolProfileCoding, false)
	coding := registryNames(codingReg)
	for name := range coding {
		if strings.HasPrefix(name, "cron_") || strings.HasPrefix(name, "browser_") ||
			strings.HasPrefix(name, "computer_") || name == "team_board" ||
			name == "mcp_add_server" || name == "ask_user" {
			t.Fatalf("coding profile exposed hidden tool %s", name)
		}
	}
	if !coding["read_file"] || !coding["bash"] {
		t.Fatal("coding profile missing core tools")
	}
}

func TestHeadlessExposesAtMost12ToolsAndShrinksSchema(t *testing.T) {
	cfg, reg := registerProfileTools(t, "", true)
	if cfg.ToolProfile != config.ToolProfileHeadless {
		t.Fatalf("print mode default profile = %q, want headless", cfg.ToolProfile)
	}
	if !cfg.DeferTools {
		t.Fatal("headless profile must enable deferred tool loading")
	}
	exposed := EffectiveToolNames(cfg, reg)
	if len(exposed) > 12 {
		t.Fatalf("headless exposes %d tools, want <= 12: %v", len(exposed), exposed)
	}
	if len(exposed) == 0 {
		t.Fatal("headless exposed no tools")
	}
	for _, name := range exposed {
		if !CoreToolName(name) {
			t.Fatalf("headless exposed non-core tool %s", name)
		}
	}
	exposedSet := map[string]bool{}
	for _, name := range exposed {
		exposedSet[name] = true
	}
	if !exposedSet["batch_read"] || !exposedSet["repo_map"] || !exposedSet["task_output"] {
		t.Fatalf("headless deferred surface must expose batch_read, repo_map and task_output, got %v", exposed)
	}

	_, fullReg := registerProfileTools(t, config.ToolProfileFull, false)
	fullDefs := fullReg.Definitions()
	headlessDefs := reg.Definitions()
	headlessExposedDefs := make([]map[string]any, 0, len(exposed))
	for _, def := range headlessDefs {
		fn, _ := def["function"].(map[string]any)
		name, _ := fn["name"].(string)
		if exposedSet[name] {
			headlessExposedDefs = append(headlessExposedDefs, def)
		}
	}
	if len(headlessExposedDefs) != len(exposed) {
		t.Fatalf("matched %d exposed defs, want %d", len(headlessExposedDefs), len(exposed))
	}

	headlessJSON, err := json.Marshal(SortToolDefinitionMaps(headlessExposedDefs))
	if err != nil {
		t.Fatal(err)
	}
	fullJSON, err := json.Marshal(SortToolDefinitionMaps(fullDefs))
	if err != nil {
		t.Fatal(err)
	}
	drop := 1 - float64(len(headlessJSON))/float64(len(fullJSON))
	t.Logf("schema bytes: full=%d headless=%d drop=%.1f%%", len(fullJSON), len(headlessJSON), drop*100)
	if drop < 0.45 {
		t.Fatalf("headless schema size only dropped %.1f%%, want >= 45%%", drop*100)
	}

	fullNames := registryNames(fullReg)
	for _, name := range exposed {
		if !fullNames[name] {
			t.Fatalf("headless core tool %s missing from full profile", name)
		}
	}
}

func TestDesktopAndFullProfilesZeroRegression(t *testing.T) {
	_, fullReg := registerProfileTools(t, config.ToolProfileFull, false)
	_, desktopReg := registerProfileTools(t, config.ToolProfileDesktop, false)
	full := registryNames(fullReg)
	desktop := registryNames(desktopReg)

	coreCoding := []string{
		"read_file", "write_file", "edit_file", "apply_patch", "list_dir", "glob",
		"grep", "repo_map", "web_fetch", "web_search", "use_skill", "diagnostics",
		"bash", "todo_write", "task_output", "kill_task", "read_tool_output",
		"spawn_agent", "tool_search", "goal", "analyze_image",
		"memory_read", "memory_save", "memory_search",
	}
	for _, name := range coreCoding {
		if !full[name] {
			t.Fatalf("full profile lost tool %s", name)
		}
	}
	for _, name := range append(append([]string{}, coreCoding...),
		"browser_open", "computer_screenshot", "ask_user", "lsp_symbols", "mcp_add_server",
		"cron_create", "team_board",
	) {
		if !full[name] {
			t.Fatalf("full profile lost tool %s", name)
		}
	}
	for _, name := range append(append([]string{}, coreCoding...),
		"browser_open", "computer_screenshot", "ask_user", "lsp_symbols",
	) {
		if !desktop[name] {
			t.Fatalf("desktop profile lost tool %s", name)
		}
	}
}

func TestSortToolDefinitionsDeterministic(t *testing.T) {
	_, reg := registerProfileTools(t, config.ToolProfileFull, false)
	defs := reg.Definitions()
	reversed := make([]map[string]any, len(defs))
	for i := range defs {
		reversed[i] = defs[len(defs)-1-i]
	}
	a, err := json.Marshal(SortToolDefinitionMaps(defs))
	if err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(SortToolDefinitionMaps(reversed))
	if err != nil {
		t.Fatal(err)
	}
	if string(a) != string(b) {
		t.Fatal("sorted tool schemas differ after input permutation")
	}

	converted := config.ToolDefinitionsFromRegistry(defs)
	reversedConverted := config.ToolDefinitionsFromRegistry(reversed)
	sa := SortToolDefinitions(converted)
	sb := SortToolDefinitions(reversedConverted)
	if len(sa) != len(sb) || len(sa) == 0 {
		t.Fatalf("unexpected definition count: %d vs %d", len(sa), len(sb))
	}
	for i := range sa {
		if sa[i].Function.Name != sb[i].Function.Name {
			t.Fatalf("sorted definitions differ at %d: %s vs %s", i, sa[i].Function.Name, sb[i].Function.Name)
		}
		if i > 0 && sa[i-1].Function.Name > sa[i].Function.Name {
			t.Fatalf("definitions not sorted at %d: %s > %s", i, sa[i-1].Function.Name, sa[i].Function.Name)
		}
	}
	if !reflect.DeepEqual(sa, sb) {
		t.Fatal("sorted ToolDefinitions differ after input permutation")
	}
}

func TestHeadlessToolSearchRevealsNonCoreButNotHiddenFamilies(t *testing.T) {
	cfg, reg := registerProfileTools(t, config.ToolProfileHeadless, false)
	guard := profileTestGuard(cfg, cfg.Cwd)
	search, ok := reg.Get("tool_search")
	if !ok {
		t.Fatal("tool_search not registered")
	}
	raw, _ := json.Marshal(map[string]any{"query": "web_fetch"})
	res, err := search.Execute(context.Background(), raw)
	if err != nil || res == nil || res.IsError {
		t.Fatalf("tool_search failed: %v %+v", err, res)
	}
	if !strings.Contains(res.Content, "web_fetch") {
		t.Fatalf("headless tool_search did not reveal web_fetch: %s", res.Content)
	}
	raw, _ = json.Marshal(map[string]any{"query": "cron"})
	res, err = search.Execute(context.Background(), raw)
	if err != nil || res == nil || res.IsError {
		t.Fatalf("tool_search failed: %v %+v", err, res)
	}
	if strings.Contains(res.Content, "cron_create") {
		t.Fatalf("headless tool_search revealed hidden cron tool: %s", res.Content)
	}
	_ = guard
}

func TestMinimalProfileExposesSixCoreToolsAndShrinksSchema(t *testing.T) {
	cfg, minReg := registerProfileTools(t, config.ToolProfileMinimal, false)
	if cfg.ToolProfile != config.ToolProfileMinimal {
		t.Fatalf("profile = %q, want minimal", cfg.ToolProfile)
	}
	exposed := EffectiveToolNames(cfg, minReg)
	want := []string{"bash", "edit_file", "glob", "grep", "read_file", "write_file"}
	if !reflect.DeepEqual(exposed, want) {
		t.Fatalf("minimal build tools = %v, want %v", exposed, want)
	}

	_, fullReg := registerProfileTools(t, config.ToolProfileFull, false)
	minJSON, err := json.Marshal(SortToolDefinitionMaps(minReg.Definitions()))
	if err != nil {
		t.Fatal(err)
	}
	fullJSON, err := json.Marshal(SortToolDefinitionMaps(fullReg.Definitions()))
	if err != nil {
		t.Fatal(err)
	}
	drop := 1 - float64(len(minJSON))/float64(len(fullJSON))
	t.Logf("schema bytes: full=%d minimal=%d drop=%.1f%%", len(fullJSON), len(minJSON), drop*100)
	if drop < 0.75 {
		t.Fatalf("minimal schema size only dropped %.1f%%, want >= 75%%", drop*100)
	}

	root := t.TempDir()
	planCfg := config.Load(config.Overrides{
		Provider: "demo", Cwd: root, DataDir: root, Mode: config.ModePlan, Yes: true,
		ToolProfile: config.ToolProfileMinimal,
	})
	planReg, err := RegisterAll(&planCfg, profileTestGuard(&planCfg, root), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !registryNames(planReg)[ExitPlanModeToolName] {
		t.Fatalf("minimal plan mode missing %s: %v", ExitPlanModeToolName, planReg.List())
	}
}
