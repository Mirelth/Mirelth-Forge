package session

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/textutil"
)

// Workspace Progress Ledger (v1.2 pillar 2.1) is the cross-session single
// source of truth for a workspace's active task. It lives under the data dir
// keyed by projectMemoryKey so it never dirties the user's repository:
//
//	<dataDir>/workspaces/<projectKey>/progress.md
//	<dataDir>/workspaces/<projectKey>/progress-archive/<YYYY-MM-DD>-<slug>.md
//
// An optional mirror at <cwd>/.forge/progress.md is written only when the
// caller opts in and confirms workspace trust.
const (
	// ProgressBudgetBytes is the hard byte budget for the active ledger and
	// its archive snapshot. Older trail entries and details are trimmed first.
	ProgressBudgetBytes = 6 * 1024

	ProgressLedgerTitle = "# Workspace Progress Ledger"

	ProgressSectionGoal      = "Active Goal"
	ProgressSectionChecklist = "Progress & Checklist"
	ProgressSectionFindings  = "Key Findings & Decisions"
	ProgressSectionBlockers  = "Blockers & Next Action"
	ProgressSectionTrail     = "Session Trail"

	ProgressStatusActive   = "active"
	ProgressStatusDone     = "done"
	ProgressStatusArchived = "archived"

	ProgressStateTodo  = "todo"
	ProgressStateDoing = "doing"
	ProgressStateDone  = "done"

	// ProgressEnvHeadless, ProgressEnvEval, ProgressEnvHarbor and
	// ProgressUsageJSONEnv identify non-interactive/stateless runs where
	// workspace progress auto-injection and auto-writes stay disabled.
	ProgressEnvHeadless   = "FORGE_HEADLESS"
	ProgressEnvEval       = "FORGE_EVAL"
	ProgressEnvHarbor     = "FORGE_HARBOR"
	ProgressUsageJSONEnv  = "FORGE_USAGE_JSON"
	ProgressEvalModeEnv   = "FORGE_EVAL_MODE"
	ProgressHarborTaskEnv = "HARBOR_TASK_ID"

	// ProgressModeEnv explicitly overrides automatic ledger enablement.
	ProgressModeEnv = "FORGE_PROGRESS_LEDGER"
)

var (
	// ErrProgressNotFound reports that no active ledger exists for the workspace.
	ErrProgressNotFound = errors.New("工作区进度账本不存在")
	// ErrProgressMirrorUntrusted reports that mirroring was requested without
	// the caller confirming workspace trust.
	ErrProgressMirrorUntrusted = errors.New("工作区未受信任，拒绝写入进度账本镜像")
)

// ProgressChecklistItem is one entry of the "Progress & Checklist" section.
type ProgressChecklistItem struct {
	State string // done | doing | todo
	ID    string // optional task id rendered as (t1)
	Text  string
}

// ProgressTrailEntry is one line of the "Session Trail" section.
type ProgressTrailEntry struct {
	At      time.Time
	Session string
	Text    string
}

// ProgressLedger is the parsed five-section Workspace Progress Ledger.
type ProgressLedger struct {
	Updated    time.Time
	Status     string
	Slug       string
	ActiveGoal []string
	Checklist  []ProgressChecklistItem
	Findings   []string
	Blockers   []string
	Trail      []ProgressTrailEntry
}

// ProgressOptions controls a ledger write.
type ProgressOptions struct {
	// Mirror enables the optional <cwd>/.forge/progress.md mirror.
	Mirror bool
	// WorkspaceTrusted must be true for the mirror to be written; callers
	// enforce workspace trust before opting in.
	WorkspaceTrusted bool
	// Now overrides the clock (tests). Zero means time.Now().
	Now time.Time
}

// ProgressPatch describes incremental modifications for UpdateProgress.
// Nil pointer/slice fields leave their section untouched; a non-nil empty
// slice replaces the section with an empty one.
type ProgressPatch struct {
	ActiveGoal  *string
	Checklist   []ProgressChecklistItem
	Findings    []string
	Blockers    []string
	AddFindings []string
	AddBlockers []string
	Status      string
	Slug        string
	Session     string
	Trail       string
}

// ProgressCheckpoint is a checkpoint write that appends a trail entry and may
// also refresh goal/checklist/findings/blockers in the same atomic write.
type ProgressCheckpoint struct {
	Session     string
	Summary     string
	ActiveGoal  *string
	Checklist   []ProgressChecklistItem
	Findings    []string
	Blockers    []string
	AddFindings []string
	AddBlockers []string
	Status      string
	Slug        string
}

// ProgressDir returns <dataDir>/workspaces/<projectKey> or "" when dataDir or
// cwd is empty.
func ProgressDir(dataDir, cwd string) string {
	if dataDir == "" || cwd == "" {
		return ""
	}
	return filepath.Join(dataDir, "workspaces", projectMemoryKey(cwd))
}

// ProgressArchiveDir returns <dataDir>/workspaces/<projectKey>/progress-archive.
func ProgressArchiveDir(dataDir, cwd string) string {
	dir := ProgressDir(dataDir, cwd)
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, "progress-archive")
}

// ProgressPaths returns the active ledger path and the optional mirror path.
func ProgressPaths(dataDir, cwd string) (activePath, mirrorPath string) {
	dir := ProgressDir(dataDir, cwd)
	if dir == "" {
		return "", ""
	}
	return filepath.Join(dir, "progress.md"), filepath.Join(cwd, ".forge", "progress.md")
}

// ProgressMirrorPath returns <cwd>/.forge/progress.md, or "" when cwd is empty.
func ProgressMirrorPath(cwd string) string {
	if cwd == "" {
		return ""
	}
	return filepath.Join(cwd, ".forge", "progress.md")
}

// ProgressStatelessMode reports whether the process runs in a headless, eval
// or Harbor mode where workspace progress auto-injection and auto-writes are
// disabled by default.
func ProgressStatelessMode() bool {
	return progressStatelessFrom(os.Getenv)
}

func progressStatelessFrom(getenv func(string) string) bool {
	for _, key := range []string{ProgressEnvHeadless, ProgressEnvEval, ProgressEnvHarbor} {
		if enabled, ok := progressToggle(getenv(key)); ok && enabled {
			return true
		}
	}
	for _, key := range []string{ProgressEvalModeEnv, ProgressUsageJSONEnv, ProgressHarborTaskEnv} {
		if strings.TrimSpace(getenv(key)) != "" {
			return true
		}
	}
	return false
}

// ProgressAutoEnabled reports whether automatic workspace progress ledger
// behaviors (resume injection, goal/todo/compact sync) may run. An explicit
// FORGE_PROGRESS_LEDGER=1/true/yes/on override wins; otherwise stateless modes
// and non-interactive runs stay disabled.
func ProgressAutoEnabled(interactive bool) bool {
	return progressAutoEnabledFrom(os.Getenv, interactive)
}

func progressAutoEnabledFrom(getenv func(string) string, interactive bool) bool {
	if enabled, ok := progressToggle(getenv(ProgressModeEnv)); ok {
		return enabled
	}
	if progressStatelessFrom(getenv) {
		return false
	}
	return interactive
}

func progressToggle(raw string) (enabled, ok bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true, true
	case "0", "false", "no", "off":
		return false, true
	}
	return false, false
}

// ProgressExists reports whether an active ledger file exists for the workspace.
func ProgressExists(dataDir, cwd string) bool {
	active, _ := ProgressPaths(dataDir, cwd)
	return active != "" && fileExists(active)
}

// LoadProgress reads and parses the active ledger. It returns
// ErrProgressNotFound when no active file exists.
func LoadProgress(dataDir, cwd string) (*ProgressLedger, error) {
	active, _ := ProgressPaths(dataDir, cwd)
	if active == "" {
		return nil, fmt.Errorf("未设置数据目录或工作目录")
	}
	return loadProgressFile(active)
}

func loadProgressFile(path string) (*ProgressLedger, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, ErrProgressNotFound
		}
		return nil, err
	}
	return ParseProgress(string(raw)), nil
}

// ParseProgress parses the five-section Markdown template leniently; missing
// sections or metadata produce zero-valued fields.
func ParseProgress(content string) *ProgressLedger {
	l := &ProgressLedger{Status: ProgressStatusActive}
	content = strings.ReplaceAll(content, "\r\n", "\n")
	section := ""
	for _, line := range strings.Split(content, "\n") {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "## ") {
			section = normalizeProgressHeading(strings.TrimSpace(strings.TrimPrefix(trimmed, "## ")))
			continue
		}
		if strings.HasPrefix(trimmed, "# ") {
			continue
		}
		if section == "" {
			if trimmed != "" {
				parseProgressMetaLine(trimmed, l)
			}
			continue
		}
		if trimmed == "" {
			continue
		}
		switch section {
		case ProgressSectionGoal:
			appendProgressLine(&l.ActiveGoal, trimmed)
		case ProgressSectionChecklist:
			if item, ok := parseProgressChecklistLine(trimmed); ok {
				l.Checklist = append(l.Checklist, item)
			}
		case ProgressSectionFindings:
			if isProgressTrimMarker(trimmed) {
				continue
			}
			appendProgressLine(&l.Findings, trimmed)
		case ProgressSectionBlockers:
			if isProgressTrimMarker(trimmed) {
				continue
			}
			appendProgressLine(&l.Blockers, trimmed)
		case ProgressSectionTrail:
			if entry, ok := parseProgressTrailLine(trimmed); ok {
				l.Trail = append(l.Trail, entry)
			}
		}
	}
	if strings.TrimSpace(l.Status) == "" {
		l.Status = ProgressStatusActive
	}
	return l
}

func normalizeProgressHeading(heading string) string {
	low := strings.ToLower(strings.TrimSpace(heading))
	switch low {
	case "active goal", "goal":
		return ProgressSectionGoal
	case "progress & checklist", "progress and checklist", "checklist":
		return ProgressSectionChecklist
	case "key findings & decisions", "key findings and decisions", "key findings", "findings":
		return ProgressSectionFindings
	case "blockers & next action", "blockers and next action", "blockers", "next action":
		return ProgressSectionBlockers
	case "session trail", "trail":
		return ProgressSectionTrail
	}
	return heading
}

func parseProgressMetaLine(line string, l *ProgressLedger) {
	if !strings.Contains(line, ":") {
		return
	}
	for _, part := range strings.Split(line, "|") {
		kv := strings.SplitN(part, ":", 2)
		if len(kv) != 2 {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(kv[0]))
		val := strings.TrimSpace(kv[1])
		switch key {
		case "updated":
			if t, err := time.Parse(time.RFC3339, val); err == nil {
				l.Updated = t
			} else if t, err := time.Parse("2006-01-02", val); err == nil {
				l.Updated = t
			}
		case "status":
			if val != "" {
				l.Status = val
			}
		case "slug":
			l.Slug = val
		}
	}
}

var progressBulletPrefixRe = regexp.MustCompile(`^[-*•]\s+`)

func stripProgressBullet(line string) string {
	line = strings.TrimSpace(line)
	return strings.TrimSpace(progressBulletPrefixRe.ReplaceAllString(line, ""))
}

func appendProgressLine(dst *[]string, line string) {
	line = stripProgressBullet(line)
	if line != "" {
		*dst = append(*dst, line)
	}
}

func isProgressTrimMarker(line string) bool {
	trimmed := strings.TrimSpace(stripProgressBullet(line))
	return strings.HasPrefix(trimmed, "…(") || strings.HasPrefix(trimmed, "...(")
}

var progressChecklistRe = regexp.MustCompile(`^[-*]\s+\[([ xX~])\]\s*(?:\(([^)]*)\)\s*)?(.*)$`)

func parseProgressChecklistLine(line string) (ProgressChecklistItem, bool) {
	m := progressChecklistRe.FindStringSubmatch(strings.TrimSpace(line))
	if m == nil {
		return ProgressChecklistItem{}, false
	}
	state := ProgressStateTodo
	switch m[1] {
	case "x", "X":
		state = ProgressStateDone
	case "~":
		state = ProgressStateDoing
	}
	text := strings.TrimSpace(m[3])
	if text == "" {
		return ProgressChecklistItem{}, false
	}
	return ProgressChecklistItem{State: state, ID: strings.TrimSpace(m[2]), Text: text}, true
}

func parseProgressTrailLine(line string) (ProgressTrailEntry, bool) {
	rest := stripProgressBullet(line)
	if rest == "" || strings.HasPrefix(rest, "…(") || strings.HasPrefix(rest, "...(") {
		return ProgressTrailEntry{}, false
	}
	var entry ProgressTrailEntry
	if len(rest) >= 10 && isProgressDate(rest[:10]) {
		if t, err := time.Parse("2006-01-02", rest[:10]); err == nil {
			entry.At = t
		}
		rest = strings.TrimSpace(rest[10:])
		if strings.HasPrefix(rest, "T") {
			if idx := strings.IndexAny(rest, " \t"); idx > 0 {
				if ts, err := time.Parse(time.RFC3339, rest[:idx]); err == nil {
					entry.At = ts
				}
				rest = strings.TrimSpace(rest[idx:])
			} else if ts, err := time.Parse(time.RFC3339, rest); err == nil {
				entry.At = ts
				rest = ""
			}
		}
	}
	if strings.HasPrefix(rest, "session=") {
		rest = strings.TrimPrefix(rest, "session=")
		if idx := strings.Index(rest, ":"); idx >= 0 {
			entry.Session = strings.TrimSpace(rest[:idx])
			rest = strings.TrimSpace(rest[idx+1:])
		} else {
			entry.Session = strings.TrimSpace(rest)
			rest = ""
		}
	}
	rest = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(rest), ":"))
	entry.Text = rest
	if entry.Text == "" && entry.Session == "" && entry.At.IsZero() {
		return ProgressTrailEntry{}, false
	}
	return entry, true
}

func isProgressDate(s string) bool {
	if len(s) != 10 || s[4] != '-' || s[7] != '-' {
		return false
	}
	for i, r := range s {
		if i == 4 || i == 7 {
			continue
		}
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// RenderProgress renders the ledger in the canonical five-section template.
func RenderProgress(l *ProgressLedger) string {
	if l == nil {
		l = &ProgressLedger{}
	}
	return renderProgressLedgerWithMarkers(l, progressTrimMarkers{})
}

type progressTrimMarkers struct {
	trail     int
	findings  int
	checklist int
	blockers  int
}

func renderProgressLedgerWithMarkers(l *ProgressLedger, m progressTrimMarkers) string {
	var sb strings.Builder
	sb.WriteString(ProgressLedgerTitle)
	sb.WriteString("\n")
	updated := l.Updated
	if updated.IsZero() {
		updated = time.Now().UTC()
	}
	status := strings.TrimSpace(l.Status)
	if status == "" {
		status = ProgressStatusActive
	}
	fmt.Fprintf(&sb, "Updated: %s | Status: %s | Slug: %s\n\n",
		updated.UTC().Format(time.RFC3339), singleLine(status), progressSlug(l))

	sb.WriteString("## " + ProgressSectionGoal + "\n")
	for _, line := range l.ActiveGoal {
		if line = singleLine(line); line != "" {
			sb.WriteString("- " + line + "\n")
		}
	}
	sb.WriteString("\n")

	sb.WriteString("## " + ProgressSectionChecklist + "\n")
	for _, item := range l.Checklist {
		text := singleLine(item.Text)
		if text == "" {
			continue
		}
		icon := " "
		switch item.State {
		case ProgressStateDone:
			icon = "x"
		case ProgressStateDoing:
			icon = "~"
		}
		if id := singleLine(item.ID); id != "" {
			fmt.Fprintf(&sb, "- [%s] (%s) %s\n", icon, id, text)
		} else {
			fmt.Fprintf(&sb, "- [%s] %s\n", icon, text)
		}
	}
	if m.checklist > 0 {
		fmt.Fprintf(&sb, "- …(trimmed %d earlier checklist items; see progress-archive/)\n", m.checklist)
	}
	sb.WriteString("\n")

	sb.WriteString("## " + ProgressSectionFindings + "\n")
	if m.findings > 0 {
		fmt.Fprintf(&sb, "- …(trimmed %d earlier findings; see progress-archive/)\n", m.findings)
	}
	for _, line := range l.Findings {
		if line = singleLine(line); line != "" {
			sb.WriteString("- " + line + "\n")
		}
	}
	sb.WriteString("\n")

	sb.WriteString("## " + ProgressSectionBlockers + "\n")
	if m.blockers > 0 {
		fmt.Fprintf(&sb, "- …(trimmed %d earlier blockers; see progress-archive/)\n", m.blockers)
	}
	for _, line := range l.Blockers {
		if line = singleLine(line); line != "" {
			sb.WriteString("- " + line + "\n")
		}
	}
	sb.WriteString("\n")

	sb.WriteString("## " + ProgressSectionTrail + "\n")
	if m.trail > 0 {
		fmt.Fprintf(&sb, "- …(trimmed %d older trail entries; see progress-archive/)\n", m.trail)
	}
	fallbackDate := updated.UTC()
	for _, entry := range l.Trail {
		text := singleLine(entry.Text)
		session := singleLine(entry.Session)
		if text == "" && session == "" {
			continue
		}
		at := entry.At
		if at.IsZero() {
			at = fallbackDate
		}
		if session != "" {
			fmt.Fprintf(&sb, "- %s session=%s: %s\n", at.UTC().Format("2006-01-02"), session, text)
		} else {
			fmt.Fprintf(&sb, "- %s: %s\n", at.UTC().Format("2006-01-02"), text)
		}
	}
	return sb.String()
}

func singleLine(s string) string {
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	return strings.TrimSpace(s)
}

var progressSlugInvalidRe = regexp.MustCompile(`[^a-z0-9]+`)

func sanitizeProgressSlug(raw string) string {
	raw = strings.ToLower(strings.TrimSpace(raw))
	raw = progressSlugInvalidRe.ReplaceAllString(raw, "-")
	raw = strings.Trim(raw, "-")
	if len(raw) > 48 {
		raw = strings.Trim(raw[:48], "-")
	}
	return raw
}

func progressSlug(l *ProgressLedger) string {
	if l == nil {
		return "progress"
	}
	if slug := sanitizeProgressSlug(l.Slug); slug != "" {
		return slug
	}
	for _, line := range l.ActiveGoal {
		if slug := sanitizeProgressSlug(line); slug != "" {
			if len(slug) > 32 {
				slug = strings.Trim(slug[:32], "-")
			}
			if slug != "" {
				return slug
			}
		}
	}
	return "progress"
}

func cloneProgressLedger(src *ProgressLedger) *ProgressLedger {
	if src == nil {
		return &ProgressLedger{}
	}
	dst := &ProgressLedger{
		Updated:    src.Updated,
		Status:     src.Status,
		Slug:       src.Slug,
		ActiveGoal: append([]string(nil), src.ActiveGoal...),
		Checklist:  append([]ProgressChecklistItem(nil), src.Checklist...),
		Findings:   append([]string(nil), src.Findings...),
		Blockers:   append([]string(nil), src.Blockers...),
		Trail:      append([]ProgressTrailEntry(nil), src.Trail...),
	}
	return dst
}

func normalizeProgressLines(lines []string) []string {
	out := make([]string, 0, len(lines))
	for _, line := range lines {
		normalized := strings.ReplaceAll(line, "\r\n", "\n")
		for _, part := range strings.Split(normalized, "\n") {
			if part = stripProgressBullet(part); part != "" {
				out = append(out, part)
			}
		}
	}
	return out
}

func normalizeProgressChecklist(items []ProgressChecklistItem) []ProgressChecklistItem {
	out := make([]ProgressChecklistItem, 0, len(items))
	for _, item := range items {
		state := strings.ToLower(strings.TrimSpace(item.State))
		switch state {
		case ProgressStateDone, ProgressStateDoing, ProgressStateTodo:
		default:
			state = ProgressStateTodo
		}
		text := singleLine(item.Text)
		if text == "" {
			continue
		}
		out = append(out, ProgressChecklistItem{
			State: state,
			ID:    singleLine(item.ID),
			Text:  text,
		})
	}
	return out
}

func normalizeProgressTrail(entries []ProgressTrailEntry) []ProgressTrailEntry {
	out := make([]ProgressTrailEntry, 0, len(entries))
	for _, entry := range entries {
		text := singleLine(entry.Text)
		session := singleLine(entry.Session)
		if text == "" && session == "" {
			continue
		}
		out = append(out, ProgressTrailEntry{At: entry.At, Session: session, Text: text})
	}
	return out
}

func redactProgressText(s string) string {
	out, _ := security.RedactSecrets(s)
	return out
}

func redactProgressLedger(l *ProgressLedger) *ProgressLedger {
	out := cloneProgressLedger(l)
	out.Status = redactProgressText(out.Status)
	out.Slug = redactProgressText(out.Slug)
	for i := range out.ActiveGoal {
		out.ActiveGoal[i] = redactProgressText(out.ActiveGoal[i])
	}
	for i := range out.Checklist {
		out.Checklist[i].ID = redactProgressText(out.Checklist[i].ID)
		out.Checklist[i].Text = redactProgressText(out.Checklist[i].Text)
	}
	for i := range out.Findings {
		out.Findings[i] = redactProgressText(out.Findings[i])
	}
	for i := range out.Blockers {
		out.Blockers[i] = redactProgressText(out.Blockers[i])
	}
	for i := range out.Trail {
		out.Trail[i].Session = redactProgressText(out.Trail[i].Session)
		out.Trail[i].Text = redactProgressText(out.Trail[i].Text)
	}
	return out
}

func prepareProgressLedger(src *ProgressLedger, now time.Time) *ProgressLedger {
	l := cloneProgressLedger(src)
	if now.IsZero() {
		now = time.Now()
	}
	l.Updated = now.UTC()
	if strings.TrimSpace(l.Status) == "" {
		l.Status = ProgressStatusActive
	}
	// Redact before line normalization so multi-line secrets (e.g. PEM blocks
	// embedded in a single field) are matched whole instead of being split.
	l = redactProgressLedger(l)
	l.ActiveGoal = normalizeProgressLines(l.ActiveGoal)
	l.Checklist = normalizeProgressChecklist(l.Checklist)
	l.Findings = normalizeProgressLines(l.Findings)
	l.Blockers = normalizeProgressLines(l.Blockers)
	l.Trail = normalizeProgressTrail(l.Trail)
	l = redactProgressLedger(l)
	if strings.TrimSpace(l.Slug) == "" {
		l.Slug = progressSlug(l)
	}
	l.Slug = progressSlug(l)
	return l
}

// fitProgressBudget renders l within maxBytes (default ProgressBudgetBytes) by
// trimming the oldest trail entries and details first. The result is always
// valid UTF-8 and never exceeds the budget.
func fitProgressBudget(src *ProgressLedger, maxBytes int) string {
	if maxBytes <= 0 {
		maxBytes = ProgressBudgetBytes
	}
	l := cloneProgressLedger(src)
	var markers progressTrimMarkers
	render := func() string {
		return renderProgressLedgerWithMarkers(l, markers)
	}
	out := render()
	for len(out) > maxBytes && len(l.Trail) > 0 {
		l.Trail = l.Trail[1:]
		markers.trail++
		out = render()
	}
	for len(out) > maxBytes && len(l.Findings) > 0 {
		l.Findings = l.Findings[1:]
		markers.findings++
		out = render()
	}
	for len(out) > maxBytes && len(l.Checklist) > 0 {
		idx := 0
		for i, item := range l.Checklist {
			if item.State == ProgressStateDone {
				idx = i
				break
			}
		}
		l.Checklist = append(l.Checklist[:idx], l.Checklist[idx+1:]...)
		markers.checklist++
		out = render()
	}
	for len(out) > maxBytes && len(l.Blockers) > 0 {
		l.Blockers = l.Blockers[1:]
		markers.blockers++
		out = render()
	}
	if len(out) > maxBytes {
		suffix := "\n…(trimmed to 6 KiB budget; see progress-archive/)\n"
		limit := maxBytes - len(suffix)
		if limit <= 0 {
			out, _ = textutil.TruncateBytes(out, maxBytes)
			if utf8.RuneCountInString(out) > 0 {
				// TruncateBytes already yields valid UTF-8.
				return out
			}
			return out
		}
		prefix, _ := textutil.TruncateBytes(out, limit)
		out = prefix + suffix
		if len(out) > maxBytes {
			out, _ = textutil.TruncateBytes(out, maxBytes)
		}
	}
	return out
}

// TrimProgress returns the parsed view of the ledger fitted to maxBytes along
// with the exact rendered bytes that would be persisted.
func TrimProgress(l *ProgressLedger, maxBytes int) (*ProgressLedger, string) {
	if maxBytes <= 0 {
		maxBytes = ProgressBudgetBytes
	}
	content := fitProgressBudget(l, maxBytes)
	return ParseProgress(content), content
}

// SaveProgress normalizes, redacts, trims to the 6 KiB budget, and atomically
// writes the ledger under the workspace cross-process lock.
func SaveProgress(dataDir, cwd string, ledger *ProgressLedger, opts ProgressOptions) error {
	if err := validateProgressOptions(dataDir, cwd, opts); err != nil {
		return err
	}
	wsDir := ProgressDir(dataDir, cwd)
	unlock, err := lockProgressWorkspace(wsDir)
	if err != nil {
		return err
	}
	defer unlock()
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	_, err = saveProgressLocked(dataDir, cwd, ledger, opts, now)
	return err
}

func validateProgressOptions(dataDir, cwd string, opts ProgressOptions) error {
	if dataDir == "" || cwd == "" {
		return fmt.Errorf("未设置数据目录或工作目录")
	}
	if opts.Mirror && !opts.WorkspaceTrusted {
		return ErrProgressMirrorUntrusted
	}
	return nil
}

func lockProgressWorkspace(wsDir string) (func(), error) {
	if err := os.MkdirAll(wsDir, 0o700); err != nil {
		return nil, err
	}
	return lockSessionDir(wsDir)
}

func saveProgressLocked(dataDir, cwd string, ledger *ProgressLedger, opts ProgressOptions, now time.Time) (*ProgressLedger, error) {
	prepared := prepareProgressLedger(ledger, now)
	content := fitProgressBudget(prepared, ProgressBudgetBytes)
	activePath, _ := ProgressPaths(dataDir, cwd)
	if err := writeFileAtomic(activePath, []byte(content), 0o600); err != nil {
		return nil, err
	}
	if opts.Mirror {
		if err := writeProgressMirror(cwd, []byte(content)); err != nil {
			return nil, fmt.Errorf("进度账本镜像写入失败: %w", err)
		}
	}
	return ParseProgress(content), nil
}

// UpdateProgress applies an incremental patch atomically under the workspace
// lock, creating the ledger when missing.
func UpdateProgress(dataDir, cwd string, patch ProgressPatch, opts ProgressOptions) (*ProgressLedger, error) {
	if err := validateProgressOptions(dataDir, cwd, opts); err != nil {
		return nil, err
	}
	wsDir := ProgressDir(dataDir, cwd)
	unlock, err := lockProgressWorkspace(wsDir)
	if err != nil {
		return nil, err
	}
	defer unlock()
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	return updateProgressLocked(dataDir, cwd, patch, opts, now)
}

func updateProgressLocked(dataDir, cwd string, patch ProgressPatch, opts ProgressOptions, now time.Time) (*ProgressLedger, error) {
	activePath, _ := ProgressPaths(dataDir, cwd)
	l, err := loadProgressFile(activePath)
	if err != nil {
		if !errors.Is(err, ErrProgressNotFound) {
			return nil, err
		}
		l = &ProgressLedger{Status: ProgressStatusActive}
	}
	if patch.ActiveGoal != nil {
		l.ActiveGoal = normalizeProgressLines([]string{*patch.ActiveGoal})
	}
	if patch.Checklist != nil {
		l.Checklist = patch.Checklist
	}
	if patch.Findings != nil {
		l.Findings = patch.Findings
	}
	if patch.Blockers != nil {
		l.Blockers = patch.Blockers
	}
	if len(patch.AddFindings) > 0 {
		l.Findings = append(l.Findings, patch.AddFindings...)
	}
	if len(patch.AddBlockers) > 0 {
		l.Blockers = append(l.Blockers, patch.AddBlockers...)
	}
	if strings.TrimSpace(patch.Status) != "" {
		l.Status = patch.Status
	}
	if strings.TrimSpace(patch.Slug) != "" {
		l.Slug = patch.Slug
	}
	if strings.TrimSpace(patch.Trail) != "" || strings.TrimSpace(patch.Session) != "" {
		l.Trail = append(l.Trail, ProgressTrailEntry{
			At:      now.UTC(),
			Session: singleLine(patch.Session),
			Text:    singleLine(patch.Trail),
		})
	}
	return saveProgressLocked(dataDir, cwd, l, opts, now)
}

// CheckpointProgress appends a trail entry and optional section updates in one
// atomic write.
func CheckpointProgress(dataDir, cwd string, cp ProgressCheckpoint, opts ProgressOptions) (*ProgressLedger, error) {
	return UpdateProgress(dataDir, cwd, ProgressPatch{
		ActiveGoal:  cp.ActiveGoal,
		Checklist:   cp.Checklist,
		Findings:    cp.Findings,
		Blockers:    cp.Blockers,
		AddFindings: cp.AddFindings,
		AddBlockers: cp.AddBlockers,
		Status:      cp.Status,
		Slug:        cp.Slug,
		Session:     cp.Session,
		Trail:       cp.Summary,
	}, opts)
}

// ArchiveProgress atomically writes the active ledger to
// <dataDir>/workspaces/<projectKey>/progress-archive/<YYYY-MM-DD>-<slug>.md,
// removes the active file and any mirror, and returns the archive path.
func ArchiveProgress(dataDir, cwd string, opts ProgressOptions) (string, error) {
	if err := validateProgressOptions(dataDir, cwd, opts); err != nil {
		return "", err
	}
	wsDir := ProgressDir(dataDir, cwd)
	unlock, err := lockProgressWorkspace(wsDir)
	if err != nil {
		return "", err
	}
	defer unlock()
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	now = now.UTC()
	activePath, mirrorPath := ProgressPaths(dataDir, cwd)
	l, err := loadProgressFile(activePath)
	if err != nil {
		return "", err
	}
	l.Status = ProgressStatusArchived
	prepared := prepareProgressLedger(l, now)
	content := fitProgressBudget(prepared, ProgressBudgetBytes)
	archiveDir := ProgressArchiveDir(dataDir, cwd)
	if err := os.MkdirAll(archiveDir, 0o700); err != nil {
		return "", err
	}
	base := now.Format("2006-01-02") + "-" + progressSlug(prepared)
	archivePath := uniqueProgressArchivePath(archiveDir, base)
	if err := writeFileAtomic(archivePath, []byte(content), 0o600); err != nil {
		return "", err
	}
	if err := os.Remove(activePath); err != nil && !os.IsNotExist(err) {
		return archivePath, err
	}
	if mirrorPath != "" {
		if info, err := os.Lstat(mirrorPath); err == nil && info.Mode().IsRegular() {
			_ = os.Remove(mirrorPath)
		}
	}
	return archivePath, nil
}

func uniqueProgressArchivePath(dir, base string) string {
	candidate := filepath.Join(dir, base+".md")
	for i := 2; fileExists(candidate); i++ {
		candidate = filepath.Join(dir, fmt.Sprintf("%s-%d.md", base, i))
	}
	return candidate
}

// ProgressSummary returns a compact, bounded resume hint for the active
// ledger, or "" when no active ledger exists.
func ProgressSummary(dataDir, cwd string, maxBytes int) string {
	l, err := LoadProgress(dataDir, cwd)
	if err != nil {
		return ""
	}
	if maxBytes <= 0 {
		maxBytes = 1024
	}
	activePath, _ := ProgressPaths(dataDir, cwd)
	status := strings.TrimSpace(l.Status)
	if status == "" {
		status = ProgressStatusActive
	}
	var sb strings.Builder
	sb.WriteString(ProgressLedgerTitle + "\n")
	fmt.Fprintf(&sb, "Path: %s\n", activePath)
	fmt.Fprintf(&sb, "Status: %s | Slug: %s\n", singleLine(status), progressSlug(l))
	if len(l.ActiveGoal) > 0 {
		fmt.Fprintf(&sb, "Goal: %s\n", singleLine(strings.Join(l.ActiveGoal, " ")))
	}
	done, total := 0, len(l.Checklist)
	for _, item := range l.Checklist {
		if item.State == ProgressStateDone {
			done++
		}
	}
	if total > 0 {
		fmt.Fprintf(&sb, "Checklist: %d/%d done\n", done, total)
		for _, item := range l.Checklist {
			if item.State != ProgressStateDone {
				fmt.Fprintf(&sb, "Next todo: [%s] %s\n", item.State, singleLine(item.Text))
				break
			}
		}
	}
	if len(l.Findings) > 0 {
		fmt.Fprintf(&sb, "Key finding: %s\n", singleLine(l.Findings[len(l.Findings)-1]))
	}
	if len(l.Blockers) > 0 {
		fmt.Fprintf(&sb, "Next action: %s\n", singleLine(strings.Join(l.Blockers, " / ")))
	}
	if len(l.Trail) > 0 {
		last := l.Trail[len(l.Trail)-1]
		fmt.Fprintf(&sb, "Last trail: %s\n", singleLine(last.Text))
	}
	summary := sb.String()
	if len(summary) > maxBytes {
		if maxBytes <= 3 {
			trimmed, _ := textutil.TruncateBytes(summary, maxBytes)
			return trimmed
		}
		prefix, _ := textutil.TruncateBytes(summary, maxBytes-3)
		summary = prefix + "…"
	}
	return summary
}

func writeProgressMirror(cwd string, content []byte) error {
	if cwd == "" {
		return nil
	}
	forgeDir := filepath.Join(cwd, ".forge")
	if info, err := os.Lstat(forgeDir); err == nil {
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("拒绝写入符号链接目录: %s", forgeDir)
		}
		if !info.IsDir() {
			return fmt.Errorf("镜像目录不是目录: %s", forgeDir)
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.MkdirAll(forgeDir, 0o700); err != nil {
		return err
	}
	if err := ensureProgressMirrorIgnored(forgeDir); err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(forgeDir, "progress.md"), content, 0o600)
}

func ensureProgressMirrorIgnored(forgeDir string) error {
	gitignorePath := filepath.Join(forgeDir, ".gitignore")
	raw, err := os.ReadFile(gitignorePath)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	content := strings.ReplaceAll(string(raw), "\r\n", "\n")
	for _, line := range strings.Split(content, "\n") {
		switch strings.TrimSpace(line) {
		case "progress.md", "/progress.md", ".forge/", "/.forge/", "*":
			return nil
		}
	}
	if content != "" && !strings.HasSuffix(content, "\n") {
		content += "\n"
	}
	content += "progress.md\n"
	return writeFileAtomic(gitignorePath, []byte(content), 0o600)
}

func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("拒绝写入符号链接文件: %s", path)
	}
	f, err := os.CreateTemp(dir, ".progress-*.tmp")
	if err != nil {
		return err
	}
	tmpName := f.Name()
	cleanup := func() {
		_ = f.Close()
		_ = os.Remove(tmpName)
	}
	if err := f.Chmod(perm); err != nil {
		cleanup()
		return err
	}
	if _, err := f.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := f.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if d, err := os.Open(dir); err == nil {
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}
