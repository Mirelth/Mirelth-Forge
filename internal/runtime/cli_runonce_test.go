package runtime

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

func TestRunOnceUsageJSON(t *testing.T) {
	usagePath := filepath.Join(t.TempDir(), "nested", "usage.json")
	t.Setenv("FORGE_USAGE_JSON", usagePath)

	cfg := config.Config{
		Provider: "demo",
		DataDir:  t.TempDir(),
		Cwd:      t.TempDir(),
		Approval: config.ApprovalNever,
		MaxTurns: 4,
	}
	code := RunOnce(context.Background(), cfg, "hello", nil)
	if code != 0 {
		t.Fatalf("RunOnce returned %d, want 0", code)
	}

	raw, err := os.ReadFile(usagePath)
	if err != nil {
		t.Fatalf("failed to read usage JSON %s: %v", usagePath, err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("failed to unmarshal usage JSON: %v\nraw: %s", err, string(raw))
	}
	for _, key := range []string{"input_tokens", "output_tokens", "cache_read_tokens", "cache_creation_tokens", "cost_usd"} {
		if _, ok := got[key]; !ok {
			t.Fatalf("missing key %q in usage JSON: %s", key, string(raw))
		}
	}
}

func TestRunOnceUsageJSONWrittenWhenContextCanceled(t *testing.T) {
	usagePath := filepath.Join(t.TempDir(), "usage.json")
	t.Setenv("FORGE_USAGE_JSON", usagePath)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	cfg := config.Config{
		Provider: "demo",
		DataDir:  t.TempDir(),
		Cwd:      t.TempDir(),
		Approval: config.ApprovalNever,
		MaxTurns: 4,
	}
	_ = RunOnce(ctx, cfg, "hello", nil)

	raw, err := os.ReadFile(usagePath)
	if err != nil {
		t.Fatalf("usage JSON not flushed on canceled context: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("invalid usage JSON: %v\nraw: %s", err, string(raw))
	}
	for _, key := range []string{"input_tokens", "output_tokens", "cache_read_tokens", "cache_creation_tokens", "cost_usd"} {
		if _, ok := got[key]; !ok {
			t.Fatalf("missing key %q in usage JSON: %s", key, string(raw))
		}
	}
	entries, err := os.ReadDir(filepath.Dir(usagePath))
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Fatalf("temporary usage file left behind: %s", e.Name())
		}
	}
}

func TestRunOnceUsageSnapshotIncludesPendingTurnRecords(t *testing.T) {
	tree := session.NewTree(t.TempDir())
	tree.RecordUsage(100, 20, 0.01)
	cost := synth.NewCostTracker(config.SynthPricingMap(), nil)
	eng := &Engine{Tree: tree, Cost: cost}
	st := newUsageSnapshotState(eng)
	if err := cost.Record("gpt-4o-mini", "s", "forge", synth.Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15}); err != nil {
		t.Fatalf("Record: %v", err)
	}
	// Memory extraction is booked directly into the tree; its cost record must
	// not be added on top of the tree totals.
	if err := cost.Record("gpt-4o-mini", "s", memoryExtractionAgent, synth.Usage{PromptTokens: 30, CompletionTokens: 10, TotalTokens: 40}); err != nil {
		t.Fatalf("Record memory: %v", err)
	}

	live := st.snapshot(eng, true)
	if live.InputTokens != 110 || live.OutputTokens != 25 {
		t.Fatalf("live tokens = %d/%d, want 110/25", live.InputTokens, live.OutputTokens)
	}
	if live.CostUSD <= 0.01 {
		t.Fatalf("live cost = %v, want pending record cost added", live.CostUSD)
	}

	settled := st.snapshot(eng, false)
	if settled.InputTokens != 100 || settled.OutputTokens != 20 || settled.CostUSD != 0.01 {
		t.Fatalf("settled snapshot = %+v, want tree totals only", settled)
	}

	// Simulate recordTurnUsage folding the pending forge record into the tree
	// before the next flush: the snapshot must not add that record twice.
	recs := cost.Records()
	tree.RecordUsage(recs[0].PromptTokens, recs[0].CompletionTokens, recs[0].CostUSD)
	afterSettle := st.snapshot(eng, true)
	if afterSettle.InputTokens != live.InputTokens || afterSettle.OutputTokens != live.OutputTokens {
		t.Fatalf("settled live tokens = %d/%d, want %d/%d without double counting",
			afterSettle.InputTokens, afterSettle.OutputTokens, live.InputTokens, live.OutputTokens)
	}
	if afterSettle.CostUSD > live.CostUSD+1e-9 {
		t.Fatalf("settled live cost = %v, want no more than %v", afterSettle.CostUSD, live.CostUSD)
	}

	// A new in-flight record after the settle is still added on top of the tree.
	if err := cost.Record("gpt-4o-mini", "s", "forge", synth.Usage{PromptTokens: 4, CompletionTokens: 2, TotalTokens: 6}); err != nil {
		t.Fatalf("Record: %v", err)
	}
	next := st.snapshot(eng, true)
	if next.InputTokens != 114 || next.OutputTokens != 27 {
		t.Fatalf("next live tokens = %d/%d, want 114/27", next.InputTokens, next.OutputTokens)
	}
}

func TestUsageTrackerFlushesIncrementallyAndAtomically(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "usage.json")
	prev := runOnceUsageFlushInterval
	runOnceUsageFlushInterval = 10 * time.Millisecond
	defer func() { runOnceUsageFlushInterval = prev }()

	tree := session.NewTree(t.TempDir())
	cost := synth.NewCostTracker(config.SynthPricingMap(), nil)
	eng := &Engine{Tree: tree, Cost: cost}

	ctx, tracker := startRunOnceUsageTracker(context.Background(), path, eng)
	if ctx == nil {
		t.Fatal("tracker did not return a context")
	}
	if err := cost.Record("gpt-4o-mini", "s", "forge", synth.Usage{PromptTokens: 12, CompletionTokens: 3, TotalTokens: 15}); err != nil {
		t.Fatalf("Record: %v", err)
	}

	deadline := time.Now().Add(2 * time.Second)
	var last runOnceUsage
	for {
		raw, err := os.ReadFile(path)
		if err == nil && json.Unmarshal(raw, &last) == nil && last.InputTokens == 12 && last.OutputTokens == 3 {
			break
		}
		if time.Now().After(deadline) {
			if err != nil {
				t.Fatalf("incremental usage file not written: %v", err)
			}
			t.Fatalf("incremental usage never reflected live tokens: %s", raw)
		}
		time.Sleep(10 * time.Millisecond)
	}
	tracker.finish(nil)

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile after finish: %v", err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("invalid final usage JSON: %v", err)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Fatalf("temporary usage file left behind: %s", e.Name())
		}
	}
}

func TestWriteFileAtomicReplacesExistingFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "usage.json")
	if err := writeFileAtomic(path, []byte("{}\n"), 0o600); err != nil {
		t.Fatalf("first write: %v", err)
	}
	if err := writeFileAtomic(path, []byte("{\"input_tokens\":1}\n"), 0o600); err != nil {
		t.Fatalf("overwrite: %v", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if string(raw) != "{\"input_tokens\":1}\n" {
		t.Fatalf("content = %q", string(raw))
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "usage.json" {
		t.Fatalf("unexpected files after atomic overwrite: %+v", entries)
	}
}
