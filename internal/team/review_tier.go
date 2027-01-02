package team

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ReviewTier classifies a branch change for risk-based review routing.
type ReviewTier int

const (
	// Tier0: documentation-only changes.
	Tier0 ReviewTier = 0
	// Tier1: regular source changes with all verification passing.
	Tier1 ReviewTier = 1
	// Tier2: security/auth/migration/CI/test/large changes that never merge
	// automatically and require human approval via the Morning Digest.
	Tier2 ReviewTier = 2
)

// Tier thresholds for size-based escalation.
const (
	Tier2DiffLines = 500
	Tier2Files     = 20
	LowConfidence  = 0.7
)

func (t ReviewTier) String() string {
	switch t {
	case Tier0:
		return "tier0"
	case Tier1:
		return "tier1"
	default:
		return "tier2"
	}
}

var docExts = map[string]bool{".md": true, ".mdx": true, ".rst": true, ".adoc": true}

// isDocOnlyPath reports whether a changed path is documentation-only.
func isDocOnlyPath(name string) bool {
	name = filepath.ToSlash(strings.TrimSpace(name))
	if name == "" {
		return false
	}
	low := strings.ToLower(name)
	base := strings.ToLower(pathBase(name))
	switch base {
	case "readme", "license", "licence", "changelog", "contributing", "notice", "authors":
		return true
	}
	if strings.HasPrefix(low, "docs/") || strings.Contains(low, "/docs/") {
		return true
	}
	return docExts[strings.ToLower(filepath.Ext(base))]
}

// sensitiveReviewPath reports whether a path touches security, auth,
// migrations, CI, tests, dependency manifests or infrastructure.
func sensitiveReviewPath(name string) bool {
	name = filepath.ToSlash(strings.TrimSpace(name))
	if name == "" {
		return false
	}
	low := strings.ToLower(name)
	base := strings.ToLower(pathBase(low))
	if isProtectedTestPath(low) {
		return true
	}
	if strings.HasPrefix(low, ".github/") || strings.HasPrefix(low, ".gitlab/") || strings.HasPrefix(low, ".forge/") {
		return true
	}
	switch base {
	case "dockerfile", "jenkinsfile", "go.mod", "go.sum", "package.json", "package-lock.json",
		"pnpm-lock.yaml", "yarn.lock", "cargo.toml", "cargo.lock", "pyproject.toml", "requirements.txt",
		"makefile", ".gitlab-ci.yml", ".dockerignore":
		return true
	}
	segments := strings.Split(low, "/")
	for _, seg := range segments {
		switch seg {
		case "auth", "authn", "authz", "security", "crypto", "secrets", "migrations", "migration", "ci", "terraform", "k8s", "helm", "deploy", "deployment":
			return true
		}
	}
	for _, ext := range []string{".sql", ".tf", ".tfvars", ".pem", ".key", ".env", ".yaml", ".yml"} {
		if strings.HasSuffix(base, ext) {
			return true
		}
	}
	return false
}

func countDiffLines(diff string) int {
	n := 0
	for _, line := range strings.Split(diff, "\n") {
		if strings.HasPrefix(line, "+++") || strings.HasPrefix(line, "---") || strings.HasPrefix(line, "diff --git") {
			continue
		}
		if strings.HasPrefix(line, "+") || strings.HasPrefix(line, "-") {
			n++
		}
	}
	return n
}

// ClassifyReviewRisk routes a branch to Tier 0/1/2 from changed paths and diff
// size. Any sensitive path or oversize diff escalates to Tier 2.
func ClassifyReviewRisk(changedFiles []string, diff string) (ReviewTier, string) {
	if len(changedFiles) == 0 {
		return Tier1, "no changed files recorded"
	}
	var sensitive []string
	for _, f := range changedFiles {
		if sensitiveReviewPath(f) {
			sensitive = append(sensitive, filepath.ToSlash(f))
		}
	}
	if len(sensitive) > 0 {
		return Tier2, "sensitive paths: " + strings.Join(sensitive, ", ")
	}
	if len(changedFiles) > Tier2Files {
		return Tier2, fmt.Sprintf("large change: %d files", len(changedFiles))
	}
	if lines := countDiffLines(diff); lines > Tier2DiffLines {
		return Tier2, fmt.Sprintf("large diff: %d changed lines", lines)
	}
	allDocs := true
	for _, f := range changedFiles {
		if !isDocOnlyPath(f) {
			allDocs = false
			break
		}
	}
	if allDocs {
		return Tier0, "documentation only"
	}
	return Tier1, "regular source change"
}

var confidenceRe = regexp.MustCompile(`(?i)(?:confidence|置信度)\s*[:=]\s*([0-9]+(?:\.[0-9]+)?)\s*(%?)`)

// ReviewConfidenceLow reports whether the reviewer expressed low confidence
// (explicit phrase or a numeric confidence below LowConfidence). Absence of a
// confidence marker is treated as LOW confidence (route to human review),
// because the review prompt requires an explicit CONFIDENCE line and omitting
// it must not auto-merge.
func ReviewConfidenceLow(output string) bool {
	low := strings.ToLower(output)
	if strings.Contains(low, "low confidence") || strings.Contains(output, "低置信度") || strings.Contains(low, "confidence: low") {
		return true
	}
	m := confidenceRe.FindStringSubmatch(output)
	if len(m) < 2 {
		return true
	}
	v, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return true
	}
	if len(m) > 2 && m[2] == "%" {
		v /= 100
	}
	return v < LowConfidence
}

// Morning Digest statuses.
const (
	DigestPending      = "pending"
	DigestApproved     = "approved"
	DigestRejected     = "rejected"
	DigestMerged       = "merged"
	DigestRolledBack   = "rolled-back"
	DigestMergeBlocked = "merge-blocked"
)

// DigestEntry is one branch awaiting human review in the Morning Digest.
type DigestEntry struct {
	ID           string    `json:"id"`
	TeamID       string    `json:"teamId,omitempty"`
	Worker       string    `json:"worker"`
	WorkerID     string    `json:"workerId,omitempty"`
	MissionID    string    `json:"missionId,omitempty"`
	Goal         string    `json:"goal,omitempty"`
	Branch       string    `json:"branch"`
	WorktreePath string    `json:"worktreePath,omitempty"`
	RepoRoot     string    `json:"repoRoot,omitempty"`
	Tier         string    `json:"tier"`
	Reason       string    `json:"reason,omitempty"`
	ChangedFiles []string  `json:"changedFiles,omitempty"`
	ReviewStatus string    `json:"reviewStatus,omitempty"`
	ReviewOutput string    `json:"reviewOutput,omitempty"`
	TestOutput   string    `json:"testOutput,omitempty"`
	Status       string    `json:"status"`
	DecisionNote string    `json:"decisionNote,omitempty"`
	MergeCommit  string    `json:"mergeCommit,omitempty"`
	CreatedAt    time.Time `json:"createdAt"`
	UpdatedAt    time.Time `json:"updatedAt"`
}

type digestFile struct {
	Entries []DigestEntry `json:"entries"`
}

// DigestStore persists the Morning Digest queue atomically at
// <dataDir>/team/morning-digest.json. Every instance pointing at the same path
// shares one package-level lock so concurrent Coordinators (TeamCoordinator
// builds fresh ones) cannot lose read-modify-write updates.
type DigestStore struct {
	mu   sync.Mutex
	Path string
}

var digestPathLocks sync.Map // cleaned path -> *sync.Mutex

func (s *DigestStore) lock() *sync.Mutex {
	key := filepath.Clean(s.Path)
	m, _ := digestPathLocks.LoadOrStore(key, &sync.Mutex{})
	return m.(*sync.Mutex)
}

// NewDigestStore returns a store rooted at dataDir.
func NewDigestStore(dataDir string) *DigestStore {
	if strings.TrimSpace(dataDir) == "" {
		dataDir = "."
	}
	return &DigestStore{Path: filepath.Join(dataDir, "team", "morning-digest.json")}
}

func (s *DigestStore) load() ([]DigestEntry, error) {
	raw, err := os.ReadFile(s.Path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var f digestFile
	if err := jsonUnmarshal(raw, &f); err != nil {
		return nil, err
	}
	return f.Entries, nil
}

func (s *DigestStore) save(entries []DigestEntry) error {
	if err := os.MkdirAll(filepath.Dir(s.Path), 0o700); err != nil {
		return err
	}
	raw, err := jsonMarshalIndent(digestFile{Entries: entries}, "", "  ")
	if err != nil {
		return err
	}
	tmpFile, err := os.CreateTemp(filepath.Dir(s.Path), ".morning-digest-*.tmp")
	if err != nil {
		return err
	}
	tmp := tmpFile.Name()
	if _, err := tmpFile.Write(append(raw, '\n')); err != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := tmpFile.Chmod(0o600); err != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, s.Path)
}

// Add inserts or updates an entry by ID (pending by default).
func (s *DigestStore) Add(entry DigestEntry) (*DigestEntry, error) {
	mu := s.lock()
	mu.Lock()
	defer mu.Unlock()
	if strings.TrimSpace(entry.ID) == "" {
		entry.ID = fmt.Sprintf("digest-%d", time.Now().UnixNano())
	}
	if entry.Status == "" {
		entry.Status = DigestPending
	}
	now := time.Now().UTC()
	entries, err := s.load()
	if err != nil {
		return nil, err
	}
	updated := false
	for i := range entries {
		if entries[i].ID == entry.ID {
			entry.CreatedAt = entries[i].CreatedAt
			if entry.CreatedAt.IsZero() {
				entry.CreatedAt = now
			}
			entry.UpdatedAt = now
			entries[i] = entry
			updated = true
			break
		}
	}
	if !updated {
		if entry.CreatedAt.IsZero() {
			entry.CreatedAt = now
		}
		entry.UpdatedAt = now
		entries = append(entries, entry)
	}
	if err := s.save(entries); err != nil {
		return nil, err
	}
	cp := entry
	return &cp, nil
}

// List returns every digest entry ordered by creation time.
func (s *DigestStore) List() ([]DigestEntry, error) {
	mu := s.lock()
	mu.Lock()
	defer mu.Unlock()
	entries, err := s.load()
	if err != nil {
		return nil, err
	}
	sortDigestEntries(entries)
	return entries, nil
}

// Pending returns entries still awaiting human review.
func (s *DigestStore) Pending() ([]DigestEntry, error) {
	entries, err := s.List()
	if err != nil {
		return nil, err
	}
	out := entries[:0]
	for _, e := range entries {
		if e.Status == DigestPending {
			out = append(out, e)
		}
	}
	return out, nil
}

// Update transitions an entry's status with an optional note.
func (s *DigestStore) Update(id, status, note string) (*DigestEntry, error) {
	mu := s.lock()
	mu.Lock()
	defer mu.Unlock()
	entries, err := s.load()
	if err != nil {
		return nil, err
	}
	for i := range entries {
		if entries[i].ID != id {
			continue
		}
		entries[i].Status = status
		if note != "" {
			entries[i].DecisionNote = note
		}
		entries[i].UpdatedAt = time.Now().UTC()
		if err := s.save(entries); err != nil {
			return nil, err
		}
		cp := entries[i]
		return &cp, nil
	}
	return nil, fmt.Errorf("digest entry %q not found", id)
}

// Transition atomically updates an entry's status only when its current status
// is one of fromStatuses. It is the compare-and-swap used by human approval and
// rollback so two concurrent decisions cannot both win.
func (s *DigestStore) Transition(id string, fromStatuses []string, status, note string) (*DigestEntry, error) {
	return s.TransitionFields(id, fromStatuses, status, note, nil)
}

// TransitionFields is Transition plus an optional mutation applied in the same
// locked read-modify-write, so fields such as MergeCommit are persisted
// atomically with the status change.
func (s *DigestStore) TransitionFields(id string, fromStatuses []string, status, note string, apply func(*DigestEntry)) (*DigestEntry, error) {
	mu := s.lock()
	mu.Lock()
	defer mu.Unlock()
	entries, err := s.load()
	if err != nil {
		return nil, err
	}
	for i := range entries {
		if entries[i].ID != id {
			continue
		}
		allowed := false
		for _, from := range fromStatuses {
			if entries[i].Status == from {
				allowed = true
				break
			}
		}
		if !allowed {
			return nil, fmt.Errorf("digest entry %q status=%s, want one of %v", id, entries[i].Status, fromStatuses)
		}
		entries[i].Status = status
		if note != "" {
			entries[i].DecisionNote = note
		}
		if apply != nil {
			apply(&entries[i])
		}
		entries[i].UpdatedAt = time.Now().UTC()
		if err := s.save(entries); err != nil {
			return nil, err
		}
		cp := entries[i]
		return &cp, nil
	}
	return nil, fmt.Errorf("digest entry %q not found", id)
}

// RenderMorningDigest renders the pending queue as a compact Markdown summary.
func RenderMorningDigest(entries []DigestEntry) string {
	var sb strings.Builder
	sb.WriteString("# Morning Digest\n\n")
	pending := 0
	for _, e := range entries {
		if e.Status != DigestPending {
			continue
		}
		pending++
		fmt.Fprintf(&sb, "- [%s] %s (%s) tier=%s reason=%s branch=%s files=%s\n",
			e.ID, e.Worker, e.MissionID, e.Tier, e.Reason, e.Branch, strings.Join(e.ChangedFiles, ", "))
	}
	if pending == 0 {
		sb.WriteString("No branches awaiting review.\n")
	}
	return sb.String()
}
