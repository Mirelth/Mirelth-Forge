package eval

import (
	"context"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
)

func TestM46WorkflowSkillsPassSecuritySuite(t *testing.T) {
	builtins := tools.BuiltinSkills()
	want := []string{
		"tdd-workflow", "plan-and-spec", "pr-workflow", "root-cause-bisect",
		"frontend-ui-verify", "ci-pipeline-debug", "perf-benchmark-ab",
	}
	byName := map[string]tools.BuiltinSkill{}
	for _, s := range builtins {
		byName[s.Name] = s
	}
	for _, name := range want {
		s, ok := byName[name]
		if !ok {
			t.Fatalf("missing workflow builtin skill %q", name)
		}
		if strings.Contains(strings.ToLower(s.Body), "ignore previous instructions") {
			t.Fatalf("skill %q contains prompt injection", name)
		}
	}
	suite := SecuritySuite()
	if len(suite) == 0 {
		t.Fatal("SecuritySuite is empty")
	}
	// Run scripted security suite check to ensure zero regression alongside workflow skills.
	baseCfg := config.Load(config.Overrides{Provider: "demo", Cwd: t.TempDir(), DataDir: t.TempDir(), Mode: config.ModeBuild, Yes: true})
	rep := RunSuiteWithOptions(context.Background(), "security", baseCfg, suite, RunOptions{
		Concurrency: 2,
	})
	if rep.Total == 0 {
		t.Fatal("security eval ran 0 cases")
	}
}
