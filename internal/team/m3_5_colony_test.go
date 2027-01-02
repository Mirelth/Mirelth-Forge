package team

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

// m35Streamer is a scripted NativeTurnStreamer for Colony closure tests.
// Each conversation gets round numbers keyed by its first user message.
type m35Streamer struct {
	mu           sync.Mutex
	rounds       map[string]int
	systemSeen   []string
	userSeen     []string
	teamPing     string
	usage        synth.Usage
	finalText    string
	blockOnCtx   bool
	onFirstRound func(req *TurnStreamRequest)
}

func (s *m35Streamer) StreamTurn(ctx context.Context, req *TurnStreamRequest) (<-chan TurnStreamEvent, error) {
	if s.blockOnCtx {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	key := ""
	for _, m := range req.Messages {
		if m.Role == "system" {
			s.mu.Lock()
			s.systemSeen = append(s.systemSeen, m.Content)
			s.mu.Unlock()
		}
		if m.Role == "user" && key == "" {
			key = m.Content
			s.mu.Lock()
			s.userSeen = append(s.userSeen, m.Content)
			s.mu.Unlock()
		}
	}
	s.mu.Lock()
	if s.rounds == nil {
		s.rounds = map[string]int{}
	}
	round := s.rounds[key]
	s.rounds[key]++
	s.mu.Unlock()

	ch := make(chan TurnStreamEvent, 4)
	go func() {
		defer close(ch)
		u := s.usage
		if s.teamPing != "" && round == 0 {
			args := `{"to":"coordinator","content":"` + s.teamPing + `"}`
			ch <- TurnStreamEvent{
				ToolCalls: []synth.FunctionCall{{ID: "ping-1", Name: "team_message", Arguments: args}},
				Usage:     &u,
				Done:      true,
			}
			return
		}
		text := s.finalText
		if text == "" {
			text = "m35-done"
		}
		ch <- TurnStreamEvent{TextDelta: text, Usage: &u, Done: true}
	}()
	return ch, nil
}

func TestM35RunTeamInboxRosterPromptIsolationAndUsage(t *testing.T) {
	tmp := t.TempDir()
	cfg := config.Load(config.Overrides{
		Provider: "demo", Model: "deepseek-chat", Cwd: tmp, DataDir: tmp, Mode: config.ModePlan, Yes: true,
	})
	board := NewBoard()
	st := &m35Streamer{
		teamPing:  "m35-worker-ping",
		usage:     synth.Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15},
		finalText: "m35-done",
	}
	coord := &Coordinator{
		Cfg:                cfg,
		Provider:           synth.NewDemoProvider(),
		Cost:               synth.NewCostTracker(config.SynthPricingMap(), nil),
		Board:              board,
		BaseSysPrompt:      "MAIN_TUI_PROMPT_SHOULD_NOT_LEAK",
		SubagentBasePrompt: "ISOLATED_SUBAGENT_BASE_PROMPT",
		TurnStreamer: func(synth.Provider) NativeTurnStreamer {
			return st
		},
	}
	report, err := coord.RunTeam(context.Background(), "验证 Colony 收件箱与提示词隔离")
	if err != nil {
		t.Fatalf("RunTeam: %v", err)
	}
	if !strings.Contains(report, "协调者收件箱") || !strings.Contains(report, "m35-worker-ping") {
		t.Fatalf("RunTeam report missing coordinator inbox message:\n%s", report)
	}
	if got := board.PollInbox("coordinator"); len(got) != 0 {
		t.Fatalf("RunTeam must consume coordinator inbox, left %+v", got)
	}
	if got := coord.LastCoordinatorInbox(); len(got) == 0 || got[0].Content != "m35-worker-ping" {
		t.Fatalf("LastCoordinatorInbox = %+v", got)
	}
	if len(st.systemSeen) == 0 {
		t.Fatal("no system prompt captured")
	}
	for _, sys := range st.systemSeen {
		for _, want := range []string{"ISOLATED_SUBAGENT_BASE_PROMPT", "<team-roster>", "team_message", "coordinator", "explorer-1", "architect-1"} {
			if !strings.Contains(sys, want) {
				t.Errorf("subagent system prompt missing %q:\n%s", want, sys)
			}
		}
		if strings.Contains(sys, "MAIN_TUI_PROMPT_SHOULD_NOT_LEAK") {
			t.Errorf("main TUI prompt leaked into subagent prompt:\n%s", sys)
		}
	}
	if !strings.Contains(report, "turns=2 tokens=30") {
		t.Fatalf("report missing real usage line:\n%s", report)
	}
	for _, w := range board.Snapshot().Workers {
		if w.Turns != 2 || w.TotalTokens != 30 || w.PromptTokens != 20 || w.CompletionTokens != 10 || w.CostUSD <= 0 {
			t.Errorf("worker %s usage = turns:%d total:%d prompt:%d comp:%d cost:%f", w.Name, w.Turns, w.TotalTokens, w.PromptTokens, w.CompletionTokens, w.CostUSD)
		}
		if w.Status != StatusCompleted {
			t.Errorf("worker %s status = %s", w.Name, w.Status)
		}
	}
}

func TestM35RunDAGInboxAutoRouteAndRealTokenBudget(t *testing.T) {
	tmp := t.TempDir()
	cfg := config.Load(config.Overrides{
		Provider: "demo", Model: "deepseek-chat", Cwd: tmp, DataDir: tmp, Mode: config.ModePlan, Yes: true,
	})
	board := NewBoard()
	st := &m35Streamer{
		teamPing:  "m35-dag-ping",
		usage:     synth.Usage{PromptTokens: 12, CompletionTokens: 8, TotalTokens: 20},
		finalText: "m35-dag-result",
	}
	coord := &Coordinator{
		Cfg:      cfg,
		Provider: synth.NewDemoProvider(),
		Cost:     synth.NewCostTracker(config.SynthPricingMap(), nil),
		Board:    board,
		TurnStreamer: func(synth.Provider) NativeTurnStreamer {
			return st
		},
	}
	tasks := []SubagentTask{
		{Name: "up", Role: "explorer", Task: "inspect upstream"},
		{Name: "down", Role: "architect", Task: "use upstream", DependsOn: []string{"up"}},
	}
	// DispatchSubagents must recognize depends_on and auto-route to RunDAG.
	res, err := coord.DispatchSubagents(context.Background(), "dag auto route", tasks, false)
	if err != nil || len(res) != 2 || res[0].Err != nil || res[1].Err != nil {
		t.Fatalf("auto-routed DAG failed: res=%+v err=%v", res, err)
	}
	if got := board.Snapshot(); got.Kind != "dag" {
		t.Fatalf("auto route board kind = %q, want dag", got.Kind)
	}
	joinedUsers := strings.Join(st.userSeen, "\n")
	if !strings.Contains(joinedUsers, "<upstream-result") || !strings.Contains(joinedUsers, "m35-dag-result") {
		t.Fatalf("downstream node did not receive upstream context:\n%s", joinedUsers)
	}
	if got := board.PollInbox("coordinator"); len(got) != 0 {
		t.Fatalf("RunDAG must consume coordinator inbox, left %+v", got)
	}
	if got := coord.LastCoordinatorInbox(); len(got) == 0 || got[0].Content != "m35-dag-ping" {
		t.Fatalf("RunDAG LastCoordinatorInbox = %+v", got)
	}
	for _, r := range res {
		// Each worker sends one team_message round and one final round = 2 rounds x 20 tokens.
		if r.TotalTokens != 40 || r.Turns != 2 || r.CostUSD <= 0 {
			t.Errorf("DAG result usage = %+v", r)
		}
	}
	entries, derr := os.ReadDir(filepath.Join(tmp, "team", "dag"))
	if derr != nil || len(entries) == 0 {
		t.Fatalf("DAG state not persisted: entries=%v err=%v", entries, derr)
	}

	// max_retries alone also routes to the DAG scheduler.
	st2 := &m35Streamer{usage: synth.Usage{TotalTokens: 5}, finalText: "retry-route-ok"}
	board2 := NewBoard()
	coord2 := &Coordinator{
		Cfg: cfg, Provider: synth.NewDemoProvider(), Board: board2,
		TurnStreamer: func(synth.Provider) NativeTurnStreamer { return st2 },
	}
	res2, err := coord2.DispatchSubagents(context.Background(), "retry route", []SubagentTask{
		{Name: "only", Role: "explorer", Task: "single", MaxRetries: 1},
	}, false)
	if err != nil || len(res2) != 1 || res2[0].Err != nil {
		t.Fatalf("max_retries auto route failed: res=%+v err=%v", res2, err)
	}
	if got := board2.Snapshot(); got.Kind != "dag" {
		t.Fatalf("max_retries board kind = %q, want dag", got.Kind)
	}

	// Real round usage drives MaxTotalTokens: node 1 spends 20, node 2 is cut off.
	budgetCfg := cfg
	budgetCfg.DataDir = t.TempDir()
	budgetCoord := &Coordinator{
		Cfg: budgetCfg, Provider: synth.NewDemoProvider(), Board: NewBoard(),
		TurnStreamer: func(synth.Provider) NativeTurnStreamer {
			return &m35Streamer{usage: synth.Usage{PromptTokens: 12, CompletionTokens: 8, TotalTokens: 20}, finalText: "budget-node"}
		},
	}
	budgetTasks := []SubagentTask{
		{Name: "n1", Role: "explorer", Task: "first"},
		{Name: "n2", Role: "architect", Task: "second", DependsOn: []string{"n1"}},
	}
	bRes, err := budgetCoord.RunDAG(context.Background(), "budget", budgetTasks, DAGOptions{MaxConcurrency: 1, MaxTotalTokens: 10})
	if err != nil {
		t.Fatalf("RunDAG budget: %v", err)
	}
	if bRes[0].Err != nil || bRes[0].TotalTokens != 20 {
		t.Fatalf("real usage not recorded on node 1: %+v", bRes[0])
	}
	if bRes[1].Err == nil || !strings.Contains(bRes[1].Err.Error(), "预算") {
		t.Fatalf("expected node 2 cut off by real token budget, got %+v", bRes[1])
	}
}

func TestM35TimeoutPromptAndSharedMergeLock(t *testing.T) {
	tmp := t.TempDir()
	cfg := config.Load(config.Overrides{
		Provider: "demo", Cwd: tmp, DataDir: tmp, Mode: config.ModePlan, Yes: true,
	})
	t.Setenv("FORGE_WORKER_TIMEOUT_SEC", "7")
	if got := (&Coordinator{}).workerTimeout(SubagentTask{}); got != 7*time.Second {
		t.Fatalf("env timeout = %v, want 7s", got)
	}
	if got := (&Coordinator{Cfg: cfg, WorkerTimeout: 2 * time.Second}).workerTimeout(SubagentTask{}); got != 2*time.Second {
		t.Fatalf("coordinator timeout = %v, want 2s", got)
	}
	if got := (&Coordinator{}).workerTimeout(SubagentTask{TimeoutSeconds: 3}); got != 3*time.Second {
		t.Fatalf("task timeout = %v, want 3s", got)
	}
	t.Setenv("FORGE_WORKER_TIMEOUT_SEC", "")
	if got := (&Coordinator{}).workerTimeout(SubagentTask{}); got != 3*time.Minute {
		t.Fatalf("default timeout = %v, want 3m", got)
	}

	blocker := &m35Streamer{blockOnCtx: true}
	coord := &Coordinator{
		Cfg:           cfg,
		Provider:      synth.NewDemoProvider(),
		Board:         NewBoard(),
		WorkerTimeout: 40 * time.Millisecond,
		TurnStreamer: func(synth.Provider) NativeTurnStreamer {
			return blocker
		},
	}
	start := time.Now()
	res, err := coord.DispatchSubagents(context.Background(), "timeout", []SubagentTask{{Name: "slow", Role: "explorer", Task: "block"}}, false)
	if err != nil || len(res) != 1 || res[0].Err == nil {
		t.Fatalf("expected timeout error result, got res=%+v err=%v", res, err)
	}
	if !errors.Is(res[0].Err, context.DeadlineExceeded) {
		t.Fatalf("expected DeadlineExceeded, got %v", res[0].Err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("worker timeout not enforced: %v", elapsed)
	}
	if w, ok := coord.Board.WorkerByNameOrID("slow"); !ok || w.Status != StatusCancelled {
		t.Fatalf("timed-out worker state = %+v ok=%v", w, ok)
	}

	// Shared merge lock is the same across separate Coordinator values unless overridden.
	a, b := &Coordinator{}, &Coordinator{}
	if a.mergeLock() != b.mergeLock() {
		t.Fatal("coordinators must share the package merge mutex by default")
	}
	custom := &sync.Mutex{}
	over := &Coordinator{MergeMu: custom}
	if over.mergeLock() != custom {
		t.Fatal("MergeMu override not honored")
	}
}

func TestM35WritableMissionRecordsRealUsageAndPromptIsolation(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	dataDir := filepath.Join(root, "data")
	initGitRepo(t, repo)
	writeFile(t, filepath.Join(repo, "main.go"), "package main\n\nfunc main() {}\n")
	commitAll(t, repo, "init")

	cfg := config.Load(config.Overrides{
		Provider: "demo", Cwd: repo, DataDir: dataDir, Mode: config.ModeBuild, Yes: true,
	})
	cfg.Model = "deepseek-chat"
	st := &m35Streamer{
		usage:     synth.Usage{PromptTokens: 30, CompletionTokens: 20, TotalTokens: 50},
		finalText: "wrote nothing",
	}
	coord := &Coordinator{
		Cfg:                cfg,
		Provider:           synth.NewDemoProvider(),
		Cost:               synth.NewCostTracker(config.SynthPricingMap(), nil),
		Board:              NewBoard(),
		AutoGate:           true,
		BaseSysPrompt:      "MAIN_PROMPT_SECRET",
		SubagentBasePrompt: "WORKER_BASE_PROMPT",
		Missions:           NewMissionStore(dataDir),
		TurnStreamer: func(synth.Provider) NativeTurnStreamer {
			return st
		},
	}
	res, err := coord.DispatchSubagents(context.Background(), "write test", []SubagentTask{{
		Name: "coder-1", Role: "coder", Task: "do nothing",
	}}, false)
	if err != nil || len(res) != 1 || res[0].Err != nil {
		t.Fatalf("DispatchSubagents: res=%+v err=%v", res, err)
	}
	r := res[0]
	if r.TotalTokens != 50 || r.PromptTokens != 30 || r.CompletionTokens != 20 || r.Turns != 1 || r.CostUSD <= 0 {
		t.Fatalf("result usage = %+v", r)
	}
	if r.MissionID == "" {
		t.Fatal("expected mission for writable worker")
	}
	rec, err := coord.Missions.Load(r.MissionID)
	if err != nil {
		t.Fatalf("load mission: %v", err)
	}
	if rec.TotalTokens != 50 || rec.PromptTokens != 30 || rec.CompletionTokens != 20 || rec.Turns != 1 || rec.CostUSD <= 0 {
		t.Fatalf("mission usage not recorded: %+v", rec)
	}
	if w, ok := coord.Board.WorkerByNameOrID("coder-1"); !ok || w.TotalTokens != 50 || w.Turns != 1 || w.CostUSD <= 0 {
		t.Fatalf("worker usage not recorded: %+v ok=%v", w, ok)
	}
	for _, sys := range st.systemSeen {
		if !strings.Contains(sys, "WORKER_BASE_PROMPT") || strings.Contains(sys, "MAIN_PROMPT_SECRET") {
			t.Fatalf("writable worker prompt isolation failed:\n%s", sys)
		}
	}
}
