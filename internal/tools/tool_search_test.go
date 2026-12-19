package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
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
}
