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
	CacheCreationTokens int     `json:"cache_creation_tokens"`
	CostUSD             float64 `json:"cost_usd"`
	Error               string  `json:"error,omitempty"`
}

// runOnceUsageFlushInterval bounds how long usage sits unflushed between
// tool-round callbacks if no tool call happens for a while.
var runOnceUsageFlushInterval = 500 * time.Millisecond

// runOnceUsageSnapshot merges the engine's persisted turn totals with the live
// cost records of the in-flight turn. The tree only receives per-turn usage
// when RunTurn returns; the cost tracker already holds one record per LLM call
// (including a mid-turn fallback), so pending records are added while the turn
// is still running.
func runOnceUsageSnapshot(eng *Engine, includePending bool) runOnceUsage {
	u := eng.UsageSnapshot()
	payload := runOnceUsage{
		InputTokens:         u.InputTokens,
		OutputTokens:        u.OutputTokens,
		CacheReadTokens:     u.CacheReadTokens,
		CacheCreationTokens: u.CacheCreationTokens,
		CostUSD:             u.CostUSD,
	}
	if includePending && eng.Cost != nil && eng.Tree != nil {
		for _, r := range eng.Cost.Records() {
			if r.AgentName == memoryExtractionAgent {
				continue
			}
			payload.InputTokens += r.PromptTokens
			payload.OutputTokens += r.CompletionTokens
			payload.CostUSD += r.CostUSD
		}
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

func writeRunOnceUsage(path string, eng *Engine, runErr error) {
	payload := runOnceUsageSnapshot(eng, false)
	if runErr != nil {
		payload.Error = runErr.Error()
	}
	if err := writeRunOnceUsageData(path, payload); err != nil {
		fmt.Fprintf(os.Stderr, "[warn] failed to write usage file: %v\n", err)
	}
}

// usageTracker refreshes FORGE_USAGE_JSON while RunOnce is running and turns
// SIGTERM/SIGINT into context cancellation so the final snapshot is flushed.
type usageTracker struct {
	path string
	eng  *Engine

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
	payload := runOnceUsageSnapshot(t.eng, !t.turnDone)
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

func RunOnce(ctx context.Context, cfg config.Config, prompt string, images []string) int {
	eng, err := NewEngine(ctx, cfg, EngineOptions{
		Confirm: func(req tools.ApprovalPrompt) tools.ApprovalChoice {
			fmt.Fprintf(os.Stderr, i18n.T("[denied] 非交互模式拒绝 %s %s（自动授权请加 --yes）\n"), req.ToolName, req.Detail)
			return tools.ChoiceNo
		},
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "[error] %v\n", err)
		return 1
	}
	defer eng.Close()

	usagePath := strings.TrimSpace(os.Getenv("FORGE_USAGE_JSON"))
	var tracker *usageTracker
	runCtx := ctx
	if usagePath != "" {
		runCtx, tracker = startRunOnceUsageTracker(ctx, usagePath, eng)
	}

	out, err := eng.RunTurn(runCtx, prompt, images,
		func(tok string) { fmt.Print(tok) },
		nil,
		func(kind, info string) {
			if kind == "call" {
				fmt.Fprintf(os.Stderr, "[tool] %s\n", info)
			}
			if tracker != nil {
				tracker.flush(false, nil)
			}
		},
	)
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
		fmt.Fprintf(os.Stderr, "[error] %v\n", err)
		return 1
	}
	return 0
}
