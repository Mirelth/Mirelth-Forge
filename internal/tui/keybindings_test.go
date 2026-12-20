package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestKeyBindingsLoadOverrideUnbindAndSample(t *testing.T) {
	dir := t.TempDir()

	// Defaults when file does not exist
	kb, err := LoadKeyBindings(dir)
	if err != nil {
		t.Fatalf("LoadKeyBindings default: %v", err)
	}
	if kb.ActionFor(KeyAltA) != "colony.hub" || kb.ActionFor(KeyAltP) != "model.cycle" || kb.ActionFor(KeyShiftTab) != "mode.cycle" {
		t.Fatalf("unexpected default bindings: alt+a=%q alt+p=%q shift+tab=%q", kb.ActionFor(KeyAltA), kb.ActionFor(KeyAltP), kb.ActionFor(KeyShiftTab))
	}
	if kb.ActionFor(KeyAltT) != "todo.panel" || kb.ActionFor(KeyAltE) != "trace.toggle" || kb.ActionFor(KeyCtrlY) != "reply.copy" {
		t.Fatalf("unexpected new default bindings: alt+t=%q alt+e=%q ctrl+y=%q", kb.ActionFor(KeyAltT), kb.ActionFor(KeyAltE), kb.ActionFor(KeyCtrlY))
	}

	// Write sample template and reload cleanly
	samplePath, err := WriteSampleKeyBindings(dir)
	if err != nil {
		t.Fatalf("WriteSampleKeyBindings: %v", err)
	}
	if filepath.Base(samplePath) != "keybindings.json" {
		t.Fatalf("unexpected sample path: %s", samplePath)
	}
	if _, err := LoadKeyBindings(dir); err != nil {
		t.Fatalf("LoadKeyBindings sample: %v", err)
	}

	// Override colony.hub to ctrl+o (stealing it from tool_output.toggle) and unbind editor.open
	raw := `{"colony.hub": "ctrl+o", "editor.open": ""}`
	if err := os.WriteFile(samplePath, []byte(raw), 0o600); err != nil {
		t.Fatalf("write override: %v", err)
	}
	kb, err = LoadKeyBindings(dir)
	if err != nil {
		t.Fatalf("LoadKeyBindings override: %v", err)
	}
	if kb.ActionFor(KeyCtrlO) != "colony.hub" {
		t.Fatalf("expected ctrl+o -> colony.hub, got %q", kb.ActionFor(KeyCtrlO))
	}
	if kb.ActionFor(KeyAltA) != "" {
		t.Fatalf("expected old alt+a unbound after override, got %q", kb.ActionFor(KeyAltA))
	}
	if kb.ActionFor(KeyCtrlX) != "" {
		t.Fatalf("expected ctrl+x unbound, got %q", kb.ActionFor(KeyCtrlX))
	}
	if formatted := FormatKeyBindings(kb); !strings.Contains(formatted, "colony.hub") || !strings.Contains(formatted, "keybindings.json") {
		t.Fatalf("unexpected formatted keybindings:\n%s", formatted)
	}
}
