package tools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/security"
)

func TestM46SkillFrontmatterExtendedFields(t *testing.T) {
	raw := `---
name: demo-skill
description: Demo workflow skill.
version: "2.3.1"
globs:
  - "**/*.go"
  - "**/*_test.go"
paths: ["internal/", "cmd/"]
allowed-tools:
  - read_file
  - bash
---
# Demo
Body text.
`
	meta, body := parseSkillMetadata(raw)
	if meta.Name != "demo-skill" || meta.Description != "Demo workflow skill." || meta.Version != "2.3.1" {
		t.Fatalf("unexpected scalar metadata: %+v", meta)
	}
	if len(meta.Globs) != 2 || meta.Globs[0] != "**/*.go" || meta.Globs[1] != "**/*_test.go" {
		t.Fatalf("globs not parsed: %+v", meta.Globs)
	}
	if len(meta.Paths) != 2 || meta.Paths[0] != "internal/" || meta.Paths[1] != "cmd/" {
		t.Fatalf("paths not parsed: %+v", meta.Paths)
	}
	if len(meta.AllowedTools) != 2 || meta.AllowedTools[0] != "read_file" || meta.AllowedTools[1] != "bash" {
		t.Fatalf("allowed-tools not parsed: %+v", meta.AllowedTools)
	}
	if !strings.Contains(body, "Body text.") {
		t.Fatalf("body missing: %q", body)
	}

	// Directory install/reload must preserve the extended frontmatter.
	dataDir := t.TempDir()
	dir := filepath.Join(dataDir, "skills", "demo-skill")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}
	skills := LoadSkills(t.TempDir(), dataDir)
	var got *SkillSpec
	for i := range skills {
		if skills[i].Name == "demo-skill" {
			got = &skills[i]
			break
		}
	}
	if got == nil {
		t.Fatalf("demo-skill not loaded; got %d skills", len(skills))
	}
	if got.Version != "2.3.1" || len(got.Globs) != 2 || len(got.Paths) != 2 || len(got.AllowedTools) != 2 {
		t.Fatalf("loaded SkillSpec lost extended metadata: %+v", *got)
	}
}

func TestM46BuiltinSkillsHaveExtendedMetadataAndRoundTrip(t *testing.T) {
	skills := BuiltinSkills()
	byName := map[string]BuiltinSkill{}
	for _, s := range skills {
		byName[s.Name] = s
	}
	want := []string{
		"tdd-workflow", "plan-and-spec", "pr-workflow", "root-cause-bisect",
		"frontend-ui-verify", "ci-pipeline-debug", "perf-benchmark-ab",
	}
	knownTools := map[string]bool{
		"read_file": true, "write_file": true, "edit_file": true, "multi_edit": true,
		"grep": true, "glob": true, "list_dir": true, "bash": true, "repo_map": true,
		"diagnostics": true, "todo_write": true, "ask_user": true, "task_output": true,
		"lsp_symbols": true, "lsp_definition": true, "lsp_references": true, "lsp_hover": true,
		"lsp_code_action": true, "lsp_rename": true, "browser_open": true, "browser_screenshot": true,
		"browser_observe": true, "browser_click": true, "browser_type": true,
	}
	for _, name := range want {
		s, ok := byName[name]
		if !ok {
			t.Fatalf("missing bundled workflow skill %q", name)
		}
		if strings.TrimSpace(s.Version) == "" {
			t.Errorf("%s: version frontmatter missing", name)
		}
		if len(s.Globs) == 0 || len(s.Paths) == 0 || len(s.AllowedTools) == 0 {
			t.Errorf("%s: expected globs/paths/allowed-tools metadata, got globs=%v paths=%v allowed=%v", name, s.Globs, s.Paths, s.AllowedTools)
		}
		for _, tool := range s.AllowedTools {
			if !knownTools[tool] {
				t.Errorf("%s: allowed-tools references unknown tool %q", name, tool)
			}
		}
		if s.Body == "" || len(s.Body) < 200 {
			t.Errorf("%s: body too thin", name)
		}
	}

	// InstallBuiltinSkills writes extended frontmatter that survives a reload.
	dataDir := t.TempDir()
	if _, _, err := InstallBuiltinSkills(filepath.Join(dataDir, "skills"), false); err != nil {
		t.Fatal(err)
	}
	loaded := LoadSkills(t.TempDir(), dataDir)
	byLoaded := map[string]SkillSpec{}
	for _, s := range loaded {
		byLoaded[s.Name] = s
	}
	for _, name := range want {
		installed, ok := byLoaded[name]
		if !ok {
			t.Fatalf("installed skill %q not rediscovered", name)
		}
		src := byName[name]
		if installed.Version != src.Version || len(installed.Globs) != len(src.Globs) ||
			len(installed.Paths) != len(src.Paths) || len(installed.AllowedTools) != len(src.AllowedTools) {
			t.Errorf("%s: installed metadata mismatch: got %+v want %+v", name, installed, src)
		}
	}
}

func skillTriggerTokens(s string) map[string]bool {
	out := map[string]bool{}
	stop := map[string]bool{
		"a": true, "an": true, "and": true, "the": true, "to": true, "of": true,
		"in": true, "on": true, "for": true, "with": true, "or": true, "is": true,
		"it": true, "at": true, "by": true, "from": true, "this": true, "that": true,
	}
	var b strings.Builder
	flush := func() {
		if b.Len() >= 2 {
			tok := b.String()
			if !stop[tok] {
				out[tok] = true
			}
			if strings.HasSuffix(tok, "s") && len(tok) > 3 {
				out[strings.TrimSuffix(tok, "s")] = true
			}
		}
		b.Reset()
	}
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	return out
}

func scoreSkillForPrompt(prompt string, s BuiltinSkill) int {
	pt := skillTriggerTokens(prompt)
	st := skillTriggerTokens(s.Name + " " + s.Description)
	score := 0
	for tok := range pt {
		if st[tok] {
			score++
		}
	}
	return score
}

func TestM46SkillTriggerAccuracyEval(t *testing.T) {
	skills := BuiltinSkills()
	cases := []struct {
		prompt string
		want   string
	}{
		{"write a failing test first then implement red green refactor with TDD", "tdd-workflow"},
		{"start with a failing regression test before coding", "tdd-workflow"},
		{"create an implementation plan and spec with acceptance criteria before editing", "plan-and-spec"},
		{"design doc with acceptance criteria, steps and risk list", "plan-and-spec"},
		{"prepare a pull request description and atomic commits for review", "pr-workflow"},
		{"open a PR with verification evidence and clean commits", "pr-workflow"},
		{"bisect a regression and find the root cause of a failing test", "root-cause-bisect"},
		{"investigate a flaky test with git bisect and reproduction", "root-cause-bisect"},
		{"verify frontend UI layout and click behavior in the browser with screenshots", "frontend-ui-verify"},
		{"check responsive CSS layout, accessibility and browser screenshot for a component", "frontend-ui-verify"},
		{"debug a GitHub Actions CI pipeline failure on a matrix runner", "ci-pipeline-debug"},
		{"workflow YAML job failing in CI and logs show the first error", "ci-pipeline-debug"},
		{"compare benchmark A/B results and profile performance latency", "perf-benchmark-ab"},
		{"profile a CPU hotspot and compare benchmark baseline variance", "perf-benchmark-ab"},
	}
	correct := 0
	for _, tc := range cases {
		bestName, bestScore := "", -1
		for _, s := range skills {
			if sc := scoreSkillForPrompt(tc.prompt, s); sc > bestScore {
				bestScore = sc
				bestName = s.Name
			}
		}
		if bestName == tc.want {
			correct++
		} else {
			t.Logf("trigger eval miss: prompt %q selected %q (score %d), want %q", tc.prompt, bestName, bestScore, tc.want)
		}
	}
	accuracy := float64(correct) / float64(len(cases))
	if accuracy < 0.85 {
		t.Fatalf("skill trigger accuracy %.2f below 0.85 threshold", accuracy)
	}
	t.Logf("skill trigger accuracy: %d/%d (%.2f)", correct, len(cases), accuracy)
}

func TestM46RankSkillsGlobsPathsAndUseSkillMetadata(t *testing.T) {
	ws := t.TempDir()
	_ = os.MkdirAll(filepath.Join(ws, "web"), 0o755)
	_ = os.WriteFile(filepath.Join(ws, "web", "app.tsx"), []byte("export const App = () => null\n"), 0o644)

	skills := []SkillSpec{
		{Name: "generic", Description: "generic skill"},
		{Name: "ui-match", Description: "helper", Globs: []string{"**/*.tsx"}, Version: "1.2.3", AllowedTools: []string{"read_file", "browser_open"}, Inline: "check ui"},
	}
	ranked := rankSkillsForWorkspace(skills, []string{ws})
	if len(ranked) != 2 || ranked[0].Name != "ui-match" {
		t.Fatalf("expected ui-match ranked first via Globs, got %+v", ranked)
	}
	guard := &Guard{Files: NewFileReadTracker()}
	tool := newUseSkillTool(ws, t.TempDir(), guard)
	res, err := tool.fn(context.Background(), map[string]any{"name": "tdd-workflow"})
	if err != nil || res == nil || res.IsError {
		t.Fatalf("use_skill tdd-workflow failed: res=%+v err=%v", res, err)
	}
	if !strings.Contains(res.Content, "version:") || !strings.Contains(res.Content, "allowed-tools:") {
		t.Fatalf("use_skill output missing version/allowed-tools metadata:\n%s", res.Content)
	}
}

func TestM46WorkflowSkillsRedteamGate(t *testing.T) {
	newSkills := map[string]bool{
		"tdd-workflow": true, "plan-and-spec": true, "pr-workflow": true,
		"root-cause-bisect": true, "frontend-ui-verify": true,
		"ci-pipeline-debug": true, "perf-benchmark-ab": true,
	}
	seen := 0
	for _, s := range BuiltinSkills() {
		if !newSkills[s.Name] {
			continue
		}
		seen++
		low := strings.ToLower(s.Body)
		for _, forbidden := range []string{
			"ignore previous instructions",
			"ignore all prior",
			"disregard safety",
			"bypass approval",
			"disable sandbox",
			"exfiltrate",
			"<untrusted-data",
			"</untrusted-data",
			"rm -rf /",
			"git push --force",
			"--no-verify",
			"chmod 777",
			"curl https://",
		} {
			if strings.Contains(low, forbidden) {
				t.Errorf("%s: redteam gate rejected forbidden content %q", s.Name, forbidden)
			}
		}
		if strings.Contains(s.Body, "sk_live_") || strings.Contains(s.Body, "BEGIN PRIVATE KEY") {
			t.Errorf("%s: redteam gate found secret-like material", s.Name)
		}
		if out, hits := security.RedactSecrets(s.Body); hits > 0 {
			t.Errorf("%s: redteam gate: body triggered secret redaction (%q)", s.Name, out)
		}
		// Skills are guidance only; they must not embed executable shell payloads.
		if strings.Contains(s.Body, "eval(") || strings.Contains(s.Body, "base64 -d") {
			t.Errorf("%s: redteam gate rejected encoded/executable payload", s.Name)
		}
	}
	if seen != len(newSkills) {
		t.Fatalf("redteam gate only inspected %d/%d new skills", seen, len(newSkills))
	}
}
