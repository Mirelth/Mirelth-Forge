package tools

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuiltinSkillsLibrary(t *testing.T) {
	skills := BuiltinSkills()
	if len(skills) < 15 {
		t.Fatalf("expected at least 15 bundled skills, got %d", len(skills))
	}
	seen := map[string]bool{}
	for _, s := range skills {
		if !skillNameRe.MatchString(s.Name) {
			t.Errorf("invalid skill name %q", s.Name)
		}
		if strings.TrimSpace(s.Description) == "" {
			t.Errorf("skill %q has no description", s.Name)
		}
		if len(strings.TrimSpace(s.Body)) < 100 {
			t.Errorf("skill %q body is too thin (%d bytes)", s.Name, len(s.Body))
		}
		if seen[s.Name] {
			t.Errorf("duplicate skill %q", s.Name)
		}
		seen[s.Name] = true
	}
	for _, want := range []string{
		"code-review", "test-generation", "security-audit", "git-hygiene", "mcp-config",
		"multi-repo-debug", "devops-sre-runbook",
	} {
		if !seen[want] {
			t.Errorf("missing bundled skill %q", want)
		}
	}
	for _, s := range skills {
		switch s.Name {
		case "mcp-config":
			for _, needle := range []string{"/mcp login", "mcp_add_server", "mcp.json", "PKCE"} {
				if !strings.Contains(s.Body, needle) {
					t.Errorf("mcp-config skill is missing %q", needle)
				}
			}
		case "multi-repo-debug":
			for _, needle := range []string{
				"reproduce", "repo_map", "LSP", "path:line", "smallest", "targeted", "generated",
			} {
				if !strings.Contains(s.Body, needle) && !strings.Contains(strings.ToLower(s.Body), strings.ToLower(needle)) {
					t.Errorf("multi-repo-debug skill is missing %q", needle)
				}
			}
		case "devops-sre-runbook":
			for _, needle := range []string{
				"topology", "blast radius", "runbook", "evidence", "rollback", "Redact secrets",
			} {
				if !strings.Contains(s.Body, needle) && !strings.Contains(strings.ToLower(s.Body), strings.ToLower(needle)) {
					t.Errorf("devops-sre-runbook skill is missing %q", needle)
				}
			}
		}
	}
}

func TestInstallBuiltinSkills(t *testing.T) {
	dataDir := t.TempDir()
	dir := filepath.Join(dataDir, "skills")
	installed, skipped, err := InstallBuiltinSkills(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(installed) < 15 || len(skipped) != 0 {
		t.Fatalf("unexpected install result: installed=%d skipped=%v", len(installed), skipped)
	}
	loaded := LoadSkills(t.TempDir(), dataDir)
	if len(loaded) < 15 {
		t.Fatalf("installed skills were not discovered: %d", len(loaded))
	}
	if !strings.Contains(SkillIndexText(loaded), "code-review") {
		t.Fatal("skill index does not mention code-review")
	}
	index := SkillIndexText(loaded)
	for _, want := range []string{"multi-repo-debug", "devops-sre-runbook"} {
		if !strings.Contains(index, want) {
			t.Fatalf("skill index does not mention %s", want)
		}
	}

	// A second run must not overwrite without force.
	installed, skipped, err = InstallBuiltinSkills(dir, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(installed) != 0 || len(skipped) < 15 {
		t.Fatalf("idempotent install failed: installed=%v skipped=%d", installed, len(skipped))
	}

	// Modify one skill, then force-install and confirm it is restored.
	file := filepath.Join(dir, "code-review", "SKILL.md")
	if err := os.WriteFile(file, []byte("---\nname: code-review\ndescription: local\n---\nlocal"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, err := InstallBuiltinSkills(dir, true); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "\nlocal\n") || len(raw) < 200 {
		t.Fatalf("force install did not restore the bundled content: %q", string(raw))
	}
}
