package team

import (
	"fmt"
	"strings"
	"sync"
	"time"
)

type WorkerStatus string

const (
	StatusQueued    WorkerStatus = "queued"
	StatusRunning   WorkerStatus = "running"
	StatusCompleted WorkerStatus = "completed"
	StatusFailed    WorkerStatus = "failed"
	StatusCancelled WorkerStatus = "cancelled"
)

type WorkerState struct {
	ID               string        `json:"id"`
	Name             string        `json:"name"`
	Role             string        `json:"role"`
	Model            string        `json:"model"`
	Thinking         string        `json:"thinking,omitempty"`
	ReadOnly         bool          `json:"readOnly"`
	WorktreePath     string        `json:"worktreePath,omitempty"`
	Branch           string        `json:"branch,omitempty"`
	MissionID        string        `json:"missionId,omitempty"`
	MissionState     string        `json:"missionState,omitempty"`
	ReviewStatus     string        `json:"reviewStatus,omitempty"`
	MergeStatus      string        `json:"mergeStatus,omitempty"`
	MergeError       string        `json:"mergeError,omitempty"`
	ChangedFiles     []string      `json:"changedFiles,omitempty"`
	PatchText        string        `json:"patchText,omitempty"`
	PatchApplied     bool          `json:"patchApplied,omitempty"`
	Task             string        `json:"task"`
	Status           WorkerStatus  `json:"status"`
	StartedAt        time.Time     `json:"startedAt,omitempty"`
	FinishedAt       time.Time     `json:"finishedAt,omitempty"`
	Duration         time.Duration `json:"duration,omitempty"`
	PromptTokens     int           `json:"promptTokens,omitempty"`
	CompletionTokens int           `json:"completionTokens,omitempty"`
	TotalTokens      int           `json:"totalTokens,omitempty"`
	CostUSD          float64       `json:"costUsd,omitempty"`
	Turns            int           `json:"turns,omitempty"`
	Summary          string        `json:"summary,omitempty"`
	FullOutput       string        `json:"fullOutput,omitempty"`
	Error            string        `json:"error,omitempty"`
}

type BoardMessage struct {
	Timestamp time.Time `json:"timestamp"`
	From      string    `json:"from"`
	To        string    `json:"to"`
	Kind      string    `json:"kind"` // brief | report | review | debate | system
	Content   string    `json:"content"`
}

type BoardSnapshot struct {
	TeamID     string
	Kind       string // "subagents" | "team" | "debate"
	Goal       string
	Status     WorkerStatus
	StartedAt  time.Time
	FinishedAt time.Time
	Workers    []WorkerState
	Messages   []BoardMessage
}

func (s BoardSnapshot) ActiveCount() int {
	n := 0
	for _, w := range s.Workers {
		if w.Status == StatusQueued || w.Status == StatusRunning {
			n++
		}
	}
	return n
}

func (s BoardSnapshot) DoneCount() int {
	n := 0
	for _, w := range s.Workers {
		if w.Status == StatusCompleted || w.Status == StatusFailed || w.Status == StatusCancelled {
			n++
		}
	}
	return n
}

// Board holds the live state and shared message stream of active and recent
// subagent / team executions.
type Board struct {
	mu         sync.RWMutex
	teamID     string
	kind       string
	goal       string
	status     WorkerStatus
	startedAt  time.Time
	finishedAt time.Time
	workers    []*WorkerState
	workerIdx  map[string]int
	messages   []BoardMessage
	steering   map[string][]string
	inbox      map[string][]BoardMessage
	onUpdate   func(BoardSnapshot)
}

func NewBoard() *Board {
	return &Board{
		workerIdx: map[string]int{},
		steering:  map[string][]string{},
		inbox:     map[string][]BoardMessage{},
	}
}

func (b *Board) SetOnUpdate(fn func(BoardSnapshot)) {
	b.mu.Lock()
	b.onUpdate = fn
	b.mu.Unlock()
}

func (b *Board) StartRun(teamID, kind, goal string) {
	b.mu.Lock()
	b.teamID = teamID
	b.kind = kind
	b.goal = goal
	b.status = StatusRunning
	b.startedAt = time.Now()
	b.finishedAt = time.Time{}
	b.workers = nil
	b.workerIdx = map[string]int{}
	b.messages = nil
	b.steering = map[string][]string{}
	b.inbox = map[string][]BoardMessage{}
	cb := b.onUpdate
	snap := b.snapshotLocked()
	b.mu.Unlock()
	if cb != nil {
		cb(snap)
	}
}

func (b *Board) AddWorker(w WorkerState) {
	b.mu.Lock()
	if w.Status == "" {
		w.Status = StatusQueued
	}
	cp := w
	b.workerIdx[w.ID] = len(b.workers)
	b.workers = append(b.workers, &cp)
	cb := b.onUpdate
	snap := b.snapshotLocked()
	b.mu.Unlock()
	if cb != nil {
		cb(snap)
	}
}

func (b *Board) UpdateWorker(id string, mutate func(w *WorkerState)) {
	b.mu.Lock()
	if idx, ok := b.workerIdx[id]; ok {
		mutate(b.workers[idx])
	}
	cb := b.onUpdate
	snap := b.snapshotLocked()
	b.mu.Unlock()
	if cb != nil {
		cb(snap)
	}
}

func (b *Board) Post(from, to, kind, content string) {
	b.mu.Lock()
	b.messages = append(b.messages, BoardMessage{
		Timestamp: time.Now(),
		From:      from,
		To:        to,
		Kind:      kind,
		Content:   strings.TrimSpace(content),
	})
	if len(b.messages) > 200 {
		b.messages = b.messages[len(b.messages)-200:]
	}
	cb := b.onUpdate
	snap := b.snapshotLocked()
	b.mu.Unlock()
	if cb != nil {
		cb(snap)
	}
}

func (b *Board) FinishRun(status WorkerStatus) {
	b.mu.Lock()
	b.status = status
	b.finishedAt = time.Now()
	cb := b.onUpdate
	snap := b.snapshotLocked()
	b.mu.Unlock()
	if cb != nil {
		cb(snap)
	}
}

func (b *Board) Clear() {
	b.mu.Lock()
	b.teamID = ""
	b.kind = ""
	b.goal = ""
	b.status = ""
	b.startedAt = time.Time{}
	b.finishedAt = time.Time{}
	b.workers = nil
	b.workerIdx = map[string]int{}
	b.messages = nil
	b.steering = map[string][]string{}
	b.inbox = map[string][]BoardMessage{}
	cb := b.onUpdate
	snap := b.snapshotLocked()
	b.mu.Unlock()
	if cb != nil {
		cb(snap)
	}
}

// Steer injects a live correction for a running worker through the shared
// message board. The instruction is surfaced in that worker's next tool result
// (see steeringTool in gate_flow.go), so it takes effect without restarting the
// task. Returns false when the member is unknown.
func (b *Board) Steer(to, content string) bool {
	content = strings.TrimSpace(content)
	if content == "" {
		return false
	}
	b.mu.Lock()
	idx, ok := b.lookupLocked(to)
	if !ok {
		b.mu.Unlock()
		return false
	}
	worker := b.workers[idx]
	// Corrections can only reach a worker that is queued (will start with tools
	// installed) or running. Terminal members cannot consume them.
	if worker.Status != StatusRunning && worker.Status != StatusQueued {
		b.mu.Unlock()
		return false
	}
	id := worker.ID
	if b.steering == nil {
		b.steering = map[string][]string{}
	}
	b.steering[id] = append(b.steering[id], content)
	b.messages = append(b.messages, BoardMessage{
		Timestamp: time.Now(),
		From:      "user",
		To:        b.workers[idx].Name,
		Kind:      "steer",
		Content:   content,
	})
	if len(b.messages) > 200 {
		b.messages = b.messages[len(b.messages)-200:]
	}
	cb := b.onUpdate
	snap := b.snapshotLocked()
	b.mu.Unlock()
	if cb != nil {
		cb(snap)
	}
	return true
}

// DrainSteering consumes pending steering instructions for one worker.
func (b *Board) DrainSteering(id string) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.steering == nil {
		return nil
	}
	msgs := b.steering[id]
	if len(msgs) == 0 {
		return nil
	}
	delete(b.steering, id)
	return append([]string(nil), msgs...)
}

// SendDirect routes a peer/coordinator message to "coordinator" or any active
// or registered worker (matched by name or ID), records it on the board stream,
// and enqueues it in the recipient's inbox.
func (b *Board) SendDirect(from, to, content string) bool {
	content = strings.TrimSpace(content)
	if content == "" {
		return false
	}
	from = strings.TrimSpace(from)
	if from == "" {
		from = "coordinator"
	}
	toTrim := strings.TrimSpace(to)
	if toTrim == "" {
		return false
	}
	b.mu.Lock()
	key := ""
	displayTo := toTrim
	if strings.EqualFold(toTrim, "coordinator") {
		key = "coordinator"
		displayTo = "coordinator"
	} else if idx, ok := b.lookupLocked(toTrim); ok {
		key = strings.ToLower(b.workers[idx].ID)
		displayTo = b.workers[idx].Name
	} else {
		b.mu.Unlock()
		return false
	}
	msg := BoardMessage{
		Timestamp: time.Now(),
		From:      from,
		To:        displayTo,
		Kind:      "direct",
		Content:   content,
	}
	if b.inbox == nil {
		b.inbox = map[string][]BoardMessage{}
	}
	b.inbox[key] = append(b.inbox[key], msg)
	b.messages = append(b.messages, msg)
	if len(b.messages) > 200 {
		b.messages = b.messages[len(b.messages)-200:]
	}
	cb := b.onUpdate
	snap := b.snapshotLocked()
	b.mu.Unlock()
	if cb != nil {
		cb(snap)
	}
	return true
}

// PollInbox drains and returns pending direct messages addressed to recipient
// ("coordinator", worker ID, or worker name).
func (b *Board) PollInbox(recipient string) []BoardMessage {
	r := strings.TrimSpace(recipient)
	if r == "" {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.inbox == nil {
		return nil
	}
	key := strings.ToLower(r)
	if key != "coordinator" {
		if idx, ok := b.lookupLocked(r); ok {
			key = strings.ToLower(b.workers[idx].ID)
		}
	}
	msgs := b.inbox[key]
	if len(msgs) == 0 {
		return nil
	}
	delete(b.inbox, key)
	return append([]BoardMessage(nil), msgs...)
}

func (b *Board) lookupLocked(query string) (int, bool) {
	q := strings.ToLower(strings.TrimSpace(query))
	if idx, ok := b.workerIdx[query]; ok {
		return idx, true
	}
	for i, w := range b.workers {
		if strings.ToLower(w.ID) == q || strings.ToLower(w.Name) == q {
			return i, true
		}
	}
	return 0, false
}

func (b *Board) Snapshot() BoardSnapshot {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.snapshotLocked()
}

func (b *Board) WorkerByNameOrID(query string) (WorkerState, bool) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	idx, ok := b.lookupLocked(query)
	if !ok {
		return WorkerState{}, false
	}
	return *b.workers[idx], true
}

func (b *Board) snapshotLocked() BoardSnapshot {
	ws := make([]WorkerState, len(b.workers))
	for i, w := range b.workers {
		ws[i] = *w
		if len(w.ChangedFiles) > 0 {
			ws[i].ChangedFiles = append([]string(nil), w.ChangedFiles...)
		}
	}
	msgs := make([]BoardMessage, len(b.messages))
	copy(msgs, b.messages)
	return BoardSnapshot{
		TeamID:     b.teamID,
		Kind:       b.kind,
		Goal:       b.goal,
		Status:     b.status,
		StartedAt:  b.startedAt,
		FinishedAt: b.finishedAt,
		Workers:    ws,
		Messages:   msgs,
	}
}

// RenderBoard formats a human-readable snapshot of the team roster and shared message board.
func RenderBoard(snap BoardSnapshot) string {
	if snap.TeamID == "" && len(snap.Workers) == 0 && len(snap.Messages) == 0 {
		return "当前会话尚未启动 Colony 蚁群。可使用 /colony <任务>、/debate <问题> 或让模型自动派发子代理。"
	}
	var sb strings.Builder
	kindLabel := "Colony 蚁群"
	switch snap.Kind {
	case "subagents":
		kindLabel = "并行子代理"
	case "debate":
		kindLabel = "多代理方案辩论"
	}
	fmt.Fprintf(&sb, "【%s】%s  [%s]\n", kindLabel, snap.Goal, snap.Status)
	if len(snap.Workers) > 0 {
		sb.WriteString("成员状态：\n")
		for _, w := range snap.Workers {
			icon := "○"
			switch w.Status {
			case StatusRunning:
				icon = "⠋"
			case StatusCompleted:
				icon = "✓"
			case StatusFailed:
				icon = "✗"
			case StatusCancelled:
				icon = "⊘"
			}
			modeTag := "ro"
			if !w.ReadOnly {
				if w.WorktreePath != "" {
					modeTag = "worktree"
				} else {
					modeTag = "rw"
				}
			}
			dur := ""
			if w.Duration > 0 {
				dur = fmt.Sprintf(" (%.1fs)", w.Duration.Seconds())
			} else if w.Status == StatusRunning && !w.StartedAt.IsZero() {
				dur = fmt.Sprintf(" (%.1fs…)", time.Since(w.StartedAt).Seconds())
			}
			line := fmt.Sprintf("  %s %-14s [%-9s|%s] %s%s", icon, w.Name, w.Role, modeTag, w.Model, dur)
			if w.Branch != "" {
				line += " · " + w.Branch
			}
			if w.ReviewStatus != "" {
				line += " · review:" + w.ReviewStatus
			}
			if w.MergeStatus != "" {
				line += " · merge:" + w.MergeStatus
			}
			if len(w.ChangedFiles) > 0 {
				applied := "待合并: /colony apply " + w.Name
				if w.PatchApplied {
					applied = "已合并"
				}
				line += fmt.Sprintf(" · 改动 %d 文件 (%s)", len(w.ChangedFiles), applied)
			}
			sb.WriteString(line + "\n")
			if w.Summary != "" {
				sb.WriteString("      " + w.Summary + "\n")
			} else if w.Error != "" {
				sb.WriteString("      error: " + w.Error + "\n")
			}
			if w.MergeError != "" {
				sb.WriteString("      merge gate: " + w.MergeError + "\n")
			}
		}
	}
	if len(snap.Messages) > 0 {
		sb.WriteString("共享消息板（最近记录）：\n")
		start := 0
		if len(snap.Messages) > 8 {
			start = len(snap.Messages) - 8
		}
		for _, m := range snap.Messages[start:] {
			preview := strings.Join(strings.Fields(m.Content), " ")
			rs := []rune(preview)
			if len(rs) > 100 {
				preview = string(rs[:100]) + "…"
			}
			fmt.Fprintf(&sb, "  [%s] %s → %s (%s): %s\n",
				m.Timestamp.Format("15:04:05"), m.From, m.To, m.Kind, preview)
		}
	}
	return strings.TrimRight(sb.String(), "\n")
}
