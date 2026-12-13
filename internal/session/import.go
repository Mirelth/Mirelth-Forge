package session

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/security"
)

// ImportSource identifies an external agent whose session transcripts can be
// imported into Forge.
type ImportSource string

const (
	SourceClaudeCode ImportSource = "claude-code"
	SourceCodex      ImportSource = "codex"

	// DefaultImportLimit bounds how many sessions one import run creates.
	DefaultImportLimit = 50
	// MaxImportLimit is the hard ceiling for a single import run.
	MaxImportLimit = 500

	maxTranscriptBytes     = 64 << 20
	maxTranscriptFiles     = 5000
	maxImportedMessages    = 4000
	maxImportedMessageChar = 20000
)

// ParseImportSource normalizes a user-supplied source name.
func ParseImportSource(raw string) (ImportSource, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "claude", "claude-code", "claudecode", "claude_code":
		return SourceClaudeCode, true
	case "codex", "codex-cli":
		return SourceCodex, true
	}
	return "", false
}

// Label returns a human-readable source name.
func (s ImportSource) Label() string {
	switch s {
	case SourceClaudeCode:
		return "Claude Code"
	case SourceCodex:
		return "Codex"
	}
	return string(s)
}

// DefaultImportRoots returns the conventional transcript roots for a source.
// Environment overrides are honored, mirroring the respective CLIs.
func DefaultImportRoots(src ImportSource) []string {
	switch src {
	case SourceClaudeCode:
		if v := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR")); v != "" {
			return []string{filepath.Join(v, "projects")}
		}
	case SourceCodex:
		if v := strings.TrimSpace(os.Getenv("CODEX_HOME")); v != "" {
			return []string{filepath.Join(v, "sessions")}
		}
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return nil
	}
	switch src {
	case SourceClaudeCode:
		return []string{filepath.Join(home, ".claude", "projects")}
	case SourceCodex:
		return []string{filepath.Join(home, ".codex", "sessions")}
	}
	return nil
}

// ImportOptions configures one import run.
type ImportOptions struct {
	Source  ImportSource
	Roots   []string
	Since   time.Time
	Limit   int
	DataDir string
	Cwd     string
	DryRun  bool
}

// ImportedSession describes one session created by an import run.
type ImportedSession struct {
	Source     ImportSource `json:"source"`
	OriginalID string       `json:"originalId"`
	ForgeID    string       `json:"forgeId,omitempty"`
	Title      string       `json:"title"`
	Cwd        string       `json:"cwd,omitempty"`
	Messages   int          `json:"messages"`
	StartedAt  int64        `json:"startedAt,omitempty"`
	EndedAt    int64        `json:"endedAt,omitempty"`
	Archive    string       `json:"archive,omitempty"`
	Redacted   int          `json:"redacted,omitempty"`
}

// ImportSkip records a transcript that was examined but not imported.
type ImportSkip struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// ImportReport summarizes an import run.
type ImportReport struct {
	Source     ImportSource      `json:"source"`
	Roots      []string          `json:"roots"`
	DryRun     bool              `json:"dryRun,omitempty"`
	Scanned    int               `json:"scanned"`
	Matched    int               `json:"matched"`
	Imported   []ImportedSession `json:"imported"`
	Skipped    []ImportSkip      `json:"skipped,omitempty"`
	Messages   int               `json:"messages"`
	ArchiveDir string            `json:"archiveDir,omitempty"`
}

type importedMessage struct {
	Role string `json:"role"`
	Text string `json:"text"`
	At   int64  `json:"at,omitempty"`
}

type importedTranscript struct {
	Source     ImportSource
	OriginalID string
	Path       string
	Cwd        string
	StartedAt  time.Time
	EndedAt    time.Time
	Messages   []importedMessage
	Redacted   int
	firstUser  string
}

type importCandidate struct {
	path    string
	modTime time.Time
}

type importLedgerEntry struct {
	ForgeID    string `json:"forgeId"`
	Path       string `json:"path,omitempty"`
	ImportedAt int64  `json:"importedAt"`
	Messages   int    `json:"messages"`
}

type importLedger struct {
	Version int                          `json:"version"`
	Entries map[string]importLedgerEntry `json:"entries"`
}

func importsDir(dataDir string, src ImportSource) string {
	return filepath.Join(dataDir, "imports", string(src))
}

func importLedgerPath(dataDir string, src ImportSource) string {
	return filepath.Join(importsDir(dataDir, src), "index.json")
}

func importArchiveDir(dataDir string, src ImportSource) string {
	return filepath.Join(importsDir(dataDir, src), "archive")
}

func loadImportLedger(path string) *importLedger {
	ledger := &importLedger{Version: 1, Entries: map[string]importLedgerEntry{}}
	raw, err := os.ReadFile(path)
	if err != nil {
		return ledger
	}
	var stored importLedger
	if json.Unmarshal(raw, &stored) != nil || stored.Entries == nil {
		return ledger
	}
	ledger.Entries = stored.Entries
	return ledger
}

func saveImportLedger(path string, ledger *importLedger) error {
	ledger.Version = 1
	raw, err := json.MarshalIndent(ledger, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.%d.tmp", path, time.Now().UnixNano())
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ImportSessions scans external transcript roots and archives each matching
// session as a Forge session whose first node is a structured summary. Source
// provenance is stored on the tree (and snapshot) as SessionSource.
func ImportSessions(opts ImportOptions) (ImportReport, error) {
	report := ImportReport{Source: opts.Source, DryRun: opts.DryRun}
	if opts.DataDir == "" {
		return report, fmt.Errorf("数据目录为空")
	}
	if opts.Source != SourceClaudeCode && opts.Source != SourceCodex {
		return report, fmt.Errorf("不支持的会话来源：%s", opts.Source)
	}
	roots := opts.Roots
	if len(roots) == 0 {
		roots = DefaultImportRoots(opts.Source)
	}
	if len(roots) == 0 {
		return report, fmt.Errorf("未找到 %s 会话目录，请用 --root 指定", opts.Source.Label())
	}
	report.Roots = roots

	limit := opts.Limit
	if limit <= 0 {
		limit = DefaultImportLimit
	}
	if limit > MaxImportLimit {
		limit = MaxImportLimit
	}

	var candidates []importCandidate
	for _, root := range roots {
		found, err := scanTranscriptFiles(root, &report)
		if err != nil {
			return report, err
		}
		candidates = append(candidates, found...)
	}

	type parsed struct {
		tr *importedTranscript
	}
	var inWindow []parsed
	seenIDs := map[string]bool{}
	for _, c := range candidates {
		tr, err := parseTranscript(opts.Source, c.path)
		if err != nil || tr == nil || len(tr.Messages) == 0 {
			reason := "unreadable"
			if tr != nil && len(tr.Messages) == 0 {
				reason = "empty"
			}
			report.Skipped = append(report.Skipped, ImportSkip{Path: c.path, Reason: reason})
			continue
		}
		end := tr.EndedAt
		if end.IsZero() {
			end = c.modTime
			tr.EndedAt = end
		}
		if tr.StartedAt.IsZero() {
			tr.StartedAt = end
		}
		if !opts.Since.IsZero() && end.Before(opts.Since) {
			report.Skipped = append(report.Skipped, ImportSkip{Path: c.path, Reason: "outside-window"})
			continue
		}
		if seenIDs[tr.OriginalID] {
			report.Skipped = append(report.Skipped, ImportSkip{Path: c.path, Reason: "duplicate"})
			continue
		}
		seenIDs[tr.OriginalID] = true
		inWindow = append(inWindow, parsed{tr: tr})
	}
	report.Matched = len(inWindow)
	sort.SliceStable(inWindow, func(i, j int) bool {
		return inWindow[i].tr.EndedAt.After(inWindow[j].tr.EndedAt)
	})

	ledgerPath := importLedgerPath(opts.DataDir, opts.Source)
	ledger := loadImportLedger(ledgerPath)
	archiveDir := importArchiveDir(opts.DataDir, opts.Source)
	report.ArchiveDir = archiveDir
	imported := 0
	for _, p := range inWindow {
		tr := p.tr
		if _, exists := ledger.Entries[tr.OriginalID]; exists {
			report.Skipped = append(report.Skipped, ImportSkip{Path: tr.Path, Reason: "already-imported"})
			continue
		}
		if imported >= limit {
			report.Skipped = append(report.Skipped, ImportSkip{Path: tr.Path, Reason: "limit"})
			continue
		}
		effectiveCwd := tr.Cwd
		if effectiveCwd == "" {
			effectiveCwd = opts.Cwd
		}
		entry := ImportedSession{
			Source:     tr.Source,
			OriginalID: tr.OriginalID,
			Title:      importTitle(tr),
			Cwd:        effectiveCwd,
			Messages:   len(tr.Messages),
			StartedAt:  tr.StartedAt.UnixMilli(),
			EndedAt:    tr.EndedAt.UnixMilli(),
			Redacted:   tr.Redacted,
		}
		if !opts.DryRun {
			tree := tr.buildTree(opts)
			if err := tree.Save(opts.DataDir); err != nil {
				return report, fmt.Errorf("保存导入会话 %s 失败：%w", tr.OriginalID, err)
			}
			entry.ForgeID = tree.ID
			archive, err := writeImportArchive(archiveDir, tr)
			if err != nil {
				return report, fmt.Errorf("归档导入会话 %s 失败：%w", tr.OriginalID, err)
			}
			entry.Archive = archive
			ledger.Entries[tr.OriginalID] = importLedgerEntry{
				ForgeID:    tree.ID,
				Path:       tr.Path,
				ImportedAt: time.Now().UnixMilli(),
				Messages:   len(tr.Messages),
			}
			// Persist the ledger per session so an interrupted run does not
			// re-import everything it already wrote.
			if err := saveImportLedger(ledgerPath, ledger); err != nil {
				return report, fmt.Errorf("写入导入索引失败：%w", err)
			}
		}
		report.Imported = append(report.Imported, entry)
		report.Messages += len(tr.Messages)
		imported++
	}
	return report, nil
}

// scanTranscriptFiles collects *.jsonl transcript files beneath root. Only
// transcript files are opened: credential files such as auth.json or
// .credentials.json never match the extension filter.
func scanTranscriptFiles(root string, report *ImportReport) ([]importCandidate, error) {
	var out []importCandidate
	walkErr := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			if path == root {
				return nil // missing root is reported by the caller via an empty scan
			}
			return nil
		}
		if d.IsDir() {
			if path != root && strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		name := d.Name()
		if strings.HasPrefix(name, ".") || !strings.HasSuffix(strings.ToLower(name), ".jsonl") {
			return nil
		}
		info, infoErr := d.Info()
		if infoErr != nil || info.Size() > maxTranscriptBytes {
			return nil
		}
		report.Scanned++
		if report.Scanned > maxTranscriptFiles {
			return io.EOF
		}
		out = append(out, importCandidate{path: path, modTime: info.ModTime()})
		return nil
	})
	if walkErr != nil && walkErr != io.EOF {
		return nil, walkErr
	}
	return out, nil
}

func parseTranscript(src ImportSource, path string) (*importedTranscript, error) {
	tr := &importedTranscript{Source: src, Path: path}
	switch src {
	case SourceClaudeCode:
		if err := parseClaudeTranscript(path, tr); err != nil {
			return nil, err
		}
	case SourceCodex:
		if err := parseCodexTranscript(path, tr); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("不支持的来源：%s", src)
	}
	if tr.OriginalID == "" {
		base := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
		if base == "" {
			return nil, fmt.Errorf("无法确定会话 ID：%s", path)
		}
		tr.OriginalID = base
	}
	return tr, nil
}

func forEachJSONLine(path string, fn func(line []byte)) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	reader := bufio.NewReaderSize(f, 256*1024)
	for {
		line, err := reader.ReadBytes('\n')
		trimmed := strings.TrimSpace(string(line))
		if trimmed != "" {
			fn([]byte(trimmed))
		}
		if err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
	}
}

type claudeRecord struct {
	Type        string `json:"type"`
	UUID        string `json:"uuid"`
	SessionID   string `json:"sessionId"`
	Timestamp   string `json:"timestamp"`
	Cwd         string `json:"cwd"`
	IsSidechain bool   `json:"isSidechain"`
	IsMeta      bool   `json:"isMeta"`
	Message     struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

func parseClaudeTranscript(path string, tr *importedTranscript) error {
	return forEachJSONLine(path, func(line []byte) {
		var rec claudeRecord
		if json.Unmarshal(line, &rec) != nil {
			return
		}
		if rec.SessionID != "" && tr.OriginalID == "" {
			tr.OriginalID = rec.SessionID
		}
		if rec.Cwd != "" && tr.Cwd == "" {
			tr.Cwd = rec.Cwd
		}
		if ts := parseTranscriptTime(rec.Timestamp); !ts.IsZero() {
			tr.observeTime(ts)
		}
		if rec.IsSidechain || rec.IsMeta {
			return
		}
		role := normalizeTranscriptRole(rec.Message.Role)
		if role == "" {
			return
		}
		text := extractMessageText(rec.Message.Content)
		tr.addMessage(role, text, rec.Timestamp)
	})
}

type codexRecord struct {
	Timestamp string          `json:"timestamp"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
}

type codexPayload struct {
	ID        string          `json:"id"`
	Timestamp string          `json:"timestamp"`
	Cwd       string          `json:"cwd"`
	Type      string          `json:"type"`
	Role      string          `json:"role"`
	Content   json.RawMessage `json:"content"`
}

func parseCodexTranscript(path string, tr *importedTranscript) error {
	return forEachJSONLine(path, func(line []byte) {
		var rec codexRecord
		if json.Unmarshal(line, &rec) != nil {
			return
		}
		var payload codexPayload
		if len(rec.Payload) > 0 {
			if json.Unmarshal(rec.Payload, &payload) != nil {
				return
			}
		}
		if ts := parseTranscriptTime(rec.Timestamp); !ts.IsZero() {
			tr.observeTime(ts)
		}
		if ts := parseTranscriptTime(payload.Timestamp); !ts.IsZero() {
			tr.observeTime(ts)
		}
		if payload.Cwd != "" && tr.Cwd == "" {
			tr.Cwd = payload.Cwd
		}
		switch rec.Type {
		case "session_meta":
			if payload.ID != "" && tr.OriginalID == "" {
				tr.OriginalID = payload.ID
			}
		case "response_item":
			if payload.Type != "message" {
				return
			}
			role := normalizeTranscriptRole(payload.Role)
			if role == "" {
				return
			}
			tr.addMessage(role, extractMessageText(payload.Content), rec.Timestamp)
		}
	})
}

// extractMessageText pulls plain text out of a string or content-part array,
// skipping tool calls/results so imports stay readable.
func extractMessageText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var direct string
	if json.Unmarshal(raw, &direct) == nil {
		return strings.TrimSpace(direct)
	}
	var parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(raw, &parts) != nil {
		return ""
	}
	var texts []string
	for _, p := range parts {
		switch p.Type {
		case "text", "input_text", "output_text":
			if t := strings.TrimSpace(p.Text); t != "" {
				texts = append(texts, t)
			}
		}
	}
	return strings.Join(texts, "\n")
}

func normalizeTranscriptRole(role string) string {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "user":
		return "user"
	case "assistant":
		return "assistant"
	}
	return ""
}

func parseTranscriptTime(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02T15:04:05.000Z"} {
		if ts, err := time.Parse(layout, raw); err == nil {
			return ts
		}
	}
	return time.Time{}
}

func (tr *importedTranscript) observeTime(ts time.Time) {
	if ts.IsZero() {
		return
	}
	if tr.StartedAt.IsZero() || ts.Before(tr.StartedAt) {
		tr.StartedAt = ts
	}
	if tr.EndedAt.IsZero() || ts.After(tr.EndedAt) {
		tr.EndedAt = ts
	}
}

func (tr *importedTranscript) addMessage(role, text, rawTS string) {
	if role == "" {
		return
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	if len(tr.Messages) >= maxImportedMessages {
		return
	}
	redacted, hits := security.RedactSecrets(text)
	tr.Redacted += hits
	runes := []rune(redacted)
	if len(runes) > maxImportedMessageChar {
		redacted = string(runes[:maxImportedMessageChar]) + "…"
	}
	msg := importedMessage{Role: role, Text: redacted}
	if ts := parseTranscriptTime(rawTS); !ts.IsZero() {
		msg.At = ts.UnixMilli()
	}
	tr.Messages = append(tr.Messages, msg)
	if role == "user" && tr.firstUser == "" {
		tr.firstUser = redacted
	}
}

func importTitle(tr *importedTranscript) string {
	base := tr.Source.Label()
	snippet := strings.Join(strings.Fields(tr.firstUser), " ")
	if snippet == "" {
		snippet = tr.OriginalID
	}
	runes := []rune(snippet)
	if len(runes) > 40 {
		snippet = string(runes[:40]) + "…"
	}
	if snippet == "" {
		return base
	}
	return base + " · " + snippet
}

func buildImportSummary(tr *importedTranscript) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "[导入摘要] 来源：%s\n", tr.Source.Label())
	if tr.OriginalID != "" {
		fmt.Fprintf(&sb, "原始会话：%s\n", tr.OriginalID)
	}
	fmt.Fprintf(&sb, "来源文件：%s\n", filepath.ToSlash(tr.Path))
	if !tr.StartedAt.IsZero() {
		fmt.Fprintf(&sb, "时间范围：%s → %s\n",
			tr.StartedAt.UTC().Format("2006-01-02 15:04:05 UTC"),
			tr.EndedAt.UTC().Format("2006-01-02 15:04:05 UTC"))
	}
	if tr.Cwd != "" {
		fmt.Fprintf(&sb, "工作目录：%s\n", tr.Cwd)
	}
	users, assistants := 0, 0
	for _, m := range tr.Messages {
		if m.Role == "user" {
			users++
		} else {
			assistants++
		}
	}
	fmt.Fprintf(&sb, "消息数：用户 %d / 助手 %d\n", users, assistants)
	if tr.firstUser != "" {
		first := strings.Join(strings.Fields(tr.firstUser), " ")
		if runes := []rune(first); len(runes) > 200 {
			first = string(runes[:200]) + "…"
		}
		fmt.Fprintf(&sb, "首条用户消息：%s\n", first)
	}
	if tr.Redacted > 0 {
		fmt.Fprintf(&sb, "已脱敏：%d 处疑似密钥\n", tr.Redacted)
	}
	return strings.TrimRight(sb.String(), "\n")
}

func (tr *importedTranscript) buildTree(opts ImportOptions) *Tree {
	cwd := tr.Cwd
	if cwd == "" {
		cwd = opts.Cwd
	}
	start := tr.StartedAt
	if start.IsZero() {
		start = time.Now()
	}
	ended := tr.EndedAt
	if ended.IsZero() {
		ended = start
	}
	tree := NewTree(cwd)
	tree.Title = importTitle(tr)
	tree.Source = &SessionSource{
		Kind:       string(tr.Source),
		OriginalID: tr.OriginalID,
		Path:       filepath.ToSlash(tr.Path),
		ImportedAt: time.Now().UnixMilli(),
		StartedAt:  start.UnixMilli(),
		EndedAt:    ended.UnixMilli(),
	}
	tree.CreatedAt = start.UnixMilli()
	summary := tree.Append("summary", buildImportSummary(tr), "", 0)
	summary.CreatedAt = start.UnixMilli()
	for _, m := range tr.Messages {
		node := tree.Append(m.Role, m.Text, "", 0)
		if m.At > 0 {
			node.CreatedAt = m.At
		}
	}
	tree.UpdatedAt = ended.UnixMilli()
	return tree
}

func sanitizeFileComponent(raw string) string {
	var sb strings.Builder
	for _, r := range raw {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			sb.WriteRune(r)
		default:
			sb.WriteRune('_')
		}
	}
	out := strings.Trim(sb.String(), "._")
	if out == "" {
		return "session"
	}
	if len(out) > 80 {
		out = out[:80]
	}
	return out
}

func writeImportArchive(dir string, tr *importedTranscript) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	name := sanitizeFileComponent(tr.OriginalID) + ".jsonl"
	path := filepath.Join(dir, name)
	var sb strings.Builder
	header := map[string]any{
		"type":       "header",
		"source":     string(tr.Source),
		"originalId": tr.OriginalID,
		"path":       filepath.ToSlash(tr.Path),
		"cwd":        tr.Cwd,
		"startedAt":  tr.StartedAt.UnixMilli(),
		"endedAt":    tr.EndedAt.UnixMilli(),
		"messages":   len(tr.Messages),
		"redacted":   tr.Redacted,
	}
	raw, err := json.Marshal(header)
	if err != nil {
		return "", err
	}
	sb.Write(raw)
	sb.WriteByte('\n')
	for _, m := range tr.Messages {
		line, err := json.Marshal(m)
		if err != nil {
			return "", err
		}
		sb.Write(line)
		sb.WriteByte('\n')
	}
	tmp := fmt.Sprintf("%s.%d.tmp", path, time.Now().UnixNano())
	if err := os.WriteFile(tmp, []byte(sb.String()), 0o600); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, path); err != nil {
		return "", err
	}
	return path, nil
}
