package tui

import (
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
)

func TestModelPickerIsLocalizedAndKeyboardFirst(t *testing.T) {
	prev := i18n.Current()
	defer i18n.SetLang(prev)
	i18n.SetLang(i18n.EN)

	cfg := config.Load(config.Overrides{Provider: "demo", Model: "demo-model", Cwd: t.TempDir(), DataDir: t.TempDir()})
	p := buildModelPicker(cfg)
	if p.Kind != "model" {
		t.Fatalf("kind = %q", p.Kind)
	}
	if hasHanText(p.Title) || hasHanText(p.Hint) {
		t.Fatalf("picker chrome not localized: %q / %q", p.Title, p.Hint)
	}

	// Typing filters, backspace widens again, and the index stays in range.
	p.Filter = "zzz-no-such-model"
	filterModelPicker(p)
	if len(p.Items) != 0 || p.Idx != 0 {
		t.Fatalf("filter should empty the list, got %d items idx=%d", len(p.Items), p.Idx)
	}
	p.Filter = ""
	filterModelPicker(p)
	if len(p.Items) == 0 {
		t.Fatal("clearing the filter should restore the list")
	}

	frame := strings.Join(renderPickerModal(p, 100), "\n")
	if !strings.Contains(frame, "Enter switch") {
		t.Fatalf("picker footer not localized:\n%s", frame)
	}
	if hasHanText(frame) {
		t.Fatalf("picker frame still contains Chinese:\n%s", frame)
	}
}

func hasHanText(s string) bool {
	for _, r := range s {
		if r >= 0x4e00 && r <= 0x9fff {
			return true
		}
	}
	return false
}
