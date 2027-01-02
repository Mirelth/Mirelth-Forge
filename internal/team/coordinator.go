package team

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/textutil"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

// SubagentTask describes a single specialized subagent assignment.
type SubagentTask struct {
	Name           string                `json:"name,omitempty"`
	Role           string                `json:"role,omitempty"`
	Task           string                `json:"task"`
	DependsOn      []string              `json:"depends_on,omitempty"`
	MaxRetries     int                   `json:"max_retries,omitempty"`
	ResumeID       string                `json:"resume_id,omitempty"`
	Provider       string                `json:"provider,omitempty"`
	Model          string                `json:"model,omitempty"`
	BaseURL        string                `json:"base_url,omitempty"`
	Thinking       config.ThinkingEffort `json:"thinking,omitempty"`
	FilesScope     []string              `json:"files_scope,omitempty"`
	Worktree       *bool                 `json:"worktree,omitempty"`
	TimeoutSeconds int                   `json:"timeout_seconds,omitempty"`
}

// ToolBuilder creates the guarded toolset for a subagent operating in targetCwd.
type ToolBuilder func(targetCwd string, readOnly bool) []synth.Tool

// Coordinator orchestrates specialized subagents, multi-role agent teams, and
// Synth v8.0 structured debates while publishing live updates to Board.
type Coordinator struct {
	Cfg           config.Config
	Provider      synth.Provider
	Cost          *synth.CostTracker
	Board         *Board
	BuildTools    ToolBuilder
	BaseSysPrompt string
	AgentModels   map[string]config.ModelRoute
	// OnBilling optionally books LLM calls into the persistent billing ledger.
	OnBilling func(agent, worker, model string, usage *synth.Usage)

	// AutoGate enables the review + merge gate for writable workers. RunTeam
	// turns it on; direct spawn_agent dispatches keep it off.
	AutoGate bool
	// Gate configures verification commands for the merge gate.
	Gate GateOptions
	// Reviewer overrides the LLM reviewer dispatch (used by tests and embedders).
	// When nil, a read-only reviewer subagent reviews the branch diff.
	Reviewer func(ctx context.Context, prompt string) (string, error)
	// Missions overrides the persistent mission store (defaults to Cfg.DataDir).
	Missions *MissionStore
	// TurnStreamer overrides how subagents drive one native model round. When
	// nil, providers implementing config.NativeToolStreamer are used
	// automatically via StreamTurn; other providers fall back to the built-in
	// Stream + CallTools adapter.
	TurnStreamer func(synth.Provider) NativeTurnStreamer
	// ParallelReadOnly overrides the classifier deciding which tool calls run
	// concurrently inside one subagent round.
	ParallelReadOnly func(tool synth.Tool, raw json.RawMessage) bool

	// WorkerTimeout bounds a single subagent run (default 3m). A task-level
	// TimeoutSeconds overrides it; FORGE_WORKER_TIMEOUT_SEC supplies a default.
	WorkerTimeout time.Duration
	// SubagentBasePrompt is the isolated base system prompt for subagents.
	// When non-empty it replaces BaseSysPrompt, preventing the main TUI prompt
	// from leaking into subagent conversations.
	SubagentBasePrompt string

	// MergeMu optionally overrides the package-level merge lock shared by all
	// coordinators; nil uses sharedMergeMu.
	MergeMu     *sync.Mutex
	missionOnce sync.Once
	digestOnce  sync.Once
	digest      *DigestStore
	// forceReadOnly is set on the short-lived coordinator used for reviewer
	// dispatches so a user role override cannot turn review into a write task.
	forceReadOnly bool

	inboxMu          sync.Mutex
	coordinatorInbox []BoardMessage
	inboxTracking    bool
	inboxPollerStop  chan struct{}
	inboxPollerDone  chan struct{}
}

var maxSubagentParallelTools = 8

// sharedMergeMu serializes main-worktree merges across every Coordinator
// instance (TeamCoordinator builds a fresh Coordinator per call).
var sharedMergeMu sync.Mutex

func (c *Coordinator) mergeLock() *sync.Mutex {
	if c != nil && c.MergeMu != nil {
		return c.MergeMu
	}
	return &sharedMergeMu
}

// TurnStreamRequest carries one model round for the subagent native loop.
type TurnStreamRequest struct {
	Model       string
	Messages    []synth.ChatMessage
	Tools       []synth.ToolDefinition
	Temperature *float64
	MaxTokens   int
}

// TurnStreamEvent unifies streamed text, accumulated tool calls and usage for
// one round of the subagent native loop.
type TurnStreamEvent struct {
	TextDelta string
	ToolCalls []synth.FunctionCall
	Usage     *synth.Usage
	Done      bool
	Error     string
	// Err preserves the underlying error chain (for example
	// context.DeadlineExceeded / context.Canceled) when the stream reports a
	// failure. Error stays the human-readable message.
	Err error
}

// classifyTurnError turns a stream error event into a Go error that preserves
// context cancellation/deadline identity, even when the provider only supplied
// an error string (as legacy providers and the S2-1 adapter may do).
func classifyTurnError(ctx context.Context, cause error, msg string) error {
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if cause != nil {
		return cause
	}
	lower := strings.ToLower(msg)
	switch {
	case strings.Contains(lower, context.DeadlineExceeded.Error()):
		return context.DeadlineExceeded
	case strings.Contains(lower, context.Canceled.Error()):
		return context.Canceled
	}
	return fmt.Errorf("%s", msg)
}

// NativeTurnStreamer is the single-stream round contract used by subagents. It
// mirrors S2-1's config.NativeToolStreamer so the loop can switch to that
// interface without touching dispatch once it lands.
type NativeTurnStreamer interface {
	StreamTurn(ctx context.Context, req *TurnStreamRequest) (<-chan TurnStreamEvent, error)
}

// legacyTurnStreamer adapts the existing Synth Stream + CallTools contract to
// the single-stream turn loop. Forge's toolStreamProvider answers the CallTools
// step from the captured stream, so tool-enabled rounds stay single-request.
type legacyTurnStreamer struct {
	provider synth.Provider
}

func (l legacyTurnStreamer) StreamTurn(ctx context.Context, req *TurnStreamRequest) (<-chan TurnStreamEvent, error) {
	if l.provider == nil {
		return nil, fmt.Errorf("子代理 Provider 未配置")
	}
	if req == nil {
		return nil, fmt.Errorf("nil turn request")
	}
	compReq := &synth.CompletionRequest{
		Model:       req.Model,
		Messages:    append([]synth.ChatMessage(nil), req.Messages...),
		Temperature: req.Temperature,
		MaxTokens:   req.MaxTokens,
	}
	streamCh, err := l.provider.Stream(ctx, compReq)
	if err != nil {
		return nil, err
	}
	out := make(chan TurnStreamEvent, 16)
	go func() {
		defer close(out)
		send := func(ev TurnStreamEvent) bool {
			select {
			case out <- ev:
				return true
			case <-ctx.Done():
				return false
			}
		}
		streamed := false
		var usage *synth.Usage
		for c := range streamCh {
			if c.Error != "" {
				cause := classifyTurnError(ctx, nil, c.Error)
				send(TurnStreamEvent{Error: c.Error, Err: cause, Done: true})
				return
			}
			if c.Content != "" {
				streamed = true
				if !send(TurnStreamEvent{TextDelta: c.Content}) {
					return
				}
			}
			if c.Usage != nil && (c.Usage.PromptTokens > 0 || c.Usage.CompletionTokens > 0 || c.Usage.TotalTokens > 0) {
				u := *c.Usage
				usage = &u
			}
		}
		if err := ctx.Err(); err != nil {
			send(TurnStreamEvent{Error: err.Error(), Err: err, Done: true})
			return
		}
		var calls []synth.FunctionCall
		if len(req.Tools) > 0 {
			resp, cerr := l.provider.CallTools(ctx, &synth.ToolCallRequest{
				Model:    req.Model,
				Messages: compReq.Messages,
				Tools:    req.Tools,
			})
			if cerr != nil {
				cause := classifyTurnError(ctx, cerr, cerr.Error())
				send(TurnStreamEvent{Error: cerr.Error(), Err: cause, Done: true})
				return
			}
			if resp != nil {
				calls = resp.ToolCalls
				if !streamed && resp.Content != "" {
					if !send(TurnStreamEvent{TextDelta: resp.Content}) {
						return
					}
				}
				if usage == nil && (resp.Usage.PromptTokens > 0 || resp.Usage.CompletionTokens > 0 || resp.Usage.TotalTokens > 0) {
					u := resp.Usage
					usage = &u
				}
			}
		}
		send(TurnStreamEvent{ToolCalls: calls, Usage: usage, Done: true})
	}()
	return out, nil
}

// configTurnStreamerAdapter bridges config.NativeToolStreamer into the
// subagent NativeTurnStreamer contract so subagents reuse single-stream
// StreamTurn without falling back to the two-step Stream + CallTools flow.
type configTurnStreamerAdapter struct {
	streamer config.NativeToolStreamer
}

func (a configTurnStreamerAdapter) StreamTurn(ctx context.Context, req *TurnStreamRequest) (<-chan TurnStreamEvent, error) {
	if a.streamer == nil {
		return nil, fmt.Errorf("子代理 NativeToolStreamer 未配置")
	}
	if req == nil {
		return nil, fmt.Errorf("nil turn request")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cfgReq := &config.TurnStreamRequest{
		Model:       req.Model,
		Messages:    append([]synth.ChatMessage(nil), req.Messages...),
		Tools:       req.Tools,
		Temperature: req.Temperature,
		MaxTokens:   req.MaxTokens,
	}
	src, err := a.streamer.StreamTurn(ctx, cfgReq)
	if err != nil {
		return nil, err
	}
	out := make(chan TurnStreamEvent, 16)
	go func() {
		defer close(out)
		send := func(ev TurnStreamEvent) bool {
			select {
			case out <- ev:
				return true
			case <-ctx.Done():
				return false
			}
		}
		var lastCalls []synth.FunctionCall
		var lastUsage *synth.Usage
		for ev := range src {
			if ev.Error != "" {
				cause := classifyTurnError(ctx, nil, ev.Error)
				send(TurnStreamEvent{Error: ev.Error, Err: cause, Done: true})
				return
			}
			if ev.TextDelta != "" {
				if !send(TurnStreamEvent{TextDelta: ev.TextDelta}) {
					return
				}
			}
			if len(ev.ToolCalls) > 0 {
				lastCalls = append([]synth.FunctionCall(nil), ev.ToolCalls...)
			}
			if ev.Usage != nil && (ev.Usage.PromptTokens > 0 || ev.Usage.CompletionTokens > 0 || ev.Usage.TotalTokens > 0) {
				u := *ev.Usage
				lastUsage = &u
			}
			if ev.Done {
				send(TurnStreamEvent{ToolCalls: lastCalls, Usage: lastUsage, Done: true})
				return
			}
		}
		if err := ctx.Err(); err != nil {
			send(TurnStreamEvent{Error: err.Error(), Err: err, Done: true})
			return
		}
		send(TurnStreamEvent{ToolCalls: lastCalls, Usage: lastUsage, Done: true})
	}()
	return out, nil
}

func (c *Coordinator) newTurnStreamer(provider synth.Provider) NativeTurnStreamer {
	if c != nil && c.TurnStreamer != nil {
		if s := c.TurnStreamer(provider); s != nil {
			return s
		}
	}
	if streamer, ok := provider.(config.NativeToolStreamer); ok {
		return configTurnStreamerAdapter{streamer: streamer}
	}
	return legacyTurnStreamer{provider: provider}
}

// subagentNativeLoopEnabled reports whether subagents use the Forge-native
// parallel read-only loop (default on; FORGE_NATIVE_LOOP=0 falls back to
// Synth's ReActAgent, mirroring the main engine escape hatch).
func subagentNativeLoopEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("FORGE_NATIVE_LOOP"))) {
	case "0", "false", "no", "off":
		return false
	}
	return true
}

// SubagentUsage is the real per-worker token/cost/turn accounting collected
// from provider stream events (not estimated from prompt text).
type SubagentUsage struct {
	PromptTokens     int     `json:"prompt_tokens,omitempty"`
	CompletionTokens int     `json:"completion_tokens,omitempty"`
	TotalTokens      int     `json:"total_tokens,omitempty"`
	CostUSD          float64 `json:"cost_usd,omitempty"`
	Turns            int     `json:"turns,omitempty"`
}

var (
	synthPricingOnce sync.Once
	synthPricingMap  map[string]synth.ModelPricing
)

func workerPricingMap() map[string]synth.ModelPricing {
	synthPricingOnce.Do(func() {
		synthPricingMap = config.SynthPricingMap()
	})
	return synthPricingMap
}

// workerTimeout resolves the effective timeout for one subagent task:
// task timeout_seconds > Coordinator.WorkerTimeout > FORGE_WORKER_TIMEOUT_SEC > 3m.
func (c *Coordinator) workerTimeout(task SubagentTask) time.Duration {
	if task.TimeoutSeconds > 0 {
		return time.Duration(task.TimeoutSeconds) * time.Second
	}
	if c != nil && c.WorkerTimeout > 0 {
		return c.WorkerTimeout
	}
	if raw := strings.TrimSpace(os.Getenv("FORGE_WORKER_TIMEOUT_SEC")); raw != "" {
		if n, err := strconv.Atoi(raw); err == nil && n > 0 {
			return time.Duration(n) * time.Second
		}
	}
	return 3 * time.Minute
}

func (u *SubagentUsage) normalize(model string) {
	if u == nil {
		return
	}
	if u.TotalTokens == 0 {
		u.TotalTokens = u.PromptTokens + u.CompletionTokens
	}
	if u.CostUSD == 0 && u.TotalTokens > 0 {
		u.CostUSD = synth.EstimateCost(model, synth.Usage{
			PromptTokens:     u.PromptTokens,
			CompletionTokens: u.CompletionTokens,
			TotalTokens:      u.TotalTokens,
		}, workerPricingMap())
	}
}

func applyUsageToResult(dst *SubagentResult, u SubagentUsage) {
	if dst == nil {
		return
	}
	u.normalize(dst.Model)
	dst.PromptTokens = u.PromptTokens
	dst.CompletionTokens = u.CompletionTokens
	dst.TotalTokens = u.TotalTokens
	dst.CostUSD = u.CostUSD
	dst.Turns = u.Turns
}

func (c *Coordinator) applyUsageToWorker(id string, u SubagentUsage, model string) {
	if c == nil || c.Board == nil {
		return
	}
	u.normalize(model)
	c.Board.UpdateWorker(id, func(w *WorkerState) {
		w.PromptTokens = u.PromptTokens
		w.CompletionTokens = u.CompletionTokens
		w.TotalTokens = u.TotalTokens
		w.CostUSD = u.CostUSD
		w.Turns = u.Turns
	})
}

func (c *Coordinator) applyUsageToMission(rec *MissionRecord, u SubagentUsage, model string) {
	if c == nil || rec == nil {
		return
	}
	u.normalize(model)
	c.saveMission(rec, func(m *MissionRecord) {
		m.PromptTokens = u.PromptTokens
		m.CompletionTokens = u.CompletionTokens
		m.TotalTokens = u.TotalTokens
		m.CostUSD = u.CostUSD
		m.Turns = u.Turns
	})
}

// teamRosterText discloses the current Colony roster and the team_message
// protocol to every subagent so peer/coordinator messaging is discoverable.
func (c *Coordinator) teamRosterText() string {
	if c == nil || c.Board == nil {
		return ""
	}
	snap := c.Board.Snapshot()
	if len(snap.Workers) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("<team-roster>\n")
	sb.WriteString("- coordinator: 协调者（轮询收件箱，接收汇报/请求；用 team_message to=coordinator 发送）\n")
	for _, w := range snap.Workers {
		fmt.Fprintf(&sb, "- %s (id=%s, role=%s", w.Name, w.ID, w.Role)
		if w.ReadOnly {
			sb.WriteString(", read-only")
		}
		sb.WriteString(")\n")
	}
	sb.WriteString("Use the team_message tool (to=coordinator or a teammate name/ID, content=...) to ask questions, share findings, or report blockers. Messages are delivered to the recipient's inbox and surfaced automatically.\n</team-roster>")
	return sb.String()
}

// SubagentResult holds the outcome of a single dispatched subagent.
type SubagentResult struct {
	ID               string
	Name             string
	Role             string
	Model            string
	Output           string
	ChangedFiles     []string
	PatchText        string
	Branch           string
	WorktreePath     string
	MissionID        string
	ResumeID         string
	ReviewStatus     string
	ReviewOutput     string
	TestOutput       string
	MergeStatus      string
	MergeError       string
	PatchApplied     bool
	PromptTokens     int
	CompletionTokens int
	TotalTokens      int
	CostUSD          float64
	Turns            int
	Err              error

	worktree *WorktreeHandle
}

// TokenUsage returns the normalized total token count for reporting/budgets.
func (r SubagentResult) TokenUsage() int {
	if r.TotalTokens > 0 {
		return r.TotalTokens
	}
	return r.PromptTokens + r.CompletionTokens
}

// DispatchSubagents runs up to 6 specialized subagents with bounded concurrency (max 4),
// isolated git worktrees for writable roles when enabled, and live Board tracking.
// Tasks carrying depends_on or max_retries are automatically routed to RunDAG.
func (c *Coordinator) DispatchSubagents(ctx context.Context, goal string, tasks []SubagentTask, reuseBoard bool) ([]SubagentResult, error) {
	if len(tasks) == 0 {
		return nil, nil
	}
	if ShouldRouteToDAG(tasks) {
		return c.RunDAG(ctx, goal, tasks, DAGOptions{MaxConcurrency: 4, ReuseBoard: reuseBoard})
	}
	return c.dispatchSubagentsDirect(ctx, goal, tasks, reuseBoard)
}

// ShouldRouteToDAG reports whether tasks require dependency/retry scheduling.
func ShouldRouteToDAG(tasks []SubagentTask) bool {
	for _, t := range tasks {
		if len(t.DependsOn) > 0 || t.MaxRetries > 0 {
			return true
		}
	}
	return false
}

func (c *Coordinator) dispatchSubagentsDirect(ctx context.Context, goal string, tasks []SubagentTask, reuseBoard bool) ([]SubagentResult, error) {
	if len(tasks) == 0 {
		return nil, nil
	}
	if len(tasks) > 6 {
		tasks = tasks[:6]
	}

	roles := LoadRoles(c.Cfg.Cwd, c.Cfg.DataDir)
	teamID := fmt.Sprintf("team-%d", time.Now().UnixMilli()%1000000)
	if !reuseBoard {
		title := strings.TrimSpace(goal)
		if title == "" {
			title = fmt.Sprintf("并行派发 %d 个子代理", len(tasks))
		}
		c.Board.StartRun(teamID, "subagents", title)
	}

	type prepared struct {
		idx          int
		id           string
		name         string
		spec         RoleSpec
		cfg          config.Config
		provider     synth.Provider
		readOnly     bool
		useWT        bool
		task         SubagentTask
		originalTask string
		resume       *MissionRecord
	}

	preps := make([]prepared, 0, len(tasks))
	for i, t := range tasks {
		originalTask := strings.TrimSpace(t.Task)
		var prevWorker *WorkerState
		var resumeRec *MissionRecord
		if rid := strings.TrimSpace(t.ResumeID); rid != "" {
			if c.Board != nil {
				if pw, ok := c.Board.WorkerByNameOrID(rid); ok {
					cp := pw
					prevWorker = &cp
				}
			}
			if rec, rerr := c.missionStore().FindByResumeID(rid); rerr == nil && rec != nil {
				resumeRec = rec
			}
			if resumeRec == nil && prevWorker != nil && strings.TrimSpace(prevWorker.MissionID) != "" {
				if rec, lerr := c.missionStore().Load(prevWorker.MissionID); lerr == nil && rec != nil {
					resumeRec = rec
				}
			}
		}
		if resumeRec != nil {
			if strings.TrimSpace(t.Task) == "" || strings.TrimSpace(t.Task) == strings.TrimSpace(resumeRec.Task) {
				t.Task = "继续完成上述断点中的原始任务；已有 worktree 改动必须保留，不要重做已完成部分，直接补齐剩余工作并给出最终结果。"
			}
			if strings.TrimSpace(t.Role) == "" {
				t.Role = resumeRec.Role
			}
			if strings.TrimSpace(t.Name) == "" {
				t.Name = resumeRec.Worker
			}
			if originalTask == "" {
				originalTask = strings.TrimSpace(resumeRec.Task)
			}
		}
		roleKey := strings.ToLower(strings.TrimSpace(t.Role))
		if roleKey == "" && prevWorker != nil {
			roleKey = strings.ToLower(strings.TrimSpace(prevWorker.Role))
		}
		if roleKey == "" {
			roleKey = "explorer"
		}
		if prevWorker != nil || resumeRec != nil {
			var ctxBuf strings.Builder
			ctxID, ctxName, ctxRole := "", "", ""
			resumeID := strings.TrimSpace(t.ResumeID)
			if prevWorker != nil {
				ctxID, ctxName, ctxRole = prevWorker.ID, prevWorker.Name, prevWorker.Role
			}
			if resumeRec != nil {
				if ctxID == "" {
					ctxID = resumeRec.WorkerID
				}
				if ctxName == "" {
					ctxName = resumeRec.Worker
				}
				if ctxRole == "" {
					ctxRole = resumeRec.Role
				}
				if resumeID == "" {
					resumeID = resumeRec.ResumeID
				}
			}
			fmt.Fprintf(&ctxBuf, "<previous-worker-context id=%q name=%q role=%q resume_id=%q>\n", ctxID, ctxName, ctxRole, resumeID)
			if resumeRec != nil {
				prevTask := strings.TrimSpace(resumeRec.Task)
				if prevTask == "" {
					prevTask = strings.TrimSpace(resumeRec.Goal)
				}
				fmt.Fprintf(&ctxBuf, "Original task: %s\nCheckpoint state: %s (attempt %d)\n", prevTask, resumeRec.CheckpointState, resumeRec.Attempts)
				if strings.TrimSpace(resumeRec.Error) != "" {
					fmt.Fprintf(&ctxBuf, "Previous error: %s\n", resumeRec.Error)
				}
				if strings.TrimSpace(resumeRec.PartialOutput) != "" {
					partial := resumeRec.PartialOutput
					if trunc, truncated := textutil.TruncateRunes(partial, 2000); truncated {
						partial = trunc + "…"
					}
					fmt.Fprintf(&ctxBuf, "Previous partial output:\n%s\n", partial)
				}
				if len(resumeRec.ChangedFiles) > 0 {
					fmt.Fprintf(&ctxBuf, "Previously changed files: %s\n", strings.Join(resumeRec.ChangedFiles, ", "))
				}
				if strings.TrimSpace(resumeRec.WorktreePath) != "" {
					fmt.Fprintf(&ctxBuf, "Existing isolated worktree: %s (branch %s) — continue in place and keep existing changes.\n", resumeRec.WorktreePath, resumeRec.Branch)
				}
			} else if prevWorker != nil {
				fmt.Fprintf(&ctxBuf, "Original task: %s\n\nPrevious output:\n%s", prevWorker.Task, prevWorker.FullOutput)
				if len(prevWorker.ChangedFiles) > 0 {
					fmt.Fprintf(&ctxBuf, "\n\nPreviously changed files: %s", strings.Join(prevWorker.ChangedFiles, ", "))
				}
			}
			ctxBuf.WriteString("\n</previous-worker-context>\n\nFollow-up instruction:\n")
			t.Task = ctxBuf.String() + t.Task
		}
		spec, ok := roles[roleKey]
		if !ok {
			spec = roles["explorer"]
			spec.Name = roleKey
		}
		name := strings.TrimSpace(t.Name)
		if name == "" {
			name = fmt.Sprintf("%s-%d", spec.Name, i+1)
		}
		id := fmt.Sprintf("w-%d-%s", i+1, name)
		if resumeRec != nil {
			if strings.TrimSpace(resumeRec.Worker) != "" {
				name = resumeRec.Worker
			}
			if strings.TrimSpace(resumeRec.WorkerID) != "" {
				id = resumeRec.WorkerID
			}
		}

		// Plan mode always forces subagents to read-only.
		readOnly := spec.ReadOnly || c.Cfg.Mode == config.ModePlan || c.forceReadOnly
		useWT := !readOnly && spec.Worktree
		if t.Worktree != nil {
			useWT = !readOnly && *t.Worktree
		}
		if resumeRec != nil && (strings.TrimSpace(resumeRec.WorktreePath) != "" || strings.TrimSpace(resumeRec.Branch) != "") {
			// Resume missions always reattach to their preserved worktree, even
			// in read-only modes; never silently fall back to the main checkout.
			useWT = true
		}

		subCfg := c.Cfg
		if readOnly {
			subCfg.Mode = config.ModePlan
		}
		if spec.Provider != "" {
			subCfg.Provider = spec.Provider
		}
		if t.Provider != "" {
			subCfg.Provider = strings.ToLower(strings.TrimSpace(t.Provider))
		}
		if strings.TrimSpace(t.Provider) == "" && strings.TrimSpace(t.Model) == "" && len(c.AgentModels) > 0 {
			rName := strings.TrimSpace(t.Role)
			if rName == "" {
				rName = "explorer"
			}
			if route, ok := c.AgentModels[strings.ToLower(rName)]; ok {
				if route.Provider != "" {
					t.Provider = route.Provider
				}
				if route.Model != "" {
					t.Model = route.Model
				}
				if route.BaseURL != "" {
					t.BaseURL = route.BaseURL
				}
			}
		}
		if spec.Model != "" {
			subCfg.Model = spec.Model
		}
		if t.Provider != "" {
			subCfg.Provider = strings.ToLower(strings.TrimSpace(t.Provider))
		}
		if t.Model != "" {
			subCfg.Model = strings.TrimSpace(t.Model)
		}
		if t.BaseURL != "" {
			subCfg.BaseURL = strings.TrimSpace(t.BaseURL)
		}
		if spec.Thinking != "" {
			subCfg.ThinkingEffort = spec.Thinking
		}
		if t.Thinking != "" {
			subCfg.ThinkingEffort = t.Thinking
		}

		prov := c.Provider
		if subCfg.Provider != c.Cfg.Provider || subCfg.Model != c.Cfg.Model || subCfg.BaseURL != c.Cfg.BaseURL {
			if subCfg.Provider != c.Cfg.Provider {
				if strings.TrimSpace(t.BaseURL) == "" {
					if pr, ok := config.Presets[subCfg.Provider]; ok {
						subCfg.BaseURL = pr.BaseURL
					}
				}
				subCfg.APIKey = config.ResolveProviderAPIKey(subCfg.DataDir, subCfg.Provider)
			}
			if custom, err := config.BuildProvider(subCfg); err == nil && custom != nil {
				prov = custom
			}
		}

		preps = append(preps, prepared{
			idx:          i,
			id:           id,
			name:         name,
			spec:         spec,
			cfg:          subCfg,
			provider:     prov,
			readOnly:     readOnly,
			useWT:        useWT,
			task:         t,
			originalTask: originalTask,
			resume:       resumeRec,
		})

		ws := WorkerState{
			ID:       id,
			Name:     name,
			Role:     spec.Name,
			Model:    subCfg.Model,
			Thinking: string(subCfg.ThinkingEffort),
			ReadOnly: readOnly,
			Task:     t.Task,
			Status:   StatusQueued,
		}
		if resumeRec != nil {
			ws.WorktreePath = resumeRec.WorktreePath
			ws.Branch = resumeRec.Branch
			ws.MissionID = resumeRec.ID
			ws.MissionState = MissionRunning
		}
		if existing, ok := c.Board.WorkerByNameOrID(id); ok && existing.ID == id {
			c.Board.UpdateWorker(id, func(w *WorkerState) { *w = ws })
		} else {
			c.Board.AddWorker(ws)
		}
		c.Board.Post("coordinator", name, "brief", t.Task)
	}

	results := make([]SubagentResult, len(preps))
	rosterText := c.teamRosterText()
	sem := make(chan struct{}, 4)
	var wg sync.WaitGroup

	for _, p := range preps {
		wg.Add(1)
		go func(item prepared) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				c.Board.UpdateWorker(item.id, func(w *WorkerState) {
					w.Status = StatusCancelled
					w.Error = ctx.Err().Error()
				})
				results[item.idx] = SubagentResult{ID: item.id, Name: item.name, Role: item.spec.Name, Model: item.cfg.Model, Err: ctx.Err()}
				return
			}

			start := time.Now()
			targetCwd := c.Cfg.Cwd
			var wt *WorktreeHandle
			if item.useWT {
				var h *WorktreeHandle
				var werr error
				if item.resume != nil && (strings.TrimSpace(item.resume.WorktreePath) != "" || strings.TrimSpace(item.resume.Branch) != "") {
					h, werr = c.resumeWorktree(item.resume)
				} else {
					wtID := item.id
					h, werr = CreateWorktreeWithOptions(c.Cfg.Cwd, c.Cfg.DataDir, wtID, WorktreeOptions{})
					if werr != nil {
						// A preserved dirty worktree from an earlier failed attempt
						// must never be reset or clobbered by a fresh dispatch:
						// allocate a distinct worktree id/branch instead.
						candidate := filepath.Join(c.Cfg.DataDir, "worktrees", sanitizeWorktreeID(wtID))
						if _, serr := os.Stat(candidate); serr == nil {
							altID := fmt.Sprintf("%s-%d", item.id, time.Now().UnixMilli()%1000000)
							if altH, altErr := CreateWorktreeWithOptions(c.Cfg.Cwd, c.Cfg.DataDir, altID, WorktreeOptions{}); altErr == nil {
								h, werr = altH, nil
							}
						}
					}
				}
				if werr != nil {
					if item.resume != nil {
						c.saveMission(item.resume, func(m *MissionRecord) {
							m.Status = MissionFailed
							m.Error = fmt.Sprintf("恢复隔离 worktree 失败：%v", werr)
							if strings.TrimSpace(m.CheckpointState) == "" {
								m.CheckpointState = MissionCheckpointFailed
							}
						})
					}
					c.finishWorkerError(item.id, item.name, item.spec.Name, item.cfg.Model, start, fmt.Errorf("创建隔离 worktree 失败：%w", werr), &results[item.idx])
					if item.resume != nil {
						results[item.idx].MissionID = item.resume.ID
						results[item.idx].ResumeID = item.resume.ResumeID
						results[item.idx].WorktreePath = item.resume.WorktreePath
						results[item.idx].Branch = item.resume.Branch
					}
					return
				}
				if h != nil {
					wt = h
					targetCwd = h.Path
				}
			}

			var mission *MissionRecord
			if wt != nil {
				if item.resume != nil {
					mission = item.resume
					c.saveMission(mission, func(m *MissionRecord) {
						m.TeamID = teamID
						m.Worker = item.name
						m.WorkerID = item.id
						m.Role = item.spec.Name
						if strings.TrimSpace(goal) != "" {
							m.Goal = goal
						}
						if strings.TrimSpace(m.Task) == "" {
							m.Task = item.originalTask
						}
						if m.Task == "" {
							m.Task = item.task.Task
						}
						m.Branch = wt.Branch
						m.WorktreePath = wt.Path
						m.BaseRef = wt.BaseRef
						m.Status = MissionRunning
						// Keep the previous checkpoint, ResumeID, partial output and
						// error until this attempt reaches a terminal state so a crash
						// mid-retry leaves the mission resumable.
						m.Attempts++
					})
				} else if c.AutoGate {
					mission = c.beginWritableMission(teamID, goal, item.id, item.name, item.spec.Name, wt, item.originalTask)
				}
			}

			c.Board.UpdateWorker(item.id, func(w *WorkerState) {
				w.Status = StatusRunning
				w.StartedAt = start
				if wt != nil {
					w.WorktreePath = wt.Path
					w.Branch = wt.Branch
				}
				if mission != nil {
					w.MissionID = mission.ID
					w.MissionState = MissionRunning
				}
			})

			var subTools []synth.Tool
			if c.BuildTools != nil {
				subTools = c.BuildTools(targetCwd, item.readOnly)
			}
			if c.Board != nil {
				subTools = wrapSteeringTools(subTools, c.Board, item.id)
			}
			reg := synth.NewToolRegistry()
			for _, tl := range subTools {
				_ = reg.Register(tl)
			}
			if c.Board != nil {
				_ = reg.Register(newTeamMessageTool(c.Board, item.name))
			}

			basePrompt := c.BaseSysPrompt
			if strings.TrimSpace(c.SubagentBasePrompt) != "" {
				basePrompt = c.SubagentBasePrompt
			}
			sysPrompt := item.spec.SystemPrompt
			if basePrompt != "" {
				sysPrompt = basePrompt + "\n\n<subagent-role name=\"" + item.spec.Name + "\">\n" + item.spec.SystemPrompt + "\n</subagent-role>"
			}
			if rosterText != "" {
				sysPrompt += "\n\n" + rosterText
			}
			if len(item.task.FilesScope) > 0 {
				sysPrompt += "\n\nFocus strictly on files/directories: " + strings.Join(item.task.FilesScope, ", ")
			}

			maxTurns := item.spec.MaxTurns
			if maxTurns <= 0 {
				maxTurns = 14
			}

			runCtx, cancel := context.WithTimeout(ctx, c.workerTimeout(item.task))
			defer cancel()

			sessionID := strings.TrimSpace(item.task.ResumeID)
			if sessionID == "" {
				if mission != nil {
					sessionID = mission.ID
				} else {
					sessionID = item.id
				}
			}

			var ans strings.Builder
			onToken := func(tok string) {
				ans.WriteString(tok)
			}
			onTool := func(phase, toolName, detail string) {
				if phase != "call" || c.Board == nil {
					return
				}
				live := "⚙ " + strings.TrimSpace(toolName)
				if d := strings.TrimSpace(detail); d != "" {
					live += " · " + summarizeText(d, 60)
				}
				if strings.TrimSpace(toolName) == "" {
					live = "⚙ " + summarizeText(detail, 70)
				}
				c.Board.UpdateWorker(item.id, func(w *WorkerState) {
					w.Summary = live
				})
			}

			var finalOut string
			var runErr error
			usage := SubagentUsage{}
			if subagentNativeLoopEnabled() {
				finalOut, runErr = c.runSubagentNativeLoop(runCtx, item.provider, item.cfg, sessionID, item.id, item.name, sysPrompt, item.task.Task, reg, maxTurns, onToken, onTool, &usage)
			} else {
				scopedDefs := config.ToolDefinitionsFromRegistry(reg.Definitions())
				scopedProvider := config.ScopedToolProvider(item.provider, scopedDefs)
				agentOpts := []synth.AgentOption{
					synth.WithToolkit(reg),
					synth.WithMaxTurns(maxTurns),
					synth.WithTemperature(item.cfg.Temperature),
					synth.WithContextWindow(synth.NewTokenBudgetStrategy(4)),
					synth.WithSessionID(sessionID),
				}
				if c.Cost != nil {
					agentOpts = append(agentOpts, synth.WithCostTracker(c.Cost))
				}
				costBase := 0
				if c.Cost != nil {
					costBase = len(c.Cost.Records())
				}
				agent, aerr := synth.NewAgent(item.name, sysPrompt, scopedProvider, agentOpts...)
				if aerr != nil {
					runErr = aerr
				} else {
					usage.Turns = 1
					for ev, evErr := range agent.EventsSeq(runCtx, synth.Message{Role: "user", Content: item.task.Task}) {
						if evErr != nil {
							runErr = evErr
							break
						}
						switch ev.Type {
						case synth.StreamEventToken:
							onToken(ev.Content)
						case synth.StreamEventToolCall:
							if detail := strings.TrimSpace(ev.Content); detail != "" {
								onTool("call", "", detail)
							}
						case synth.StreamEventComplete:
							if ans.Len() == 0 && ev.Content != "" {
								onToken(ev.Content)
							}
						case synth.StreamEventError:
							runErr = classifyTurnError(runCtx, nil, ev.Content)
						}
					}
					finalOut = strings.TrimSpace(ans.String())
				}
				if c.Cost != nil {
					recs := c.Cost.Records()
					if costBase > len(recs) {
						costBase = len(recs)
					}
					for _, rec := range recs[costBase:] {
						if rec.SessionID != sessionID && rec.AgentName != item.name {
							continue
						}
						usage.PromptTokens += rec.PromptTokens
						usage.CompletionTokens += rec.CompletionTokens
						usage.TotalTokens += rec.TotalTokens
						usage.CostUSD += rec.CostUSD
					}
				}
			}
			usage.normalize(item.cfg.Model)
			if runErr != nil {
				if cerr := runCtx.Err(); cerr != nil {
					runErr = cerr
				}
			}

			var changedFiles []string
			var patchText string
			if wt != nil {
				changedFiles, patchText = wt.CaptureChanges()
			}

			if runErr != nil {
				if mission == nil && wt != nil {
					mission = c.beginWritableMission(teamID, goal, item.id, item.name, item.spec.Name, wt, item.originalTask)
				}
				if mission != nil {
					c.saveMissionCheckpoint(mission, wt, strings.TrimSpace(ans.String()), runErr)
					c.applyUsageToMission(mission, usage, item.cfg.Model)
				}
				c.finishWorkerError(item.id, item.name, item.spec.Name, item.cfg.Model, start, runErr, &results[item.idx])
				applyUsageToResult(&results[item.idx], usage)
				c.applyUsageToWorker(item.id, usage, item.cfg.Model)
				results[item.idx].Branch = branchOf(wt)
				results[item.idx].WorktreePath = worktreePathOf(wt)
				results[item.idx].ChangedFiles = changedFiles
				results[item.idx].PatchText = patchText
				results[item.idx].MissionID = missionIDIf(mission)
				if mission != nil {
					results[item.idx].ResumeID = mission.ResumeID
					c.Board.UpdateWorker(item.id, func(w *WorkerState) {
						w.MissionState = MissionFailed
					})
				}
				return
			}

			finalOut = strings.TrimSpace(finalOut)
			if finalOut == "" {
				finalOut = strings.TrimSpace(ans.String())
			}
			summary := summarizeText(finalOut, 110)
			dur := time.Since(start)
			if mission != nil {
				c.saveMission(mission, func(m *MissionRecord) {
					m.ChangedFiles = append([]string(nil), changedFiles...)
					m.Status = MissionReviewing
					m.ReviewStatus = ReviewPending
					m.CheckpointState = ""
					m.Error = ""
					m.MergeError = ""
					m.PartialOutput = ""
					if wt != nil {
						m.WorktreePath = wt.Path
						m.Branch = wt.Branch
					}
				})
				c.applyUsageToMission(mission, usage, item.cfg.Model)
			}
			c.Board.UpdateWorker(item.id, func(w *WorkerState) {
				w.Status = StatusCompleted
				w.FinishedAt = time.Now()
				w.Duration = dur
				w.Summary = summary
				w.FullOutput = finalOut
				w.ChangedFiles = changedFiles
				w.PatchText = patchText
				w.PromptTokens = usage.PromptTokens
				w.CompletionTokens = usage.CompletionTokens
				w.TotalTokens = usage.TotalTokens
				w.CostUSD = usage.CostUSD
				w.Turns = usage.Turns
				if mission != nil {
					w.MissionState = mission.Status
					w.ReviewStatus = ReviewPending
				}
			})
			reportMsg := finalOut
			if len(changedFiles) > 0 {
				reportMsg += fmt.Sprintf("\n[改动文件: %s]", strings.Join(changedFiles, ", "))
			}
			if wt != nil {
				reportMsg += fmt.Sprintf("\n[分支: %s · worktree: %s]", wt.Branch, wt.Path)
				if !c.AutoGate && item.resume == nil {
					// Direct dispatch (spawn_agent) keeps the old behavior: capture
					// the patch, then release the temporary worktree. The named
					// branch survives for inspection/apply. Resumed missions keep
					// their preserved worktree until the gate/apply path decides.
					_ = wt.CleanupWorktree(false)
					c.Board.UpdateWorker(item.id, func(w *WorkerState) {
						w.WorktreePath = ""
					})
				}
			}
			c.Board.Post(item.name, "coordinator", "report", reportMsg)

			results[item.idx] = SubagentResult{
				ID:               item.id,
				Name:             item.name,
				Role:             item.spec.Name,
				Model:            item.cfg.Model,
				Output:           finalOut,
				ChangedFiles:     changedFiles,
				PatchText:        patchText,
				Branch:           branchOf(wt),
				WorktreePath:     worktreePathOf(wt),
				MissionID:        missionIDIf(mission),
				ResumeID:         resumeIDIf(mission),
				ReviewStatus:     ReviewPending,
				PromptTokens:     usage.PromptTokens,
				CompletionTokens: usage.CompletionTokens,
				TotalTokens:      usage.TotalTokens,
				CostUSD:          usage.CostUSD,
				Turns:            usage.Turns,
				worktree:         wt,
			}
		}(p)
	}

	wg.Wait()

	if c.AutoGate {
		c.runReviewGate(ctx, teamID, goal, results)
	}

	if !reuseBoard {
		finalStatus := StatusCompleted
		for _, r := range results {
			if r.Err != nil {
				finalStatus = StatusFailed
				break
			}
		}
		c.Board.FinishRun(finalStatus)
	}
	return results, nil
}

func (c *Coordinator) finishWorkerError(id, name, role, model string, start time.Time, err error, dst *SubagentResult) {
	status := StatusFailed
	if err == context.Canceled || err == context.DeadlineExceeded {
		status = StatusCancelled
	}
	dur := time.Since(start)
	c.Board.UpdateWorker(id, func(w *WorkerState) {
		w.Status = status
		w.FinishedAt = time.Now()
		w.Duration = dur
		w.Error = err.Error()
	})
	c.Board.Post(name, "coordinator", "system", "任务失败："+err.Error())
	*dst = SubagentResult{ID: id, Name: name, Role: role, Model: model, Err: err}
}

func resumeIDIf(rec *MissionRecord) string {
	if rec == nil {
		return ""
	}
	return rec.ResumeID
}

// beginWritableMission starts a durable mission record carrying the original
// task so a failed worker can be resumed later.
func (c *Coordinator) beginWritableMission(teamID, goal, workerID, workerName, role string, wt *WorktreeHandle, task string) *MissionRecord {
	rec := c.beginMission(teamID, goal, workerID, workerName, role, wt)
	if rec == nil {
		return nil
	}
	c.saveMission(rec, func(r *MissionRecord) {
		r.Task = strings.TrimSpace(task)
		if r.Task == "" {
			r.Task = strings.TrimSpace(goal)
		}
		r.Attempts = 1
	})
	return rec
}

// saveMissionCheckpoint persists the failure/timeout state, partial output,
// changed files, preserved worktree and the ResumeID needed by /colony retry.
func (c *Coordinator) saveMissionCheckpoint(rec *MissionRecord, wt *WorktreeHandle, partial string, runErr error) {
	if rec == nil {
		return
	}
	var files []string
	if wt != nil {
		files, _ = wt.CaptureChanges()
	}
	state := MissionCheckpointFailed
	switch {
	case errors.Is(runErr, context.DeadlineExceeded):
		state = MissionCheckpointTimeout
	case errors.Is(runErr, context.Canceled):
		state = MissionCheckpointCancelled
	}
	nextResume := rec.NextResumeID()
	c.saveMission(rec, func(m *MissionRecord) {
		m.Status = MissionFailed
		if runErr != nil {
			m.Error = runErr.Error()
		}
		m.CheckpointState = state
		m.PartialOutput = partial
		m.ChangedFiles = append([]string(nil), files...)
		if wt != nil {
			m.WorktreePath = wt.Path
			m.Branch = wt.Branch
		}
		m.ResumeID = nextResume
	})
}

// resumeWorktree reattaches a retried worker to its preserved worktree/branch.
// Existing uncommitted changes are kept (ReuseDirty) so retry continues in place.
func (c *Coordinator) resumeWorktree(rec *MissionRecord) (*WorktreeHandle, error) {
	if rec == nil {
		return nil, nil
	}
	id := ""
	if wtPath := strings.TrimSpace(rec.WorktreePath); wtPath != "" {
		id = filepath.Base(filepath.Clean(wtPath))
	}
	if id == "" {
		id = strings.TrimSpace(rec.WorkerID)
	}
	if id == "" {
		id = strings.TrimPrefix(strings.TrimSpace(rec.Branch), "forge/")
	}
	opts := WorktreeOptions{Branch: strings.TrimSpace(rec.Branch), ReuseDirty: true}
	if wtPath := strings.TrimSpace(rec.WorktreePath); wtPath != "" {
		opts.BaseDir = filepath.Dir(filepath.Clean(wtPath))
	}
	h, err := CreateWorktreeWithOptions(c.Cfg.Cwd, c.Cfg.DataDir, id, opts)
	if err != nil {
		return nil, err
	}
	if h == nil {
		return nil, fmt.Errorf("当前目录不是 git 仓库，无法恢复隔离 worktree")
	}
	return h, nil
}

// RetryWorker resumes a failed or timed-out writable subagent in place using
// the ResumeID checkpoint and preserved worktree saved on its MissionRecord.
// Existing worktree changes are kept.
func (c *Coordinator) RetryWorker(ctx context.Context, member string) (SubagentResult, error) {
	member = strings.TrimSpace(member)
	if member == "" {
		return SubagentResult{}, fmt.Errorf("缺少要续跑的成员名")
	}
	if c.Board == nil {
		c.Board = NewBoard()
	}
	rec, err := c.findRetryMission(member)
	if err != nil {
		return SubagentResult{}, err
	}
	if c.Cfg.Mode.IsReadOnly() {
		if c.Cfg.Mode == config.ModeAsk {
			return SubagentResult{}, fmt.Errorf("当前处于 Ask 只读模式（%s），请先执行 /build 再执行 /colony retry", c.Cfg.Mode)
		}
		return SubagentResult{}, fmt.Errorf("当前处于 Plan 只读模式（%s），请先执行 /build 再执行 /colony retry", c.Cfg.Mode)
	}
	if !rec.Retryable() {
		return SubagentResult{}, fmt.Errorf("成员 %s 当前状态为 %s，没有可续跑的失败断点（需要失败/超时且保留 worktree）", rec.Worker, rec.Status)
	}
	// /colony retry finishes the worker through the same review/merge gate as
	// RunTeam so merged worktree changes are not left stranded after success.
	c.AutoGate = true
	taskText := strings.TrimSpace(rec.Task)
	if taskText == "" {
		taskText = strings.TrimSpace(rec.Goal)
	}
	if taskText == "" {
		return SubagentResult{}, fmt.Errorf("成员 %s 的断点记录缺少原始任务文本，无法续跑", rec.Worker)
	}
	if strings.TrimSpace(rec.ResumeID) == "" {
		next := rec.NextResumeID()
		c.saveMission(rec, func(m *MissionRecord) { m.ResumeID = next })
	}
	resumeID := rec.ResumeID
	if c.Board != nil {
		c.Board.Post("coordinator", rec.Worker, "system",
			fmt.Sprintf("从断点 %s 原地续跑成员 %s（worktree %s，分支 %s）", resumeID, rec.Worker, rec.WorktreePath, rec.Branch))
	}
	results, derr := c.DispatchSubagents(ctx, rec.Goal, []SubagentTask{{
		Name:     rec.Worker,
		Role:     rec.Role,
		Task:     taskText,
		ResumeID: resumeID,
	}}, true)
	if derr != nil {
		return SubagentResult{}, derr
	}
	if len(results) == 0 {
		return SubagentResult{}, fmt.Errorf("续跑未返回结果")
	}
	res := results[0]
	if c.Board != nil {
		if res.Err == nil {
			c.Board.FinishRun(StatusCompleted)
		} else {
			c.Board.FinishRun(StatusFailed)
		}
	}
	return res, nil
}

func (c *Coordinator) findRetryMission(member string) (*MissionRecord, error) {
	store := c.missionStore()
	if rec, err := store.FindByWorker(member); err == nil && rec != nil {
		return rec, nil
	}
	if c.Board != nil {
		if w, ok := c.Board.WorkerByNameOrID(member); ok && strings.TrimSpace(w.MissionID) != "" {
			if rec, err := store.Load(w.MissionID); err == nil && rec != nil {
				return rec, nil
			}
		}
	}
	return nil, fmt.Errorf("未找到成员 %s 的任务断点记录（可先用 /colony board 查看成员）", member)
}

// runSubagentNativeLoop drives a subagent with the single-stream native loop:
// each round streams text, executes read-only tool calls concurrently in
// deterministic order, and keeps mutating calls strictly serial.
type teamMessageTool struct {
	board  *Board
	sender string
}

func newTeamMessageTool(board *Board, sender string) synth.Tool {
	return &teamMessageTool{board: board, sender: sender}
}

func (t *teamMessageTool) Name() string { return "team_message" }
func (t *teamMessageTool) Description() string {
	return "Send a direct message to \"coordinator\" or another Colony worker (by name or ID) via the shared Board inbox."
}
func (t *teamMessageTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"to":{"type":"string","description":"目标成员名/ID 或 coordinator"},"content":{"type":"string","description":"消息内容"}},"required":["to","content"]}`)
}
func (t *teamMessageTool) Execute(_ context.Context, raw json.RawMessage) (*synth.ToolResult, error) {
	if t == nil || t.board == nil {
		return synth.NewToolErrorResult("团队消息板不可用"), nil
	}
	var args struct {
		To      string `json:"to"`
		Content string `json:"content"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return synth.NewToolErrorResult("参数解析失败：" + err.Error()), nil
	}
	if !t.board.SendDirect(t.sender, args.To, args.Content) {
		return synth.NewToolErrorResult("发送失败：目标成员不存在或内容为空"), nil
	}
	return synth.NewToolResult("✓ 已发送消息给 " + args.To), nil
}

func (c *Coordinator) drainSubagentInboxFrame(workerID, workerName string) string {
	if c == nil || c.Board == nil {
		return ""
	}
	msgs := c.Board.PollInbox(workerID)
	if workerName != "" && !strings.EqualFold(workerName, workerID) {
		msgs = append(msgs, c.Board.PollInbox(workerName)...)
	}
	if len(msgs) == 0 {
		return ""
	}
	var sb strings.Builder
	sb.WriteString("<team-inbox>\n")
	for _, m := range msgs {
		fmt.Fprintf(&sb, "[%s] %s\n", m.From, m.Content)
	}
	sb.WriteString("</team-inbox>")
	return sb.String()
}

func (c *Coordinator) runSubagentNativeLoop(
	ctx context.Context,
	provider synth.Provider,
	cfg config.Config,
	sessionID string,
	workerID, workerName string,
	sysPrompt, task string,
	reg *synth.ToolRegistry,
	maxTurns int,
	onToken func(string),
	onTool func(phase, name, detail string),
	usage *SubagentUsage,
) (string, error) {
	if maxTurns <= 0 {
		maxTurns = 14
	}
	streamer := c.newTurnStreamer(provider)
	messages := []synth.ChatMessage{
		{Role: "system", Content: sysPrompt},
		{Role: "user", Content: task},
	}
	temp := cfg.Temperature
	finalText := ""
	for round := 0; round < maxTurns; round++ {
		if err := ctx.Err(); err != nil {
			return strings.TrimSpace(finalText), err
		}
		if inbox := c.drainSubagentInboxFrame(workerID, workerName); inbox != "" {
			messages = append(messages, synth.ChatMessage{Role: "user", Content: inbox})
		}
		toolDefs := config.ToolDefinitionsFromRegistry(reg.Definitions())
		reqCtx := config.WithRequestTools(ctx, toolDefs)
		ch, err := streamer.StreamTurn(reqCtx, &TurnStreamRequest{
			Model:       cfg.Model,
			Messages:    messages,
			Tools:       toolDefs,
			Temperature: &temp,
			MaxTokens:   cfg.MaxTokens,
		})
		if err != nil {
			if cerr := ctx.Err(); cerr != nil {
				return strings.TrimSpace(finalText), cerr
			}
			return strings.TrimSpace(finalText), err
		}
		var roundText strings.Builder
		var calls []synth.FunctionCall
		var usageEv *synth.Usage
		var roundErr error
		for ev := range ch {
			if ev.Error != "" {
				roundErr = classifyTurnError(ctx, ev.Err, ev.Error)
				break
			}
			if ev.TextDelta != "" {
				roundText.WriteString(ev.TextDelta)
				if onToken != nil {
					onToken(ev.TextDelta)
				}
			}
			if len(ev.ToolCalls) > 0 {
				calls = append([]synth.FunctionCall(nil), ev.ToolCalls...)
			}
			if ev.Usage != nil && (ev.Usage.PromptTokens > 0 || ev.Usage.CompletionTokens > 0 || ev.Usage.TotalTokens > 0) {
				u := *ev.Usage
				usageEv = &u
			}
		}
		if roundErr != nil {
			if cerr := ctx.Err(); cerr != nil {
				roundErr = cerr
			}
			for range ch {
			}
			return strings.TrimSpace(roundText.String()), roundErr
		}
		if err := ctx.Err(); err != nil {
			return strings.TrimSpace(roundText.String()), err
		}
		if usage != nil {
			u := synth.Usage{}
			if usageEv != nil {
				u = *usageEv
			}
			if u.TotalTokens == 0 && (u.PromptTokens > 0 || u.CompletionTokens > 0) {
				u.TotalTokens = u.PromptTokens + u.CompletionTokens
			}
			usage.PromptTokens += u.PromptTokens
			usage.CompletionTokens += u.CompletionTokens
			usage.TotalTokens += u.TotalTokens
			usage.Turns++
			if u.TotalTokens > 0 || u.PromptTokens > 0 || u.CompletionTokens > 0 {
				usage.CostUSD += synth.EstimateCost(cfg.Model, u, workerPricingMap())
			}
		}
		if c.Cost != nil && usageEv != nil {
			agentName := strings.TrimSpace(workerName)
			if agentName == "" {
				agentName = sessionID
			}
			_ = c.Cost.Record(cfg.Model, sessionID, agentName, *usageEv)
		}
		if c.OnBilling != nil {
			c.OnBilling("subagent", strings.TrimSpace(workerName), cfg.Model, usageEv)
		}
		finalText = roundText.String()
		if len(calls) == 0 {
			return strings.TrimSpace(finalText), nil
		}
		normalized := make([]synth.FunctionCall, len(calls))
		for i, tc := range calls {
			if strings.TrimSpace(tc.ID) == "" {
				tc.ID = fmt.Sprintf("tc-%d-%d", round, i)
			}
			normalized[i] = tc
		}
		messages = append(messages, synth.ChatMessage{
			Role:      "assistant",
			Content:   finalText,
			ToolCalls: normalized,
		})
		results := c.executeSubagentToolRound(ctx, reg, normalized, cfg.Approval != config.ApprovalAll, onTool)
		for i, tc := range normalized {
			res := results[i]
			if res == nil {
				res = synth.NewToolErrorResult("tool returned no result")
			}
			messages = append(messages, synth.ChatMessage{
				Role:        "tool",
				ToolCallID:  tc.ID,
				Content:     res.Content,
				IsToolError: res.IsError,
			})
		}
		if inbox := c.drainSubagentInboxFrame(workerID, workerName); inbox != "" {
			messages = append(messages, synth.ChatMessage{Role: "user", Content: inbox})
		}
	}
	return strings.TrimSpace(finalText), fmt.Errorf("max turns exceeded (%d)", maxTurns)
}

func (c *Coordinator) executeSubagentToolRound(
	ctx context.Context,
	reg *synth.ToolRegistry,
	calls []synth.FunctionCall,
	allowParallel bool,
	onTool func(phase, name, detail string),
) []*synth.ToolResult {
	results := make([]*synth.ToolResult, len(calls))
	execOne := func(tc synth.FunctionCall) *synth.ToolResult {
		if reg == nil {
			return synth.NewToolErrorResult("unknown tool: " + tc.Name)
		}
		tool, ok := reg.Get(tc.Name)
		if !ok || tool == nil {
			return synth.NewToolErrorResult("unknown tool: " + tc.Name)
		}
		raw := json.RawMessage(tc.Arguments)
		if len(strings.TrimSpace(tc.Arguments)) == 0 {
			raw = json.RawMessage(`{}`)
		}
		res, err := tool.Execute(ctx, raw)
		if err != nil {
			return synth.NewToolErrorResult(err.Error())
		}
		if res == nil {
			return synth.NewToolResult("")
		}
		return res
	}
	isParallel := func(tc synth.FunctionCall) bool {
		if !allowParallel || reg == nil {
			return false
		}
		tool, ok := reg.Get(tc.Name)
		if !ok || tool == nil {
			return false
		}
		raw := json.RawMessage(tc.Arguments)
		if len(strings.TrimSpace(tc.Arguments)) == 0 {
			raw = json.RawMessage(`{}`)
		}
		return c.parallelReadOnlyAllowed(tool, raw)
	}
	emitCall := func(tc synth.FunctionCall) {
		if onTool != nil {
			onTool("call", tc.Name, subagentToolDetail(tc.Arguments))
		}
	}
	emitResult := func(tc synth.FunctionCall, res *synth.ToolResult) {
		if onTool != nil && res != nil {
			onTool("result", tc.Name, res.Content)
		}
	}
	for i := 0; i < len(calls); {
		if !isParallel(calls[i]) {
			emitCall(calls[i])
			results[i] = execOne(calls[i])
			emitResult(calls[i], results[i])
			i++
			continue
		}
		j := i + 1
		for j < len(calls) && isParallel(calls[j]) {
			j++
		}
		if j-i == 1 {
			emitCall(calls[i])
			results[i] = execOne(calls[i])
			emitResult(calls[i], results[i])
			i = j
			continue
		}
		// Emit every call event before launching the concurrent batch so the
		// board reflects the full round immediately.
		for idx := i; idx < j; idx++ {
			emitCall(calls[idx])
		}
		sem := make(chan struct{}, maxSubagentParallelTools)
		var wg sync.WaitGroup
		for idx := i; idx < j; idx++ {
			idx := idx
			wg.Add(1)
			go func() {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				results[idx] = execOne(calls[idx])
			}()
		}
		wg.Wait()
		for idx := i; idx < j; idx++ {
			emitResult(calls[idx], results[idx])
		}
		i = j
	}
	return results
}

// parallelReadOnlyChecker is implemented by tool wrappers that enforce the
// guarded-tool read-only / Guard-policy redline (tools.ToolParallelReadOnlyAllowed
// uses the same method). internal/team cannot import internal/tools directly
// because internal/tools imports internal/team.
type parallelReadOnlyChecker interface {
	ParallelReadOnlyAllowed(raw json.RawMessage) bool
}

func (c *Coordinator) parallelReadOnlyAllowed(tool synth.Tool, raw json.RawMessage) bool {
	if tool == nil {
		return false
	}
	for {
		st, ok := tool.(steeringTool)
		if !ok {
			break
		}
		tool = st.inner
		if tool == nil {
			return false
		}
	}
	if c.ParallelReadOnly != nil {
		return c.ParallelReadOnly(tool, raw)
	}
	if checker, ok := tool.(parallelReadOnlyChecker); ok {
		return checker.ParallelReadOnlyAllowed(raw)
	}
	// Non-guarded tools have no redline metadata and always stay serial.
	return false
}

func subagentToolDetail(arguments string) string {
	raw := strings.TrimSpace(arguments)
	if raw == "" {
		return ""
	}
	var args map[string]any
	if json.Unmarshal([]byte(raw), &args) != nil {
		return ""
	}
	for _, key := range []string{"path", "file_path", "pattern", "dir", "command", "query", "url"} {
		if v, ok := args[key]; ok {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				return summarizeText(s, 60)
			}
		}
	}
	return ""
}

// RunTeam executes an end-to-end multi-role agent team workflow:
// 1. Coordinator plans parallel role assignments
// 2. Specialized workers execute concurrently (with worktree isolation for writers)
// 3. Each writer's named branch gets a read-only reviewer + merge gate
// 4. Coordinator synthesizes the final deliverable
func (c *Coordinator) RunTeam(ctx context.Context, goal string) (string, error) {
	goal = strings.TrimSpace(goal)
	if goal == "" {
		return "", fmt.Errorf("缺少团队任务目标")
	}
	// RunTeam is the team workflow: writer branches are reviewed and gated.
	c.AutoGate = true
	teamID := fmt.Sprintf("team-%d", time.Now().UnixMilli()%1000000)
	c.Board.StartRun(teamID, "team", goal)
	c.Board.Post("coordinator", "all", "system", "开始规划 Colony 蚁群分工："+goal)
	stopInbox := c.beginInboxTracking(ctx)

	// Stage 1: Plan tasks (LLM-driven JSON plan with safe deterministic fallback)
	planned := c.planTeamTasks(ctx, goal)

	// Stage 2: Execute workers (use DAG scheduler when depends_on/retry edges exist)
	hasDeps := ShouldRouteToDAG(planned)
	var workerResults []SubagentResult
	var err error
	if hasDeps {
		workerResults, err = c.RunDAG(ctx, goal, planned, DAGOptions{MaxConcurrency: 4, ReuseBoard: true})
	} else {
		workerResults, err = c.dispatchSubagentsDirect(ctx, goal, planned, true)
	}
	if err != nil {
		stopInbox()
		c.Board.FinishRun(StatusFailed)
		return "", err
	}
	// Writable workers are already reviewed and gated by AutoGate inside their
	// dispatch; no duplicate final cross-review stage is run here.
	stopInbox()

	allResults := workerResults
	finalStatus := StatusCompleted
	for _, r := range allResults {
		if r.Err != nil {
			finalStatus = StatusFailed
			break
		}
	}
	c.Board.FinishRun(finalStatus)

	// Stage 3: Synthesize final structured team report
	var report strings.Builder
	fmt.Fprintf(&report, "## Colony 蚁群交付报告\n\n**目标**：%s\n\n", goal)
	for _, r := range allResults {
		badge := "✓"
		if r.Err != nil {
			badge = "✗"
		}
		fmt.Fprintf(&report, "### %s %s (`%s` · `%s`)\n", badge, r.Name, r.Role, r.Model)
		if r.Turns > 0 || r.TokenUsage() > 0 || r.CostUSD > 0 {
			fmt.Fprintf(&report, "- 用量：turns=%d tokens=%d cost=$%.4f\n", r.Turns, r.TokenUsage(), r.CostUSD)
		}
		if r.Err != nil {
			fmt.Fprintf(&report, "- 执行失败：%v\n", r.Err)
			if r.WorktreePath != "" || r.MissionID != "" {
				fmt.Fprintf(&report, "- 断点已保存：worktree `%s`（分支 `%s`），ResumeID `%s`；执行 `/colony retry %s` 可原地续跑\n", r.WorktreePath, r.Branch, r.ResumeID, r.Name)
			}
			report.WriteString("\n")
			continue
		}
		if len(r.ChangedFiles) > 0 {
			fmt.Fprintf(&report, "- 隔离 Worktree 改动文件：`%s`（执行 `/colony apply %s` 可经快照保护后合回主工作区）\n",
				strings.Join(r.ChangedFiles, "`, `"), r.Name)
		}
		report.WriteString(r.Output + "\n\n")
	}
	if inbox := c.LastCoordinatorInbox(); len(inbox) > 0 {
		report.WriteString("## 协调者收件箱\n\n")
		for _, m := range inbox {
			fmt.Fprintf(&report, "- [%s → coordinator] %s\n", m.From, m.Content)
		}
		report.WriteString("\n")
	}
	report.WriteString("> 提示：输入 `/colony board` 可随时回看成员耗时与共享消息板。")
	return strings.TrimSpace(report.String()), nil
}

func (c *Coordinator) planTeamTasks(ctx context.Context, goal string) []SubagentTask {
	// Fast deterministic plan for offline demo provider or cancelled context
	if c.Cfg.Provider != "demo" && c.Cfg.Provider != "mock" && c.Provider != nil {
		roles := ListRoles(c.Cfg.Cwd, c.Cfg.DataDir)
		var roleNames []string
		for _, r := range roles {
			roleNames = append(roleNames, fmt.Sprintf("%s(%s)", r.Name, r.Description))
		}
		planPrompt := fmt.Sprintf(`You are the Coordinator of a Forge subagent team.
Available roles: %s
Current mode: %s
User goal: %s

Decompose the goal into 2 to 4 concrete subagent tasks (use optional "depends_on" when a downstream task needs an upstream task's findings or edits first).
Return ONLY a JSON array of objects with schema:
[{"name":"short-id","role":"explorer|architect|coder|reviewer|tester","task":"clear actionable brief","depends_on":["optional-upstream-name"],"files_scope":["optional/path"]}]
Do not wrap in prose.`, strings.Join(roleNames, "; "), c.Cfg.Mode, goal)

		pCtx, cancel := context.WithTimeout(ctx, 25*time.Second)
		defer cancel()
		resp, err := c.Provider.Complete(pCtx, &synth.CompletionRequest{
			Model: c.Cfg.Model,
			Messages: []synth.ChatMessage{
				{Role: "system", Content: "Return valid JSON array only."},
				{Role: "user", Content: planPrompt},
			},
		})
		if err == nil && resp != nil {
			if c.Cost != nil && (resp.Usage.PromptTokens > 0 || resp.Usage.CompletionTokens > 0 || resp.Usage.TotalTokens > 0) {
				_ = c.Cost.Record(c.Cfg.Model, "team-plan", "planTeamTasks", resp.Usage)
			}
			if c.OnBilling != nil {
				var u *synth.Usage
				if resp.Usage.PromptTokens > 0 || resp.Usage.CompletionTokens > 0 || resp.Usage.TotalTokens > 0 {
					cp := resp.Usage
					u = &cp
				}
				c.OnBilling("team-plan", "coordinator", c.Cfg.Model, u)
			}
			if parsed := extractPlanJSON(resp.Content); len(parsed) > 0 {
				return parsed
			}
		}
	}

	// Sensible multi-role default plan
	if c.Cfg.Mode == config.ModePlan {
		return []SubagentTask{
			{Name: "explorer-1", Role: "explorer", Task: "调研与以下目标相关的代码结构、关键入口与依赖：" + goal},
			{Name: "architect-1", Role: "architect", Task: "基于代码现状为以下目标设计分步技术方案、边界与风险控制：" + goal},
		}
	}
	return []SubagentTask{
		{Name: "explorer-1", Role: "explorer", Task: "快速定位与以下目标相关的核心文件、符号及测试现状：" + goal},
		{Name: "architect-1", Role: "architect", Task: "分析以下目标的架构边界、接口设计与关键约束：" + goal},
		{Name: "coder-1", Role: "coder", Task: "评估并提出针对以下目标的具体代码实现方案（如需修改请在隔离工作区完成最小改动）：" + goal},
	}
}

func extractPlanJSON(raw string) []SubagentTask {
	s := strings.TrimSpace(raw)
	if idx := strings.IndexByte(s, '['); idx >= 0 {
		if end := strings.LastIndexByte(s, ']'); end > idx {
			s = s[idx : end+1]
		}
	}
	var tasks []SubagentTask
	if err := json.Unmarshal([]byte(s), &tasks); err != nil {
		return nil
	}
	var valid []SubagentTask
	for _, t := range tasks {
		if strings.TrimSpace(t.Task) != "" {
			valid = append(valid, t)
		}
	}
	if len(valid) > 4 {
		valid = valid[:4]
	}
	return valid
}

// ---- Synth v8.0 Native Multi-Agent Debate (/debate) ----

type llmDebater struct {
	id        string
	name      string
	stance    string
	provider  synth.Provider
	model     string
	board     *Board
	cost      *synth.CostTracker
	onBilling func(agent, worker, model string, usage *synth.Usage)
}

func (d *llmDebater) ID() string   { return d.id }
func (d *llmDebater) Name() string { return d.name }

func (d *llmDebater) ask(ctx context.Context, prompt string) (string, error) {
	resp, err := d.provider.Complete(ctx, &synth.CompletionRequest{
		Model: d.model,
		Messages: []synth.ChatMessage{
			{Role: "system", Content: d.stance},
			{Role: "user", Content: prompt},
		},
	})
	if err != nil {
		return "", err
	}
	if d.cost != nil && (resp.Usage.PromptTokens > 0 || resp.Usage.CompletionTokens > 0 || resp.Usage.TotalTokens > 0) {
		_ = d.cost.Record(d.model, "debate", d.name, resp.Usage)
	}
	if d.onBilling != nil {
		var u *synth.Usage
		if resp.Usage.PromptTokens > 0 || resp.Usage.CompletionTokens > 0 || resp.Usage.TotalTokens > 0 {
			cp := resp.Usage
			u = &cp
		}
		d.onBilling("debate", d.name, d.model, u)
	}
	return strings.TrimSpace(resp.Content), nil
}

func (d *llmDebater) PresentArgument(ctx context.Context, topic string) (string, error) {
	d.board.UpdateWorker(d.id, func(w *WorkerState) { w.Status = StatusRunning; w.StartedAt = time.Now() })
	out, err := d.ask(ctx, "请就以下技术议题给出你的核心立论（简洁列出要点、权衡与证据）：\n"+topic)
	if err != nil {
		return "", err
	}
	d.board.Post(d.name, "all", "debate", out)
	return out, nil
}

func (d *llmDebater) RespondToArgument(ctx context.Context, opponentArg string) (string, error) {
	out, err := d.ask(ctx, "请针对以下对方观点给出反驳、补充或折中收敛建议（保持客观简洁）：\n"+opponentArg)
	if err != nil {
		return "", err
	}
	d.board.Post(d.name, "all", "debate", out)
	return out, nil
}

// RunDebate runs a structured 2-round multi-agent architecture debate using
// Mirelth-Synth v8.0's native `synth.NewDebate` engine.
func (c *Coordinator) RunDebate(ctx context.Context, topic string) (string, error) {
	topic = strings.TrimSpace(topic)
	if topic == "" {
		return "", fmt.Errorf("缺少辩论议题")
	}
	teamID := fmt.Sprintf("debate-%d", time.Now().UnixMilli()%1000000)
	c.Board.StartRun(teamID, "debate", topic)

	pro := &llmDebater{
		id:        "debater-pro",
		name:      "architect-pro",
		stance:    "You are the Proponent Architect in a technical debate. Argue constructively for clean architecture, developer velocity, and pragmatic adoption. Match the user's language.",
		provider:  c.Provider,
		model:     c.Cfg.Model,
		board:     c.Board,
		cost:      c.Cost,
		onBilling: c.OnBilling,
	}
	con := &llmDebater{
		id:        "debater-con",
		name:      "skeptic-reviewer",
		stance:    "You are the Skeptic Reviewer in a technical debate. Challenge assumptions, surface hidden complexity, operational/security risks, and propose safer alternatives. Match the user's language.",
		provider:  c.Provider,
		model:     c.Cfg.Model,
		board:     c.Board,
		cost:      c.Cost,
		onBilling: c.OnBilling,
	}

	c.Board.AddWorker(WorkerState{ID: pro.id, Name: pro.name, Role: "architect", Model: c.Cfg.Model, ReadOnly: true, Task: "正方立论与权衡", Status: StatusQueued})
	c.Board.AddWorker(WorkerState{ID: con.id, Name: con.name, Role: "reviewer", Model: c.Cfg.Model, ReadOnly: true, Task: "反方挑战与风控", Status: StatusQueued})

	debate := synth.NewDebate(synth.DebateConfig{
		MaxRounds: 2,
		Timeout:   2 * time.Minute,
	})
	_ = debate.AddDebater(pro)
	_ = debate.AddDebater(con)

	res, err := debate.Execute(ctx, topic)
	if err != nil {
		c.Board.FinishRun(StatusFailed)
		return "", err
	}
	for _, id := range []string{pro.id, con.id} {
		c.Board.UpdateWorker(id, func(w *WorkerState) {
			w.Status = StatusCompleted
			w.FinishedAt = time.Now()
			w.Duration = res.Duration
			w.Summary = fmt.Sprintf("完成 %d 轮辩论", res.Rounds)
		})
	}
	c.Board.FinishRun(StatusCompleted)

	var sb strings.Builder
	fmt.Fprintf(&sb, "## 多代理架构辩论（Synth Debate）\n\n**议题**：%s  \n**轮数**：%d · **共识度**：%.0f%% · **耗时**：%.1fs\n\n",
		topic, res.Rounds, res.Agreement*100, res.Duration.Seconds())
	for _, arg := range res.Arguments {
		tag := "立论"
		if arg.Type == "response" {
			tag = "交锋回应"
		}
		fmt.Fprintf(&sb, "### Round %d · %s（%s）\n%s\n\n", arg.Round, arg.DebaterName, tag, strings.TrimSpace(arg.Content))
	}
	if strings.TrimSpace(res.Consensus) != "" {
		fmt.Fprintf(&sb, "### 综合共识结论\n%s\n", strings.TrimSpace(res.Consensus))
	}
	return strings.TrimSpace(sb.String()), nil
}

func summarizeText(s string, maxRunes int) string {
	line := strings.Join(strings.Fields(s), " ")
	if trunc, ok := textutil.TruncateRunes(line, maxRunes); ok {
		return trunc + "…"
	}
	return line
}
