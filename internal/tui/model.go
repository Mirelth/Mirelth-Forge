package tui

import (
	"fmt"
	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
	"strings"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/team"
	"github.com/Mirelth/Mirelth-Forge/internal/textutil"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
)

type EntryRole string

const (
	RoleSystem      EntryRole = "system"
	RoleUser        EntryRole = "user"
	RoleAssistant   EntryRole = "assistant"
	RoleThought     EntryRole = "thought"
	RoleTool        EntryRole = "tool"
	RoleNotice      EntryRole = "notice"
	RoleError       EntryRole = "error"
	RoleTurnSummary EntryRole = "turn_summary"
)

type TurnStats struct {
	Duration        time.Duration
	InputTokens     int
	OutputTokens    int
	CacheReadTokens int
	CostUSD         float64
	ToolCalls       int
	ReadTools       int
	EditTools       int
	CmdTools        int
	OtherTools      int
	LinesAdded      int
	LinesRemoved    int
	ThoughtLines    int
}

type Entry struct {
	Role  EntryRole
	Title string
	Body  string
	// Command stores an optional argument preview (bash command or file path).
	Command string
	// ToolCallID carries the provider tool-call id so parallel tool events can
	// be correlated by id instead of transcript position.
	ToolCallID string
	// Live marks a tool entry that is still receiving streamed output; the
	// streaming preview is replaced by the final tool result.
	Live bool
	// Incomplete marks a tool entry whose turn ended without a result, e.g. a
	// tool error or a user abort. The streamed preview is kept for review.
	Incomplete      bool
	StartedAt       time.Time
	Duration        time.Duration
	TurnID          int
	Stats           *TurnStats
	ThoughtOverride int8 // 0 inherit, 1 expanded, -1 collapsed
	ToolOverride    int8 // 0 inherit, 1 expanded, -1 collapsed
	Retryable       bool

	cachedTLines        []transcriptLine
	cachedW             int
	cachedThoughts      bool
	cachedToolOut       bool
	cachedTraces        bool
	cachedTurnCollapsed bool
	cachedThoughtExp    bool
	cachedToolExp       bool
}

type HeaderMeta struct {
	Version        string
	Provider       string
	BaseURL        string
	HasAPIKey      bool
	Model          string
	ContextLength  int
	ThinkingEffort config.ThinkingEffort
	Mode           config.Mode
	Branch         string
	Snapshots      int
	Cwd            string
	ContextTokens  int
	ContextPct     int
	InputTokens    int
	OutputTokens   int
	CostUSD        float64
	MaxCostUSD     float64
	CacheHitPct    int
	HasCacheStats  bool
	Worktree       string
	SensitiveRoute string
	Tainted        bool
	PendingDigest  int
	MouseOff       bool
}

type BannerCard struct {
	Kind  string
	Title string
	Body  string
	Hint  string
}

type ApprovalState struct {
	Prompt   tools.ApprovalPrompt
	Reply    chan tools.ApprovalChoice
	Scroll   int
	OpenedAt time.Time
}

type PickerItem struct {
	ID     string
	Label  string
	Detail string
}

type PickerState struct {
	Kind   string // "tree" | "resume" | "model" | "ask_user"
	Title  string
	Hint   string
	Items  []PickerItem
	Idx    int
	All    []PickerItem // unfiltered items, used by the model picker
	Filter string
	// Body carries multi-line context rendered between the header and items.
	// Plan review uses it for the summary/plan text.
	Body       []string
	BodyScroll int
	// PlanReview marks an ask_user prompt emitted by exit_plan_mode.
	PlanReview bool
}

type Model struct {
	Width         int
	Height        int
	Entries       []Entry
	StreamAnswer  string
	StreamThought string
	Streaming     bool
	SpinnerIdx    int
	// Mode is the UI-owned snapshot used by paint and the idle gate. It is only
	// mutated on the event-loop goroutine: initialized from the engine once,
	// refreshed from TurnOutput.Mode after a turn, and updated by idle slash or
	// shortcut mode switches. It must never be read from eng.Cfg concurrently.
	Mode         config.Mode
	ShowThoughts bool
	// ShowToolOutput expands every long tool output in the transcript; false
	// keeps them folded to a summary plus head/tail lines.
	ShowToolOutput bool
	// CollapseTraces folds completed turns' thought and tool entries behind
	// their summary header until toggled open with Alt+E.
	CollapseTraces          bool
	TurnTraceOverride       map[int]bool
	CurrentTurnID           int
	TurnStartedAt           time.Time
	TurnBaseInputTokens     int
	TurnBaseOutputTokens    int
	TurnBaseCacheReadTokens int
	TurnBaseCostUSD         float64
	ActiveToolName          string
	ActiveToolDetail        string
	ActiveToolStartedAt     time.Time
	HitRegions              []HitRegion
	ScrollOffset            int // lines scrolled up from bottom; 0 follows latest output
	lastBodyTotal           int
	PendingScrollEntryIdx   int
	LastPrompt              string
	LastImages              []string
	LastFailedPrompt        string
	LastFailedImages        []string
	LastEsc                 time.Time
	SearchQuery             string
	MouseHintShown          bool
	streamAnsCacheLen       int
	streamAnsCacheW         int
	streamAnsCacheLines     []string
	streamAnsCacheAt        time.Time

	IntroFrame    int
	IntroActive   bool
	Banner        *BannerCard
	suspendTerm   func() func()
	runQuickShell func(cmdText string)

	Input         *InputEditor
	CompKind      string
	CompItems     []CompletionItem
	CompIdx       int
	CompOpen      bool
	PendingImages []string

	Setup         *SetupState
	Modal         *ApprovalState
	Picker        *PickerState
	Team          *team.BoardSnapshot
	ShowTeamPanel bool
	Todos         []tools.TodoItem
	QueuedPrompts []string
	Mono          bool
	CompactStatus bool
	MouseCapture  bool
	AutoConfirmed bool
	BaseApproval  config.ApprovalMode
	Bindings      *KeyBindings
	StatusNote    string
	LastCtrlC     time.Time
}

func NewModel(w, h int) *Model {
	if w <= 0 {
		w = 100
	}
	if h <= 0 {
		h = 30
	}
	return &Model{
		Width:                 w,
		Height:                h,
		Input:                 NewInputEditor(),
		MouseCapture:          true,
		Bindings:              DefaultKeyBindings(),
		PendingScrollEntryIdx: -1,
	}
}

func (m *Model) AppendEntry(role EntryRole, title, body string) {
	if role == RoleError {
		body = textutil.SanitizeFmtArtifacts(body)
	}
	m.Entries = append(m.Entries, Entry{Role: role, Title: title, Body: body})
	if len(m.Entries) > 400 {
		m.Entries = m.Entries[len(m.Entries)-400:]
	}
}

func (m *Model) ClearTranscript() {
	m.Entries = nil
	m.ScrollOffset = 0
	m.lastBodyTotal = 0
	m.SearchQuery = ""
	m.PendingScrollEntryIdx = -1
}

func (m *Model) ToggleThoughts() {
	m.ShowThoughts = !m.ShowThoughts
	for i := range m.Entries {
		m.Entries[i].ThoughtOverride = 0
	}
	if m.ShowThoughts {
		m.StatusNote = i18n.T("已展开思考过程（Ctrl+T 收起）")
	} else {
		m.StatusNote = i18n.T("已收起思考过程（Ctrl+T 展开）")
	}
}

// ToggleToolOutput expands or folds every long tool output in the transcript.
func (m *Model) ToggleToolOutput() {
	m.ShowToolOutput = !m.ShowToolOutput
	for i := range m.Entries {
		m.Entries[i].ToolOverride = 0
	}
	foldable := m.FoldableToolOutputs()
	if m.ShowToolOutput {
		if foldable > 0 {
			m.StatusNote = fmt.Sprintf(i18n.T("已展开 %d 条工具输出（Ctrl+O 收起）"), foldable)
		} else {
			m.StatusNote = i18n.T("当前没有可折叠的工具输出（Ctrl+O 收起）")
		}
	} else {
		m.StatusNote = i18n.T("已折叠工具输出（Ctrl+O 展开）")
	}
}

// BeginTurn starts turn timing and records cumulative usage baselines.
func (m *Model) BeginTurn(baseIn, baseOut int, baseCost float64) {
	m.CurrentTurnID++
	m.TurnStartedAt = time.Now()
	m.TurnBaseInputTokens = baseIn
	m.TurnBaseOutputTokens = baseOut
	m.TurnBaseCacheReadTokens = 0
	m.TurnBaseCostUSD = baseCost
	m.ActiveToolName = ""
	m.ActiveToolDetail = ""
	m.ActiveToolStartedAt = time.Time{}
}

// SetTurnBaseCacheRead stores the cumulative cache-read baseline for the active turn.
func (m *Model) SetTurnBaseCacheRead(n int) {
	m.TurnBaseCacheReadTokens = n
}

// ToggleTraces collapses or expands completed turns' thought and tool entries.
func (m *Model) ToggleTraces() {
	m.CollapseTraces = !m.CollapseTraces
	m.TurnTraceOverride = nil
	turns := 0
	for _, e := range m.Entries {
		if e.Role == RoleTurnSummary {
			turns++
		}
	}
	if m.CollapseTraces {
		if turns > 0 {
			m.StatusNote = fmt.Sprintf(i18n.T("已收起 %d 轮工具与思考轨迹（Alt+E 展开）"), turns)
		} else {
			m.StatusNote = i18n.T("已开启轨迹收起（Alt+E 展开）")
		}
	} else {
		m.StatusNote = i18n.T("已展开全部工具与思考轨迹（Alt+E 收起）")
	}
}

// IsTurnTraceCollapsed returns whether a specific turn's trace is collapsed.
func (m *Model) IsTurnTraceCollapsed(turnID int) bool {
	if turnID > 0 && m.TurnTraceOverride != nil {
		if v, ok := m.TurnTraceOverride[turnID]; ok {
			return v
		}
	}
	return m.CollapseTraces
}

// ToggleTurnTrace toggles trace visibility for a single completed turn.
func (m *Model) ToggleTurnTrace(turnID int) {
	if turnID <= 0 {
		return
	}
	if m.TurnTraceOverride == nil {
		m.TurnTraceOverride = map[int]bool{}
	}
	next := !m.IsTurnTraceCollapsed(turnID)
	m.TurnTraceOverride[turnID] = next
	if next {
		m.StatusNote = i18n.T("已收起本轮轨迹（点击或按 Alt+E 展开）")
	} else {
		m.StatusNote = i18n.T("已展开本轮轨迹（点击或按 Alt+E 收起）")
	}
}

// IsThoughtExpanded returns the effective expansion state of one thought entry.
func (m *Model) IsThoughtExpanded(e *Entry) bool {
	if e != nil {
		if e.ThoughtOverride > 0 {
			return true
		}
		if e.ThoughtOverride < 0 {
			return false
		}
	}
	return m.ShowThoughts
}

// IsToolExpanded returns the effective expansion state of one tool entry.
func (m *Model) IsToolExpanded(e *Entry) bool {
	if e != nil {
		if e.ToolOverride > 0 {
			return true
		}
		if e.ToolOverride < 0 {
			return false
		}
	}
	return m.ShowToolOutput
}

// ToggleEntryThought toggles a single thought entry independently.
func (m *Model) ToggleEntryThought(idx int) {
	if idx < 0 || idx >= len(m.Entries) || m.Entries[idx].Role != RoleThought {
		return
	}
	e := &m.Entries[idx]
	if m.IsThoughtExpanded(e) {
		e.ThoughtOverride = -1
		m.StatusNote = i18n.T("已收起该思考过程")
	} else {
		e.ThoughtOverride = 1
		m.StatusNote = i18n.T("已展开该思考过程")
	}
	e.cachedTLines = nil
}

// ToggleEntryTool toggles a single tool output independently.
func (m *Model) ToggleEntryTool(idx int) {
	if idx < 0 || idx >= len(m.Entries) || m.Entries[idx].Role != RoleTool {
		return
	}
	e := &m.Entries[idx]
	if m.IsToolExpanded(e) {
		e.ToolOverride = -1
		m.StatusNote = i18n.T("已收起该工具输出")
	} else {
		e.ToolOverride = 1
		m.StatusNote = i18n.T("已展开该工具输出")
	}
	e.cachedTLines = nil
}

// SetActiveToolDetail records a live tool's argument preview (command or path).
func (m *Model) SetActiveToolDetail(name, detail string) {
	detail = strings.TrimSpace(detail)
	if detail == "" {
		return
	}
	m.ActiveToolDetail = detail
	for i := len(m.Entries) - 1; i >= 0; i-- {
		e := &m.Entries[i]
		if e.Role == RoleTool && e.Live {
			if name == "" || strings.EqualFold(e.Title, name) || e.Command == "" {
				e.Command = detail
				e.cachedTLines = nil
			}
			break
		}
	}
}

// FinishTurnTrace inserts a RoleTurnSummary header right before the first
// tool or thought entry belonging to turnID.
func (m *Model) FinishTurnTrace(turnID int, stats *TurnStats) {
	if turnID <= 0 || stats == nil {
		return
	}
	insertAt := -1
	for i, e := range m.Entries {
		if e.TurnID == turnID && (e.Role == RoleTool || e.Role == RoleThought) {
			insertAt = i
			break
		}
	}
	if insertAt < 0 {
		return
	}
	summary := Entry{
		Role:   RoleTurnSummary,
		TurnID: turnID,
		Stats:  stats,
	}
	m.Entries = append(m.Entries, Entry{})
	copy(m.Entries[insertAt+1:], m.Entries[insertAt:])
	m.Entries[insertAt] = summary
	if len(m.Entries) > 400 {
		m.Entries = m.Entries[len(m.Entries)-400:]
	}
}

// LatestAssistantReply returns the body of the most recent non-empty assistant entry.
func (m *Model) LatestAssistantReply() string {
	for i := len(m.Entries) - 1; i >= 0; i-- {
		if m.Entries[i].Role == RoleAssistant && strings.TrimSpace(m.Entries[i].Body) != "" {
			return m.Entries[i].Body
		}
	}
	return ""
}

// AppendToolCall opens a live tool entry that streamed output can attach to.
// Any still-live entry from an earlier call never produced a result, so it is
// closed as incomplete first.
func (m *Model) AppendToolCall(name string) {
	m.FinalizeLiveTools()
	name = strings.TrimSpace(name)
	if name == "" {
		name = i18n.T("工具")
	}
	now := time.Now()
	m.AppendEntry(RoleTool, name, "")
	e := &m.Entries[len(m.Entries)-1]
	e.Live = true
	e.StartedAt = now
	e.TurnID = m.CurrentTurnID
	m.ActiveToolName = name
	m.ActiveToolDetail = ""
	m.ActiveToolStartedAt = now
}

// AppendToolLine appends one streamed output line to the live tool entry.
func (m *Model) AppendToolLine(line string) {
	if len(m.Entries) == 0 {
		return
	}
	e := &m.Entries[len(m.Entries)-1]
	if e.Role != RoleTool || !e.Live {
		return
	}
	if e.Body != "" {
		e.Body += "\n"
	}
	e.Body += line
	if lines := strings.Split(e.Body, "\n"); len(lines) > toolLiveMaxLines {
		e.Body = strings.Join(lines[len(lines)-toolLiveMaxLines:], "\n")
	}
	e.cachedTLines = nil
}

// AppendToolResult finalizes the latest tool entry with its result body,
// replacing any live streaming preview of the same output. An empty result
// keeps the streamed preview instead of erasing already-visible output.
func (m *Model) AppendToolResult(result string) {
	body := ClampToolBody(strings.TrimRight(result, "\r\n"))
	if n := len(m.Entries); n > 0 && m.Entries[n-1].Role == RoleTool {
		e := &m.Entries[n-1]
		if body != "" {
			e.Body = body
		}
		if !e.StartedAt.IsZero() {
			e.Duration = time.Since(e.StartedAt)
		}
		e.Live = false
		e.Incomplete = false
		e.cachedTLines = nil
		m.ActiveToolName = ""
		m.ActiveToolDetail = ""
		m.ActiveToolStartedAt = time.Time{}
		return
	}
	if body == "" {
		return
	}
	m.AppendEntry(RoleTool, i18n.T("工具输出"), body)
}

// AppendToolCallEvent opens a live tool entry for a structured tool call.
// Parallel read-only batches emit all call events before any result, so this
// keeps peer entries live instead of finalizing them as incomplete; results
// correlate back through ToolCallID.
func (m *Model) AppendToolCallEvent(id, name, detail string) {
	id = strings.TrimSpace(id)
	name = strings.TrimSpace(name)
	if name == "" {
		name = i18n.T("工具")
	}
	detail = strings.TrimSpace(detail)
	now := time.Now()
	m.AppendEntry(RoleTool, name, "")
	e := &m.Entries[len(m.Entries)-1]
	e.ToolCallID = id
	e.Live = true
	e.StartedAt = now
	e.TurnID = m.CurrentTurnID
	if detail != "" {
		e.Command = detail
	}
	m.ActiveToolName = name
	m.ActiveToolDetail = detail
	m.ActiveToolStartedAt = now
}

// AppendToolResultEvent finalizes the live tool entry matching id, falling
// back to the earliest live entry (results are emitted in call order) when the
// provider supplied no id.
func (m *Model) AppendToolResultEvent(id, result string) {
	body := ClampToolBody(strings.TrimRight(result, "\r\n"))
	id = strings.TrimSpace(id)
	idx := -1
	if id != "" {
		for i := len(m.Entries) - 1; i >= 0; i-- {
			e := &m.Entries[i]
			if e.Role == RoleTool && e.ToolCallID == id {
				idx = i
				break
			}
		}
	}
	if idx < 0 {
		for i := range m.Entries {
			if m.Entries[i].Role == RoleTool && m.Entries[i].Live {
				idx = i
				break
			}
		}
	}
	if idx >= 0 {
		e := &m.Entries[idx]
		if body != "" {
			e.Body = body
		}
		if e.Live && !e.StartedAt.IsZero() {
			e.Duration = time.Since(e.StartedAt)
		}
		e.Live = false
		e.Incomplete = false
		e.cachedTLines = nil
		m.refreshActiveTool()
		return
	}
	if body == "" {
		return
	}
	m.AppendEntry(RoleTool, i18n.T("工具输出"), body)
}

func (m *Model) refreshActiveTool() {
	for i := len(m.Entries) - 1; i >= 0; i-- {
		e := &m.Entries[i]
		if e.Role == RoleTool && e.Live {
			m.ActiveToolName = e.Title
			m.ActiveToolDetail = e.Command
			m.ActiveToolStartedAt = e.StartedAt
			return
		}
	}
	m.ActiveToolName = ""
	m.ActiveToolDetail = ""
	m.ActiveToolStartedAt = time.Time{}
}

// FinalizeLiveTools closes every tool entry that is still marked as streaming.
// A turn can end without a result event (tool error, user abort), and leaving
// Live set would keep advertising "live output" after the turn is over.
func (m *Model) FinalizeLiveTools() {
	for i := range m.Entries {
		e := &m.Entries[i]
		if e.Role == RoleTool && e.Live {
			if !e.StartedAt.IsZero() && e.Duration == 0 {
				e.Duration = time.Since(e.StartedAt)
			}
			e.Live = false
			e.Incomplete = true
			e.cachedTLines = nil
		}
	}
	m.ActiveToolName = ""
	m.ActiveToolDetail = ""
	m.ActiveToolStartedAt = time.Time{}
}

// FoldableToolOutputs counts tool entries long enough to fold.
func (m *Model) FoldableToolOutputs() int {
	count := 0
	for _, e := range m.Entries {
		if e.Role == RoleTool && len(splitOutputLines(e.Body)) > toolFoldThreshold {
			count++
		}
	}
	return count
}

func (m *Model) ScrollBy(delta int) {
	m.ScrollOffset += delta
	if m.ScrollOffset < 0 {
		m.ScrollOffset = 0
	}
}

func (m *Model) SetCompletions(kind string, items []CompletionItem) {
	m.CompKind = kind
	m.CompItems = items
	if len(items) == 0 {
		m.CompOpen = false
		m.CompIdx = 0
		return
	}
	m.CompOpen = true
	if m.CompIdx >= len(items) {
		m.CompIdx = 0
	}
}

func (m *Model) CloseCompletions() {
	m.CompOpen = false
	m.CompItems = nil
	m.CompKind = ""
	m.CompIdx = 0
}

func (m *Model) CycleCompletion(step int) {
	if len(m.CompItems) == 0 {
		return
	}
	n := len(m.CompItems)
	m.CompIdx = ((m.CompIdx+step)%n + n) % n
}

func (m *Model) AcceptCompletion() bool {
	if !m.CompOpen || len(m.CompItems) == 0 {
		return false
	}
	item := m.CompItems[m.CompIdx]
	ok := m.Input.ApplyCompletion(m.CompKind, item.Insert)
	m.CloseCompletions()
	return ok
}
