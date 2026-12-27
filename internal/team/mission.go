package team

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Mission status values persisted for every writable team worker. The mission
// file is the durable record of branch, worktree, review verdict and merge
// outcome, so a restart or a user inspection never loses track of isolated work.
const (
	MissionPlanned      = "planned"
	MissionRunning      = "running"
	MissionReviewing    = "reviewing"
	MissionReviewed     = "reviewed"
	MissionReviewFailed = "review-failed"
	MissionMergeBlocked = "merge-blocked"
	MissionMerged       = "merged"
	MissionFailed       = "failed"
	MissionNoChanges    = "no-changes"
)

// Review verdict values.
const (
	ReviewPending = "pending"
	ReviewPassed  = "passed"
	ReviewFailed  = "failed"
	ReviewUnknown = "unknown"
)

// Checkpoint states persisted when a writable worker stops before review.
const (
	MissionCheckpointFailed    = "failed"
	MissionCheckpointTimeout   = "timeout"
	MissionCheckpointCancelled = "cancelled"
)

// MissionRecord is the lightweight persistent state file for one team worker.
type MissionRecord struct {
	ID              string    `json:"id"`
	TeamID          string    `json:"teamId,omitempty"`
	Worker          string    `json:"worker"`
	WorkerID        string    `json:"workerId,omitempty"`
	Role            string    `json:"role"`
	Goal            string    `json:"goal,omitempty"`
	Task            string    `json:"task,omitempty"`
	Branch          string    `json:"branch"`
	WorktreePath    string    `json:"worktreePath"`
	BaseRef         string    `json:"baseRef,omitempty"`
	Status          string    `json:"status"`
	ReviewStatus    string    `json:"reviewStatus,omitempty"`
	ReviewOutput    string    `json:"reviewOutput,omitempty"`
	TestOutput      string    `json:"testOutput,omitempty"`
	ChangedFiles    []string  `json:"changedFiles,omitempty"`
	MergeError      string    `json:"mergeError,omitempty"`
	Error           string    `json:"error,omitempty"`
	ResumeID        string    `json:"resumeId,omitempty"`
	CheckpointState string    `json:"checkpointState,omitempty"`
	Attempts        int       `json:"attempts,omitempty"`
	PartialOutput   string    `json:"partialOutput,omitempty"`
	CreatedAt       time.Time `json:"createdAt"`
	UpdatedAt       time.Time `json:"updatedAt"`
}

// Retryable reports whether the mission stopped with a preserved checkpoint
// that /colony retry can resume in place. A stale MissionRunning record that
// still carries a checkpoint and worktree (interrupted retry) stays retryable.
func (r *MissionRecord) Retryable() bool {
	if r == nil {
		return false
	}
	if r.Status != MissionFailed && r.Status != MissionRunning {
		return false
	}
	if strings.TrimSpace(r.CheckpointState) == "" {
		return false
	}
	return strings.TrimSpace(r.WorktreePath) != "" || strings.TrimSpace(r.Branch) != ""
}

// NextResumeID returns the checkpoint token for the current attempt. It is
// saved on failure and passed back as SubagentTask.ResumeID on retry.
func (r *MissionRecord) NextResumeID() string {
	attempt := r.Attempts
	if attempt < 1 {
		attempt = 1
	}
	return fmt.Sprintf("%s-a%d", r.ID, attempt)
}

// MissionStore writes mission records under <dataDir>/team/missions.
type MissionStore struct {
	Dir string
	mu  sync.Mutex
}

// NewMissionStore returns a store rooted at dataDir. An empty dataDir falls back
// to the current directory so callers never lose writes silently.
func NewMissionStore(dataDir string) *MissionStore {
	if strings.TrimSpace(dataDir) == "" {
		dataDir = "."
	}
	return &MissionStore{Dir: filepath.Join(dataDir, "team", "missions")}
}

func (s *MissionStore) path(id string) string {
	return filepath.Join(s.Dir, sanitizeWorktreeID(id)+".json")
}

// Save atomically writes a mission record.
func (s *MissionStore) Save(rec *MissionRecord) error {
	if s == nil || rec == nil {
		return nil
	}
	if strings.TrimSpace(rec.ID) == "" {
		return fmt.Errorf("mission id 不能为空")
	}
	now := time.Now().UTC()
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = now
	}
	rec.UpdatedAt = now
	raw, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(s.Dir, 0o700); err != nil {
		return err
	}
	target := s.path(rec.ID)
	tmp := target + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, target)
}

// Load reads one mission record by id.
func (s *MissionStore) Load(id string) (*MissionRecord, error) {
	raw, err := os.ReadFile(s.path(id))
	if err != nil {
		return nil, err
	}
	var rec MissionRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return nil, err
	}
	return &rec, nil
}

// List returns all mission records ordered by creation time.
func (s *MissionStore) List() ([]MissionRecord, error) {
	entries, err := os.ReadDir(s.Dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []MissionRecord
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".json") {
			continue
		}
		raw, rerr := os.ReadFile(filepath.Join(s.Dir, e.Name()))
		if rerr != nil {
			continue
		}
		var rec MissionRecord
		if json.Unmarshal(raw, &rec) == nil {
			out = append(out, rec)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].CreatedAt.Equal(out[j].CreatedAt) {
			return out[i].ID < out[j].ID
		}
		return out[i].CreatedAt.Before(out[j].CreatedAt)
	})
	return out, nil
}

// FindByResumeID returns the newest mission record carrying resumeID as its
// latest checkpoint token.
func (s *MissionStore) FindByResumeID(resumeID string) (*MissionRecord, error) {
	resumeID = strings.TrimSpace(resumeID)
	if s == nil || resumeID == "" {
		return nil, nil
	}
	all, err := s.List()
	if err != nil {
		return nil, err
	}
	var match *MissionRecord
	for i := range all {
		rec := all[i]
		if rec.ResumeID != resumeID {
			continue
		}
		if match == nil || rec.UpdatedAt.After(match.UpdatedAt) {
			cp := rec
			match = &cp
		}
	}
	return match, nil
}

// FindByWorker returns the newest mission record matching a worker name,
// worker id, or mission id (case-insensitive).
func (s *MissionStore) FindByWorker(query string) (*MissionRecord, error) {
	query = strings.ToLower(strings.TrimSpace(query))
	if s == nil || query == "" {
		return nil, nil
	}
	all, err := s.List()
	if err != nil {
		return nil, err
	}
	var match *MissionRecord
	for i := range all {
		rec := all[i]
		if strings.ToLower(rec.Worker) != query && strings.ToLower(rec.WorkerID) != query && strings.ToLower(rec.ID) != query {
			continue
		}
		if match == nil || rec.UpdatedAt.After(match.UpdatedAt) {
			cp := rec
			match = &cp
		}
	}
	return match, nil
}

// MissionSummary renders a compact human-readable state for the board/report.
func MissionSummary(rec *MissionRecord) string {
	if rec == nil {
		return ""
	}
	parts := []string{rec.Status}
	if rec.ReviewStatus != "" {
		parts = append(parts, "review:"+rec.ReviewStatus)
	}
	if rec.MergeError != "" {
		parts = append(parts, "merge-blocked")
	}
	if rec.Retryable() && rec.ResumeID != "" {
		parts = append(parts, "resume:"+rec.ResumeID)
	}
	return strings.Join(parts, " · ")
}
