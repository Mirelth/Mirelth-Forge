package team

import (
	"context"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func TestValidateDAG(t *testing.T) {
	if err := ValidateDAG([]SubagentTask{
		{Name: "a", Task: "step a"},
		{Name: "b", Task: "step b", DependsOn: []string{"a"}},
	}); err != nil {
		t.Fatalf("valid DAG rejected: %v", err)
	}

	if err := ValidateDAG([]SubagentTask{
		{Name: "a", Task: "step a", DependsOn: []string{"b"}},
		{Name: "b", Task: "step b", DependsOn: []string{"a"}},
	}); err == nil {
		t.Fatal("expected cycle error")
	}

	if err := ValidateDAG([]SubagentTask{
		{Name: "a", Task: "step a", DependsOn: []string{"missing"}},
	}); err == nil {
		t.Fatal("expected missing dependency error")
	}
}

func TestRunDAGDependenciesAndBudget(t *testing.T) {
	ctx := context.Background()
	cfg := config.Config{Provider: "demo", Model: "demo", Cwd: t.TempDir(), Mode: config.ModePlan}
	prov, err := config.BuildProvider(cfg)
	if err != nil {
		t.Fatalf("BuildProvider: %v", err)
	}
	coord := &Coordinator{
		Cfg:      cfg,
		Provider: prov,
		Board:    NewBoard(),
		BuildTools: func(_ string, _ bool) []synth.Tool {
			return nil
		},
	}

	tasks := []SubagentTask{
		{Name: "step-explore", Role: "explorer", Task: "inspect repository"},
		{Name: "step-design", Role: "architect", Task: "design plan", DependsOn: []string{"step-explore"}},
	}
	results, err := coord.RunDAG(ctx, "DAG test", tasks, DAGOptions{MaxConcurrency: 2})
	if err != nil {
		t.Fatalf("RunDAG: %v", err)
	}
	if len(results) != 2 || results[0].Err != nil || results[1].Err != nil {
		t.Fatalf("unexpected DAG results: %+v", results)
	}

	// Token budget circuit breaker test
	budgetTasks := []SubagentTask{
		{Name: "n1", Role: "explorer", Task: strings.Repeat("word ", 60)},
		{Name: "n2", Role: "architect", Task: "downstream", DependsOn: []string{"n1"}},
	}
	bRes, err := coord.RunDAG(ctx, "budget test", budgetTasks, DAGOptions{MaxConcurrency: 1, MaxTotalTokens: 1})
	if err != nil {
		t.Fatalf("RunDAG budget: %v", err)
	}
	if bRes[1].Err == nil || !strings.Contains(bRes[1].Err.Error(), "预算") {
		t.Fatalf("expected downstream node cancelled by token budget, got: %+v", bRes[1])
	}
}
