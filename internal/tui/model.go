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
	RoleSystem    EntryRole = "system"
	RoleUser      EntryRole = "user"
	RoleAssistant EntryRole = "assistant"
	RoleThought   EntryRole = "thought"
	RoleTool      EntryRole = "tool"
	RoleNotice    EntryRole = "notice"
	RoleError     EntryRole = "error"
)

type Entry struct {
	Role  EntryRole
	Title string
	Body  string
	// Live marks a tool entry that is still receiving streamed output; the
	// streaming preview is replaced by the final tool result.
	Live bool
	// Incomplete marks a tool entry whose turn ended without a result, e.g. a
	// tool error or a user abort. The streamed preview is kept for review.
	Incomplete bool

	cachedLines    []string
	cachedW        int
	cachedThoughts bool
	cachedToolOut  bool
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
}

type BannerCard struct {
	Title string
	Body  string
	Hint  string
}

type ApprovalState struct {
	Prompt tools.ApprovalPrompt
	Reply  chan tools.ApprovalChoice
	Scroll int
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
	Body []string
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
	ScrollOffset   int // lines scrolled up from bottom; 0 follows latest output

	IntroFrame  int
	IntroActive bool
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
		Width:        w,
		Height:       h,
		Input:        NewInputEditor(),
		MouseCapture: true,
		Bindings:     DefaultKeyBindings(),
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
}

func (m *Model) ToggleThoughts() {
	m.ShowThoughts = !m.ShowThoughts
	if m.ShowThoughts {
		m.StatusNote = i18n.T("已展开思考过程（Ctrl+T 收起）")
	} else {
		m.StatusNote = i18n.T("已收起思考过程（Ctrl+T 展开）")
	}
}

// ToggleToolOutput expands or folds every long tool output in the transcript.
func (m *Model) ToggleToolOutput() {
	m.ShowToolOutput = !m.ShowToolOutput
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

// AppendToolCall opens a live tool entry that streamed output can attach to.
// Any still-live entry from an earlier call never produced a result, so it is
// closed as incomplete first.
func (m *Model) AppendToolCall(name string) {
	m.FinalizeLiveTools()
	name = strings.TrimSpace(name)
	if name == "" {
		name = i18n.T("工具")
	}
	m.AppendEntry(RoleTool, name, "")
	m.Entries[len(m.Entries)-1].Live = true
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
	e.cachedLines = nil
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
		e.Live = false
		e.Incomplete = false
		e.cachedLines = nil
		return
	}
	if body == "" {
		return
	}
	m.AppendEntry(RoleTool, i18n.T("工具输出"), body)
}

// FinalizeLiveTools closes every tool entry that is still marked as streaming.
// A turn can end without a result event (tool error, user abort), and leaving
// Live set would keep advertising "live output" after the turn is over.
func (m *Model) FinalizeLiveTools() {
	for i := range m.Entries {
		e := &m.Entries[i]
		if e.Role == RoleTool && e.Live {
			e.Live = false
			e.Incomplete = true
			e.cachedLines = nil
		}
	}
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
