package runtime

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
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

	// Simulate recordTurnUsage folding the pending forge record into the tree,
	// then a new record (e.g. the first LLM call of a nested goal turn) arrives
	// before the next flush. The snapshot must include the new record and must
	// not re-add the folded one.
	recs := cost.Records()
	tree.RecordUsage(recs[0].PromptTokens, recs[0].CompletionTokens, recs[0].CostUSD)
	if err := cost.Record("gpt-4o-mini", "s", "forge", synth.Usage{PromptTokens: 4, CompletionTokens: 2, TotalTokens: 6}); err != nil {
		t.Fatalf("Record nested: %v", err)
	}
	recsAfter := cost.Records()
	nestedRec := recsAfter[len(recsAfter)-1]
	next := st.snapshot(eng, true)
	if next.InputTokens != 114 || next.OutputTokens != 27 {
		t.Fatalf("next live tokens = %d/%d, want 114/27 (record appended before snapshot must not be lost)",
			next.InputTokens, next.OutputTokens)
	}
	wantCost := live.CostUSD + nestedRec.CostUSD
	if diff := next.CostUSD - wantCost; diff > 1e-9 || diff < -1e-9 {
		t.Fatalf("next live cost = %v, want %v without double counting", next.CostUSD, wantCost)
	}

	// Folding the nested record settles the remaining prefix cleanly.
	tree.RecordUsage(nestedRec.PromptTokens, nestedRec.CompletionTokens, nestedRec.CostUSD)
	final := st.snapshot(eng, true)
	if final.InputTokens != 114 || final.OutputTokens != 27 {
		t.Fatalf("final live tokens = %d/%d, want 114/27", final.InputTokens, final.OutputTokens)
	}
	if diff := final.CostUSD - next.CostUSD; diff > 1e-9 || diff < -1e-9 {
		t.Fatalf("final live cost = %v, want %v", final.CostUSD, next.CostUSD)
	}
}

func TestRunOnceUsageSnapshotKeepsPendingAcrossMemoryExtraction(t *testing.T) {
	tree := session.NewTree(t.TempDir())
	cost := synth.NewCostTracker(config.SynthPricingMap(), nil)
	eng := &Engine{Tree: tree, Cost: cost}
	st := newUsageSnapshotState(eng)
	if err := cost.Record("gpt-4o-mini", "s", "forge", synth.Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15}); err != nil {
		t.Fatalf("Record: %v", err)
	}
	// Background memory extraction books its usage directly into the tree and
	// then records a tagged cost entry; the forge record is still unfolded.
	tree.RecordUsage(30, 10, 0.02)
	if err := cost.Record("gpt-4o-mini", "s", memoryExtractionAgent, synth.Usage{PromptTokens: 30, CompletionTokens: 10, TotalTokens: 40}); err != nil {
		t.Fatalf("Record memory: %v", err)
	}

	live := st.snapshot(eng, true)
	if live.InputTokens != 40 || live.OutputTokens != 15 {
		t.Fatalf("live tokens = %d/%d, want 40/15 (memory once + pending forge)", live.InputTokens, live.OutputTokens)
	}
	if live.CostUSD <= 0.02 {
		t.Fatalf("live cost = %v, want pending forge cost on top of tree", live.CostUSD)
	}

	// A record appended before the next snapshot is kept alongside the pending one.
	if err := cost.Record("gpt-4o-mini", "s", "forge", synth.Usage{PromptTokens: 4, CompletionTokens: 2, TotalTokens: 6}); err != nil {
		t.Fatalf("Record nested: %v", err)
	}
	next := st.snapshot(eng, true)
	if next.InputTokens != 44 || next.OutputTokens != 17 {
		t.Fatalf("next live tokens = %d/%d, want 44/17", next.InputTokens, next.OutputTokens)
	}

	// Folding the forge records settles the prefix and leaves no double count.
	recs := cost.Records()
	var in, out int
	var foldCost float64
	for _, r := range recs {
		if r.AgentName != memoryExtractionAgent {
			in += r.PromptTokens
			out += r.CompletionTokens
			foldCost += r.CostUSD
		}
	}
	tree.RecordUsage(in, out, foldCost)
	final := st.snapshot(eng, true)
	if final.InputTokens != 44 || final.OutputTokens != 17 {
		t.Fatalf("final live tokens = %d/%d, want 44/17", final.InputTokens, final.OutputTokens)
	}
	if final.CostUSD > next.CostUSD+1e-9 {
		t.Fatalf("final live cost = %v, want no more than %v", final.CostUSD, next.CostUSD)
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

type cacheStatStubProvider struct {
	read int
	miss int
}

func (p *cacheStatStubProvider) Complete(context.Context, *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	return &synth.CompletionResponse{}, nil
}

func (p *cacheStatStubProvider) Stream(context.Context, *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	ch := make(chan synth.Chunk)
	close(ch)
	return ch, nil
}

func (p *cacheStatStubProvider) CallTools(context.Context, *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	return &synth.ToolCallResponse{}, nil
}

func (p *cacheStatStubProvider) Info() synth.ModelInfo { return synth.ModelInfo{Name: "stub"} }

func (p *cacheStatStubProvider) CacheStats() config.CacheStats {
	return config.CacheStats{CacheReadTokens: p.read}
}

func (p *cacheStatStubProvider) CacheMissTokens() int { return p.miss }

func TestRunOnceUsageSnapshotIncludesPromptCacheMiss(t *testing.T) {
	tree := session.NewTree(t.TempDir())
	cost := synth.NewCostTracker(config.SynthPricingMap(), nil)
	eng := &Engine{
		Tree:     tree,
		Cost:     cost,
		Provider: &cacheStatStubProvider{read: 12, miss: 7},
	}
	st := newUsageSnapshotState(eng)
	got := st.snapshot(eng, true)
	if got.CacheReadTokens != 12 || got.CacheMissTokens != 7 {
		t.Fatalf("snapshot cache = %+v, want read=12 miss=7", got)
	}
}

func TestRunOnceUsageJSONIncludesOpenAICacheStats(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_REASONING_STRATEGY", "")
	t.Setenv("FORGE_REASONING_REPLAY", "")
	usagePath := filepath.Join(t.TempDir(), "usage.json")
	t.Setenv("FORGE_USAGE_JSON", usagePath)

	var chatRequests int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		chatRequests++
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"because\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hello\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"usage\":{\"prompt_tokens\":20,\"completion_tokens\":5,\"total_tokens\":25,\"prompt_tokens_details\":{\"cached_tokens\":8}}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	cfg := config.Config{
		Provider:      "openai",
		BaseURL:       srv.URL + "/v1",
		APIKey:        "sk-test",
		Model:         "gpt-4o-mini",
		ContextLength: 32000,
		Cwd:           t.TempDir(),
		DataDir:       t.TempDir(),
		Approval:      config.ApprovalNever,
		MaxTurns:      4,
	}
	if code := RunOnce(context.Background(), cfg, "hello", nil); code != 0 {
		t.Fatalf("RunOnce returned %d, want 0", code)
	}
	if chatRequests != 1 {
		t.Fatalf("chat requests = %d, want 1", chatRequests)
	}
	raw, err := os.ReadFile(usagePath)
	if err != nil {
		t.Fatalf("read usage JSON: %v", err)
	}
	var got runOnceUsage
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal usage JSON: %v\nraw: %s", err, raw)
	}
	if got.CacheReadTokens != 8 || got.CacheMissTokens != 12 {
		t.Fatalf("usage cache = read %d miss %d, want read 8 miss 12\nraw: %s",
			got.CacheReadTokens, got.CacheMissTokens, raw)
	}
	if got.InputTokens <= 0 || got.OutputTokens <= 0 {
		t.Fatalf("usage tokens = %d/%d, want positive\nraw: %s", got.InputTokens, got.OutputTokens, raw)
	}
}

func TestRunOncePrintsProviderReasoningOnce(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_REASONING_STRATEGY", "")
	t.Setenv("FORGE_REASONING_REPLAY", "")
	t.Setenv("FORGE_USAGE_JSON", "")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"because\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hello\"}}]}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	cfg := config.Config{
		Provider:      "openai",
		BaseURL:       srv.URL + "/v1",
		APIKey:        "sk-test",
		Model:         "gpt-4o-mini",
		ContextLength: 32000,
		Cwd:           t.TempDir(),
		DataDir:       t.TempDir(),
		Approval:      config.ApprovalNever,
		MaxTurns:      2,
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe: %v", err)
	}
	oldStderr := os.Stderr
	os.Stderr = w
	code := RunOnce(context.Background(), cfg, "hello", nil)
	os.Stderr = oldStderr
	_ = w.Close()
	raw, readErr := io.ReadAll(r)
	_ = r.Close()
	if readErr != nil {
		t.Fatalf("read stderr: %v", readErr)
	}
	if code != 0 {
		t.Fatalf("RunOnce returned %d, want 0; stderr=%s", code, raw)
	}
	if n := strings.Count(string(raw), "because"); n != 1 {
		t.Fatalf("provider reasoning printed %d times, want 1; stderr=%q", n, raw)
	}
	if !strings.Contains(string(raw), "[thought] because") {
		t.Fatalf("missing thought line in stderr: %q", raw)
	}
}

func TestRunOnceSlashCommands(t *testing.T) {
	if !isRunOnceSlashCommand("/progress") || !isRunOnceSlashCommand("/goal 完成验收") {
		t.Fatal("expected /progress and /goal to be recognized as slash commands")
	}
	if isRunOnceSlashCommand("/etc/hosts") || isRunOnceSlashCommand("/progress\nnext line") {
		t.Fatal("Unix paths and multi-line prompts must not be treated as slash commands")
	}
	t.Setenv("FORGE_PROGRESS_LEDGER", "1")
	dataDir := t.TempDir()
	cwd := t.TempDir()
	cfg := config.Config{
		Provider: "demo",
		Cwd:      cwd,
		DataDir:  dataDir,
		Approval: config.ApprovalNever,
		MaxTurns: 2,
	}
	oldStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	code := RunOnce(context.Background(), cfg, "/progress", nil)
	os.Stdout = oldStdout
	_ = w.Close()
	raw, _ := io.ReadAll(r)
	_ = r.Close()
	if code != 0 {
		t.Fatalf("RunOnce(/progress) exit=%d out=%s", code, raw)
	}
	if !strings.Contains(string(raw), "进度账本") {
		t.Fatalf("expected /progress output, got %q", string(raw))
	}
}
