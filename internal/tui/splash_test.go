package tui

import (
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
)

func TestHeroBannerNarrowAndNoColor(t *testing.T) {
	meta := HeaderMeta{
		Version:        "0.3.1",
		Provider:       "anthropic",
		Model:          "claude-sonnet-4-20250514",
		ContextLength:  200000,
		ThinkingEffort: config.ThinkingMedium,
		Branch:         "main",
		Snapshots:      2,
		Cwd:            "/workspace/project",
		HasAPIKey:      true,
	}

	// Narrow terminal (< 72 cols) must degrade to compact 2-line header.
	narrow := renderHeroBanner(meta, 56, introMaxFrames, false)
	if len(narrow) != 2 {
		t.Fatalf("expected 2 compact lines for narrow terminal, got %d", len(narrow))
	}
	for _, line := range narrow {
		if w := DisplayWidth(StripANSI(line)); w > 56 {
			t.Fatalf("narrow banner line exceeded width 56 (got %d): %s", w, StripANSI(line))
		}
	}

	// NO_COLOR must suppress all ANSI escape sequences.
	t.Setenv("NO_COLOR", "1")
	plain := renderHeroBanner(meta, 100, introMaxFrames, false)
	if len(plain) != len(forgeLogoGrid) {
		t.Fatalf("expected %d rows in wide banner, got %d", len(forgeLogoGrid), len(plain))
	}
	joined := strings.Join(plain, "\n")
	if strings.Contains(joined, "\x1b[") {
		t.Fatalf("expected zero ANSI escape codes under NO_COLOR, got:\n%s", joined)
	}
	if !strings.Contains(joined, "Audit:ON") {
		t.Fatalf("expected status badge on settled wide banner, got:\n%s", joined)
	}
}
