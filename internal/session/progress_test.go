package session

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestProgressPathsLayout(t *testing.T) {
	dataDir := t.TempDir()
	cwd := t.TempDir()
	active, mirror := ProgressPaths(dataDir, cwd)
	wantDir := filepath.Join(dataDir, "workspaces", projectMemoryKey(cwd))
	if got := ProgressDir(dataDir, cwd); got != wantDir {
		t.Fatalf("ProgressDir = %q, want %q", got, wantDir)
	}
	if active != filepath.Join(wantDir, "progress.md") {
		t.Fatalf("active path = %q", active)
	}
	if mirror != filepath.Join(cwd, ".forge", "progress.md") {
		t.Fatalf("mirror path = %q", mirror)
	}
	if got := ProgressArchiveDir(dataDir, cwd); got != filepath.Join(wantDir, "progress-archive") {
		t.Fatalf("archive dir = %q", got)
	}
	if ProgressMirrorPath("") != "" {
		t.Fatal("empty cwd should have no mirror path")
	}
	if a, m := ProgressPaths("", cwd); a != "" || m != "" {
		t.Fatalf("empty dataDir paths = %q, %q", a, m)
	}
	if a, m := ProgressPaths(dataDir, ""); a != "" || m != "" {
		t.Fatalf("empty cwd paths = %q, %q", a, m)
	}
}

func TestProgressTemplateRoundTrip(t *testing.T) {
	template := `# Workspace Progress Ledger
Updated: 2026-12-27T12:00:00Z | Status: active | Slug: refactor-auth-flow

## Active Goal
- 重构认证流程并通过全部单测

## Progress & Checklist
- [x] (t1) 已完成事项
- [~] (t2) 进行中事项
- [ ] (t3) 待办事项

## Key Findings & Decisions
- 已验证事实、关键文件路径与排除的错误假设

## Blockers & Next Action
- 当前阻塞点及下次新会话醒来的第一步动作

## Session Trail
- 2026-12-27 session=abc123: 完成阶段 1 并通过单测
`
	parsed := ParseProgress(template)
	if got, want := parsed.Updated.UTC().Format(time.RFC3339), "2026-12-27T12:00:00Z"; got != want {
		t.Fatalf("Updated = %q, want %q", got, want)
	}
	if parsed.Status != ProgressStatusActive || parsed.Slug != "refactor-auth-flow" {
		t.Fatalf("meta = status %q slug %q", parsed.Status, parsed.Slug)
	}
	if len(parsed.ActiveGoal) != 1 || parsed.ActiveGoal[0] != "重构认证流程并通过全部单测" {
		t.Fatalf("ActiveGoal = %+v", parsed.ActiveGoal)
	}
	if len(parsed.Checklist) != 3 {
		t.Fatalf("Checklist len = %d", len(parsed.Checklist))
	}
	if parsed.Checklist[0].State != ProgressStateDone || parsed.Checklist[0].ID != "t1" || parsed.Checklist[0].Text != "已完成事项" {
		t.Fatalf("item0 = %+v", parsed.Checklist[0])
	}
	if parsed.Checklist[1].State != ProgressStateDoing || parsed.Checklist[2].State != ProgressStateTodo {
		t.Fatalf("states = %+v %+v", parsed.Checklist[1], parsed.Checklist[2])
	}
	if len(parsed.Findings) != 1 || len(parsed.Blockers) != 1 {
		t.Fatalf("findings/blockers = %+v / %+v", parsed.Findings, parsed.Blockers)
	}
	if len(parsed.Trail) != 1 || parsed.Trail[0].Session != "abc123" || parsed.Trail[0].Text != "完成阶段 1 并通过单测" {
		t.Fatalf("trail = %+v", parsed.Trail)
	}
	if parsed.Trail[0].At.UTC().Format("2006-01-02") != "2026-12-27" {
		t.Fatalf("trail date = %v", parsed.Trail[0].At)
	}

	dataDir := t.TempDir()
	cwd := t.TempDir()
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	if err := SaveProgress(dataDir, cwd, parsed, ProgressOptions{Now: now}); err != nil {
		t.Fatalf("SaveProgress: %v", err)
	}
	loaded, err := LoadProgress(dataDir, cwd)
	if err != nil {
		t.Fatalf("LoadProgress: %v", err)
	}
	if loaded.Slug != parsed.Slug || loaded.Status != ProgressStatusActive {
		t.Fatalf("loaded meta = %+v", loaded)
	}
	if len(loaded.Checklist) != 3 || loaded.Checklist[1].State != ProgressStateDoing {
		t.Fatalf("loaded checklist = %+v", loaded.Checklist)
	}
	rendered := RenderProgress(loaded)
	if !strings.HasPrefix(rendered, ProgressLedgerTitle+"\n") {
		t.Fatalf("rendered missing title: %q", rendered)
	}
	for _, heading := range []string{
		"## " + ProgressSectionGoal,
		"## " + ProgressSectionChecklist,
		"## " + ProgressSectionFindings,
		"## " + ProgressSectionBlockers,
		"## " + ProgressSectionTrail,
	} {
		if !strings.Contains(rendered, heading) {
			t.Fatalf("rendered missing %q", heading)
		}
	}
	if again := ParseProgress(rendered); again.Slug != loaded.Slug || len(again.Trail) != 1 {
		t.Fatalf("re-parse mismatch: %+v", again)
	}
}

func TestProgressParseLenientAndSlugDerivation(t *testing.T) {
	content := "# Workspace Progress Ledger\nUpdated: 2026-12-27 | Status: active | Slug: \n\n" +
		"## Active Goal\n- Fix Build Pipeline!\n\n" +
		"## Key Findings & Decisions\n- fact one\n- …(trimmed 2 earlier findings; see progress-archive/)\n\n" +
		"## Unknown Section\n- ignored\n"
	parsed := ParseProgress(content)
	if parsed.Updated.Format("2006-01-02") != "2026-12-27" {
		t.Fatalf("Updated date = %v", parsed.Updated)
	}
	if len(parsed.Findings) != 1 || parsed.Findings[0] != "fact one" {
		t.Fatalf("findings = %+v", parsed.Findings)
	}
	if len(parsed.Checklist) != 0 || len(parsed.Blockers) != 0 || len(parsed.Trail) != 0 {
		t.Fatalf("unexpected sections: %+v", parsed)
	}
	if got := progressSlug(parsed); got != "fix-build-pipeline" {
		t.Fatalf("derived slug = %q", got)
	}
	if got := sanitizeProgressSlug("  My Weird/Slug!! 2026  "); got != "my-weird-slug-2026" {
		t.Fatalf("sanitizeProgressSlug = %q", got)
	}
	if got := progressSlug(&ProgressLedger{ActiveGoal: []string{"中文目标"}}); got != "progress" {
		t.Fatalf("non-ascii fallback slug = %q", got)
	}
	// Trail with no leading date / session still parses leniently.
	trail := ParseProgress("## Session Trail\n- plain note\n- 2026-12-27 session=abc123: did work\n")
	if len(trail.Trail) != 2 || trail.Trail[0].Text != "plain note" || trail.Trail[1].Session != "abc123" {
		t.Fatalf("lenient trail = %+v", trail.Trail)
	}
}

func TestProgressSaveAtomicWrite(t *testing.T) {
	dataDir := t.TempDir()
	cwd := t.TempDir()
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	if err := SaveProgress(dataDir, cwd, &ProgressLedger{
		Slug:       "atomic-test",
		ActiveGoal: []string{"write atomically"},
		Checklist:  []ProgressChecklistItem{{State: ProgressStateTodo, ID: "t1", Text: "step"}},
		Findings:   []string{"fact A"},
		Blockers:   []string{"next step"},
		Trail:      []ProgressTrailEntry{{At: now, Session: "s1", Text: "started"}},
	}, ProgressOptions{Now: now}); err != nil {
		t.Fatalf("SaveProgress: %v", err)
	}
	activePath, _ := ProgressPaths(dataDir, cwd)
	raw, err := os.ReadFile(activePath)
	if err != nil {
		t.Fatalf("read active: %v", err)
	}
	if !strings.Contains(string(raw), "fact A") || !strings.Contains(string(raw), "started") {
		t.Fatalf("content missing data: %s", raw)
	}
	if info, err := os.Stat(activePath); err != nil {
		t.Fatalf("stat: %v", err)
	} else if runtime.GOOS != "windows" && info.Mode().Perm()&0o077 != 0 {
		t.Fatalf("active file mode = %v, want 0600", info.Mode().Perm())
	}
	assertNoProgressTempFiles(t, ProgressDir(dataDir, cwd))

	// Overwrite with a new ledger; the old content must be fully replaced.
	if err := SaveProgress(dataDir, cwd, &ProgressLedger{
		Slug:       "atomic-test",
		ActiveGoal: []string{"second goal"},
		Findings:   []string{"fact B"},
	}, ProgressOptions{Now: now.Add(time.Minute)}); err != nil {
		t.Fatalf("second SaveProgress: %v", err)
	}
	raw, err = os.ReadFile(activePath)
	if err != nil {
		t.Fatalf("read active after overwrite: %v", err)
	}
	if strings.Contains(string(raw), "fact A") || !strings.Contains(string(raw), "fact B") {
		t.Fatalf("overwrite did not replace content: %s", raw)
	}
	if strings.Contains(string(raw), "Updated: 2026-12-27T12:00:00Z") || !strings.Contains(string(raw), "Updated: 2026-12-27T12:01:00Z") {
		t.Fatalf("updated timestamp not refreshed: %s", raw)
	}
	assertNoProgressTempFiles(t, ProgressDir(dataDir, cwd))
}

func TestProgressSaveRejectsSymlinkTarget(t *testing.T) {
	dataDir := t.TempDir()
	cwd := t.TempDir()
	wsDir := ProgressDir(dataDir, cwd)
	if err := os.MkdirAll(wsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(t.TempDir(), "victim.txt")
	if err := os.WriteFile(victim, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	activePath, _ := ProgressPaths(dataDir, cwd)
	if err := os.Symlink(victim, activePath); err != nil {
		t.Skipf("symlink unavailable on this platform: %v", err)
	}
	err := SaveProgress(dataDir, cwd, &ProgressLedger{ActiveGoal: []string{"x"}}, ProgressOptions{})
	if err == nil {
		t.Fatal("SaveProgress followed a symlink target")
	}
	got, _ := os.ReadFile(victim)
	if string(got) != "original" {
		t.Fatalf("victim modified through symlink: %q", got)
	}
}

func TestProgressRedactsSecrets(t *testing.T) {
	dataDir := t.TempDir()
	cwd := t.TempDir()
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	openAIKey := "sk" + "-proj-" + strings.Repeat("A", 24)
	githubToken := "ghp" + "_" + strings.Repeat("B", 36)
	awsKey := "AKIA" + "ABCDEFGHIJKLMNOP"
	privateKey := "-----BEGIN " + "PRIVATE KEY-----\nMIIEpAIBAAKCAQEA1234567890\n-----END " + "PRIVATE KEY-----"
	envSecret := "MY_API_KEY=" + "supersecretvalue12345"

	if err := SaveProgress(dataDir, cwd, &ProgressLedger{
		Slug:       "secret-test",
		ActiveGoal: []string{"use key " + openAIKey},
		Checklist: []ProgressChecklistItem{
			{State: ProgressStateTodo, ID: "t1", Text: "token " + githubToken},
		},
		Findings: []string{"aws " + awsKey, envSecret},
		Blockers: []string{"pem " + privateKey},
		Trail: []ProgressTrailEntry{
			{At: now, Session: "session-" + awsKey, Text: "trail " + openAIKey},
		},
	}, ProgressOptions{Now: now}); err != nil {
		t.Fatalf("SaveProgress: %v", err)
	}
	activePath, _ := ProgressPaths(dataDir, cwd)
	raw, err := os.ReadFile(activePath)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	text := string(raw)
	for _, secret := range []string{openAIKey, githubToken, awsKey, "MIIEpAIBAAKCAQEA1234567890", "supersecretvalue12345"} {
		if strings.Contains(text, secret) {
			t.Fatalf("secret leaked into ledger (%q):\n%s", secret, text)
		}
	}
	if !strings.Contains(text, "[REDACTED") {
		t.Fatalf("expected redaction markers in ledger:\n%s", text)
	}

	// UpdateProgress must redact too.
	if _, err := UpdateProgress(dataDir, cwd, ProgressPatch{
		AddFindings: []string{"new key " + openAIKey},
		Trail:       "checkpoint with " + githubToken,
		Session:     "s2",
	}, ProgressOptions{Now: now.Add(time.Minute)}); err != nil {
		t.Fatalf("UpdateProgress: %v", err)
	}
	raw, err = os.ReadFile(activePath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), openAIKey) || strings.Contains(string(raw), githubToken) {
		t.Fatalf("secret leaked after UpdateProgress:\n%s", raw)
	}
}

func TestProgressBudgetTrimOldestTrail(t *testing.T) {
	dataDir := t.TempDir()
	cwd := t.TempDir()
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	var trail []ProgressTrailEntry
	for i := 0; i < 180; i++ {
		trail = append(trail, ProgressTrailEntry{
			At:      now.Add(-time.Duration(180-i) * time.Hour),
			Session: "sess-" + strings.Repeat("x", 8),
			Text:    "entry-" + itoa(i) + " " + strings.Repeat("记录", 12),
		})
	}
	oldestText := trail[0].Text
	newestText := trail[len(trail)-1].Text
	if err := SaveProgress(dataDir, cwd, &ProgressLedger{
		Slug:       "budget-test",
		ActiveGoal: []string{"keep within 6 KiB"},
		Checklist:  []ProgressChecklistItem{{State: ProgressStateDoing, ID: "t1", Text: "trim oldest trail"}},
		Findings:   []string{"important finding"},
		Blockers:   []string{"next action"},
		Trail:      trail,
	}, ProgressOptions{Now: now}); err != nil {
		t.Fatalf("SaveProgress: %v", err)
	}
	activePath, _ := ProgressPaths(dataDir, cwd)
	raw, err := os.ReadFile(activePath)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > ProgressBudgetBytes {
		t.Fatalf("ledger size = %d, exceeds %d", len(raw), ProgressBudgetBytes)
	}
	text := string(raw)
	if strings.Count(text, "## ") != 5 {
		t.Fatalf("trimmed ledger lost sections:\n%s", text)
	}
	if strings.Contains(text, oldestText) {
		t.Fatalf("oldest trail entry was not trimmed")
	}
	if !strings.Contains(text, newestText) {
		t.Fatalf("newest trail entry missing after trim")
	}
	if !strings.Contains(text, "progress-archive") || !strings.Contains(text, "trimmed") {
		t.Fatalf("trim marker missing:\n%s", text)
	}
	loaded, err := LoadProgress(dataDir, cwd)
	if err != nil {
		t.Fatalf("LoadProgress after trim: %v", err)
	}
	if len(loaded.Trail) == 0 || loaded.Trail[len(loaded.Trail)-1].Text != newestText {
		t.Fatalf("loaded trail tail = %+v", loaded.Trail)
	}
	if !strings.Contains(strings.Join(loaded.ActiveGoal, "\n"), "keep within 6 KiB") {
		t.Fatalf("goal lost during trim: %+v", loaded.ActiveGoal)
	}
	if len(loaded.Findings) != 1 || loaded.Findings[0] != "important finding" {
		t.Fatalf("newest findings lost: %+v", loaded.Findings)
	}
	assertNoProgressTempFiles(t, ProgressDir(dataDir, cwd))
}

func TestProgressBudgetTrimDetailsAndHardCap(t *testing.T) {
	dataDir := t.TempDir()
	cwd := t.TempDir()
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	var findings []string
	for i := 0; i < 160; i++ {
		findings = append(findings, "finding-"+itoa(i)+" "+strings.Repeat("细节", 10))
	}
	var blockers []string
	for i := 0; i < 80; i++ {
		blockers = append(blockers, "blocker-"+itoa(i)+" "+strings.Repeat("阻塞", 10))
	}
	var checklist []ProgressChecklistItem
	for i := 0; i < 80; i++ {
		state := ProgressStateTodo
		if i%2 == 0 {
			state = ProgressStateDone
		}
		checklist = append(checklist, ProgressChecklistItem{State: state, ID: "t" + itoa(i), Text: "item " + strings.Repeat("任务", 8)})
	}
	if err := SaveProgress(dataDir, cwd, &ProgressLedger{
		Slug:       "budget-details",
		ActiveGoal: []string{"trim details"},
		Checklist:  checklist,
		Findings:   findings,
		Blockers:   blockers,
	}, ProgressOptions{Now: now}); err != nil {
		t.Fatalf("SaveProgress: %v", err)
	}
	activePath, _ := ProgressPaths(dataDir, cwd)
	raw, err := os.ReadFile(activePath)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > ProgressBudgetBytes {
		t.Fatalf("size = %d > %d", len(raw), ProgressBudgetBytes)
	}
	if strings.Count(string(raw), "## ") != 5 {
		t.Fatalf("sections missing:\n%s", raw)
	}
	if !strings.Contains(string(raw), "progress-archive") {
		t.Fatalf("missing archive marker:\n%s", raw)
	}

	// Extreme single field must still be capped with valid UTF-8.
	huge := &ProgressLedger{
		Slug:       "huge",
		ActiveGoal: []string{strings.Repeat("目标", 5000)},
		Findings:   []string{strings.Repeat("发现", 5000)},
	}
	if err := SaveProgress(dataDir, cwd, huge, ProgressOptions{Now: now}); err != nil {
		t.Fatalf("SaveProgress huge: %v", err)
	}
	raw, err = os.ReadFile(activePath)
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) > ProgressBudgetBytes {
		t.Fatalf("huge ledger size = %d > %d", len(raw), ProgressBudgetBytes)
	}
	if !utf8.Valid(raw) {
		t.Fatal("huge ledger is not valid UTF-8")
	}
	if _, err := LoadProgress(dataDir, cwd); err != nil {
		t.Fatalf("LoadProgress huge: %v", err)
	}

	trimmed, content := TrimProgress(&ProgressLedger{
		ActiveGoal: []string{strings.Repeat("预算", 400)},
	}, 512)
	if len(content) > 512 || !utf8.ValidString(content) || trimmed == nil {
		t.Fatalf("TrimProgress len=%d valid=%v", len(content), utf8.ValidString(content))
	}
}

func TestProgressArchiveFlow(t *testing.T) {
	dataDir := t.TempDir()
	cwd := t.TempDir()
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	if err := SaveProgress(dataDir, cwd, &ProgressLedger{
		Slug:       "refactor-auth-flow",
		Status:     ProgressStatusDone,
		ActiveGoal: []string{"重构认证流程"},
		Checklist:  []ProgressChecklistItem{{State: ProgressStateDone, ID: "t1", Text: "完成"}},
		Findings:   []string{"关键发现"},
		Blockers:   []string{"无"},
		Trail:      []ProgressTrailEntry{{At: now, Session: "abc", Text: "done"}},
	}, ProgressOptions{Now: now, Mirror: true, WorkspaceTrusted: true}); err != nil {
		t.Fatalf("SaveProgress: %v", err)
	}
	mirrorPath := ProgressMirrorPath(cwd)
	if _, err := os.Stat(mirrorPath); err != nil {
		t.Fatalf("mirror missing before archive: %v", err)
	}

	if _, err := ArchiveProgress(dataDir, cwd, ProgressOptions{Now: now}); err != nil {
		t.Fatalf("ArchiveProgress: %v", err)
	}
	activePath, _ := ProgressPaths(dataDir, cwd)
	if _, err := os.Stat(activePath); !os.IsNotExist(err) {
		t.Fatalf("active ledger still exists after archive: %v", err)
	}
	if _, err := os.Stat(mirrorPath); !os.IsNotExist(err) {
		t.Fatalf("mirror still exists after archive: %v", err)
	}
	if ProgressExists(dataDir, cwd) {
		t.Fatal("ProgressExists true after archive")
	}
	if _, err := LoadProgress(dataDir, cwd); !errors.Is(err, ErrProgressNotFound) {
		t.Fatalf("LoadProgress after archive err = %v, want ErrProgressNotFound", err)
	}
	archivePath := filepath.Join(ProgressArchiveDir(dataDir, cwd), "2026-12-27-refactor-auth-flow.md")
	raw, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatalf("archive file missing: %v", err)
	}
	archived := ParseProgress(string(raw))
	if archived.Status != ProgressStatusArchived || archived.Slug != "refactor-auth-flow" {
		t.Fatalf("archive meta = status %q slug %q", archived.Status, archived.Slug)
	}
	if !strings.Contains(string(raw), "重构认证流程") || !strings.Contains(string(raw), "关键发现") {
		t.Fatalf("archive content lost:\n%s", raw)
	}
	if _, err := ArchiveProgress(dataDir, cwd, ProgressOptions{Now: now}); !errors.Is(err, ErrProgressNotFound) {
		t.Fatalf("archive missing ledger err = %v, want ErrProgressNotFound", err)
	}

	// A second active task with the same slug/date archives beside the first.
	if err := SaveProgress(dataDir, cwd, &ProgressLedger{
		Slug:       "refactor-auth-flow",
		ActiveGoal: []string{"second run"},
	}, ProgressOptions{Now: now}); err != nil {
		t.Fatalf("second SaveProgress: %v", err)
	}
	secondPath, err := ArchiveProgress(dataDir, cwd, ProgressOptions{Now: now})
	if err != nil {
		t.Fatalf("second ArchiveProgress: %v", err)
	}
	if secondPath == archivePath {
		t.Fatalf("second archive overwrote first: %s", secondPath)
	}
	if filepath.Base(secondPath) != "2026-12-27-refactor-auth-flow-2.md" {
		t.Fatalf("second archive name = %q", filepath.Base(secondPath))
	}
	if _, err := os.Stat(archivePath); err != nil {
		t.Fatalf("first archive disappeared: %v", err)
	}
}

func TestProgressArchiveSanitizesSlug(t *testing.T) {
	dataDir := t.TempDir()
	cwd := t.TempDir()
	now := time.Date(2027, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := SaveProgress(dataDir, cwd, &ProgressLedger{
		Slug:       "My Weird/Slug!!",
		ActiveGoal: []string{"goal"},
	}, ProgressOptions{Now: now}); err != nil {
		t.Fatal(err)
	}
	path, err := ArchiveProgress(dataDir, cwd, ProgressOptions{Now: now})
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(path) != "2027-01-02-my-weird-slug.md" {
		t.Fatalf("archive name = %q", filepath.Base(path))
	}
}

func TestProgressUpdateAndCheckpoint(t *testing.T) {
	dataDir := t.TempDir()
	cwd := t.TempDir()
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)

	goal := "ship ledger"
	ledger, err := UpdateProgress(dataDir, cwd, ProgressPatch{
		Slug:       "ledger",
		ActiveGoal: &goal,
		Checklist:  []ProgressChecklistItem{{State: ProgressStateTodo, ID: "t1", Text: "write storage"}},
		Findings:   []string{"storage path decided"},
		Blockers:   []string{"none"},
		Session:    "s1",
		Trail:      "started",
		Status:     ProgressStatusActive,
	}, ProgressOptions{Now: now})
	if err != nil {
		t.Fatalf("UpdateProgress create: %v", err)
	}
	if len(ledger.ActiveGoal) != 1 || ledger.ActiveGoal[0] != "ship ledger" {
		t.Fatalf("goal = %+v", ledger.ActiveGoal)
	}
	if len(ledger.Trail) != 1 || ledger.Trail[0].Session != "s1" || ledger.Trail[0].Text != "started" {
		t.Fatalf("trail = %+v", ledger.Trail)
	}

	// nil fields stay untouched; appended entries accumulate.
	ledger, err = UpdateProgress(dataDir, cwd, ProgressPatch{
		AddFindings: []string{"atomic rename works"},
		AddBlockers: []string{"run tests"},
		Trail:       "checkpoint two",
		Session:     "s2",
	}, ProgressOptions{Now: now.Add(time.Hour)})
	if err != nil {
		t.Fatalf("UpdateProgress append: %v", err)
	}
	if len(ledger.Findings) != 2 || ledger.Findings[1] != "atomic rename works" {
		t.Fatalf("findings = %+v", ledger.Findings)
	}
	if len(ledger.Blockers) != 2 || ledger.Blockers[1] != "run tests" {
		t.Fatalf("blockers = %+v", ledger.Blockers)
	}
	if len(ledger.Trail) != 2 || ledger.Trail[1].Text != "checkpoint two" {
		t.Fatalf("trail = %+v", ledger.Trail)
	}
	if len(ledger.Checklist) != 1 {
		t.Fatalf("checklist changed unexpectedly: %+v", ledger.Checklist)
	}

	// Non-nil empty slices clear a section.
	ledger, err = UpdateProgress(dataDir, cwd, ProgressPatch{
		Findings: []string{},
		Checklist: []ProgressChecklistItem{
			{State: ProgressStateDone, ID: "t1", Text: "write storage"},
			{State: ProgressStateDoing, ID: "t2", Text: "write tests"},
		},
	}, ProgressOptions{Now: now.Add(2 * time.Hour)})
	if err != nil {
		t.Fatalf("UpdateProgress clear: %v", err)
	}
	if len(ledger.Findings) != 0 {
		t.Fatalf("findings not cleared: %+v", ledger.Findings)
	}
	if len(ledger.Checklist) != 2 || ledger.Checklist[0].State != ProgressStateDone {
		t.Fatalf("checklist = %+v", ledger.Checklist)
	}

	// Checkpoint updates sections and appends the trail atomically.
	newGoal := "ship ledger v2"
	ledger, err = CheckpointProgress(dataDir, cwd, ProgressCheckpoint{
		Session:     "s3",
		Summary:     "mid-flight checkpoint",
		ActiveGoal:  &newGoal,
		AddFindings: []string{"trim verified"},
	}, ProgressOptions{Now: now.Add(3 * time.Hour)})
	if err != nil {
		t.Fatalf("CheckpointProgress: %v", err)
	}
	if len(ledger.ActiveGoal) != 1 || ledger.ActiveGoal[0] != "ship ledger v2" {
		t.Fatalf("goal after checkpoint = %+v", ledger.ActiveGoal)
	}
	if len(ledger.Trail) != 3 || ledger.Trail[2].Session != "s3" || ledger.Trail[2].Text != "mid-flight checkpoint" {
		t.Fatalf("trail after checkpoint = %+v", ledger.Trail)
	}
	if len(ledger.Findings) != 1 || ledger.Findings[0] != "trim verified" {
		t.Fatalf("findings after checkpoint = %+v", ledger.Findings)
	}
	if ledger.Trail[0].Text != "started" || ledger.Trail[1].Text != "checkpoint two" {
		t.Fatalf("trail order broken: %+v", ledger.Trail)
	}
	activePath, _ := ProgressPaths(dataDir, cwd)
	raw, err := os.ReadFile(activePath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "2026-12-27 session=s3: mid-flight checkpoint") {
		t.Fatalf("trail line format:\n%s", raw)
	}
}

func TestProgressMirrorRequiresTrust(t *testing.T) {
	dataDir := t.TempDir()
	cwd := t.TempDir()
	err := SaveProgress(dataDir, cwd, &ProgressLedger{ActiveGoal: []string{"mirror"}}, ProgressOptions{Mirror: true})
	if !errors.Is(err, ErrProgressMirrorUntrusted) {
		t.Fatalf("err = %v, want ErrProgressMirrorUntrusted", err)
	}
	if ProgressExists(dataDir, cwd) {
		t.Fatal("ledger written despite untrusted mirror rejection")
	}
	if _, err := os.Stat(ProgressMirrorPath(cwd)); !os.IsNotExist(err) {
		t.Fatalf("mirror written despite untrusted rejection: %v", err)
	}
}

func TestProgressMirrorWritesAndIgnores(t *testing.T) {
	dataDir := t.TempDir()
	cwd := t.TempDir()
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	opts := ProgressOptions{Now: now, Mirror: true, WorkspaceTrusted: true}
	if err := SaveProgress(dataDir, cwd, &ProgressLedger{
		Slug:       "mirror-test",
		ActiveGoal: []string{"mirror goal"},
		Findings:   []string{"mirror finding"},
		Trail:      []ProgressTrailEntry{{At: now, Session: "s1", Text: "mirror trail"}},
	}, opts); err != nil {
		t.Fatalf("SaveProgress: %v", err)
	}
	activePath, mirrorPath := ProgressPaths(dataDir, cwd)
	activeRaw, err := os.ReadFile(activePath)
	if err != nil {
		t.Fatal(err)
	}
	mirrorRaw, err := os.ReadFile(mirrorPath)
	if err != nil {
		t.Fatalf("mirror missing: %v", err)
	}
	if string(activeRaw) != string(mirrorRaw) {
		t.Fatalf("mirror differs from primary:\nprimary:\n%s\nmirror:\n%s", activeRaw, mirrorRaw)
	}
	gitignore, err := os.ReadFile(filepath.Join(cwd, ".forge", ".gitignore"))
	if err != nil {
		t.Fatalf("mirror .gitignore missing: %v", err)
	}
	if !strings.Contains(string(gitignore), "progress.md") {
		t.Fatalf(".forge/.gitignore does not ignore progress.md: %q", gitignore)
	}
	// Existing .gitignore content is preserved and not duplicated.
	if err := ensureProgressMirrorIgnored(filepath.Join(cwd, ".forge")); err != nil {
		t.Fatalf("ensureProgressMirrorIgnored: %v", err)
	}
	gitignoreAfter, _ := os.ReadFile(filepath.Join(cwd, ".forge", ".gitignore"))
	if strings.Count(string(gitignoreAfter), "progress.md") != 1 {
		t.Fatalf(".forge/.gitignore duplicated entry: %q", gitignoreAfter)
	}
	// UpdateProgress refreshes the mirror too.
	if _, err := UpdateProgress(dataDir, cwd, ProgressPatch{Trail: "mirror update", Session: "s2"}, opts); err != nil {
		t.Fatalf("UpdateProgress mirror: %v", err)
	}
	mirrorRaw, _ = os.ReadFile(mirrorPath)
	if !strings.Contains(string(mirrorRaw), "mirror update") || !strings.Contains(string(mirrorRaw), "mirror goal") {
		t.Fatalf("mirror not refreshed:\n%s", mirrorRaw)
	}
}

func TestProgressMirrorRejectsSymlinkDir(t *testing.T) {
	dataDir := t.TempDir()
	cwd := t.TempDir()
	target := t.TempDir()
	if err := os.Symlink(target, filepath.Join(cwd, ".forge")); err != nil {
		t.Skipf("symlink unavailable on this platform: %v", err)
	}
	err := SaveProgress(dataDir, cwd, &ProgressLedger{ActiveGoal: []string{"x"}}, ProgressOptions{Mirror: true, WorkspaceTrusted: true})
	if err == nil {
		t.Fatal("mirror followed a symlink directory")
	}
	if _, statErr := os.Stat(filepath.Join(target, "progress.md")); !os.IsNotExist(statErr) {
		t.Fatalf("mirror wrote through symlink: %v", statErr)
	}
}

func TestProgressMirrorSymlinkTargetRejected(t *testing.T) {
	dataDir := t.TempDir()
	cwd := t.TempDir()
	forgeDir := filepath.Join(cwd, ".forge")
	if err := os.MkdirAll(forgeDir, 0o700); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(t.TempDir(), "victim.txt")
	if err := os.WriteFile(victim, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(forgeDir, "progress.md")); err != nil {
		t.Skipf("symlink unavailable on this platform: %v", err)
	}
	err := SaveProgress(dataDir, cwd, &ProgressLedger{ActiveGoal: []string{"x"}}, ProgressOptions{Mirror: true, WorkspaceTrusted: true})
	if err == nil {
		t.Fatal("mirror wrote through a symlink target")
	}
	got, _ := os.ReadFile(victim)
	if string(got) != "keep" {
		t.Fatalf("victim modified: %q", got)
	}
}

func TestProgressStatelessIsolation(t *testing.T) {
	envKeys := []string{
		ProgressEnvHeadless, ProgressEnvEval, ProgressEnvHarbor,
		ProgressUsageJSONEnv, ProgressEvalModeEnv, ProgressHarborTaskEnv,
		ProgressModeEnv,
	}
	clear := func(t *testing.T) {
		t.Helper()
		for _, k := range envKeys {
			t.Setenv(k, "")
		}
	}

	t.Run("interactive default enabled", func(t *testing.T) {
		clear(t)
		if ProgressStatelessMode() {
			t.Fatal("stateless mode active with clean env")
		}
		if !ProgressAutoEnabled(true) {
			t.Fatal("interactive session should enable progress")
		}
		if ProgressAutoEnabled(false) {
			t.Fatal("non-interactive session should not enable progress")
		}
	})

	cases := []struct {
		name      string
		env       map[string]string
		stateless bool
	}{
		{"headless", map[string]string{ProgressEnvHeadless: "1"}, true},
		{"headless true", map[string]string{ProgressEnvHeadless: "true"}, true},
		{"headless disabled", map[string]string{ProgressEnvHeadless: "0"}, false},
		{"eval", map[string]string{ProgressEnvEval: "1"}, true},
		{"harbor", map[string]string{ProgressEnvHarbor: "yes"}, true},
		{"usage json marker", map[string]string{ProgressUsageJSONEnv: "/logs/forge-usage.json"}, true},
		{"eval mode marker", map[string]string{ProgressEvalModeEnv: "1"}, true},
		{"harbor task marker", map[string]string{ProgressHarborTaskEnv: "task-1"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clear(t)
			for k, v := range tc.env {
				t.Setenv(k, v)
			}
			if got := ProgressStatelessMode(); got != tc.stateless {
				t.Fatalf("ProgressStatelessMode = %v, want %v", got, tc.stateless)
			}
			if tc.stateless && ProgressAutoEnabled(true) {
				t.Fatal("stateless mode must disable auto progress")
			}
		})
	}

	t.Run("explicit override", func(t *testing.T) {
		clear(t)
		t.Setenv(ProgressEnvHeadless, "1")
		if ProgressAutoEnabled(true) {
			t.Fatal("headless should disable auto progress by default")
		}
		t.Setenv(ProgressModeEnv, "1")
		if !ProgressAutoEnabled(false) {
			t.Fatal("explicit FORGE_PROGRESS_LEDGER=1 should override stateless mode")
		}
		t.Setenv(ProgressModeEnv, "0")
		if ProgressAutoEnabled(true) {
			t.Fatal("explicit FORGE_PROGRESS_LEDGER=0 should disable progress")
		}
	})

	t.Run("pure helper", func(t *testing.T) {
		get := func(m map[string]string) func(string) string {
			return func(k string) string { return m[k] }
		}
		if progressStatelessFrom(get(nil)) {
			t.Fatal("nil env should not be stateless")
		}
		if !progressStatelessFrom(get(map[string]string{ProgressEnvHeadless: "on"})) {
			t.Fatal("on should be truthy")
		}
		if !progressAutoEnabledFrom(get(map[string]string{ProgressModeEnv: "true"}), false) {
			t.Fatal("explicit true should enable")
		}
		if progressAutoEnabledFrom(get(map[string]string{ProgressEnvEval: "1"}), true) {
			t.Fatal("eval should disable auto")
		}
	})
}

func TestProgressSummary(t *testing.T) {
	dataDir := t.TempDir()
	cwd := t.TempDir()
	if got := ProgressSummary(dataDir, cwd, 0); got != "" {
		t.Fatalf("summary for missing ledger = %q", got)
	}
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	if err := SaveProgress(dataDir, cwd, &ProgressLedger{
		Slug:       "summary-test",
		ActiveGoal: []string{"finish the ledger"},
		Checklist: []ProgressChecklistItem{
			{State: ProgressStateDone, ID: "t1", Text: "storage"},
			{State: ProgressStateDoing, ID: "t2", Text: "tests"},
		},
		Findings: []string{"finding one", "finding two"},
		Blockers: []string{"next action here"},
		Trail:    []ProgressTrailEntry{{At: now, Session: "s1", Text: "last checkpoint"}},
	}, ProgressOptions{Now: now}); err != nil {
		t.Fatal(err)
	}
	activePath, _ := ProgressPaths(dataDir, cwd)
	summary := ProgressSummary(dataDir, cwd, 1024)
	for _, want := range []string{
		activePath,
		"finish the ledger",
		"Checklist: 1/2 done",
		"tests",
		"finding two",
		"next action here",
		"last checkpoint",
	} {
		if !strings.Contains(summary, want) {
			t.Fatalf("summary missing %q:\n%s", want, summary)
		}
	}
	if strings.Contains(summary, "finding one") {
		t.Fatalf("summary should only include latest finding:\n%s", summary)
	}
	bounded := ProgressSummary(dataDir, cwd, 80)
	if len(bounded) > 80 {
		t.Fatalf("bounded summary len = %d > 80", len(bounded))
	}
}

func TestProgressValidationErrors(t *testing.T) {
	if err := SaveProgress("", t.TempDir(), &ProgressLedger{}, ProgressOptions{}); err == nil {
		t.Fatal("SaveProgress with empty dataDir should fail")
	}
	if err := SaveProgress(t.TempDir(), "", &ProgressLedger{}, ProgressOptions{}); err == nil {
		t.Fatal("SaveProgress with empty cwd should fail")
	}
	if _, err := LoadProgress("", t.TempDir()); err == nil {
		t.Fatal("LoadProgress with empty dataDir should fail")
	}
	if _, err := UpdateProgress(t.TempDir(), t.TempDir(), ProgressPatch{}, ProgressOptions{Mirror: true}); !errors.Is(err, ErrProgressMirrorUntrusted) {
		t.Fatalf("UpdateProgress untrusted mirror err = %v", err)
	}
	if _, err := ArchiveProgress(t.TempDir(), t.TempDir(), ProgressOptions{Mirror: true}); !errors.Is(err, ErrProgressMirrorUntrusted) {
		t.Fatalf("ArchiveProgress untrusted mirror err = %v", err)
	}
}

func TestProgressConcurrentWritersInProcess(t *testing.T) {
	dataDir := t.TempDir()
	cwd := t.TempDir()
	const writers = 12
	errs := make(chan error, writers)
	for i := 0; i < writers; i++ {
		i := i
		go func() {
			_, err := UpdateProgress(dataDir, cwd, ProgressPatch{
				Session:     "worker-" + itoa(i),
				Trail:       "parallel entry " + itoa(i),
				AddFindings: []string{"parallel finding " + itoa(i)},
			}, ProgressOptions{})
			errs <- err
		}()
	}
	for i := 0; i < writers; i++ {
		if err := <-errs; err != nil {
			t.Fatalf("concurrent UpdateProgress: %v", err)
		}
	}
	ledger, err := LoadProgress(dataDir, cwd)
	if err != nil {
		t.Fatalf("LoadProgress: %v", err)
	}
	if len(ledger.Trail) != writers {
		t.Fatalf("trail entries = %d, want %d", len(ledger.Trail), writers)
	}
	if len(ledger.Findings) != writers {
		t.Fatalf("findings = %d, want %d", len(ledger.Findings), writers)
	}
	seen := map[string]bool{}
	for _, entry := range ledger.Trail {
		seen[entry.Text] = true
	}
	for i := 0; i < writers; i++ {
		if !seen["parallel entry "+itoa(i)] {
			t.Fatalf("missing trail entry %d", i)
		}
	}
	assertNoProgressTempFiles(t, ProgressDir(dataDir, cwd))
}

func TestProgressCrossProcessLock(t *testing.T) {
	if runtime.GOOS != "windows" && runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("cross-process file lock only implemented on unix/windows")
	}
	dataDir := t.TempDir()
	cwd := t.TempDir()
	coordDir := t.TempDir()
	readyPath := filepath.Join(coordDir, "ready")
	releasePath := filepath.Join(coordDir, "release")
	cmd := progressHelperCommand(t, "hold", dataDir, cwd,
		"GO_PROGRESS_READY="+readyPath,
		"GO_PROGRESS_RELEASE="+releasePath,
	)
	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	if err := cmd.Start(); err != nil {
		t.Fatalf("start helper: %v", err)
	}
	started := false
	defer func() {
		_ = os.WriteFile(releasePath, []byte("1"), 0o600)
		if started && cmd.Process != nil {
			_ = cmd.Wait()
		}
	}()
	started = true
	deadline := time.Now().Add(10 * time.Second)
	ready := false
	for time.Now().Before(deadline) {
		if _, err := os.Stat(readyPath); err == nil {
			ready = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !ready {
		t.Fatalf("helper did not acquire the lock in time: %s", out.String())
	}

	done := make(chan error, 1)
	go func() {
		done <- SaveProgress(dataDir, cwd, &ProgressLedger{
			Slug:       "lock-test",
			ActiveGoal: []string{"must wait for lock"},
		}, ProgressOptions{})
	}()
	select {
	case err := <-done:
		t.Fatalf("SaveProgress finished while another process held the lock (err=%v)", err)
	case <-time.After(300 * time.Millisecond):
	}
	if err := os.WriteFile(releasePath, []byte("1"), 0o600); err != nil {
		t.Fatalf("release helper: %v", err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("SaveProgress after lock release: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("SaveProgress did not proceed after lock release")
	}
	if err := cmd.Wait(); err != nil {
		t.Fatalf("helper failed: %v\n%s", err, out.String())
	}
	started = false
	ledger, err := LoadProgress(dataDir, cwd)
	if err != nil {
		t.Fatalf("LoadProgress: %v", err)
	}
	if len(ledger.ActiveGoal) != 1 || ledger.ActiveGoal[0] != "must wait for lock" {
		t.Fatalf("ledger = %+v", ledger)
	}
}

func TestProgressCrossProcessUpdates(t *testing.T) {
	if runtime.GOOS != "windows" && runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("cross-process file lock only implemented on unix/windows")
	}
	dataDir := t.TempDir()
	cwd := t.TempDir()
	const procs = 3
	var cmds []*exec.Cmd
	var outs []*bytes.Buffer
	for i := 0; i < procs; i++ {
		cmd := progressHelperCommand(t, "append", dataDir, cwd,
			"GO_PROGRESS_SESSION=proc-"+itoa(i),
			"GO_PROGRESS_TRAIL=subprocess entry "+itoa(i),
		)
		buf := &bytes.Buffer{}
		cmd.Stdout = buf
		cmd.Stderr = buf
		if err := cmd.Start(); err != nil {
			t.Fatalf("start helper %d: %v", i, err)
		}
		cmds = append(cmds, cmd)
		outs = append(outs, buf)
	}
	for i, cmd := range cmds {
		if err := cmd.Wait(); err != nil {
			t.Fatalf("helper %d failed: %v\n%s", i, err, outs[i].String())
		}
	}
	ledger, err := LoadProgress(dataDir, cwd)
	if err != nil {
		t.Fatalf("LoadProgress: %v", err)
	}
	if len(ledger.Trail) != procs {
		t.Fatalf("trail entries = %d, want %d: %+v", len(ledger.Trail), procs, ledger.Trail)
	}
	seen := map[string]bool{}
	for _, entry := range ledger.Trail {
		seen[entry.Text] = true
	}
	for i := 0; i < procs; i++ {
		if !seen["subprocess entry "+itoa(i)] {
			t.Fatalf("missing subprocess entry %d in %+v", i, ledger.Trail)
		}
	}
	assertNoProgressTempFiles(t, ProgressDir(dataDir, cwd))
}

func TestProgressHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_PROGRESS_HELPER") != "1" {
		return
	}
	mode := os.Getenv("GO_PROGRESS_HELPER_MODE")
	dataDir := os.Getenv("GO_PROGRESS_DATA_DIR")
	cwd := os.Getenv("GO_PROGRESS_CWD")
	switch mode {
	case "hold":
		wsDir := ProgressDir(dataDir, cwd)
		unlock, err := lockProgressWorkspace(wsDir)
		if err != nil {
			t.Fatalf("helper lock: %v", err)
		}
		defer unlock()
		readyPath := os.Getenv("GO_PROGRESS_READY")
		releasePath := os.Getenv("GO_PROGRESS_RELEASE")
		if err := os.WriteFile(readyPath, []byte("ready"), 0o600); err != nil {
			t.Fatalf("helper ready: %v", err)
		}
		deadline := time.Now().Add(15 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(releasePath); err == nil {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	case "append":
		if _, err := UpdateProgress(dataDir, cwd, ProgressPatch{
			Session: os.Getenv("GO_PROGRESS_SESSION"),
			Trail:   os.Getenv("GO_PROGRESS_TRAIL"),
		}, ProgressOptions{}); err != nil {
			t.Fatalf("helper update: %v", err)
		}
	}
}

func progressHelperCommand(t *testing.T, mode, dataDir, cwd string, extraEnv ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestProgressHelperProcess$", "-test.v")
	env := append(os.Environ(),
		"GO_WANT_PROGRESS_HELPER=1",
		"GO_PROGRESS_HELPER_MODE="+mode,
		"GO_PROGRESS_DATA_DIR="+dataDir,
		"GO_PROGRESS_CWD="+cwd,
	)
	env = append(env, extraEnv...)
	cmd.Env = env
	return cmd
}

func assertNoProgressTempFiles(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir(%s): %v", dir, err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".progress-") && strings.HasSuffix(name, ".tmp") {
			t.Fatalf("leftover temp file: %s", filepath.Join(dir, name))
		}
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	neg := n < 0
	if neg {
		n = -n
	}
	var digits [20]byte
	i := len(digits)
	for n > 0 {
		i--
		digits[i] = byte('0' + n%10)
		n /= 10
	}
	if neg {
		i--
		digits[i] = '-'
	}
	return string(digits[i:])
}
