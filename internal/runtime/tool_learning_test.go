package runtime

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

// sequenceToolProvider replays one scripted tool-call round per CallTools
// invocation and answers with plain text once the script is exhausted. It keeps
// the provider deterministic while exercising Synth's real ReAct loop.
type sequenceToolProvider struct {
	mu       sync.Mutex
	rounds   [][]synth.FunctionCall
	step     int
	requests []*synth.ToolCallRequest
}

func (p *sequenceToolProvider) Complete(context.Context, *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	return &synth.CompletionResponse{Content: "done"}, nil
}

func (p *sequenceToolProvider) Stream(context.Context, *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	ch := make(chan synth.Chunk, 1)
	ch <- synth.Chunk{Content: "working", Done: true}
	close(ch)
	return ch, nil
}

func (p *sequenceToolProvider) CallTools(_ context.Context, req *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.requests = append(p.requests, req)
	if p.step >= len(p.rounds) {
		return &synth.ToolCallResponse{Content: "done"}, nil
	}
	round := p.rounds[p.step]
	p.step++
	return &synth.ToolCallResponse{ToolCalls: round}, nil
}

func (p *sequenceToolProvider) Info() synth.ModelInfo {
	return synth.ModelInfo{Name: "sequence-tool", Provider: "mock"}
}

func (p *sequenceToolProvider) messages() []synth.ChatMessage {
	p.mu.Lock()
	defer p.mu.Unlock()
	var out []synth.ChatMessage
	for _, req := range p.requests {
		out = append(out, req.Messages...)
	}
	return out
}

func newToolLearningEngine(t *testing.T) *Engine {
	t.Helper()
	root := t.TempDir()
	cwd := filepath.Join(root, "work")
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatalf("mkdir cwd: %v", err)
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		t.Fatalf("mkdir data: %v", err)
	}
	t.Setenv("FORGE_AUTO_MEMORY", "0")
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: cwd, DataDir: dataDir, Yes: true})
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	t.Cleanup(eng.Close)
	return eng
}

func useToolScript(t *testing.T, eng *Engine, rounds ...[]synth.FunctionCall) *sequenceToolProvider {
	t.Helper()
	p := &sequenceToolProvider{rounds: rounds}
	eng.Provider = p
	if err := eng.RebuildAgent(); err != nil {
		t.Fatalf("RebuildAgent: %v", err)
	}
	return p
}

func writeCall(id, path, content string) []synth.FunctionCall {
	return []synth.FunctionCall{{
		ID:        id,
		Name:      "write_file",
		Arguments: `{"path":"` + path + `","content":"` + content + `"}`,
	}}
}

func assertFile(t *testing.T, eng *Engine, name, want string) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(eng.Cfg.Cwd, name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	if got := string(raw); got != want {
		t.Fatalf("%s = %q, want %q", name, got, want)
	}
}

// TestToolLearningKeepsArgsWithinTurn reproduces M34: two calls to the same
// tool with different arguments inside one RunTurn. The second call must reach
// the executor with its own arguments instead of the first call's history.
func TestToolLearningKeepsArgsWithinTurn(t *testing.T) {
	eng := newToolLearningEngine(t)
	useToolScript(t, eng,
		writeCall("tc-1", "a.txt", "alpha"),
		writeCall("tc-2", "b.txt", "beta"),
	)

	out, err := eng.RunTurn(context.Background(), "write two files", nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if out.ToolCalls != 2 {
		t.Fatalf("tool calls = %d, want 2", out.ToolCalls)
	}
	assertFile(t, eng, "a.txt", "alpha")
	assertFile(t, eng, "b.txt", "beta")
}

// TestToolLearningKeepsArgsAcrossTurns is the cross-RunTurn variant: the
// success recorded in the first turn must not overwrite the second turn's args.
func TestToolLearningKeepsArgsAcrossTurns(t *testing.T) {
	eng := newToolLearningEngine(t)
	useToolScript(t, eng,
		writeCall("tc-1", "a.txt", "alpha"),
		nil, // end turn 1
		writeCall("tc-2", "b.txt", "beta"),
	)

	if _, err := eng.RunTurn(context.Background(), "write a", nil, nil, nil, nil); err != nil {
		t.Fatalf("first RunTurn: %v", err)
	}
	if _, err := eng.RunTurn(context.Background(), "write b", nil, nil, nil, nil); err != nil {
		t.Fatalf("second RunTurn: %v", err)
	}
	assertFile(t, eng, "a.txt", "alpha")
	assertFile(t, eng, "b.txt", "beta")
}

// TestAgentMemoryStillReadsSessionHistory guards the other half of the
// WithMemory contract: hiding ToolLearning records must not remove the
// List-based readback that carries earlier turns into a new RunTurn.
func TestAgentMemoryStillReadsSessionHistory(t *testing.T) {
	eng := newToolLearningEngine(t)
	sid := eng.MemorySessionID()
	if err := eng.Memory.Add(context.Background(), &synth.Episode{
		ID:        "seed-1",
		SessionID: sid,
		Role:      "user",
		Content:   "PRIOR_TURN_MARKER",
	}); err != nil {
		t.Fatalf("seed memory: %v", err)
	}
	p := useToolScript(t, eng)

	if _, err := eng.RunTurn(context.Background(), "continue from history", nil, nil, nil, nil); err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	found := false
	for _, m := range p.messages() {
		if strings.Contains(m.Content, "PRIOR_TURN_MARKER") {
			found = true
			break
		}
	}
	if !found {
		t.Fatal("session history was not injected: the memory store passed to WithMemory lost its List readback")
	}
}

// TestDuplicateReadUsesCurrentArgs verifies the duplicate-read accounting rule
// the bug broke: reading two different files in one turn is not a duplicate
// read, even though both calls share the same tool name.
func TestDuplicateReadUsesCurrentArgs(t *testing.T) {
	eng := newToolLearningEngine(t)
	for name, content := range map[string]string{"a.txt": "alpha", "b.txt": "beta"} {
		if err := os.WriteFile(filepath.Join(eng.Cfg.Cwd, name), []byte(content), 0o644); err != nil {
			t.Fatalf("seed %s: %v", name, err)
		}
	}
	useToolScript(t, eng,
		[]synth.FunctionCall{{ID: "tc-1", Name: "read_file", Arguments: `{"path":"a.txt"}`}},
		[]synth.FunctionCall{{ID: "tc-2", Name: "read_file", Arguments: `{"path":"b.txt"}`}},
	)

	var results []string
	out, err := eng.RunTurn(context.Background(), "read two files", nil, nil, nil, func(kind, detail string) {
		if kind == "result" {
			results = append(results, detail)
		}
	})
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if out.Trajectory.DuplicateReads != 0 {
		t.Fatalf("duplicate reads = %d, want 0 (distinct files must not be counted as repeats)", out.Trajectory.DuplicateReads)
	}
	if len(results) != 2 {
		t.Fatalf("tool results = %d, want 2: %v", len(results), results)
	}
	if !strings.Contains(results[0], "alpha") || !strings.Contains(results[1], "beta") {
		t.Fatalf("reads returned wrong contents: %v", results)
	}
}
