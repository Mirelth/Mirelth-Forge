package runtime

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

// Soft-wrap reminder thresholds and doom-loop detection limits.
const (
	softWrapRemainingPct = 15
	loopErrRepeatLimit   = 3
	loopCallWindow       = 10
	loopRepeatLimit      = 4
)

const (
	budgetReminderTag         = "<budget-reminder>"
	reflectionInterruptionTag = "<reflection-interruption>"
	timeBudgetReminderTag     = "<time-budget-reminder>"
)

// Wall-clock turn budget watermarks (percent of TurnTimeBudgetSec elapsed).
const (
	timeBudgetWarnPct     = 75
	timeBudgetCriticalPct = 90
)

// Static reminder bodies: they never embed elapsed seconds so crossing a
// watermark appends deterministic tail bytes and prompt prefixes stay stable.
const (
	timeBudgetWarn75Text = timeBudgetReminderTag + `
75% of the wall-clock turn budget is used. Stop starting new exploration: finish the current edit, keep the patch minimal, and prepare to verify.
` + timeBudgetReminderTag

	timeBudgetWarn90Text = timeBudgetReminderTag + `
90% of the wall-clock turn budget is used. Converge immediately: save all artifacts, run the most critical verification now, and report an honest status of what works and what remains.
` + timeBudgetReminderTag
)

// promptGuardState tracks the progress of a single RunTurn and decides when
// to append reminder system messages to the next model request. Requests that
// repeat the exact same conversation (Stream followed by CallTools/Complete
// for one reasoning round, or provider retries) reuse the previous result so
// message prefixes stay byte-stable and provider fingerprints still match.
type promptGuardState struct {
	mu               sync.Mutex
	maxTurns         int
	rounds           int
	lastKey          string
	lastOut          []synth.ChatMessage
	budgetSent       bool
	loopSig          string
	cwd              string
	obsOutputs       *tools.OutputStore
	obsCfg           obsMaskConfig
	obsNextAdvance   int
	obsMaskWatermark int
	obsMaskCache     map[string]string
	obsMaskIDs       map[string]string
	obsMaskedLast    int

	hasMutatingCall        bool
	readOnlyStreak         int
	editsCount             int
	hasVerifyAfterLastEdit bool
	editCheckpointSent     bool
	funnelHintSent         bool

	// Wall-clock turn budget tracking. startedAt is captured at turn reset and
	// now is injectable for deterministic tests.
	startedAt       time.Time
	now             func() time.Time
	timeBudgetSec   int
	timeBudgetStage int
}

func newPromptGuardState(maxTurns int) *promptGuardState {
	s := &promptGuardState{
		obsCfg:        obsMaskConfigFromEnv(),
		obsMaskCache:  map[string]string{},
		obsMaskIDs:    map[string]string{},
		now:           time.Now,
		timeBudgetSec: config.ActiveTurnTimeBudgetSec(),
	}
	s.startedAt = s.nowTime()
	s.setMaxTurns(maxTurns)
	return s
}

func (s *promptGuardState) nowTime() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// setClock swaps the time source and restarts the turn timer at the new now.
func (s *promptGuardState) setClock(now func() time.Time) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if now == nil {
		now = time.Now
	}
	s.now = now
	s.startedAt = now()
	s.timeBudgetStage = 0
	s.mu.Unlock()
}

// setTurnTimeBudget configures the wall-clock budget for this guard state
// (seconds; <=0 disables the reminder) and restarts the watermark tracking.
func (s *promptGuardState) setTurnTimeBudget(sec int) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.timeBudgetSec = sec
	s.timeBudgetStage = 0
	s.mu.Unlock()
}

func (s *promptGuardState) setOutputStore(store *tools.OutputStore) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.obsOutputs = store
	s.mu.Unlock()
}

func (s *promptGuardState) setCwd(cwd string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.cwd = cwd
	s.mu.Unlock()
}

func (s *promptGuardState) setMaxTurns(maxTurns int) {
	if s == nil {
		return
	}
	if maxTurns <= 0 {
		maxTurns = config.DefaultMaxTurns
	}
	s.mu.Lock()
	s.maxTurns = maxTurns
	s.mu.Unlock()
}

// reset clears per-turn progress. Called at the start of every RunTurn (and
// never on mid-turn agent rebuilds).
func (s *promptGuardState) reset(maxTurns int) {
	if s == nil {
		return
	}
	if maxTurns <= 0 {
		maxTurns = config.DefaultMaxTurns
	}
	s.mu.Lock()
	s.maxTurns = maxTurns
	s.rounds = 0
	s.lastKey = ""
	s.lastOut = nil
	s.budgetSent = false
	s.loopSig = ""
	s.obsCfg = obsMaskConfigFromEnv()
	s.obsNextAdvance = 0
	s.obsMaskWatermark = 0
	s.obsMaskCache = map[string]string{}
	s.obsMaskIDs = map[string]string{}
	s.obsMaskedLast = 0
	s.hasMutatingCall = false
	s.readOnlyStreak = 0
	s.editsCount = 0
	s.hasVerifyAfterLastEdit = false
	s.editCheckpointSent = false
	s.funnelHintSent = false
	s.startedAt = s.nowTime()
	s.timeBudgetStage = 0
	s.mu.Unlock()
}

// timeBudgetNotesLocked returns the reminder bodies for any newly crossed
// wall-clock watermarks. Each of the 75%/90% thresholds fires at most once per
// turn, and only the tail gains new bytes when a threshold is crossed.
func (s *promptGuardState) timeBudgetNotesLocked() []string {
	if s.timeBudgetSec <= 0 || s.startedAt.IsZero() {
		return nil
	}
	nowTime := s.nowTime()
	if nowTime.Before(s.startedAt) {
		return nil
	}
	elapsed := nowTime.Sub(s.startedAt)
	budget := time.Duration(s.timeBudgetSec) * time.Second
	warn75 := budget * timeBudgetWarnPct / 100
	warn90 := budget * timeBudgetCriticalPct / 100
	level := 0
	switch {
	case elapsed >= warn90:
		level = 2
	case elapsed >= warn75:
		level = 1
	}
	if level <= s.timeBudgetStage {
		return nil
	}
	var notes []string
	if s.timeBudgetStage < 1 && level >= 1 {
		notes = append(notes, timeBudgetWarn75Text)
	}
	if s.timeBudgetStage < 2 && level >= 2 {
		notes = append(notes, timeBudgetWarn90Text)
	}
	s.timeBudgetStage = level
	return notes
}

func (s *promptGuardState) prepare(messages []synth.ChatMessage) []synth.ChatMessage {
	if s == nil {
		return messages
	}
	key := promptGuardRequestKey(messages)
	s.mu.Lock()
	defer s.mu.Unlock()
	if key == s.lastKey && s.lastOut != nil {
		return s.lastOut
	}
	s.lastKey = key
	s.rounds++

	prog := scanGuardProgress(messages, s.cwd)
	s.hasMutatingCall = prog.hasMutatingCall
	s.readOnlyStreak = prog.readOnlyStreak
	s.editsCount = prog.editsCount
	s.hasVerifyAfterLastEdit = prog.hasVerifyAfterEdit

	s.obsMaskedLast = 0
	projected := s.projectObsMasked(messages, prog)
	projected = s.projectToolImages(projected)

	var notes []string
	if !s.funnelHintSent && prog.editsCount == 0 && blindExploreCount(messages) >= 4 {
		s.funnelHintSent = true
		notes = append(notes, "<exploration-funnel>\nDetected 4+ blind read_file/list_dir calls without using structured discovery first. Follow the exploration funnel: repo_map (architecture & high-centrality symbols) -> grep (exact symbol/text lookup) -> batch_read (read targeted files in one call).\n</exploration-funnel>")
	}
	if !s.editCheckpointSent && !prog.hasMutatingCall && prog.editsCount == 0 && prog.hasAnyToolCall {
		timeTrigger := s.maxTurns > 0 && s.rounds*2 >= s.maxTurns
		streakTrigger := prog.readOnlyStreak >= editCheckpointReadOnlyStreak
		if timeTrigger || streakTrigger {
			s.editCheckpointSent = true
			notes = append(notes, fmt.Sprintf("%s\nUsed %d/%d turns with %d consecutive read-only rounds and no file edits yet. Converge now: apply a minimal verifiable patch (write_file/edit_file/apply_patch), then run targeted tests instead of continuing unbounded exploration.\n%s",
				editCheckpointTag, s.rounds, s.maxTurns, prog.readOnlyStreak, editCheckpointTag))
		}
	}
	if prog.editsCount > 0 && !prog.hasVerifyAfterEdit {
		notes = append(notes, fmt.Sprintf("%s\nCompleted %d edit(s) without verification after the last change. Run targeted tests or a build check on modified files before giving the final answer.\n%s",
			verifyBeforeFinishTag, prog.editsCount, verifyBeforeFinishTag))
	}
	if !s.budgetSent && s.maxTurns > 0 {
		remaining := s.maxTurns - s.rounds + 1
		if remaining > 0 && remaining*100 <= s.maxTurns*softWrapRemainingPct {
			s.budgetSent = true
			notes = append(notes, fmt.Sprintf("%s\nTurn budget nearly exhausted (~%d of %d left). Stop exploratory calls: finish the critical edit, run final verification, and conclude concisely.\n%s",
				budgetReminderTag, remaining, s.maxTurns, budgetReminderTag))
		}
	}
	if sig, detail := detectDoomLoop(messages); sig != "" {
		if sig != s.loopSig {
			s.loopSig = sig
			notes = append(notes, fmt.Sprintf("%s\nDetected a repeated loop (%s). Stop mechanical retries: re-check the error, paths/permissions/environment, and assumptions, then switch to a materially different approach or fix the root cause directly.\n%s",
				reflectionInterruptionTag, detail, reflectionInterruptionTag))
		}
	} else {
		s.loopSig = ""
	}
	notes = append(notes, s.timeBudgetNotesLocked()...)

	out := make([]synth.ChatMessage, 0, len(projected)+len(notes))
	out = append(out, projected...)
	for _, note := range notes {
		// Append at the tail so the existing system prompt and conversation
		// prefix stay byte-identical for prompt caching.
		out = append(out, synth.ChatMessage{Role: "system", Content: note})
	}
	s.lastOut = out
	return out
}

func (s *promptGuardState) lastObsMaskedCount() int {
	if s == nil {
		return 0
	}
	s.mu.Lock()
	n := s.obsMaskedLast
	s.obsMaskedLast = 0
	s.mu.Unlock()
	return n
}

// promptGuardProvider is the provider middleware that injects fence/reflection
// reminders right before each model request.
type promptGuardProvider struct {
	synth.Provider
	state *promptGuardState
}

func (p *promptGuardProvider) guard(messages []synth.ChatMessage) []synth.ChatMessage {
	if p == nil || p.state == nil {
		return messages
	}
	return p.state.prepare(messages)
}

func (p *promptGuardProvider) Complete(ctx context.Context, req *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	if req != nil {
		cp := *req
		cp.Messages = p.guard(req.Messages)
		req = &cp
	}
	return p.Provider.Complete(ctx, req)
}

func (p *promptGuardProvider) Stream(ctx context.Context, req *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	if req != nil {
		cp := *req
		cp.Messages = p.guard(req.Messages)
		req = &cp
	}
	return p.Provider.Stream(ctx, req)
}

func (p *promptGuardProvider) CallTools(ctx context.Context, req *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	if req != nil {
		cp := *req
		cp.Messages = p.guard(req.Messages)
		req = &cp
	}
	return p.Provider.CallTools(ctx, req)
}

func blindExploreCount(messages []synth.ChatMessage) int {
	blind := 0
	for _, m := range messages {
		if strings.ToLower(strings.TrimSpace(m.Role)) != "assistant" {
			continue
		}
		for _, tc := range m.ToolCalls {
			switch strings.ToLower(strings.TrimSpace(tc.Name)) {
			case "repo_map", "grep", "batch_read", "glob":
				blind = 0
			case "read_file", "list_dir":
				blind++
			}
		}
	}
	return blind
}

func promptGuardRequestKey(messages []synth.ChatMessage) string {
	h := sha256.New()
	write := func(v string) {
		_, _ = h.Write([]byte(v))
		_, _ = h.Write([]byte{0})
	}
	for _, m := range messages {
		write(m.Role)
		write(m.Content)
		write(m.ToolCallID)
		if m.IsToolError {
			write("err")
		}
		for _, tc := range m.ToolCalls {
			write(tc.ID)
			write(tc.Name)
			write(tc.Arguments)
		}
	}
	return hex.EncodeToString(h.Sum(nil))
}

type guardToolCall struct {
	id   string
	name string
	key  string
}

type guardToolResult struct {
	name    string
	content string
	isErr   bool
}

// detectDoomLoop scans the conversation for two mechanical looping patterns:
//   - the last 3+ tool results are consecutive errors from the same tool
//     (whether or not the error text is byte-identical)
//   - one file/command target recurs 4+ times in the last 10 tool calls
//
// It returns a stable signature for the detected pattern plus a short,
// deliberately data-free description (tool outputs are untrusted data).
func detectDoomLoop(messages []synth.ChatMessage) (string, string) {
	var calls []guardToolCall
	var results []guardToolResult
	byID := map[string]guardToolCall{}
	for _, m := range messages {
		switch strings.ToLower(strings.TrimSpace(m.Role)) {
		case "assistant":
			for _, tc := range m.ToolCalls {
				c := guardToolCall{
					id:   tc.ID,
					name: strings.ToLower(strings.TrimSpace(tc.Name)),
					key:  guardToolCallKey(tc.Name, tc.Arguments),
				}
				calls = append(calls, c)
				if c.id != "" {
					byID[c.id] = c
				}
			}
		case "tool":
			name := ""
			if c, ok := byID[m.ToolCallID]; ok {
				name = c.name
			}
			results = append(results, guardToolResult{
				name:    name,
				content: normalizeGuardText(m.Content),
				isErr:   m.IsToolError,
			})
		}
	}

	if len(results) >= loopErrRepeatLimit {
		tail := results[len(results)-1]
		if tail.isErr && tail.name != "" {
			count := 0
			sameContent := 0
			for i := len(results) - 1; i >= 0; i-- {
				r := results[i]
				if r.isErr && r.name == tail.name {
					count++
					if r.content == tail.content {
						sameContent++
					}
					continue
				}
				break
			}
			if count >= loopErrRepeatLimit {
				detail := fmt.Sprintf("工具 %s 连续 %d 次报错", tail.name, count)
				if sameContent >= loopErrRepeatLimit {
					detail = fmt.Sprintf("工具 %s 连续 %d 次相同报错", tail.name, sameContent)
				}
				return "tool-error:" + tail.name, detail
			}
		}
	}

	window := calls
	if len(window) > loopCallWindow {
		window = window[len(window)-loopCallWindow:]
	}
	counts := map[string]int{}
	bestKey := ""
	bestCount := 0
	for _, c := range window {
		if c.key == "" {
			continue
		}
		counts[c.key]++
		if counts[c.key] > bestCount {
			bestCount = counts[c.key]
			bestKey = c.key
		}
	}
	if bestCount >= loopRepeatLimit && bestKey != "" {
		target := "工具调用"
		if idx := strings.Index(bestKey, ":"); idx > 0 {
			target = bestKey[:idx]
		}
		return "repeat:" + shortGuardHash(bestKey), fmt.Sprintf("最近 %d 次工具调用中 %s 对同一文件/命令重复 %d 次", len(window), target, bestCount)
	}
	return "", ""
}

func guardToolCallKey(rawName, rawArgs string) string {
	name := strings.ToLower(strings.TrimSpace(rawName))
	if name == "" {
		return ""
	}
	var parsed map[string]any
	if json.Unmarshal([]byte(rawArgs), &parsed) == nil {
		switch name {
		case "bash", "shell", "run_command", "exec", "terminal":
			for _, k := range []string{"command", "cmd", "script"} {
				if v, ok := parsed[k].(string); ok {
					if cmd := normalizeGuardText(v); cmd != "" {
						return name + ":cmd:" + cmd
					}
				}
			}
		}
		for _, k := range []string{"path", "file_path", "filePath", "file", "target_file"} {
			if v, ok := parsed[k].(string); ok {
				if p := normalizeGuardText(v); p != "" {
					return name + ":path:" + p
				}
			}
		}
	}
	args := normalizeGuardText(rawArgs)
	if args == "" {
		return name
	}
	return name + ":args:" + args
}

func normalizeGuardText(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.Join(strings.Fields(s), " ")
}

func shortGuardHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:6])
}
