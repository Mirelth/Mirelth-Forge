package tui

import (
	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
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
	Kind   string // "tree" | "resume" | "model"
	Title  string
	Hint   string
	Items  []PickerItem
	Idx    int
	All    []PickerItem // unfiltered items, used by the model picker
	Filter string
}

type Model struct {
	Width         int
	Height        int
	Entries       []Entry
	StreamAnswer  string
	StreamThought string
	Streaming     bool
	SpinnerIdx    int
	ShowThoughts  bool
	ScrollOffset  int // lines scrolled up from bottom; 0 follows latest output

	IntroFrame  int
	IntroActive bool
	Banner      *BannerCard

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
