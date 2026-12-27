package team

import (
	"strings"
	"testing"
	"time"
)

func TestMissionCheckpointRoundTripAndRetryable(t *testing.T) {
	store := NewMissionStore(t.TempDir())
	rec := &MissionRecord{
		ID:              "team-1-w-1-coder-1",
		TeamID:          "team-1",
		Worker:          "coder-1",
		WorkerID:        "w-1-coder-1",
		Role:            "coder",
		Goal:            "实现功能",
		Task:            "在 worktree 中创建 note.txt",
		Branch:          "forge/w-1-coder-1",
		WorktreePath:    "/tmp/wt/w-1-coder-1",
		BaseRef:         "abc123",
		Status:          MissionFailed,
		Error:           "模拟超时",
		ResumeID:        "team-1-w-1-coder-1-a1",
		CheckpointState: MissionCheckpointTimeout,
		Attempts:        1,
		PartialOutput:   "已完成一半",
		ChangedFiles:    []string{"note.txt"},
	}
	if err := store.Save(rec); err != nil {
		t.Fatalf("Save failed: %v", err)
	}
	loaded, err := store.Load(rec.ID)
	if err != nil || loaded == nil {
		t.Fatalf("Load failed: %v", err)
	}
	if loaded.Task != rec.Task || loaded.ResumeID != rec.ResumeID || loaded.CheckpointState != MissionCheckpointTimeout {
		t.Fatalf("checkpoint metadata not persisted: %+v", loaded)
	}
	if loaded.Attempts != 1 || loaded.PartialOutput != "已完成一半" || len(loaded.ChangedFiles) != 1 || loaded.ChangedFiles[0] != "note.txt" {
		t.Fatalf("checkpoint details not persisted: %+v", loaded)
	}
	if !loaded.Retryable() {
		t.Fatalf("failed worktree checkpoint should be retryable: %+v", loaded)
	}
	if got := loaded.NextResumeID(); got != rec.ID+"-a1" {
		t.Fatalf("NextResumeID = %q, want %q", got, rec.ID+"-a1")
	}
	loaded.Attempts = 2
	if got := loaded.NextResumeID(); got != rec.ID+"-a2" {
		t.Fatalf("NextResumeID(attempt 2) = %q", got)
	}

	loaded.Status = MissionMerged
	loaded.CheckpointState = ""
	if loaded.Retryable() {
		t.Fatalf("merged record must not be retryable")
	}
	// Stale running record carrying a retained checkpoint stays retryable.
	stale := *loaded
	stale.Status = MissionRunning
	stale.CheckpointState = MissionCheckpointFailed
	stale.WorktreePath = "/tmp/wt/w-1-coder-1"
	stale.Branch = "forge/w-1-coder-1"
	if !stale.Retryable() {
		t.Fatalf("stale running record with checkpoint/worktree must be retryable: %+v", stale)
	}
	stale.CheckpointState = ""
	if stale.Retryable() {
		t.Fatalf("fresh running record without checkpoint must not be retryable")
	}
	loaded.Status = MissionFailed
	loaded.CheckpointState = MissionCheckpointFailed
	loaded.WorktreePath = ""
	loaded.Branch = ""
	if loaded.Retryable() {
		t.Fatalf("failed record without preserved worktree/branch must not be retryable")
	}
	var nilRec *MissionRecord
	if nilRec.Retryable() {
		t.Fatalf("nil record must not be retryable")
	}
	if got := (&MissionRecord{ID: "x"}).NextResumeID(); got != "x-a1" {
		t.Fatalf("NextResumeID with zero attempts = %q, want x-a1", got)
	}
}

func TestMissionStoreFindByResumeIDAndWorker(t *testing.T) {
	store := NewMissionStore(t.TempDir())
	first := &MissionRecord{
		ID:       "team-a-w-1-coder-1",
		Worker:   "coder-1",
		WorkerID: "w-1-coder-1",
		Role:     "coder",
		Branch:   "forge/w-1-coder-1",
		Status:   MissionFailed,
		ResumeID: "team-a-w-1-coder-1-a1",
	}
	second := &MissionRecord{
		ID:       "team-a-w-2-coder-2",
		Worker:   "coder-2",
		WorkerID: "w-2-coder-2",
		Role:     "coder",
		Branch:   "forge/w-2-coder-2",
		Status:   MissionFailed,
		ResumeID: "team-a-w-2-coder-2-a1",
	}
	if err := store.Save(first); err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	if err := store.Save(second); err != nil {
		t.Fatal(err)
	}

	got, err := store.FindByResumeID(second.ResumeID)
	if err != nil || got == nil || got.ID != second.ID {
		t.Fatalf("FindByResumeID = %+v err=%v, want %s", got, err, second.ID)
	}
	if got, err := store.FindByResumeID("missing"); err != nil || got != nil {
		t.Fatalf("FindByResumeID(missing) = %+v err=%v, want nil nil", got, err)
	}
	for _, query := range []string{"coder-1", "CODER-1", "w-1-coder-1", "team-a-w-1-coder-1"} {
		got, err := store.FindByWorker(query)
		if err != nil || got == nil || got.ID != first.ID {
			t.Fatalf("FindByWorker(%q) = %+v err=%v, want %s", query, got, err, first.ID)
		}
	}
	if got, err := store.FindByWorker("nobody"); err != nil || got != nil {
		t.Fatalf("FindByWorker(nobody) = %+v err=%v, want nil nil", got, err)
	}

	// Newest record wins when a worker name repeats.
	firstUpdated := &MissionRecord{
		ID:       "team-b-w-1-coder-1",
		Worker:   "coder-1",
		WorkerID: "w-1-coder-1",
		Role:     "coder",
		Branch:   "forge/w-1-coder-1",
		Status:   MissionFailed,
		ResumeID: "team-b-w-1-coder-1-a1",
	}
	time.Sleep(5 * time.Millisecond)
	if err := store.Save(firstUpdated); err != nil {
		t.Fatal(err)
	}
	gotNew, err := store.FindByWorker("coder-1")
	if err != nil || gotNew == nil || gotNew.ID != firstUpdated.ID {
		t.Fatalf("FindByWorker should return newest record, got %+v err=%v", gotNew, err)
	}
}

func TestMissionSummaryIncludesResumeForRetryable(t *testing.T) {
	rec := &MissionRecord{
		Status:          MissionFailed,
		CheckpointState: MissionCheckpointFailed,
		WorktreePath:    "/tmp/wt",
		ResumeID:        "mission-a1",
	}
	summary := MissionSummary(rec)
	if !strings.Contains(summary, "resume:mission-a1") {
		t.Fatalf("summary missing resume token: %q", summary)
	}
	rec.Status = MissionMerged
	if again := MissionSummary(rec); strings.Contains(again, "resume:") {
		t.Fatalf("merged summary should not advertise resume: %q", again)
	}
}
