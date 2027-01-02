package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

const (
	// CronMaxTasksPerSession caps scheduled tasks for one session.
	CronMaxTasksPerSession = 50
	// CronMaxPromptBytes caps a single scheduled prompt (8KB).
	CronMaxPromptBytes = 8 * 1024
	// CronDefaultTTL expires scheduled tasks after 7 days by default.
	CronDefaultTTL = 7 * 24 * time.Hour
	// cronSearchHorizon bounds how far ahead a schedule is resolved.
	cronSearchHorizon = 4 * 366 * 24 * time.Hour
)

// Misfire policies for persisted tasks whose NextRun elapsed while the process
// was stopped.
const (
	CronMisfireSkip    = "skip"
	CronMisfireRunOnce = "run-once"
)

// CronTask is one prompt scheduled on a standard 5-field local-time expression.
type CronTask struct {
	ID        string    `json:"id"`
	Schedule  string    `json:"schedule"`
	Prompt    string    `json:"prompt"`
	Recurring bool      `json:"recurring"`
	NextRun   time.Time `json:"nextRun"`
	CreatedAt time.Time `json:"createdAt"`
	ExpiresAt time.Time `json:"expiresAt"`
	LastRun   time.Time `json:"lastRun,omitempty"`
	Runs      int       `json:"runs"`

	expr CronSchedule
}

// cronField is a bitset over one schedule field.
type cronField struct {
	bits [60]bool
	any  bool
}

// CronSchedule is a parsed standard cron expression: minute hour dom month dow.
type CronSchedule struct {
	minute cronField
	hour   cronField
	dom    cronField
	month  cronField
	dow    cronField
}

// CronManager owns the session's scheduled prompts. When dataDir is set,
// tasks are atomically persisted to <dataDir>/cron/tasks.json so they survive
// process restarts; otherwise they are in-memory for the session lifetime.
type CronManager struct {
	mu            sync.Mutex
	seq           int
	tasks         []*CronTask
	maxTasks      int
	ttl           time.Duration
	now           func() time.Time
	dataDir       string
	misfirePolicy string
	loadErr       error
}

// CronStorePath returns the persistence path for a dataDir.
func CronStorePath(dataDir string) string {
	return filepath.Join(dataDir, "cron", "tasks.json")
}

// NewCronManager builds a manager. Non-positive limits fall back to the
// documented defaults (50 tasks, 7-day expiry).
func NewCronManager(maxTasks int, ttl time.Duration) *CronManager {
	if maxTasks <= 0 || maxTasks > CronMaxTasksPerSession {
		maxTasks = CronMaxTasksPerSession
	}
	if ttl <= 0 {
		ttl = CronDefaultTTL
	}
	return &CronManager{maxTasks: maxTasks, ttl: ttl, now: time.Now, misfirePolicy: CronMisfireSkip}
}

// NewPersistentCronManager builds a manager that restores tasks from
// <dataDir>/cron/tasks.json. policy is CronMisfireSkip (default) or
// CronMisfireRunOnce for tasks missed while the process was down.
func NewPersistentCronManager(dataDir string, maxTasks int, ttl time.Duration, policy string) *CronManager {
	m := NewCronManager(maxTasks, ttl)
	m.dataDir = strings.TrimSpace(dataDir)
	if policy == CronMisfireRunOnce {
		m.misfirePolicy = CronMisfireRunOnce
	}
	if m.dataDir != "" {
		if err := m.loadLocked(); err != nil {
			m.loadErr = err
			fmt.Fprintf(os.Stderr, "[cron] failed to load persisted tasks from %s: %v\n", CronStorePath(m.dataDir), err)
		}
	}
	return m
}

// LoadErr returns any error encountered while initially loading persisted tasks.
func (m *CronManager) LoadErr() error {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.loadErr
}

// Load restores persisted tasks (used after restart). It is a no-op for
// in-memory managers.
func (m *CronManager) Load() error {
	if m == nil || m.dataDir == "" {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.loadLocked()
}

type cronPersistFile struct {
	Tasks []*CronTask `json:"tasks"`
}

func (m *CronManager) loadLocked() error {
	if m.dataDir == "" {
		return nil
	}
	raw, err := os.ReadFile(CronStorePath(m.dataDir))
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	var pf cronPersistFile
	if err := json.Unmarshal(raw, &pf); err != nil {
		return err
	}
	now := m.now()
	var restored []*CronTask
	maxSeq := 0
	for _, t := range pf.Tasks {
		if t == nil {
			continue
		}
		expr, perr := parseCronSchedule(t.Schedule)
		if perr != nil {
			continue
		}
		t.expr = expr
		if !t.ExpiresAt.IsZero() && !now.Before(t.ExpiresAt) {
			continue
		}
		if t.NextRun.IsZero() {
			next, ok := expr.next(now)
			if !ok {
				continue
			}
			t.NextRun = next
		} else if !t.NextRun.After(now) {
			if m.misfirePolicy == CronMisfireRunOnce {
				// Keep the overdue NextRun so TakeDue executes it once now.
			} else if t.Recurring {
				next, ok := expr.next(now)
				if !ok {
					continue
				}
				t.NextRun = next
			} else {
				// One-shot missed during downtime with skip policy: drop.
				continue
			}
		}
		if strings.HasPrefix(t.ID, "cron-") {
			if n, aerr := strconv.Atoi(strings.TrimPrefix(t.ID, "cron-")); aerr == nil && n > maxSeq {
				maxSeq = n
			}
		}
		restored = append(restored, t)
	}
	m.tasks = restored
	if maxSeq > m.seq {
		m.seq = maxSeq
	}
	return nil
}

func (m *CronManager) persistLocked() error {
	if m.dataDir == "" {
		return nil
	}
	dir := filepath.Join(m.dataDir, "cron")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(cronPersistFile{Tasks: m.tasks}, "", "  ")
	if err != nil {
		return err
	}
	target := CronStorePath(m.dataDir)
	f, err := os.CreateTemp(dir, ".tasks-*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	cleanup := func() {
		_ = f.Close()
		_ = os.Remove(tmp)
	}
	if err := f.Chmod(0o600); err != nil {
		cleanup()
		return err
	}
	if _, err := f.Write(append(raw, '\n')); err != nil {
		cleanup()
		return err
	}
	if err := f.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// parseCronSchedule parses a standard 5-field cron expression.
func parseCronSchedule(spec string) (CronSchedule, error) {
	fields := strings.Fields(strings.TrimSpace(spec))
	if len(fields) != 5 {
		return CronSchedule{}, fmt.Errorf("定时表达式需为 5 段（分 时 日 月 周），当前 %d 段：%q", len(fields), spec)
	}
	var s CronSchedule
	var err error
	if s.minute, err = parseCronField(fields[0], 0, 59); err != nil {
		return CronSchedule{}, fmt.Errorf("分钟段无效：%v", err)
	}
	if s.hour, err = parseCronField(fields[1], 0, 23); err != nil {
		return CronSchedule{}, fmt.Errorf("小时段无效：%v", err)
	}
	if s.dom, err = parseCronField(fields[2], 1, 31); err != nil {
		return CronSchedule{}, fmt.Errorf("日期段无效：%v", err)
	}
	if s.month, err = parseCronField(fields[3], 1, 12); err != nil {
		return CronSchedule{}, fmt.Errorf("月份段无效：%v", err)
	}
	if s.dow, err = parseCronField(fields[4], 0, 7); err != nil {
		return CronSchedule{}, fmt.Errorf("星期段无效：%v", err)
	}
	// 7 and 0 are both Sunday.
	if s.dow.bits[7] {
		s.dow.bits[0] = true
		s.dow.bits[7] = false
	}
	return s, nil
}

func parseCronField(expr string, min, max int) (cronField, error) {
	var f cronField
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return f, fmt.Errorf("字段为空")
	}
	f.any = expr == "*"
	for _, part := range strings.Split(expr, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			return f, fmt.Errorf("存在空列表项")
		}
		step := 1
		hasStep := false
		if idx := strings.IndexByte(part, '/'); idx >= 0 {
			n, err := strconv.Atoi(part[idx+1:])
			if err != nil || n <= 0 {
				return f, fmt.Errorf("步长无效：%q", part)
			}
			step = n
			hasStep = true
			part = part[:idx]
		}
		lo, hi := min, max
		switch {
		case part == "*":
			lo, hi = min, max
		case strings.Contains(part, "-"):
			bounds := strings.SplitN(part, "-", 2)
			a, aerr := strconv.Atoi(bounds[0])
			b, berr := strconv.Atoi(bounds[1])
			if aerr != nil || berr != nil {
				return f, fmt.Errorf("范围无效：%q", part)
			}
			lo, hi = a, b
		default:
			v, err := strconv.Atoi(part)
			if err != nil {
				return f, fmt.Errorf("数值无效：%q", part)
			}
			lo, hi = v, v
			if hasStep {
				// Standard cron: "5/10" means 5,15,25,... up to the field max.
				hi = max
			}
		}
		if lo < min || hi > max || lo > hi {
			return f, fmt.Errorf("%q 超出范围 %d-%d", part, min, max)
		}
		for v := lo; v <= hi; v += step {
			f.bits[v] = true
		}
	}
	return f, nil
}

func (s CronSchedule) dayMatches(t time.Time) bool {
	domOK := s.dom.bits[t.Day()]
	dowOK := s.dow.bits[int(t.Weekday())]
	if s.dom.any && s.dow.any {
		return true
	}
	if s.dom.any {
		return dowOK
	}
	if s.dow.any {
		return domOK
	}
	// Both restricted: standard cron treats them as an OR.
	return domOK || dowOK
}

// next returns the first matching minute strictly after t.
func (s CronSchedule) next(after time.Time) (time.Time, bool) {
	t := after.Truncate(time.Minute).Add(time.Minute)
	limit := after.Add(cronSearchHorizon)
	for t.Before(limit) {
		if !s.month.bits[int(t.Month())] {
			t = time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, t.Location()).AddDate(0, 1, 0)
			continue
		}
		if !s.dayMatches(t) {
			t = time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location()).AddDate(0, 0, 1)
			continue
		}
		if !s.hour.bits[t.Hour()] {
			t = t.Truncate(time.Hour).Add(time.Hour)
			continue
		}
		if !s.minute.bits[t.Minute()] {
			t = t.Add(time.Minute)
			continue
		}
		return t, true
	}
	return time.Time{}, false
}

// Create registers a scheduled prompt. recurring=false makes it one-shot.
func (m *CronManager) Create(schedule, prompt string, recurring bool) (*CronTask, error) {
	if m == nil {
		return nil, fmt.Errorf("未启用定时任务管理器")
	}
	spec := strings.TrimSpace(schedule)
	if spec == "" {
		return nil, fmt.Errorf("缺少 schedule 参数")
	}
	text := strings.TrimSpace(prompt)
	if text == "" {
		return nil, fmt.Errorf("缺少 prompt 参数")
	}
	if len(text) > CronMaxPromptBytes {
		return nil, fmt.Errorf("prompt 超过 %d 字节上限（当前 %d 字节）", CronMaxPromptBytes, len(text))
	}
	expr, err := parseCronSchedule(spec)
	if err != nil {
		return nil, err
	}
	now := m.now()

	m.mu.Lock()
	defer m.mu.Unlock()
	m.purgeLocked(now)
	if len(m.tasks) >= m.maxTasks {
		return nil, fmt.Errorf("本会话定时任务已达上限 %d，请先 cron_delete 清理", m.maxTasks)
	}
	next, ok := expr.next(now)
	if !ok {
		return nil, fmt.Errorf("定时表达式没有可计算的触发时间：%q", spec)
	}
	m.seq++
	task := &CronTask{
		ID:        fmt.Sprintf("cron-%d", m.seq),
		Schedule:  spec,
		Prompt:    text,
		Recurring: recurring,
		NextRun:   next,
		CreatedAt: now,
		ExpiresAt: now.Add(m.ttl),
		expr:      expr,
	}
	m.tasks = append(m.tasks, task)
	if err := m.persistLocked(); err != nil {
		m.tasks = m.tasks[:len(m.tasks)-1]
		return nil, fmt.Errorf("持久化定时任务失败：%w", err)
	}
	cp := *task
	return &cp, nil
}

// List returns live (non-expired) tasks ordered by next run.
func (m *CronManager) List() []CronTask {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.purgeLocked(m.now())
	out := make([]CronTask, 0, len(m.tasks))
	for _, t := range m.tasks {
		out = append(out, *t)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].NextRun.Before(out[j].NextRun) })
	return out
}

// Count reports how many live tasks are registered.
func (m *CronManager) Count() int {
	if m == nil {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.purgeLocked(m.now())
	return len(m.tasks)
}

// Delete removes a task by ID.
func (m *CronManager) Delete(id string) error {
	if m == nil {
		return fmt.Errorf("未启用定时任务管理器")
	}
	key := strings.TrimSpace(id)
	if key == "" {
		return fmt.Errorf("缺少 id 参数")
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for i, t := range m.tasks {
		if t.ID != key {
			continue
		}
		removed := m.tasks[i]
		m.tasks = append(m.tasks[:i], m.tasks[i+1:]...)
		if err := m.persistLocked(); err != nil {
			// Restore task on persistence failure.
			m.tasks = append(m.tasks[:i], append([]*CronTask{removed}, m.tasks[i:]...)...)
			return fmt.Errorf("持久化删除定时任务失败：%w", err)
		}
		return nil
	}
	return fmt.Errorf("未找到定时任务：%s", key)
}

// TakeDue consumes every task whose next run has arrived at now. Recurring
// tasks advance to their next slot; one-shot tasks are removed.
func (m *CronManager) TakeDue(now time.Time) []CronTask {
	if m == nil {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.purgeLocked(now)
	kept := m.tasks[:0]
	var due []CronTask
	for _, t := range m.tasks {
		if t.NextRun.After(now) {
			kept = append(kept, t)
			continue
		}
		t.LastRun = now
		t.Runs++
		due = append(due, *t)
		if !t.Recurring {
			continue
		}
		next, ok := t.expr.next(now)
		if !ok {
			continue
		}
		t.NextRun = next
		kept = append(kept, t)
	}
	m.tasks = kept
	if len(due) > 0 {
		if err := m.persistLocked(); err != nil {
			fmt.Fprintf(os.Stderr, "[cron] failed to persist after TakeDue: %v\n", err)
		}
	}
	return due
}

// PurgeExpired drops expired tasks and reports how many were removed.
func (m *CronManager) PurgeExpired(now time.Time) int {
	if m == nil {
		return 0
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	removed := m.purgeLocked(now)
	if removed > 0 {
		if err := m.persistLocked(); err != nil {
			fmt.Fprintf(os.Stderr, "[cron] failed to persist after PurgeExpired: %v\n", err)
		}
	}
	return removed
}

func (m *CronManager) purgeLocked(now time.Time) int {
	kept := m.tasks[:0]
	removed := 0
	for _, t := range m.tasks {
		if !t.ExpiresAt.IsZero() && !now.Before(t.ExpiresAt) {
			removed++
			continue
		}
		kept = append(kept, t)
	}
	m.tasks = kept
	return removed
}

func cronTaskLine(t CronTask) string {
	kind := "recurring"
	if !t.Recurring {
		kind = "once"
	}
	preview := t.Prompt
	if trunc, ok := truncateRunes(preview, 120); ok {
		preview = trunc + "…"
	}
	line := fmt.Sprintf("  %s  [%s]  %s  下次 %s  过期 %s  已运行 %d 次  提示词: %s",
		t.ID, kind, t.Schedule, t.NextRun.Format("2006-01-02 15:04"), t.ExpiresAt.Format("2006-01-02 15:04"), t.Runs, preview)
	if !t.LastRun.IsZero() {
		line += fmt.Sprintf("  上次 %s", t.LastRun.Format("2006-01-02 15:04"))
	}
	return line
}

func truncateRunes(s string, n int) (string, bool) {
	runes := []rune(s)
	if len(runes) <= n {
		return s, false
	}
	return string(runes[:n]), true
}

func newCronCreateTool(guard *Guard) *simpleTool {
	return &simpleTool{
		name:     "cron_create",
		desc:     "Schedule a cron prompt using a 5-field local expression (min hour day month weekday; recurring=false for one-shot). Capped at 50 tasks/session, 8KB prompt, 7-day default expiry; manage via cron_list and cron_delete.",
		readOnly: false,
		params: json.RawMessage(`{
			"type":"object",
			"properties":{
				"schedule":{"type":"string","description":"5 段 cron 表达式，例如 \"*/10 * * * *\" 或 \"0 9 * * 1-5\""},
				"prompt":{"type":"string","description":"到点后提交给模型的提示词（≤8KB）"},
				"recurring":{"type":"boolean","description":"true=周期任务（默认），false=一次性任务"}
			},
			"required":["schedule","prompt"]
		}`),
		fn: func(_ context.Context, args map[string]any) (*synth.ToolResult, error) {
			if guard == nil {
				return synth.NewToolErrorResult("当前运行环境不支持定时任务"), nil
			}
			schedule, _ := strArg(args, "schedule")
			prompt, _ := strArg(args, "prompt")
			recurring := true
			if v, ok := args["recurring"]; ok {
				if b, ok := v.(bool); ok {
					recurring = b
				}
			}
			task, err := guard.EnsureCron().Create(schedule, prompt, recurring)
			if err != nil {
				return synth.NewToolErrorResult("创建定时任务失败：" + err.Error()), nil
			}
			kind := "周期任务"
			if !task.Recurring {
				kind = "一次性任务"
			}
			return synth.NewToolResult(fmt.Sprintf(
				"✓ 已创建%s %s：%s\n下次触发：%s（本地时间）\n过期时间：%s\n使用 cron_list 查看、cron_delete(id=%q) 删除。",
				kind, task.ID, task.Schedule,
				task.NextRun.Format("2006-01-02 15:04"), task.ExpiresAt.Format("2006-01-02 15:04"), task.ID,
			)), nil
		},
	}
}

func newCronListTool(guard *Guard) *simpleTool {
	return &simpleTool{
		name:     "cron_list",
		desc:     "List scheduled cron tasks for this session (next run, expiry, run count).",
		readOnly: true,
		params:   json.RawMessage(`{"type":"object","properties":{}}`),
		fn: func(_ context.Context, _ map[string]any) (*synth.ToolResult, error) {
			if guard == nil {
				return synth.NewToolResult("当前运行环境不支持定时任务。"), nil
			}
			mgr := guard.EnsureCron()
			tasks := mgr.List()
			if len(tasks) == 0 {
				return synth.NewToolResult("当前没有定时任务。使用 cron_create(schedule, prompt) 创建。"), nil
			}
			var sb strings.Builder
			fmt.Fprintf(&sb, "定时任务（%d/%d）：", len(tasks), CronMaxTasksPerSession)
			for _, t := range tasks {
				sb.WriteByte('\n')
				sb.WriteString(cronTaskLine(t))
			}
			return synth.NewToolResult(sb.String()), nil
		},
	}
}

func newCronDeleteTool(guard *Guard) *simpleTool {
	return &simpleTool{
		name:     "cron_delete",
		desc:     "Delete a scheduled cron task by ID.",
		readOnly: false,
		params:   json.RawMessage(`{"type":"object","properties":{"id":{"type":"string","description":"定时任务 ID（如 cron-1）"}},"required":["id"]}`),
		fn: func(_ context.Context, args map[string]any) (*synth.ToolResult, error) {
			if guard == nil {
				return synth.NewToolErrorResult("当前运行环境不支持定时任务"), nil
			}
			id, _ := strArg(args, "id")
			if err := guard.EnsureCron().Delete(id); err != nil {
				return synth.NewToolErrorResult(err.Error()), nil
			}
			return synth.NewToolResult("✓ 已删除定时任务 " + strings.TrimSpace(id)), nil
		},
	}
}
