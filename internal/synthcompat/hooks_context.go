package synthcompat

import (
	"context"
	"reflect"
	"sort"
	"sync"
)

// HookPoint identifies a lifecycle hook stage.
type HookPoint string

const (
	HookBeforeRun   HookPoint = "before_run"
	HookAfterRun    HookPoint = "after_run"
	HookBeforeTurn  HookPoint = "before_turn"
	HookAfterTurn   HookPoint = "after_turn"
	HookBeforeLLM   HookPoint = "before_llm"
	HookAfterLLM    HookPoint = "after_llm"
	HookBeforeTool  HookPoint = "before_tool"
	HookAfterTool   HookPoint = "after_tool"
	HookOnError     HookPoint = "on_error"
	HookOnComplete  HookPoint = "on_complete"
)

// HookContext carries runtime context passed to registered hook callbacks.
type HookContext struct {
	AgentID   string
	SessionID string
	Turn      int
	Message   *Message
	Data      map[string]any
	Error     error
}

// HookFunc is a lifecycle hook callback.
type HookFunc func(ctx context.Context, hctx *HookContext) error

// Hook represents a single registered hook entry.
type Hook struct {
	Point    HookPoint
	Handler  HookFunc
	Priority int
}

// HookManager stores and dispatches priority-ordered lifecycle hooks.
type HookManager struct {
	mu    sync.RWMutex
	hooks map[HookPoint][]Hook
}

// Hooks is an alias for *HookManager.
type Hooks = *HookManager

// NewHookManager creates an empty HookManager.
func NewHookManager() *HookManager {
	return &HookManager{
		hooks: make(map[HookPoint][]Hook),
	}
}

// Register appends a hook for point and sorts handlers by descending priority.
func (m *HookManager) Register(point HookPoint, handler HookFunc, priority ...int) {
	if handler == nil {
		return
	}
	prio := 0
	if len(priority) > 0 {
		prio = priority[0]
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	list := append(m.hooks[point], Hook{Point: point, Handler: handler, Priority: prio})
	sort.SliceStable(list, func(i, j int) bool {
		return list[i].Priority > list[j].Priority
	})
	m.hooks[point] = list
}

// Trigger invokes all hooks registered at point in priority order.
func (m *HookManager) Trigger(ctx context.Context, point HookPoint, hctx *HookContext) error {
	m.mu.RLock()
	list := make([]Hook, len(m.hooks[point]))
	copy(list, m.hooks[point])
	m.mu.RUnlock()
	for _, h := range list {
		if err := h.Handler(ctx, hctx); err != nil {
			return err
		}
	}
	return nil
}

// Count returns the number of hooks registered at point (or total when point is empty).
func (m *HookManager) Count(point HookPoint) int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if point == "" {
		total := 0
		for _, list := range m.hooks {
			total += len(list)
		}
		return total
	}
	return len(m.hooks[point])
}

// TokenBudgetStrategy estimates tokens per message using a fixed chars-per-token ratio
// and trims the oldest non-system messages to stay within maxTokens.
type TokenBudgetStrategy struct {
	CharsPerToken int
}

// NewTokenBudgetStrategy creates a TokenBudgetStrategy (defaults charsPerToken to 4).
func NewTokenBudgetStrategy(charsPerToken int) *TokenBudgetStrategy {
	if charsPerToken <= 0 {
		charsPerToken = 4
	}
	return &TokenBudgetStrategy{CharsPerToken: charsPerToken}
}

// EstimateTokens estimates token count for text.
func (s *TokenBudgetStrategy) EstimateTokens(text string) int {
	if text == "" {
		return 0
	}
	cpt := s.CharsPerToken
	if cpt <= 0 {
		cpt = 4
	}
	return (len([]rune(text)) + cpt - 1) / cpt
}

// Trim keeps system messages and the newest suffix fitting inside maxTokens.
func (s *TokenBudgetStrategy) Trim(messages []Message, maxTokens int) []Message {
	if maxTokens <= 0 || len(messages) == 0 {
		return messages
	}
	var sys []Message
	var rest []Message
	used := 0
	for _, m := range messages {
		if string(m.Role) == "system" {
			sys = append(sys, m)
			used += s.EstimateTokens(m.Content)
		} else {
			rest = append(rest, m)
		}
	}
	var keep []Message
	for i := len(rest) - 1; i >= 0; i-- {
		tok := s.EstimateTokens(rest[i].Content)
		if used+tok > maxTokens && len(keep) > 0 {
			break
		}
		used += tok
		keep = append(keep, rest[i])
	}
	// Reverse keep back to chronological order.
	for i, j := 0, len(keep)-1; i < j; i, j = i+1, j-1 {
		keep[i], keep[j] = keep[j], keep[i]
	}
	return append(sys, keep...)
}

// noopAgentOption returns a non-nil no-op AgentOption matching v9's unexported
// agent.AgentConfig signature so agent.NewAgent never panics on a nil option.
func noopAgentOption() AgentOption {
	optType := reflect.TypeOf((*AgentOption)(nil)).Elem()
	return reflect.MakeFunc(optType, func([]reflect.Value) []reflect.Value {
		return nil
	}).Interface().(AgentOption)
}

var sharedNoopOption = noopAgentOption()

// WithHooks is a compatibility option for Synth v9's slim pkg surface.
// Synth v9's public synth/pkg does not expose agent.HookManager injection.
func WithHooks(_ Hooks) AgentOption {
	return sharedNoopOption
}

// WithCostTracker is a compatibility option for Synth v9's slim pkg surface.
// Forge's native loop records usage directly into CostTracker; the legacy
// agent fallback path estimates cost in recordTurnUsage when no records arrive.
func WithCostTracker(_ *CostTracker) AgentOption {
	return sharedNoopOption
}

// WithContextWindow is a compatibility option for Synth v9's slim pkg surface.
// Forge performs its own observation masking, redline checks, and compaction.
func WithContextWindow(_ *TokenBudgetStrategy) AgentOption {
	return sharedNoopOption
}
