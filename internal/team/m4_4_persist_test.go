package team

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func TestM44DAGPersistAndResumeFromCheckpoint(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	cfg := config.Config{Provider: "demo", Model: "demo", Cwd: t.TempDir(), DataDir: dataDir, Mode: config.ModePlan}
	prov, err := config.BuildProvider(cfg)
	if err != nil {
		t.Fatal(err)
	}
	coord := &Coordinator{
		Cfg: cfg, Provider: prov, Board: NewBoard(),
		BuildTools: func(_ string, _ bool) []synth.Tool { return nil },
	}
	tasks := []SubagentTask{
		{Name: "explore", Role: "explorer", Task: "inspect repo"},
		{Name: "design", Role: "architect", Task: "design plan", DependsOn: []string{"explore"}},
	}
	opts := DAGOptions{MaxConcurrency: 2, DAGID: "dag-m44", MissionID: "mission-m44"}
	first, err := coord.RunDAG(ctx, "persist test", tasks, opts)
	if err != nil || len(first) != 2 || first[0].Err != nil || first[1].Err != nil {
		t.Fatalf("first RunDAG: %+v err=%v", first, err)
	}
	store := NewDAGStore(dataDir)
	st, err := store.Load("dag-m44")
	if err != nil || st == nil {
		t.Fatalf("load persisted DAG: %v", err)
	}
	if st.MissionID != "mission-m44" || len(st.Nodes) != 2 || len(st.Edges) != 1 || st.Edges[0].From != "explore" || st.Edges[0].To != "design" {
		t.Fatalf("persisted DAG metadata wrong: %+v", st)
	}
	for _, n := range st.Nodes {
		if n.Status != DAGNodeDone {
			t.Fatalf("node %s status=%q want done", n.Name, n.Status)
		}
	}
	// Simulate restart: tamper persisted output for the completed node; a
	// resumed run must reuse the checkpoint instead of re-executing the node.
	for i := range st.Nodes {
		if st.Nodes[i].Name == "explore" {
			st.Nodes[i].Output = "CHECKPOINT_OUTPUT"
		}
	}
	if err := store.Save(st); err != nil {
		t.Fatal(err)
	}
	second, err := coord.RunDAG(ctx, "persist test", tasks, opts)
	if err != nil || len(second) != 2 {
		t.Fatalf("resume RunDAG: %+v err=%v", second, err)
	}
	if second[0].Output != "CHECKPOINT_OUTPUT" {
		t.Fatalf("resume did not reuse completed node: %q", second[0].Output)
	}
	if second[1].Err != nil || second[1].Output == "" {
		t.Fatalf("downstream node not executed on resume: %+v", second[1])
	}
}

func TestM44MissionAndWorktreeGC(t *testing.T) {
	dataDir := t.TempDir()
	store := NewMissionStore(dataDir)
	old := time.Now().UTC().Add(-72 * time.Hour)
	mk := func(id, status, wt string) *MissionRecord {
		rec := &MissionRecord{ID: id, Worker: "w", Role: "coder", Branch: "forge/" + id, WorktreePath: wt, Status: status}
		rec.CreatedAt = old
		rec.UpdatedAt = old
		if err := store.Save(rec); err != nil {
			t.Fatal(err)
		}
		// Force old UpdatedAt after Save sets it to now.
		rec.UpdatedAt = old
		rec.CreatedAt = old
		raw, _ := os.ReadFile(store.path(id))
		_ = raw
		return rec
	}
	_ = mk("old-merged", MissionMerged, "")
	_ = mk("old-awaiting", MissionAwaitingHuman, "")
	_ = mk("old-running", MissionRunning, "")
	// Rewrite old timestamps into the persisted files (Save stamps now).
	for _, id := range []string{"old-merged", "old-awaiting", "old-running"} {
		rec, _ := store.Load(id)
		rec.CreatedAt = old
		rec.UpdatedAt = old
		raw, _ := jsonMarshalIndent(rec, "", "  ")
		_ = os.WriteFile(store.path(id), append(raw, '\n'), 0o600)
	}
	removed, err := store.GC(24 * time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if len(removed) != 1 || removed[0] != "old-merged" {
		t.Fatalf("mission GC removed=%v want [old-merged]", removed)
	}
	if _, err := store.Load("old-awaiting"); err != nil {
		t.Fatalf("awaiting-human mission must be kept: %v", err)
	}
	if _, err := store.Load("old-running"); err != nil {
		t.Fatalf("running mission must be kept: %v", err)
	}

	// Expired worktree directories not referenced by active missions are removed.
	base := filepath.Join(dataDir, "worktrees")
	stale := filepath.Join(base, "stale-wt")
	keep := filepath.Join(base, "keep-wt")
	for _, p := range []string{stale, keep} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		oldT := time.Now().Add(-72 * time.Hour)
		_ = os.Chtimes(p, oldT, oldT)
	}
	_ = mk("active-wt", MissionAwaitingHuman, keep)
	rec, _ := store.Load("active-wt")
	rec.UpdatedAt = time.Now().UTC()
	_ = store.Save(rec)
	gone, err := GarbageCollectWorktrees(dataDir, 24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, p := range gone {
		if p == stale {
			found = true
		}
	}
	if !found {
		t.Fatalf("stale worktree not GC'd: %v", gone)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("stale worktree still exists: %v", err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatalf("active worktree was wrongly removed: %v", err)
	}
}
