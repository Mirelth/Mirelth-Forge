package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
)

func TestRunOnceInvalidResumeDoesNotPanic(t *testing.T) {
	cfg := config.Load(config.Overrides{
		Provider: "demo",
		Cwd:      t.TempDir(),
		DataDir:  t.TempDir(),
	})
	cfg.ResumeSession = "nonexistent-session-id-wave2"
	// Must return non-zero error exit code cleanly instead of panicking on nil eng.Cfg.
	if code := RunOnce(context.Background(), cfg, "hello", nil); code != 1 {
		t.Fatalf("RunOnce exit code = %d, want 1", code)
	}
}

type wave2UsageProvider struct {
	reply string
	usage synth.Usage
	calls atomic.Int32
}

func (p *wave2UsageProvider) Complete(_ context.Context, _ *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	p.calls.Add(1)
	return &synth.CompletionResponse{Content: p.reply, Usage: p.usage}, nil
}
func (p *wave2UsageProvider) Stream(_ context.Context, _ *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	ch := make(chan synth.Chunk, 1)
	ch <- synth.Chunk{Content: p.reply, Done: true}
	close(ch)
	return ch, nil
}
func (p *wave2UsageProvider) CallTools(_ context.Context, _ *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	return &synth.ToolCallResponse{Content: p.reply}, nil
}
func (p *wave2UsageProvider) Info() synth.ModelInfo {
	return synth.ModelInfo{Name: "gpt-4o-mini", Provider: "openai"}
}

func TestJudgeGoalRecordsCostAndHonorsBudget(t *testing.T) {
	dataDir := t.TempDir()
	cwd := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Model: "gpt-4o-mini", Cwd: cwd, DataDir: dataDir, Yes: true})
	prov := &wave2UsageProvider{
		reply: "DONE all good",
		usage: synth.Usage{PromptTokens: 1200, CompletionTokens: 300, TotalTokens: 1500},
	}
	cost := synth.NewCostTracker(config.SynthPricingMap(), &synth.BudgetConfig{MaxTotalCostUSD: 10})
	eng := &Engine{
		Cfg:      cfg,
		Provider: prov,
		Tree:     session.NewTree(cwd),
		Cost:     cost,
		Billing:  NewBillingLedger(dataDir),
	}
	eng.storeCfg(cfg)

	done, reason, err := eng.judgeGoal(context.Background(), "finish task")
	if err != nil || !done {
		t.Fatalf("judgeGoal = (%v, %q, %v), want done", done, reason, err)
	}
	recs := cost.Records()
	if len(recs) != 1 || recs[0].AgentName != "goal_eval" || recs[0].PromptTokens != 1200 {
		t.Fatalf("cost records = %+v, want 1 goal_eval record", recs)
	}

	// Exhausted budget must stop judgeGoal before calling the provider.
	budgetCost := synth.NewCostTracker(config.SynthPricingMap(), &synth.BudgetConfig{MaxTotalCostUSD: 0.0001})
	_ = budgetCost.Record("gpt-4o-mini", eng.MemorySessionID(), "forge", synth.Usage{PromptTokens: 50000, CompletionTokens: 10000, TotalTokens: 60000})
	eng.Cost = budgetCost
	before := prov.calls.Load()
	done, reason, err = eng.judgeGoal(context.Background(), "finish task")
	if err != nil || done || !strings.Contains(reason, "预算") {
		t.Fatalf("budget-exhausted judgeGoal = (%v, %q, %v)", done, reason, err)
	}
	if prov.calls.Load() != before {
		t.Fatalf("judgeGoal called provider despite exhausted budget")
	}
}

func TestEngineSwitchModeRestoresPreAutoApproval(t *testing.T) {
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: t.TempDir(), DataDir: t.TempDir(), Approval: config.ApprovalAll})
	pol := security.NewPolicy(config.ApprovalAll)
	eng := &Engine{
		Cfg:    cfg,
		Policy: pol,
		Guard:  &tools.Guard{Policy: pol},
	}
	eng.storeCfg(cfg)

	eng.SwitchMode(config.ModeAuto)
	if eng.cfgSnapshot().Mode != config.ModeAuto || pol.Mode() != config.ApprovalNever {
		t.Fatalf("after auto: mode=%s approval=%s", eng.cfgSnapshot().Mode, pol.Mode())
	}
	eng.SwitchMode(config.ModeBuild)
	if eng.cfgSnapshot().Mode != config.ModeBuild || pol.Mode() != config.ApprovalAll {
		t.Fatalf("after leaving auto: mode=%s approval=%s, want build/all", eng.cfgSnapshot().Mode, pol.Mode())
	}

	// Managed policy floor clamps SwitchMode(ModeAuto).
	mp := &config.ManagedPolicy{Present: true, ApprovalFloor: config.ApprovalWrites}
	eng.metaMu.Lock()
	eng.Cfg.Managed = mp
	eng.storeCfg(eng.Cfg)
	eng.metaMu.Unlock()
	eng.SwitchMode(config.ModeAuto)
	if pol.Mode() != config.ApprovalWrites {
		t.Fatalf("managed floor ignored in auto: got %s, want writes", pol.Mode())
	}
}

func TestHeadlessCronTickerPreservesNoticesWithoutSink(t *testing.T) {
	t.Setenv("FORGE_CRON_TICK_MS", "20")
	eng, err := NewEngine(context.Background(), config.Load(config.Overrides{
		Provider: "demo",
		Cwd:      t.TempDir(),
		DataDir:  t.TempDir(),
		Yes:      true,
	}), EngineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	info, err := eng.Tasks.Start(&eng.Cfg, "echo check build", false, nil)
	if err != nil {
		t.Fatal(err)
	}
	waitBackgroundExit(t, eng, info.ID)

	// Without onDue or headlessNotifier, ticker must NOT drain/discard the notice.
	ctx, cancel := context.WithCancel(context.Background())
	stop := startHeadlessCronTicker(ctx, eng, nil)
	time.Sleep(80 * time.Millisecond)
	stop()
	cancel()

	// Notice must still be deliverable once a notifier attaches.
	got := make(chan string, 1)
	eng.SetHeadlessNotifier(func(n string) {
		select {
		case got <- n:
		default:
		}
	})
	ctx2, cancel2 := context.WithCancel(context.Background())
	stop2 := startHeadlessCronTicker(ctx2, eng, nil)
	defer func() {
		stop2()
		cancel2()
	}()
	select {
	case notice := <-got:
		if !strings.Contains(notice, "check build") {
			t.Fatalf("unexpected notice: %q", notice)
		}
	case <-time.After(time.Second):
		t.Fatal("timed out waiting for headless notifier delivery")
	}
}

type wave2SlowTool struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func (w *wave2SlowTool) Name() string        { return "slow_wave2" }
func (w *wave2SlowTool) Description() string { return "slow test tool" }
func (w *wave2SlowTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object"}`)
}
func (w *wave2SlowTool) Execute(ctx context.Context, _ json.RawMessage) (*synth.ToolResult, error) {
	w.once.Do(func() { close(w.started) })
	select {
	case <-w.release:
		return synth.NewToolResult("ok"), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestMCPServerRejectsDuplicateIDAndOverload(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	eng, err := NewEngine(ctx, config.Load(config.Overrides{
		Provider: "demo",
		Cwd:      t.TempDir(),
		DataDir:  t.TempDir(),
		Yes:      true,
	}), EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	blockStart := make(chan struct{})
	releaseBlock := make(chan struct{})
	_ = eng.Registry.Register(&wave2SlowTool{started: blockStart, release: releaseBlock})

	pr, pw := io.Pipe()
	var out bytes.Buffer
	var done sync.WaitGroup
	done.Add(1)
	go func() {
		defer done.Done()
		_ = ServeMCPStreamWithOptions(ctx, eng, pr, &out, MCPStreamOptions{
			MaxConcurrency: 1,
			MaxPending:     1,
		})
	}()

	_, _ = io.WriteString(pw, `{"jsonrpc":"2.0","id":"req-1","method":"tools/call","params":{"name":"slow_wave2","arguments":{}}}`+"\n")
	<-blockStart
	// Duplicate active ID must return -32600.
	_, _ = io.WriteString(pw, `{"jsonrpc":"2.0","id":"req-1","method":"ping"}`+"\n")
	// Distinct ID while MaxPending=1 is full must return -32004.
	_, _ = io.WriteString(pw, `{"jsonrpc":"2.0","id":"req-2","method":"ping"}`+"\n")
	time.Sleep(50 * time.Millisecond)
	close(releaseBlock)
	_ = pw.Close()
	done.Wait()

	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	var sawDup, sawOverload, sawOk bool
	for _, line := range lines {
		var resp mcpServerResponse
		if json.Unmarshal([]byte(line), &resp) != nil {
			continue
		}
		if resp.Error != nil && resp.Error.Code == -32600 {
			sawDup = true
		}
		if resp.Error != nil && resp.Error.Code == -32004 {
			sawOverload = true
		}
		if resp.Error == nil && string(resp.ID) == `"req-1"` {
			sawOk = true
		}
	}
	if !sawDup || !sawOverload || !sawOk {
		t.Fatalf("sawDup=%v sawOverload=%v sawOk=%v output=\n%s", sawDup, sawOverload, sawOk, out.String())
	}
}
