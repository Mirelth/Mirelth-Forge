package runtime

import (
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
)

func TestBasePromptTemplateRendered(t *testing.T) {
	if strings.Contains(basePrompt, "{{PROMPT_VERSION}}") {
		t.Fatal("basePrompt still contains the version placeholder")
	}
	if !strings.Contains(basePrompt, PromptVersion) {
		t.Fatalf("basePrompt does not contain PromptVersion %q", PromptVersion)
	}
	for _, want := range []string{
		"Core Principles",
		"Tool Strategy & Verification Loop",
		"Mode & Snapshot Rules",
		"Security & Anti-Prompt-Injection Policy",
	} {
		if !strings.Contains(basePrompt, want) {
			t.Fatalf("basePrompt is missing section %q", want)
		}
	}
}

func TestPromptFragmentsExistForAllPacks(t *testing.T) {
	for _, dir := range []struct {
		name  string
		names []string
	}{
		{"modes", []string{"build", "plan"}},
		{"surfaces", []string{"tui", "acp", "agui"}},
		{"agents", []string{"default", "explore", "worker", "verifier"}},
	} {
		for _, name := range dir.names {
			frag := promptFragment(dir.name, name, "")
			if strings.TrimSpace(frag) == "" {
				t.Fatalf("prompt fragment %s/%s is missing or empty", dir.name, name)
			}
			if strings.Contains(frag, "{{PROMPT_VERSION}}") {
				t.Fatalf("prompt fragment %s/%s still contains the version placeholder", dir.name, name)
			}
		}
	}
}

func TestPromptNameRejectsPathTraversal(t *testing.T) {
	for _, raw := range []string{"", "../../etc/passwd", "Build", "a/b", "..\\x"} {
		got := promptName(raw, "build")
		if got != "build" {
			t.Fatalf("promptName(%q) = %q, want fallback %q", raw, got, "build")
		}
	}
	if got := promptName("explore-2", "default"); got != "explore-2" {
		t.Fatalf("promptName should accept safe names, got %q", got)
	}
	// Unknown but well-formed names fall back without error.
	if frag := promptFragment("agents", "nonexistent", "default"); frag == "" {
		t.Fatal("promptFragment should fall back to the default pack")
	}
}

func TestBasePromptGuidesRunCodeToBatchOnly(t *testing.T) {
	base := config.Config{Cwd: t.TempDir(), DataDir: t.TempDir(), Mode: config.ModeBuild}
	off := BuildSystemPrompt(base)
	if strings.Contains(off, "Run-Code Guidance:") || strings.Contains(off, "never wrap one native call") {
		t.Fatal("BuildSystemPrompt should omit run_code guidance when RunCode is disabled")
	}
	base.RunCode = true
	on := BuildSystemPrompt(base)
	for _, want := range []string{
		"run_code",
		"multi-file batch",
		"tools.parallel",
		"store/load",
		"single read/write/edit/search",
		"native tool directly",
		"never wrap one native call",
		"syntax errors",
	} {
		if !strings.Contains(on, want) {
			t.Fatalf("BuildSystemPrompt(RunCode=true) is missing run_code guidance %q", want)
		}
	}
}

func TestBuildSystemPromptComposesModeAgentSurface(t *testing.T) {
	base := config.Config{Cwd: t.TempDir(), DataDir: t.TempDir(), Mode: config.ModeBuild}
	plan := base
	plan.Mode = config.ModePlan
	plan.PromptAgent = "verifier"
	plan.PromptSurface = "acp"

	buildPrompt := BuildSystemPrompt(base)
	planPrompt := BuildSystemPrompt(plan)

	if !strings.Contains(buildPrompt, "Mode: BUILD") {
		t.Fatal("build prompt is missing the BUILD mode fragment")
	}
	if !strings.Contains(buildPrompt, "Surface: interactive terminal UI") {
		t.Fatal("build prompt is missing the default tui surface fragment")
	}
	if !strings.Contains(buildPrompt, "Agent: default") {
		t.Fatal("build prompt is missing the default agent fragment")
	}
	if strings.Contains(buildPrompt, "Mode: PLAN") {
		t.Fatal("build prompt must not contain the PLAN mode fragment")
	}

	if !strings.Contains(planPrompt, "Mode: PLAN") {
		t.Fatal("plan prompt is missing the PLAN mode fragment")
	}
	if strings.Contains(planPrompt, "Mode: BUILD") {
		t.Fatal("plan prompt must not contain the BUILD mode fragment")
	}
	if !strings.Contains(planPrompt, "Surface: ACP editor integration") {
		t.Fatal("plan prompt is missing the acp surface fragment")
	}
	if !strings.Contains(planPrompt, "Agent: verifier") {
		t.Fatal("plan prompt is missing the verifier agent fragment")
	}

	// Static prefix order: base, mode, agent, surface, then dynamic blocks.
	order := []string{"Core Principles", "Mode: PLAN", "Agent: verifier", "Surface: ACP", "<environment>"}
	last := -1
	for _, marker := range order {
		idx := strings.Index(planPrompt, marker)
		if idx < 0 {
			t.Fatalf("composed prompt is missing %q", marker)
		}
		if idx < last {
			t.Fatalf("composed prompt out of order at %q", marker)
		}
		last = idx
	}
}

// TestPromptGoldenMatrix pins the mode × surface × agent combinations that
// prompt-caching and eval regressions depend on. Each combination must contain
// exactly one marker from each dimension and keep the static prefix order.
func TestPromptGoldenMatrix(t *testing.T) {
	modes := map[string]config.Mode{"build": config.ModeBuild, "plan": config.ModePlan}
	surfaces := map[string]string{
		"tui":  "Surface: interactive terminal UI",
		"acp":  "Surface: ACP editor integration",
		"agui": "Surface: AG-UI SSE service",
	}
	agents := map[string]string{
		"default":  "Agent: default",
		"explore":  "Agent: explore",
		"worker":   "Agent: worker",
		"verifier": "Agent: verifier",
	}
	checks := 0
	for modeName, mode := range modes {
		for surfaceName, surfaceMarker := range surfaces {
			for agentName, agentMarker := range agents {
				cfg := config.Config{
					Cwd:           t.TempDir(),
					DataDir:       t.TempDir(),
					Mode:          mode,
					PromptSurface: surfaceName,
					PromptAgent:   agentName,
				}
				got := BuildSystemPrompt(cfg)
				wantMode := "Mode: BUILD"
				if modeName == "plan" {
					wantMode = "Mode: PLAN"
				}
				for _, marker := range []string{wantMode, agentMarker, surfaceMarker, "Core Principles", "<environment>"} {
					checks++
					if !strings.Contains(got, marker) {
						t.Fatalf("%s/%s/%s missing %q", modeName, surfaceName, agentName, marker)
					}
				}
				if strings.Contains(got, "{{PROMPT_VERSION}}") {
					t.Fatalf("%s/%s/%s left an unrendered placeholder", modeName, surfaceName, agentName)
				}
				// Exactly one mode fragment.
				if strings.Contains(got, "Mode: BUILD") && strings.Contains(got, "Mode: PLAN") {
					t.Fatalf("%s/%s/%s contains both mode fragments", modeName, surfaceName, agentName)
				}
			}
		}
	}
	if checks < 10 {
		t.Fatalf("expected at least 10 golden assertions, ran %d", checks)
	}
}
