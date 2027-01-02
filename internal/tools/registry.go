package tools

import (
	"context"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/browser"
	"github.com/Mirelth/Mirelth-Forge/internal/computeruse"
	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/snapshot"
	"github.com/Mirelth/Mirelth-Forge/internal/team"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

type ApprovalChoice string

const (
	ChoiceYes     ApprovalChoice = "yes"
	ChoiceNo      ApprovalChoice = "no"
	ChoiceAlways  ApprovalChoice = "always"  // session
	ChoicePersist ApprovalChoice = "persist" // save permanently to permissions.json
)

type ApprovalPrompt struct {
	ToolName         string
	Detail           string
	Preview          string // colored unified diff or command
	Rule             *security.ApprovalRule
	RiskLevel        string // "" normal | "tainted" | "irreversible"
	SuppressRemember bool   // hide/ignore [a]/[s] remember/persist options
}

type ConfirmFunc func(req ApprovalPrompt) ApprovalChoice

type toolDecisionRecord struct {
	Decision string
	Tainted  bool
}

// RecordToolDecision remembers the latest approval decision and taint state
// for a tool name so layered trace spans report real per-call metadata.
func (g *Guard) RecordToolDecision(tool, decision string, tainted bool) {
	if g == nil || tool == "" {
		return
	}
	g.mu.Lock()
	if g.lastToolDecisions == nil {
		g.lastToolDecisions = map[string]toolDecisionRecord{}
	}
	g.lastToolDecisions[tool] = toolDecisionRecord{Decision: decision, Tainted: tainted}
	g.mu.Unlock()
}

// LastToolDecision returns the latest approval decision and taint state for tool.
func (g *Guard) LastToolDecision(tool string) (string, bool) {
	if g == nil || tool == "" {
		return "", false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	rec := g.lastToolDecisions[tool]
	return rec.Decision, rec.Tainted
}

// TurnTrajectoryMetrics captures fine-grained tool execution efficiency and
// security telemetry for the current turn (used by Eval and Observability).
type TurnTrajectoryMetrics struct {
	ToolCalls          int
	ToolErrors         int
	DuplicateReads     int
	TaintedEscalations int
	RedactedSecrets    int
}

type Guard struct {
	mu                  sync.Mutex
	Cfg                 *config.Config
	Policy              *security.Policy
	Audit               *security.AuditLogger
	SessionMeta         func() (sessionID, branch string)
	Snapshots           *snapshot.Store
	Locks               *synth.FileLockManager
	rwBarrier           sync.RWMutex
	confirmMu           *sync.Mutex
	Confirm             ConfirmFunc
	OnSnapshot          func(snap *snapshot.Snapshot)
	OnShellOutput       func(line string)
	Tasks               *TaskManager
	Cron                *CronManager
	Todos               *TodoStore
	Outputs             *OutputStore
	Files               *FileReadTracker
	steerMu             sync.Mutex
	steerQueue          []string
	loopSteerMode       atomic.Int32
	tainted             bool
	taintSource         string
	turnReadPaths       map[string]int
	turnCallSigs        map[string]int
	goal                string
	revealed            map[string]bool
	revealPending       bool
	turnMetrics         TurnTrajectoryMetrics
	consecutiveErrTool  string
	consecutiveErrCount int
	SubagentRunner      func(ctx context.Context, prompts []string) ([]string, error)
	JudgeGoal           func(ctx context.Context, goal string) (bool, string, error)
	AskUser             AskUserFunc
	SubagentDispatch    func(ctx context.Context, tasks []team.SubagentTask) ([]team.SubagentResult, error)
	AnalyzeImage        func(ctx context.Context, path, question string) (string, error)
	TeamBoard           *team.Board
	LastSnapshot        int
	Computer            *computeruse.Session
	Browser             *browser.Session
	computerAuthorized  bool
	toolRegistry        *synth.ToolRegistry
	computerDenied      bool
	lastToolDecisions   map[string]toolDecisionRecord
	ExecCommand         func(ctx context.Context, cwd, command string, timeout time.Duration, env map[string]string) (stdout, stderr string, exitCode int, err error)
	goalBlocked         bool
	goalBlockReason     string
	cmdObs              []CommandObservation
	workspaceMutations  int
	shellCwdPath        string
}

// CommandObservation records one executed shell/script command so the goal
// evaluator can audit real exit codes and output instead of trusting the model.
type CommandObservation struct {
	Tool       string    `json:"tool"`
	Command    string    `json:"command"`
	ExitCode   int       `json:"exitCode"`
	OutputTail string    `json:"outputTail,omitempty"`
	At         time.Time `json:"at"`
}

func (g *Guard) ResetLastSnapshot() {
	g.mu.Lock()
	g.LastSnapshot = 0
	g.turnReadPaths = map[string]int{}
	g.turnCallSigs = map[string]int{}
	g.turnMetrics = TurnTrajectoryMetrics{}
	g.consecutiveErrTool = ""
	g.consecutiveErrCount = 0
	g.mu.Unlock()
}

// TrajectorySnapshot returns the trajectory metrics collected during the current turn.
func (g *Guard) TrajectorySnapshot() TurnTrajectoryMetrics {
	if g == nil {
		return TurnTrajectoryMetrics{}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.turnMetrics
}

// SetGoal stores the session goal used by the goal tool. Setting a goal (even
// an empty one, via clear) also clears the blocked state.
func (g *Guard) SetGoal(goal string) {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.goal = strings.TrimSpace(goal)
	g.goalBlocked = false
	g.goalBlockReason = ""
	g.mu.Unlock()
}

// Goal returns the current session goal (empty when unset).
func (g *Guard) Goal() string {
	if g == nil {
		return ""
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.goal
}

// SetGoalBlocked marks the session goal as blocked and records why. Automatic
// continuation stops until the goal is set again or cleared.
func (g *Guard) SetGoalBlocked(reason string) {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.goalBlocked = true
	g.goalBlockReason = strings.TrimSpace(reason)
	g.mu.Unlock()
}

// GoalBlocked reports the blocked flag and its recorded reason.
func (g *Guard) GoalBlocked() (bool, string) {
	if g == nil {
		return false, ""
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.goalBlocked, g.goalBlockReason
}

// WorkspaceMutations counts successful write/edit/patch operations; it is part
// of the goal loop's progress fingerprint.
func (g *Guard) WorkspaceMutations() int {
	if g == nil {
		return 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.workspaceMutations
}

// RevealTool marks an optional tool as discovered; the engine advertises it
// from the next turn on.
func (g *Guard) RevealTool(name string) {
	if g == nil || name == "" {
		return
	}
	g.mu.Lock()
	if g.revealed == nil {
		g.revealed = map[string]bool{}
	}
	if !g.revealed[name] {
		g.revealed[name] = true
		g.revealPending = true
	}
	g.mu.Unlock()
}

// RevealedTools returns a snapshot of discovered optional tools.
func (g *Guard) RevealedTools() []string {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	out := make([]string, 0, len(g.revealed))
	for name := range g.revealed {
		out = append(out, name)
	}
	return out
}

// TakeRevealPending reports whether new tools were discovered since the last
// agent rebuild.
func (g *Guard) TakeRevealPending() bool {
	if g == nil {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	pending := g.revealPending
	g.revealPending = false
	return pending
}

func (g *Guard) LastSnapshotID() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.LastSnapshot
}

// EnsureCron lazily initializes the session scheduler from the active config so
// cron_* tools work even when no scheduler was pre-created.
func (g *Guard) EnsureCron() *CronManager {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.Cron == nil {
		maxTasks := CronMaxTasksPerSession
		ttl := CronDefaultTTL
		if g.Cfg != nil {
			if g.Cfg.CronMaxTasks > 0 {
				maxTasks = g.Cfg.CronMaxTasks
			}
			if g.Cfg.CronTTLDays > 0 {
				ttl = time.Duration(g.Cfg.CronTTLDays) * 24 * time.Hour
			}
		}
		if g.Cfg != nil && strings.TrimSpace(g.Cfg.DataDir) != "" {
			policy := os.Getenv("FORGE_CRON_MISFIRE")
			g.Cron = NewPersistentCronManager(g.Cfg.DataDir, maxTasks, ttl, policy)
		} else {
			g.Cron = NewCronManager(maxTasks, ttl)
		}
	}
	return g.Cron
}

// PushSteer enqueues a live mid-turn user steering instruction.
func (g *Guard) PushSteer(msg string) {
	if g == nil || strings.TrimSpace(msg) == "" {
		return
	}
	g.steerMu.Lock()
	g.steerQueue = append(g.steerQueue, strings.TrimSpace(msg))
	g.steerMu.Unlock()
}

// SetLoopSteerOwned records whether the native agent loop owns steering
// delivery (independent user frame after the tool batch) instead of the legacy
// guardedTool path appending steering to whichever tool result finishes first.
func (g *Guard) SetLoopSteerOwned(owned bool) {
	if g == nil {
		return
	}
	if owned {
		g.loopSteerMode.Store(1)
		return
	}
	g.loopSteerMode.Store(2)
}

// LoopSteerOwned reports whether steering instructions are delivered by the
// agent loop as independent user frames. An unconfigured Guard keeps legacy
// tool-result injection unless FORGE_NATIVE_LOOP is explicitly enabled.
func (g *Guard) LoopSteerOwned() bool {
	if g == nil {
		return false
	}
	switch g.loopSteerMode.Load() {
	case 1:
		return true
	case 2:
		return false
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("FORGE_NATIVE_LOOP"))) {
	case "", "0", "false", "no", "off":
		return false
	default:
		return true
	}
}

// DrainSteer consumes and returns all pending mid-turn steering instructions.
func (g *Guard) DrainSteer() []string {
	if g == nil {
		return nil
	}
	g.steerMu.Lock()
	defer g.steerMu.Unlock()
	if len(g.steerQueue) == 0 {
		return nil
	}
	out := append([]string(nil), g.steerQueue...)
	g.steerQueue = nil
	return out
}

// SetToolRegistry records the active built-in registry so runtime bridges (PTC)
// can lazily mirror MCP/LSP and other dynamically registered tools through the
// same Guard wrappers.
func (g *Guard) SetToolRegistry(reg *synth.ToolRegistry) {
	if g == nil {
		return
	}
	g.mu.Lock()
	g.toolRegistry = reg
	g.mu.Unlock()
}

// ToolRegistry returns the active tool registry registered by RegisterAll.
func (g *Guard) ToolRegistry() *synth.ToolRegistry {
	if g == nil {
		return nil
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.toolRegistry
}
