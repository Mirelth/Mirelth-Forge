package team

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// DAG node status values persisted for crash-resume.
const (
	DAGNodePending = "pending"
	DAGNodeRunning = "running"
	DAGNodeDone    = "done"
	DAGNodeFailed  = "failed"
	DAGNodeSkipped = "skipped"
)

// DAGEdge is one persisted dependency edge (from -> to).
type DAGEdge struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// DAGNodeState is the persisted state of one DAG node.
type DAGNodeState struct {
	Name             string   `json:"name"`
	Role             string   `json:"role,omitempty"`
	Task             string   `json:"task,omitempty"`
	DependsOn        []string `json:"dependsOn,omitempty"`
	Status           string   `json:"status"`
	ErrMsg           string   `json:"errMsg,omitempty"`
	Output           string   `json:"output,omitempty"`
	ChangedFiles     []string `json:"changedFiles,omitempty"`
	Branch           string   `json:"branch,omitempty"`
	WorktreePath     string   `json:"worktreePath,omitempty"`
	MissionID        string   `json:"missionId,omitempty"`
	Attempts         int      `json:"attempts,omitempty"`
	Tokens           int      `json:"tokens,omitempty"`
	PromptTokens     int      `json:"promptTokens,omitempty"`
	CompletionTokens int      `json:"completionTokens,omitempty"`
	CostUSD          float64  `json:"costUsd,omitempty"`
	Turns            int      `json:"turns,omitempty"`
	UpdatedAt        string   `json:"updatedAt,omitempty"`
}

// DAGState is the durable DAG state machine written to <dataDir>/team/dag/<id>.json.
type DAGState struct {
	ID        string         `json:"id"`
	MissionID string         `json:"missionId,omitempty"`
	Goal      string         `json:"goal,omitempty"`
	Nodes     []DAGNodeState `json:"nodes"`
	Edges     []DAGEdge      `json:"edges,omitempty"`
	CreatedAt string         `json:"createdAt"`
	UpdatedAt string         `json:"updatedAt"`
}

// DAGStore persists DAG state files under <dataDir>/team/dag.
type DAGStore struct {
	Dir string
}

// NewDAGStore returns a DAG store rooted at dataDir.
func NewDAGStore(dataDir string) *DAGStore {
	if strings.TrimSpace(dataDir) == "" {
		dataDir = "."
	}
	return &DAGStore{Dir: filepath.Join(dataDir, "team", "dag")}
}

func (s *DAGStore) path(id string) string {
	return filepath.Join(s.Dir, sanitizeWorktreeID(id)+".json")
}

// Save atomically persists DAG state.
func (s *DAGStore) Save(state *DAGState) error {
	if s == nil || state == nil {
		return nil
	}
	if strings.TrimSpace(state.ID) == "" {
		return os.ErrInvalid
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if state.CreatedAt == "" {
		state.CreatedAt = now
	}
	state.UpdatedAt = now
	raw, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	target := s.path(state.ID)
	tmp := target + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, target)
}

// Load reads one DAG state by ID.
func (s *DAGStore) Load(id string) (*DAGState, error) {
	raw, err := os.ReadFile(s.path(id))
	if err != nil {
		return nil, err
	}
	var st DAGState
	if err := json.Unmarshal(raw, &st); err != nil {
		return nil, err
	}
	return &st, nil
}

// List returns all persisted DAG states ordered by creation time.
func (s *DAGStore) List() ([]DAGState, error) {
	entries, err := os.ReadDir(s.Dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []DAGState
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		raw, rerr := os.ReadFile(filepath.Join(s.Dir, e.Name()))
		if rerr != nil {
			continue
		}
		var st DAGState
		if json.Unmarshal(raw, &st) == nil {
			out = append(out, st)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt < out[j].CreatedAt })
	return out, nil
}

// GC removes persisted DAG states older than olderThan that are terminal (all
// nodes done/failed/skipped).
func (s *DAGStore) GC(olderThan time.Duration) ([]string, error) {
	if s == nil || olderThan <= 0 {
		return nil, nil
	}
	states, err := s.List()
	if err != nil {
		return nil, err
	}
	cutoff := time.Now().Add(-olderThan)
	var removed []string
	for _, st := range states {
		updated, perr := time.Parse(time.RFC3339Nano, st.UpdatedAt)
		if perr != nil || updated.After(cutoff) {
			continue
		}
		terminal := true
		for _, n := range st.Nodes {
			if n.Status == DAGNodePending || n.Status == DAGNodeRunning {
				terminal = false
				break
			}
		}
		if !terminal {
			continue
		}
		if err := os.Remove(s.path(st.ID)); err == nil {
			removed = append(removed, st.ID)
		}
	}
	return removed, nil
}

// dagTracker serializes concurrent node state updates into the DAGStore.
type dagTracker struct {
	mu    sync.Mutex
	store *DAGStore
	state *DAGState
}

func newDAGTracker(store *DAGStore, state *DAGState) *dagTracker {
	return &dagTracker{store: store, state: state}
}

func (t *dagTracker) update(name string, fn func(n *DAGNodeState)) {
	if t == nil || t.state == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for i := range t.state.Nodes {
		if t.state.Nodes[i].Name == name {
			fn(&t.state.Nodes[i])
			t.state.Nodes[i].UpdatedAt = time.Now().UTC().Format(time.RFC3339Nano)
			break
		}
	}
	if t.store != nil {
		_ = t.store.Save(t.state)
	}
}

// GarbageCollectWorktrees removes expired leaf worktree directories under
// <dataDir>/worktrees that are not referenced by an active mission record.
// Container directories (such as autonomous/ or best-of-n/) are walked
// recursively so an active nested worktree can never be wiped with its parent.
func GarbageCollectWorktrees(dataDir string, olderThan time.Duration) ([]string, error) {
	if olderThan <= 0 {
		return nil, nil
	}
	base := filepath.Join(dataDir, "worktrees")
	if _, err := os.Stat(base); err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	active := map[string]bool{}
	missions, _ := NewMissionStore(dataDir).List()
	for _, m := range missions {
		if m.WorktreePath == "" {
			continue
		}
		if m.Status == MissionRunning || m.Status == MissionPlanned || m.Status == MissionReviewing || m.Status == MissionAwaitingHuman || m.Status == MissionMergeBlocked || m.Retryable() {
			active[filepath.Clean(m.WorktreePath)] = true
		}
	}
	cutoff := time.Now().Add(-olderThan)
	repoRoot := ""
	for _, m := range missions {
		if m.WorktreePath != "" {
			if root, rerr := RepoRoot(m.WorktreePath); rerr == nil {
				repoRoot = root
				break
			}
		}
	}
	isWorktreeLeaf := func(dir string) bool {
		_, err := os.Stat(filepath.Join(dir, ".git"))
		return err == nil
	}
	var removed []string
	var walkDir func(dir string, isRoot bool) (hasActive bool, empty bool)
	walkDir = func(dir string, isRoot bool) (bool, bool) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return false, false
		}
		hasSubDir := false
		for _, e := range entries {
			if e.IsDir() {
				hasSubDir = true
				break
			}
		}
		if !isRoot && (isWorktreeLeaf(dir) || !hasSubDir) {
			clean := filepath.Clean(dir)
			if active[clean] {
				return true, false
			}
			info, ierr := os.Stat(dir)
			if ierr != nil || info.ModTime().After(cutoff) {
				return true, false
			}
			root := repoRoot
			if root == "" {
				if r, rerr := RepoRoot(dir); rerr == nil {
					root = r
				}
			}
			if root != "" {
				if _, gerr := runGit(root, "worktree", "remove", "--force", dir); gerr != nil {
					_ = os.RemoveAll(dir)
				}
			} else {
				_ = os.RemoveAll(dir)
			}
			removed = append(removed, dir)
			return false, true
		}
		anyActive := false
		remaining := 0
		for _, e := range entries {
			if !e.IsDir() {
				remaining++
				continue
			}
			child := filepath.Join(dir, e.Name())
			if active[filepath.Clean(child)] {
				anyActive = true
				remaining++
				continue
			}
			childActive, childEmpty := walkDir(child, false)
			if childActive {
				anyActive = true
			}
			if !childEmpty {
				remaining++
			}
		}
		if !isRoot && !anyActive && remaining == 0 {
			if info, ierr := os.Stat(dir); ierr == nil && !info.ModTime().After(cutoff) {
				_ = os.Remove(dir)
				return false, true
			}
		}
		return anyActive, remaining == 0
	}
	walkDir(base, true)
	if repoRoot != "" && len(removed) > 0 {
		_, _ = runGit(repoRoot, "worktree", "prune")
	}
	return removed, nil
}

// GC removes old terminal mission records from the store.
func (s *MissionStore) GC(olderThan time.Duration) ([]string, error) {
	if s == nil || olderThan <= 0 {
		return nil, nil
	}
	all, err := s.List()
	if err != nil {
		return nil, err
	}
	cutoff := time.Now().Add(-olderThan)
	var removed []string
	for _, rec := range all {
		if rec.UpdatedAt.After(cutoff) {
			continue
		}
		switch rec.Status {
		case MissionMerged, MissionFailed, MissionNoChanges, MissionReviewFailed:
			if rec.Retryable() {
				continue
			}
			if err := os.Remove(s.path(rec.ID)); err == nil {
				removed = append(removed, rec.ID)
			}
		}
	}
	return removed, nil
}
