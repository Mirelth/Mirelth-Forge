package tui

import (
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
)

func statusTestMeta() HeaderMeta {
	return HeaderMeta{
		Version:        "0.7.0",
		Provider:       "openai",
		BaseURL:        "https://api.openai.com/v1",
		HasAPIKey:      true,
		Model:          "gpt-4o",
		ContextLength:  128000,
		ThinkingEffort: config.ThinkingHigh,
		Mode:           config.ModeBuild,
		Branch:         "main",
		Snapshots:      1,
		Cwd:            "/repo",
	}
}

func TestStatusBarShowsEffectiveSandboxLevel(t *testing.T) {
	m := NewModel(200, 40)
	m.AppendEntry(RoleUser, "", "hello")
	meta := statusTestMeta()

	frame, _, _ := Render(m, meta)
	plain := StripANSI(frame)
	label := "sb:" + security.SandboxStatusLabel()
	if !strings.Contains(plain, label) {
		t.Fatalf("status bar must show the effective sandbox level %q:\n%s", label, plain)
	}
	if security.DetectSandbox() == security.SandboxJobObject {
		if strings.Contains(plain, "sb:seatbelt") || strings.Contains(plain, "sb:bwrap") {
			t.Fatalf("degraded host must not be presented as sandboxed:\n%s", plain)
		}
	}

	m.CompactStatus = true
	compactFrame, _, _ := Render(m, meta)
	if !strings.Contains(StripANSI(compactFrame), label) {
		t.Fatalf("compact status bar must keep the sandbox level %q", label)
	}
}

func TestStatusBarKeepsSandboxBadgeWhenNarrow(t *testing.T) {
	m := NewModel(80, 24)
	meta := statusTestMeta()
	plain := StripANSI(func() string { f, _, _ := Render(m, meta); return f }())
	label := "sb:" + security.SandboxStatusLabel()
	if !strings.Contains(plain, label) {
		t.Fatalf("narrow status bar must keep the sandbox badge %q:\n%s", label, plain)
	}
}
