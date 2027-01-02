package team

import (
	"context"
	"fmt"
	"path/filepath"
	"strings"
)

func syncDigestMissionStatus(store *DigestStore, target *DigestEntry, status string) {
	if store == nil || target == nil {
		return
	}
	dataDir := filepath.Dir(filepath.Dir(store.Path))
	if dataDir == "" || dataDir == "." {
		return
	}
	ms := NewMissionStore(dataDir)
	all, err := ms.List()
	if err != nil {
		return
	}
	for _, rec := range all {
		if (target.MissionID != "" && rec.ID == target.MissionID) ||
			(target.Branch != "" && rec.Branch == target.Branch) {
			rec.Status = status
			_ = ms.Save(&rec)
			return
		}
	}
}

// ApproveDigestEntry approves a pending Morning Digest branch and merges it
// through the full MergeGate (rebase + verification + fast-forward).
func ApproveDigestEntry(ctx context.Context, store *DigestStore, id string, opts GateOptions) (*DigestEntry, error) {
	if store == nil {
		return nil, fmt.Errorf("digest store 为空")
	}
	entries, err := store.List()
	if err != nil {
		return nil, err
	}
	var target *DigestEntry
	for i := range entries {
		if entries[i].ID == id {
			cp := entries[i]
			target = &cp
			break
		}
	}
	if target == nil {
		return nil, fmt.Errorf("digest entry %q not found", id)
	}
	if target.Status != DigestPending {
		return nil, fmt.Errorf("digest entry %q status=%s, only pending entries can be approved", id, target.Status)
	}
	if strings.TrimSpace(target.RepoRoot) == "" || strings.TrimSpace(target.WorktreePath) == "" || strings.TrimSpace(target.Branch) == "" {
		return nil, fmt.Errorf("digest entry %q missing repo/worktree/branch", id)
	}
	// Atomically claim the entry before doing any git work so a second
	// concurrent approval cannot merge the same branch twice.
	if _, cerr := store.Transition(id, []string{DigestPending}, DigestApproved, "approving"); cerr != nil {
		return nil, cerr
	}
	sharedMergeMu.Lock()
	headBefore, _ := runGit(target.RepoRoot, "rev-parse", "HEAD")
	wt := &WorktreeHandle{
		RepoRoot: target.RepoRoot,
		Path:     target.WorktreePath,
		Branch:   target.Branch,
		ID:       sanitizeWorktreeID(target.WorkerID),
	}
	mergeErr := MergeGate(ctx, wt, opts)
	headAfter, _ := runGit(target.RepoRoot, "rev-parse", "HEAD")
	sharedMergeMu.Unlock()
	if mergeErr != nil {
		_, _ = store.Transition(id, []string{DigestApproved}, DigestPending, "approve failed: "+mergeErr.Error())
		return nil, mergeErr
	}
	mergeCommit := ""
	if strings.TrimSpace(headAfter) != "" && strings.TrimSpace(headAfter) != strings.TrimSpace(headBefore) {
		mergeCommit = strings.TrimSpace(headAfter)
	}
	// Record status + MergeCommit atomically BEFORE removing the worktree, so a
	// failed write can never strand a merged branch without rollback metadata.
	merged, terr := store.TransitionFields(id, []string{DigestApproved}, DigestMerged, "approved", func(e *DigestEntry) {
		if mergeCommit != "" {
			e.MergeCommit = mergeCommit
		}
	})
	if terr != nil {
		return nil, terr
	}
	syncDigestMissionStatus(store, target, MissionMerged)
	_ = wt.CleanupWorktree(true)
	cp := *merged
	return &cp, nil
}

// RollbackDigestEntry rejects a pending entry, or reverts its merge commit
// when it was already approved and merged.
func RollbackDigestEntry(ctx context.Context, store *DigestStore, id, note string) (*DigestEntry, error) {
	if store == nil {
		return nil, fmt.Errorf("digest store 为空")
	}
	entries, err := store.List()
	if err != nil {
		return nil, err
	}
	var target *DigestEntry
	for i := range entries {
		if entries[i].ID == id {
			cp := entries[i]
			target = &cp
			break
		}
	}
	if target == nil {
		return nil, fmt.Errorf("digest entry %q not found", id)
	}
	if target.Status == DigestPending {
		if note == "" {
			note = "rejected from morning digest"
		}
		updated, uerr := store.Transition(id, []string{DigestPending}, DigestRejected, note)
		if uerr == nil {
			syncDigestMissionStatus(store, target, MissionReviewFailed)
			if strings.TrimSpace(target.RepoRoot) != "" && strings.TrimSpace(target.WorktreePath) != "" {
				wt := &WorktreeHandle{
					RepoRoot: target.RepoRoot,
					Path:     target.WorktreePath,
					Branch:   target.Branch,
					ID:       sanitizeWorktreeID(target.WorkerID),
				}
				_ = wt.CleanupWorktree(true)
			}
		}
		return updated, uerr
	}
	if target.Status == DigestMerged && strings.TrimSpace(target.MergeCommit) != "" && strings.TrimSpace(target.RepoRoot) != "" {
		if note == "" {
			note = "reverted merge commit " + target.MergeCommit
		}
		// Claim the rollback atomically so two concurrent rollbacks cannot
		// revert the same commit twice.
		claimed, cerr := store.Transition(id, []string{DigestMerged}, DigestRolledBack, note)
		if cerr != nil {
			return nil, cerr
		}
		sharedMergeMu.Lock()
		_, err := runGit(target.RepoRoot, "revert", "--no-edit", target.MergeCommit)
		sharedMergeMu.Unlock()
		if err != nil {
			_, _ = store.Transition(id, []string{DigestRolledBack}, DigestMerged, "rollback failed: "+err.Error())
			return nil, fmt.Errorf("revert %s failed: %w", target.MergeCommit, err)
		}
		syncDigestMissionStatus(store, target, MissionFailed)
		return claimed, nil
	}
	return nil, fmt.Errorf("digest entry %q status=%s cannot be rolled back", id, target.Status)
}
