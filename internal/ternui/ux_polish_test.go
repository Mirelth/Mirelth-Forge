package ternui

import (
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/runtime"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
)

func TestUXPolishTernSlashClearVsNewAndUnknown(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: dir, DataDir: dir})
	eng, err := runtime.NewEngine(t.Context(), cfg, runtime.EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	eng.Tree = session.NewTree(dir)
	origID := eng.Tree.ID
	eng.Tree.Append("user", "keep me", "", 0)

	app := &chatApp{
		ctx: t.Context(),
		eng: eng,
		messages: []chatMessage{{key: "m1", user: true, text: "keep me"}},
	}
	// /clear clears view while keeping session tree intact.
	app.handleSlash("/clear")
	if len(app.messages) != 0 {
		t.Fatalf("expected /clear to clear messages")
	}
	if app.eng.Tree.ID != origID {
		t.Fatalf("expected /clear to preserve tree ID %s, got %s", origID, app.eng.Tree.ID)
	}
	// /new starts a fresh empty session tree.
	app.handleSlash("/new")
	if app.eng.Tree.ID == origID {
		t.Fatalf("expected /new to create a new session tree")
	}
	// Unknown slash command must NOT be sent to the LLM.
	app.handleSlash("/definitely-unknown-cmd")
	if len(app.messages) != 0 {
		t.Fatalf("expected unknown slash command not to submit prompt")
	}
	if !strings.Contains(app.notice, "未知命令") {
		t.Fatalf("expected unknown command warning notice, got %q", app.notice)
	}
}
