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
	wantRows := len(forgeLogoHiRes) / 2
	if len(plain) != wantRows {
		t.Fatalf("expected %d rows in wide banner, got %d", wantRows, len(plain))
	}
	joined := strings.Join(plain, "\n")
	if strings.Contains(joined, "\x1b[") {
		t.Fatalf("expected zero ANSI escape codes under NO_COLOR, got:\n%s", joined)
	}
	if !strings.Contains(joined, "Audit:ON") {
		t.Fatalf("expected status badge on settled wide banner, got:\n%s", joined)
	}
}

func TestHeroBannerWindowsTerminalOverridesDumbTerm(t *testing.T) {
	meta := HeaderMeta{
		Version:        "1.1.0-rc1",
		Provider:       "openai",
		Model:          "test-model",
		ContextLength:  128000,
		ThinkingEffort: config.ThinkingMedium,
		Branch:         "main",
		Snapshots:      1,
		Cwd:            "/workspace/project",
		HasAPIKey:      true,
	}

	t.Setenv("NO_COLOR", "")
	t.Setenv("COLORTERM", "")
	t.Setenv("TERM", "dumb")
	t.Setenv("WT_SESSION", "test-wt-session")

	wt := strings.Join(renderHeroBanner(meta, 100, introMaxFrames, false), "\n")
	if !strings.Contains(wt, "\x1b[38;2;") || !strings.ContainsAny(wt, "▀▄█") {
		t.Fatalf("expected TrueColor half-block logo under WT_SESSION even with TERM=dumb, got:\n%s", wt)
	}
	if strings.Contains(wt, "##") {
		t.Fatalf("did not expect ASCII ## fallback under WT_SESSION, got:\n%s", wt)
	}

	t.Setenv("NO_COLOR", "1")
	noColor := strings.Join(renderHeroBanner(meta, 100, introMaxFrames, false), "\n")
	if strings.Contains(noColor, "\x1b[") || !strings.Contains(noColor, "#") || !strings.Contains(noColor, "*") {
		t.Fatalf("expected NO_COLOR to override WT_SESSION, got:\n%s", noColor)
	}
}

func TestHeroBannerAnimationStages(t *testing.T) {
	meta := HeaderMeta{
		Version:        "1.1.0-rc1",
		Provider:       "openai",
		Model:          "test-model",
		ContextLength:  128000,
		ThinkingEffort: config.ThinkingMedium,
		Branch:         "main",
		Snapshots:      1,
		Cwd:            "/workspace/project",
		HasAPIKey:      true,
	}
	t.Setenv("NO_COLOR", "")
	t.Setenv("WT_SESSION", "test-wt-session")

	early := renderHeroBanner(meta, 100, 1, true)
	mid := renderHeroBanner(meta, 100, 12, true)
	spark := renderHeroBanner(meta, 100, 20, true)
	settled := renderHeroBanner(meta, 100, introMaxFrames, false)

	wantRows := len(forgeLogoHiRes) / 2
	for name, rows := range map[string][]string{"early": early, "mid": mid, "spark": spark, "settled": settled} {
		if len(rows) != wantRows {
			t.Fatalf("%s frame expected %d rows, got %d", name, wantRows, len(rows))
		}
	}
	jEarly := strings.Join(early, "\n")
	jMid := strings.Join(mid, "\n")
	jSpark := strings.Join(spark, "\n")
	jSettled := strings.Join(settled, "\n")
	if jEarly == jMid || jMid == jSpark || jSpark == jSettled {
		t.Fatal("expected distinct animation frames across reveal, shimmer, spark pulse, and settled states")
	}
	if !strings.Contains(jSettled, "Audit:ON") {
		t.Fatal("expected settled frame to include Audit:ON badge")
	}
}
