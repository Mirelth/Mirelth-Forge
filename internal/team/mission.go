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
	MissionPlanned       = "planned"
	MissionRunning       = "running"
	MissionReviewing     = "reviewing"
	MissionReviewed      = "reviewed"
	MissionReviewFailed  = "review-failed"
	MissionMergeBlocked  = "merge-blocked"
	MissionMerged        = "merged"
	MissionFailed        = "failed"
	MissionNoChanges     = "no-changes"
	MissionAwaitingHuman = "awaiting-human"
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

// MissionBrief is the executable contract fixed at kickoff for a mission:
// goal, machine-checkable completion criteria, required evidence, known clues,
// non-goals and hard constraints. It is persisted on MissionRecord so retries,
// reviewers and handoffs evaluate against the same contract.
type MissionBrief struct {
	Goal               string   `json:"goal"`
	CompletionCriteria []string `json:"completionCriteria"`
	RequiredEvidence   []string `json:"requiredEvidence"`
	KnownClues         []string `json:"knownClues,omitempty"`
	NonGoals           []string `json:"nonGoals,omitempty"`
	HardConstraints    []string `json:"hardConstraints,omitempty"`
}

// Validate enforces the minimum executable contract: a goal, at least one
// machine-checkable completion criterion and at least one required evidence.
func (b *MissionBrief) Validate() error {
	if b == nil {
		return fmt.Errorf("brief 不能为空")
	}
	if strings.TrimSpace(b.Goal) == "" {
		return fmt.Errorf("brief 缺少目标（Goal）")
	}
	if len(cleanBriefList(b.CompletionCriteria)) == 0 {
		return fmt.Errorf("brief 缺少机器可判完成线（CompletionCriteria）")
	}
	if len(cleanBriefList(b.RequiredEvidence)) == 0 {
		return fmt.Errorf("brief 缺少必须提交的证据（RequiredEvidence）")
	}
	return nil
}

func cleanBriefList(in []string) []string {
	out := make([]string, 0, len(in))
	for _, v := range in {
		v = strings.TrimSpace(strings.TrimLeft(v, "-*• "))
		if v != "" {
			out = append(out, v)
		}
	}
	return out
}

// Normalize trims and drops blank entries in place.
func (b *MissionBrief) Normalize() {
	if b == nil {
		return
	}
	b.Goal = strings.TrimSpace(b.Goal)
	b.CompletionCriteria = cleanBriefList(b.CompletionCriteria)
	b.RequiredEvidence = cleanBriefList(b.RequiredEvidence)
	b.KnownClues = cleanBriefList(b.KnownClues)
	b.NonGoals = cleanBriefList(b.NonGoals)
	b.HardConstraints = cleanBriefList(b.HardConstraints)
}

// ParseMissionBrief parses either a JSON brief or a Markdown/YAML-heading brief
// using English or Chinese section headings (Goal/目标, CompletionCriteria/
// 完成线, RequiredEvidence/证据, KnownClues/线索, NonGoals/非目标,
// HardConstraints/硬约束).
func ParseMissionBrief(raw string) (*MissionBrief, error) {
	text := strings.TrimSpace(strings.TrimPrefix(raw, "\ufeff"))
	if text == "" {
		return nil, fmt.Errorf("brief 不能为空")
	}
	if strings.HasPrefix(text, "{") {
		var b MissionBrief
		if err := json.Unmarshal([]byte(text), &b); err != nil {
			return nil, fmt.Errorf("解析 JSON brief 失败: %w", err)
		}
		b.Normalize()
		if err := b.Validate(); err != nil {
			return nil, err
		}
		return &b, nil
	}
	b := &MissionBrief{}
	var current *[]string
	var goalLines []string
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		trim := strings.TrimSpace(line)
		if trim == "" {
			continue
		}
		if strings.HasPrefix(trim, "#") || strings.HasSuffix(trim, "：") || strings.HasSuffix(trim, ":") {
			heading := strings.TrimSpace(strings.TrimLeft(trim, "#"))
			heading = strings.TrimRight(heading, "：:")
			key := strings.ToLower(strings.TrimSpace(heading))
			isHeading := strings.HasPrefix(trim, "#") || (strings.HasSuffix(trim, "：") && len([]rune(trim)) <= 24) || (strings.HasSuffix(trim, ":") && len([]rune(trim)) <= 32)
			if isHeading {
				current = nil
				switch {
				case strings.Contains(key, "non-goal") || strings.Contains(key, "nongoal") || strings.Contains(key, "非目标"):
					current = &b.NonGoals
				case strings.Contains(key, "goal") || strings.Contains(key, "目标"):
					current = &goalLines
				case strings.Contains(key, "completion") || strings.Contains(key, "criteria") || strings.Contains(key, "完成线") || strings.Contains(key, "验收"):
					current = &b.CompletionCriteria
				case strings.Contains(key, "evidence") || strings.Contains(key, "证据"):
					current = &b.RequiredEvidence
				case strings.Contains(key, "clue") || strings.Contains(key, "线索"):
					current = &b.KnownClues
				case strings.Contains(key, "constraint") || strings.Contains(key, "约束"):
					current = &b.HardConstraints
				default:
					current = nil
				}
				continue
			}
		}
		item := strings.TrimSpace(strings.TrimLeft(trim, "-*• "))
		if item == "" {
			continue
		}
		if current == nil {
			continue
		}
		if current == &goalLines {
			goalLines = append(goalLines, item)
		} else {
			*current = append(*current, item)
		}
	}
	b.Goal = strings.Join(goalLines, " ")
	b.Normalize()
	if err := b.Validate(); err != nil {
		return nil, err
	}
	return b, nil
}

// RenderMarkdown renders the brief back into a stable Markdown contract.
func (b *MissionBrief) RenderMarkdown() string {
	if b == nil {
		return ""
	}
	var sb strings.Builder
	writeSection := func(title string, items []string) {
		if len(items) == 0 {
			return
		}
		sb.WriteString("## " + title + "\n")
		for _, it := range items {
			sb.WriteString("- " + it + "\n")
		}
		sb.WriteString("\n")
	}
	sb.WriteString("## Goal\n" + strings.TrimSpace(b.Goal) + "\n\n")
	writeSection("Completion Criteria", b.CompletionCriteria)
	writeSection("Required Evidence", b.RequiredEvidence)
	writeSection("Known Clues", b.KnownClues)
	writeSection("Non-Goals", b.NonGoals)
	writeSection("Hard Constraints", b.HardConstraints)
	return strings.TrimSpace(sb.String())
}

// MissionRecord is the lightweight persistent state file for one team worker.
type MissionRecord struct {
	ID               string        `json:"id"`
	TeamID           string        `json:"teamId,omitempty"`
	Worker           string        `json:"worker"`
	WorkerID         string        `json:"workerId,omitempty"`
	Role             string        `json:"role"`
	Goal             string        `json:"goal,omitempty"`
	Task             string        `json:"task,omitempty"`
	Brief            *MissionBrief `json:"brief,omitempty"`
	Branch           string        `json:"branch"`
	WorktreePath     string        `json:"worktreePath"`
	BaseRef          string        `json:"baseRef,omitempty"`
	Status           string        `json:"status"`
	ReviewStatus     string        `json:"reviewStatus,omitempty"`
	ReviewOutput     string        `json:"reviewOutput,omitempty"`
	TestOutput       string        `json:"testOutput,omitempty"`
	ChangedFiles     []string      `json:"changedFiles,omitempty"`
	MergeError       string        `json:"mergeError,omitempty"`
	Error            string        `json:"error,omitempty"`
	ResumeID         string        `json:"resumeId,omitempty"`
	CheckpointState  string        `json:"checkpointState,omitempty"`
	Attempts         int           `json:"attempts,omitempty"`
	PartialOutput    string        `json:"partialOutput,omitempty"`
	PromptTokens     int           `json:"promptTokens,omitempty"`
	CompletionTokens int           `json:"completionTokens,omitempty"`
	TotalTokens      int           `json:"totalTokens,omitempty"`
	CostUSD          float64       `json:"costUsd,omitempty"`
	Turns            int           `json:"turns,omitempty"`
	CreatedAt        time.Time     `json:"createdAt"`
	UpdatedAt        time.Time     `json:"updatedAt"`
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
