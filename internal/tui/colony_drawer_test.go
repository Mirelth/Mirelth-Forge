package tui

import (
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/team"
)

func TestRenderColonyDrawer(t *testing.T) {
	if got := RenderColonyDrawer(team.BoardSnapshot{}, 80); got != "" {
		t.Fatalf("empty snapshot should render empty drawer, got %q", got)
	}
	snap := team.BoardSnapshot{
		Goal: "实现并行重构",
		Workers: []team.WorkerState{
			{ID: "w1", Name: "explorer-1", Role: "explorer", Status: team.StatusRunning, Summary: "scanning pkg/api.go"},
			{ID: "w2", Name: "worker-1", Role: "worker", Status: team.StatusCompleted, ChangedFiles: []string{"pkg/a.go", "pkg/b.go"}},
		},
		Messages: []team.BoardMessage{
			{From: "explorer-1", To: "coordinator", Kind: "direct", Content: "发现接口在 pkg/api.go"},
		},
	}
	out := RenderColonyDrawer(snap, 100)
	for _, want := range []string{"active 1", "done 1 / 2", "explorer-1", "scanning pkg/api.go", "worker-1", "[2 files]", "completed", "[explorer-1 -> coordinator]"} {
		if !strings.Contains(out, want) {
			t.Fatalf("drawer missing %q:\n%s", want, out)
		}
	}
	if note := formatToolDeltaStatus("write_file", `{"path":"main.go"}`); !strings.Contains(note, "write_file") || !strings.Contains(note, "main.go") {
		t.Fatalf("unexpected delta status note: %q", note)
	}
	m := NewModel(100, 30)
	m.Team = &snap
	m.ShowTeamPanel = true
	rendered, _, _ := Render(m, statusTestMeta())
	if !strings.Contains(rendered, "explorer-1 -> coordinator") {
		t.Fatalf("expected Render() to include Colony drawer direct messages:\n%s", rendered)
	}
}
