package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
)

type runOnceUsage struct {
	InputTokens         int     `json:"input_tokens"`
	OutputTokens        int     `json:"output_tokens"`
	CacheReadTokens     int     `json:"cache_read_tokens"`
	CacheMissTokens     int     `json:"cache_miss_tokens,omitempty"`
	CacheCreationTokens int     `json:"cache_creation_tokens"`
	CostUSD             float64 `json:"cost_usd"`
	Error               string  `json:"error,omitempty"`
}

// runOnceUsageFlushInterval bounds how long usage sits unflushed between
// tool-round callbacks if no tool call happens for a while.
var runOnceUsageFlushInterval = 500 * time.Millisecond

// usageSnapshotState tracks which cost-tracker records are already reflected in
// the engine's persisted Tree totals. The tree is only updated when
// recordTurnUsage runs (at the end of each turn, including nested RunTurn
// calls) or when memory extraction is booked directly; the cost tracker records
// every LLM call immediately. Live snapshots add only the non-memory records
// that have not been folded into the tree yet.
type usageSnapshotState struct {
	pendingFrom int
	treeIn      int
	treeOut     int
	memIn       int
	memOut      int
}

func newUsageSnapshotState(eng *Engine) usageSnapshotState {
	st := usageSnapshotState{}
	if eng != nil && eng.Tree != nil {
		st.treeIn, st.treeOut, _ = eng.Tree.UsageTotals()
	}
	if eng != nil && eng.Cost != nil {
		recs := eng.Cost.Records()
		// Records present when the tracker starts are already reflected in the
		// tree totals captured above.
		st.pendingFrom = len(recs)
		for _, r := range recs {
			if r.AgentName == memoryExtractionAgent {
				st.memIn += r.PromptTokens
				st.memOut += r.CompletionTokens
			}
		}
	}
	return st
}

// snapshot merges the engine's persisted turn totals with the cost records of
// the in-flight turn that the tree has not absorbed yet. Tree growth is split
// into memory-extraction bookings (booked directly, with a matching tagged cost
// record) and recordTurnUsage folds, which always consume a prefix of the
// non-memory records; matching that prefix on token totals means records
// appended after the fold are kept pending instead of being settled too early.
func (st *usageSnapshotState) snapshot(eng *Engine, includePending bool) runOnceUsage {
	u := eng.UsageSnapshot()
	payload := runOnceUsage{
		InputTokens:         u.InputTokens,
		OutputTokens:        u.OutputTokens,
		CacheReadTokens:     u.CacheReadTokens,
		CacheMissTokens:     eng.CacheMissTokens(),
		CacheCreationTokens: u.CacheCreationTokens,
		CostUSD:             u.CostUSD,
	}
	if !includePending || eng.Cost == nil || eng.Tree == nil {
		return payload
	}
	// UsageSnapshot read the tree before Cost.Records below, so every record
	// involved in the tree delta is visible; records appended afterwards stay
	// pending and are picked up on the next snapshot.
	recs := eng.Cost.Records()
	var memIn, memOut int
	for _, r := range recs {
		if r.AgentName == memoryExtractionAgent {
			memIn += r.PromptTokens
			memOut += r.CompletionTokens
		}
	}
	nonMemDeltaIn := (u.InputTokens - st.treeIn) - (memIn - st.memIn)
	nonMemDeltaOut := (u.OutputTokens - st.treeOut) - (memOut - st.memOut)
	if nonMemDeltaIn > 0 || nonMemDeltaOut > 0 {
		accIn, accOut := 0, 0
		for i := st.pendingFrom; i < len(recs); i++ {
			r := recs[i]
			if r.AgentName == memoryExtractionAgent {
				continue
			}
			accIn += r.PromptTokens
			accOut += r.CompletionTokens
			if accIn == nonMemDeltaIn && accOut == nonMemDeltaOut {
				st.pendingFrom = i + 1
				break
			}
			if accIn > nonMemDeltaIn || accOut > nonMemDeltaOut {
				break
			}
		}
	}
	st.treeIn, st.treeOut = u.InputTokens, u.OutputTokens
	st.memIn, st.memOut = memIn, memOut
	for _, r := range recs[st.pendingFrom:] {
		if r.AgentName == memoryExtractionAgent {
			continue
		}
		payload.InputTokens += r.PromptTokens
		payload.OutputTokens += r.CompletionTokens
		cost := r.CostUSD
		if cost == 0 && (r.PromptTokens > 0 || r.CompletionTokens > 0) {
			cost, _ = config.EstimateCostUSDDetailed(eng.Cfg.Model, r.PromptTokens, r.CompletionTokens, 0, 0)
		}
		payload.CostUSD += cost
	}
	return payload
}

func writeRunOnceUsageData(path string, payload runOnceUsage) error {
	raw, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal usage: %w", err)
	}
	return writeFileAtomic(path, append(raw, '\n'), 0o600)
}

// writeFileAtomic writes to a sibling temp file and renames it into place so a
// reader (or an external killer) never observes a partially written JSON file.
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create usage dir: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".forge-usage-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := func() {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
	}
	if _, err := tmp.Write(data); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Sync(); err != nil {
		cleanup()
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, path); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// usageTracker refreshes FORGE_USAGE_JSON while RunOnce is running and turns
// SIGTERM/SIGINT into context cancellation so the final snapshot is flushed.
type usageTracker struct {
	path  string
	eng   *Engine
	state usageSnapshotState

	mu       sync.Mutex
	last     runOnceUsage
	hasLast  bool
	turnDone bool

	stopOnce sync.Once
	cancel   context.CancelFunc
	sigCh    chan os.Signal
	done     chan struct{}
}

func startRunOnceUsageTracker(parent context.Context, path string, eng *Engine) (context.Context, *usageTracker) {
	ctx, cancel := context.WithCancel(parent)
	t := &usageTracker{
		path:   path,
		eng:    eng,
		state:  newUsageSnapshotState(eng),
		cancel: cancel,
		sigCh:  make(chan os.Signal, 1),
		done:   make(chan struct{}),
	}
	signal.Notify(t.sigCh, os.Interrupt, syscall.SIGTERM)
	go t.loop(ctx)
	return ctx, t
}

func (t *usageTracker) loop(ctx context.Context) {
	defer close(t.done)
	interval := runOnceUsageFlushInterval
	if interval <= 0 {
		interval = 500 * time.Millisecond
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.sigCh:
			// Hand subsequent SIGTERM/SIGINT back to the runtime's default
			// disposition immediately: a follow-up signal must terminate the
			// process even if RunTurn takes time to unwind.
			signal.Stop(t.sigCh)
			// Persist the latest snapshot before cancellation unwinds RunTurn.
			t.flush(false, nil)
			t.cancel()
			return
		case <-ticker.C:
			t.flush(false, nil)
		}
	}
}

func (t *usageTracker) flush(force bool, runErr error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	payload := t.state.snapshot(t.eng, !t.turnDone)
	if runErr != nil {
		payload.Error = runErr.Error()
	}
	if !force && t.hasLast && payload == t.last {
		return
	}
	if err := writeRunOnceUsageData(t.path, payload); err != nil {
		fmt.Fprintf(os.Stderr, "[warn] failed to write usage file: %v\n", err)
		return
	}
	t.last = payload
	t.hasLast = true
}

func (t *usageTracker) stop() {
	t.stopOnce.Do(func() {
		signal.Stop(t.sigCh)
		t.cancel()
		<-t.done
	})
}

func (t *usageTracker) finish(runErr error) {
	t.mu.Lock()
	t.turnDone = true
	t.mu.Unlock()
	t.stop()
	t.flush(true, runErr)
}

var runOnceSlashAllowlist = map[string]bool{
	"/help": true, "/progress": true, "/goal": true, "/skills": true,
	"/agents": true, "/status": true, "/cost": true, "/models": true,
	"/mcp": true, "/memory": true, "/plugins": true, "/tree": true,
	"/doctor": true, "/telemetry": true, "/language": true,
	"/colony": true, "/team": true, "/ants": true,
}

func isRunOnceSlashCommand(prompt string) bool {
	trimmed := strings.TrimSpace(prompt)
	if trimmed == "" || strings.ContainsAny(trimmed, "\r\n") {
		return false
	}
	if !strings.HasPrefix(trimmed, "/") {
		return false
	}
	fields := strings.Fields(trimmed)
	if len(fields) == 0 {
		return false
	}
	return runOnceSlashAllowlist[strings.ToLower(fields[0])]
}

func isTTYFile(f *os.File) bool {
	if f == nil {
		return false
	}
	fi, err := f.Stat()
	return err == nil && (fi.Mode()&os.ModeCharDevice) != 0
}

func RunOnce(ctx context.Context, cfg config.Config, prompt string, images []string) int {
	// One-shot runs are always non-interactive (including piped stdin such as
	// `echo prompt | forge`): keep workspace progress auto-injection/sync off
	// unless FORGE_PROGRESS_LEDGER=1 explicitly opts in.
	cfg.Interactive = false
	stdoutTTY := isTTYFile(os.Stdout)
	stderrTTY := isTTYFile(os.Stderr)
	inThought := false
	closeThought := func() {
		if inThought {
			fmt.Fprintln(os.Stderr)
			inThought = false
		}
	}
	printThought := func(delta string) {
		if delta == "" {
			return
		}
		if !inThought {
			fmt.Fprintf(os.Stderr, "[thought] ")
			inThought = true
		}
		fmt.Fprint(os.Stderr, delta)
	}
	eng, err := NewEngine(ctx, cfg, EngineOptions{
		Confirm: func(req tools.ApprovalPrompt) tools.ApprovalChoice {
			closeThought()
			fmt.Fprintf(os.Stderr, i18n.T("[denied] 非交互模式拒绝 %s %s（自动授权请加 --yes）\n"), req.ToolName, req.Detail)
			return tools.ChoiceNo
		},
	})
	if err != nil {
		uerr := FormatUserError(err, cfg)
		fmt.Fprintf(os.Stderr, "[error] %s\n", uerr.FormatString())
		return 1
	}
	defer eng.Close()

	if isRunOnceSlashCommand(prompt) {
		slashOut, _ := ExecuteSlash(ctx, eng, strings.TrimSpace(prompt), nil)
		if slashOut != "" {
			fmt.Println(slashOut)
		}
		return 0
	}

	usagePath := strings.TrimSpace(os.Getenv("FORGE_USAGE_JSON"))
	var tracker *usageTracker
	runCtx := ctx
	if usagePath != "" {
		runCtx, tracker = startRunOnceUsageTracker(ctx, usagePath, eng)
	}
	// Enable live streaming when stdout is a TTY (unless explicitly disabled).
	if stdoutTTY {
		envLive := strings.ToLower(strings.TrimSpace(os.Getenv("FORGE_STREAM_LIVE")))
		if envLive != "0" && envLive != "false" && envLive != "off" {
			runCtx = config.WithLiveStream(runCtx, true)
		}
	}

	started := time.Now()
	out, err := eng.RunTurn(runCtx, prompt, images,
		func(tok string) {
			closeThought()
			fmt.Print(tok)
		},
		printThought,
		func(kind, info string) {
			if kind == "call" {
				closeThought()
				fmt.Fprintf(os.Stderr, "[tool] %s\n", info)
			}
			if tracker != nil {
				tracker.flush(false, nil)
			}
		},
	)
	closeThought()
	fmt.Println()
	if out != nil {
		for _, w := range out.Warnings {
			fmt.Fprintf(os.Stderr, "[warn] %s\n", w)
		}
	}
	if tracker != nil {
		tracker.finish(err)
	}
	if err != nil {
		uerr := FormatUserError(err, eng.cfgSnapshot())
		fmt.Fprintf(os.Stderr, "[error] %s\n", uerr.FormatString())
		return 1
	}
	if stderrTTY {
		u := eng.UsageSnapshot()
		dur := time.Since(started).Round(100 * time.Millisecond)
		sid := ""
		if eng.Tree != nil && eng.Tree.ID != "" {
			sid = " · session " + eng.Tree.ID
		}
		costPart := ""
		if u.CostUSD > 0 {
			costPart = fmt.Sprintf(" · $%.4f", u.CostUSD)
		}
		fmt.Fprintf(os.Stderr, "\n[done] %s · %d in / %d out%s%s\n",
			dur, u.InputTokens, u.OutputTokens, costPart, sid)
	}
	return 0
}
