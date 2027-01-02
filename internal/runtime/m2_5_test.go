package runtime

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func readBillingEntries(t *testing.T, dataDir string) []map[string]any {
	t.Helper()
	f, err := os.Open(filepath.Join(dataDir, "billing.jsonl"))
	if err != nil {
		t.Fatalf("open billing.jsonl: %v", err)
	}
	defer f.Close()
	var out []map[string]any
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var m map[string]any
		if err := json.Unmarshal(sc.Bytes(), &m); err != nil {
			t.Fatal(err)
		}
		out = append(out, m)
	}
	return out
}

func TestBillingLedgerCacheCostNullAndAppendOnly(t *testing.T) {
	tmp := t.TempDir()
	eng := &Engine{
		Cfg:     config.Config{DataDir: tmp, Provider: "anthropic"},
		Billing: NewBillingLedger(tmp),
		Tree:    nil,
	}
	ctx, span := eng.startTraceSpan(context.Background(), "llm.round", nil)
	turnTrace := span.span.TraceID
	u := synth.Usage{PromptTokens: 1_000_000, CompletionTokens: 10_000, TotalTokens: 1_010_000}
	eng.recordBilling(ctx, "forge", "", "claude-sonnet-4-5", "", &u, 800_000, 100_000, false)

	// Unknown pricing keeps token counts but records costUsd: null.
	eng.recordBilling(ctx, "forge", "", "unknown-model-xyz", "", &u, 0, 0, false)
	// Unknown usage records explicit null tokens/cost.
	eng.recordBilling(ctx, "forge", "", "gpt-4o", "", nil, 0, 0, false)

	entries := readBillingEntries(t, tmp)
	if len(entries) != 3 {
		t.Fatalf("entries = %d, want 3", len(entries))
	}
	first := entries[0]
	if first["agent"] != "forge" || first["turnId"] != turnTrace || first["priceTableVersion"] == "" || first["timestamp"] == "" {
		t.Fatalf("attribution missing: %+v", first)
	}
	wantCost := 0.1*3.00 + 0.8*0.30 + 0.1*3.75 + 0.01*15.00
	if got, _ := first["costUsd"].(float64); got < wantCost-1e-9 || got > wantCost+1e-9 {
		t.Fatalf("cache-aware costUsd = %v, want %v", first["costUsd"], wantCost)
	}
	if got, _ := first["cacheReadTokens"].(float64); got != 800_000 {
		t.Fatalf("cacheReadTokens = %v", first["cacheReadTokens"])
	}
	second := entries[1]
	if second["costUsd"] != nil {
		t.Fatalf("unknown price costUsd = %v, want null", second["costUsd"])
	}
	if got, _ := second["promptTokens"].(float64); got != 1_000_000 {
		t.Fatalf("unknown price promptTokens = %v", second["promptTokens"])
	}
	third := entries[2]
	if third["promptTokens"] != nil || third["completionTokens"] != nil || third["costUsd"] != nil {
		t.Fatalf("nil usage should encode nulls: %+v", third)
	}
	// Verify append-only: first line bytes remain a prefix after more records.
	raw, _ := os.ReadFile(filepath.Join(tmp, "billing.jsonl"))
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(lines) != 3 || !strings.Contains(lines[0], `"cacheReadTokens":800000`) {
		t.Fatalf("billing append-only layout broken: %d lines", len(lines))
	}
}

func TestCompactionCompletionBooksBilling(t *testing.T) {
	tmp := t.TempDir()
	usage := synth.Usage{PromptTokens: 1000, CompletionTokens: 100, TotalTokens: 1100}
	eng := &Engine{
		Cfg:      config.Config{DataDir: tmp, Provider: "openai", Model: "gpt-4o-mini"},
		Billing:  NewBillingLedger(tmp),
		Provider: &usageOnlyProvider{usage: usage},
		Cost:     synth.NewCostTracker(config.SynthPricingMap(), nil),
	}
	if _, err := eng.compactionCompletion(context.Background(), "gpt-4o-mini", "some transcript", ""); err != nil {
		t.Fatalf("compactionCompletion: %v", err)
	}
	entries := readBillingEntries(t, tmp)
	if len(entries) != 1 || entries[0]["agent"] != "compaction" || entries[0]["tool"] != "compaction" {
		t.Fatalf("compaction billing entry = %+v", entries)
	}
	if got, _ := entries[0]["promptTokens"].(float64); got != 1000 {
		t.Fatalf("promptTokens = %v", entries[0]["promptTokens"])
	}
	if cost, _ := entries[0]["costUsd"].(float64); cost <= 0 {
		t.Fatalf("compaction costUsd = %v, want > 0", entries[0]["costUsd"])
	}
	if len(eng.Cost.Records()) != 1 {
		t.Fatalf("compaction not booked to CostTracker: %+v", eng.Cost.Records())
	}
}
