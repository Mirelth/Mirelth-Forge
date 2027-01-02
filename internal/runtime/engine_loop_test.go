package runtime

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func TestACPToolCallTrackerCorrelatesParallelCalls(t *testing.T) {
	var tr acpToolCallTracker
	diff1 := []map[string]any{{"type": "diff", "path": "a.go"}}
	diff2 := []map[string]any{{"type": "diff", "path": "b.go"}}
	id1 := tr.start("c1", func() []map[string]any { return diff1 })
	id2 := tr.start("", func() []map[string]any { return diff2 })
	if id1 != "c1" || id2 != "tc-1" {
		t.Fatalf("resolved ids = %q, %q", id1, id2)
	}
	if tr.activeID != id2 {
		t.Fatalf("activeID = %q, want last call %q", tr.activeID, id2)
	}

	gotID, gotDiff := tr.finish("c1")
	if gotID != "c1" || !reflect.DeepEqual(gotDiff, diff1) {
		t.Fatalf("finish(c1) = %q %+v, want c1 diff1", gotID, gotDiff)
	}
	if tr.activeID != id2 {
		t.Fatalf("finishing c1 must keep later pre-emitted call active: %q", tr.activeID)
	}

	// Empty-id results fall back to the earliest pending call.
	gotID, gotDiff = tr.finish("")
	if gotID != id2 || !reflect.DeepEqual(gotDiff, diff2) {
		t.Fatalf("finish(empty) = %q %+v, want %q diff2", gotID, gotDiff, id2)
	}
	if tr.activeID != "" || len(tr.diffs) != 0 || len(tr.order) != 0 {
		t.Fatalf("tracker not drained: active=%q diffs=%v order=%v", tr.activeID, tr.diffs, tr.order)
	}
}

func TestACPToolCallTrackerEmptyIDFIFOAndReset(t *testing.T) {
	tr := &acpToolCallTracker{}
	id1 := tr.start("", func() []map[string]any { return nil })
	id2 := tr.start("", func() []map[string]any { return []map[string]any{{"path": "b"}} })
	if id1 != "tc-1" || id2 != "tc-2" {
		t.Fatalf("generated ids = %q, %q", id1, id2)
	}
	got1, diff1 := tr.finish("")
	if got1 != id1 || len(diff1) != 0 {
		t.Fatalf("first finish = %q %v", got1, diff1)
	}
	got2, diff2 := tr.finish("")
	if got2 != id2 || len(diff2) != 1 {
		t.Fatalf("second finish = %q %v", got2, diff2)
	}
	tr.start("x", func() []map[string]any { return []map[string]any{{"a": 1}} })
	tr.reset()
	if tr.activeID != "" || len(tr.diffs) != 0 || len(tr.order) != 0 {
		t.Fatalf("reset must clear tracker: %+v", tr)
	}
}

type parallelEventProbeTool struct{ name string }

func (p parallelEventProbeTool) Name() string        { return p.name }
func (p parallelEventProbeTool) Description() string { return "parallel event probe" }
func (p parallelEventProbeTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"id":{"type":"string"}}}`)
}
func (p parallelEventProbeTool) Execute(_ context.Context, raw json.RawMessage) (*synth.ToolResult, error) {
	return synth.NewToolResult("probe:" + string(raw)), nil
}

func TestNativeLoopParallelToolEventIDs(t *testing.T) {
	root := t.TempDir()
	cfg := config.Load(config.Overrides{
		Provider: "openai", APIKey: "sk-test", Model: "gpt-4o", BaseURL: "http://127.0.0.1:1/v1",
		Cwd: root, DataDir: root, Yes: true,
	})
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	reg := synth.NewToolRegistry()
	if err := reg.Register(parallelEventProbeTool{name: "parallel_probe"}); err != nil {
		t.Fatal(err)
	}
	origAllowed := nativeParallelAllowed
	nativeParallelAllowed = func(tool synth.Tool, raw json.RawMessage) bool {
		if tool != nil && tool.Name() == "parallel_probe" {
			return true
		}
		return origAllowed(tool, raw)
	}
	t.Cleanup(func() { nativeParallelAllowed = origAllowed })

	var mu sync.Mutex
	var events []ToolEvent
	eng.SetOnToolEvent(func(ev ToolEvent) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	})

	results := eng.executeNativeToolRound(context.Background(), reg, []synth.FunctionCall{
		{ID: "p1", Name: "parallel_probe", Arguments: `{"id":"1"}`},
		{ID: "p2", Name: "parallel_probe", Arguments: `{"id":"2"}`},
		{ID: "p3", Name: "parallel_probe", Arguments: `{"id":"3"}`},
	}, nil)
	if len(results) != 3 {
		t.Fatalf("results = %d, want 3", len(results))
	}

	mu.Lock()
	got := append([]ToolEvent(nil), events...)
	mu.Unlock()
	if len(got) != 9 {
		t.Fatalf("events = %d, want 9 (3 calls + 3 progress + 3 results): %+v", len(got), got)
	}
	for i, wantID := range []string{"p1", "p2", "p3"} {
		ev := got[i]
		if ev.Phase != "call" || ev.ToolCallID != wantID || ev.Name != "parallel_probe" {
			t.Fatalf("event %d = %+v, want call %s", i, ev, wantID)
		}
	}
	progressIDs := map[string]bool{}
	for i := 3; i < 6; i++ {
		ev := got[i]
		if ev.Phase != "progress" {
			t.Fatalf("event %d phase = %q, want progress", i, ev.Phase)
		}
		if ev.ToolCallID == "" {
			t.Fatalf("progress event missing ToolCallID: %+v", ev)
		}
		progressIDs[ev.ToolCallID] = true
	}
	for _, wantID := range []string{"p1", "p2", "p3"} {
		if !progressIDs[wantID] {
			t.Fatalf("missing progress for %s: %+v", wantID, got)
		}
	}
	for i, wantID := range []string{"p1", "p2", "p3"} {
		ev := got[6+i]
		if ev.Phase != "result" || ev.ToolCallID != wantID || !strings.Contains(ev.RawOutput, fmt.Sprintf(`"id":"%d"`, i+1)) {
			t.Fatalf("event %d = %+v, want ordered result %s", 6+i, ev, wantID)
		}
	}
}

type acpParallelTurnProvider struct {
	mu   sync.Mutex
	turn int
}

func (p *acpParallelTurnProvider) Complete(context.Context, *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	return nil, fmt.Errorf("legacy Complete must not be called")
}

func (p *acpParallelTurnProvider) Stream(context.Context, *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	return nil, fmt.Errorf("legacy Stream must not be called")
}

func (p *acpParallelTurnProvider) CallTools(context.Context, *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	return nil, fmt.Errorf("legacy CallTools must not be called")
}

func (p *acpParallelTurnProvider) StreamTurn(context.Context, *config.TurnStreamRequest) (<-chan config.TurnStreamEvent, error) {
	p.mu.Lock()
	turn := p.turn
	p.turn++
	p.mu.Unlock()

	ch := make(chan config.TurnStreamEvent, 4)
	if turn == 0 {
		ch <- config.TurnStreamEvent{
			ToolCalls: []synth.FunctionCall{
				{ID: "r1", Name: "read_file", Arguments: `{"path":"a.txt"}`},
				{ID: "r2", Name: "read_file", Arguments: `{"path":"b.txt"}`},
			},
			Done: true,
		}
	} else {
		ch <- config.TurnStreamEvent{TextDelta: "read both", Done: true}
	}
	close(ch)
	return ch, nil
}

func (p *acpParallelTurnProvider) Info() synth.ModelInfo {
	return synth.ModelInfo{Name: "acp-parallel", Provider: "openai"}
}

func TestACPServeParallelPreEmittedToolEvents(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	tmp := t.TempDir()
	if err := os.WriteFile(filepath.Join(tmp, "a.txt"), []byte("alpha"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "b.txt"), []byte("beta"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := config.Load(config.Overrides{
		Provider: "openai", BaseURL: "http://127.0.0.1:1/v1", APIKey: "sk-test", Model: "gpt-4o",
		Cwd: tmp, DataDir: tmp, Mode: config.ModeBuild, Approval: config.ApprovalWrites, Yes: true,
	})
	eng, err := NewEngine(ctx, cfg, EngineOptions{
		Confirm: func(_ tools.ApprovalPrompt) tools.ApprovalChoice { return tools.ChoiceNo },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	eng.Provider = &acpParallelTurnProvider{}
	if err := eng.RebuildAgent(); err != nil {
		t.Fatal(err)
	}

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	errCh := make(chan error, 1)
	go func() {
		errCh <- ServeACPStream(ctx, eng, inR, outW)
		_ = outW.Close()
	}()
	defer func() {
		_ = inW.Close()
		if serr := <-errCh; serr != nil {
			t.Fatalf("ServeACPStream error: %v", serr)
		}
	}()

	frames := make(chan map[string]any, 256)
	go func() {
		sc := bufio.NewScanner(outR)
		sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
		for sc.Scan() {
			var m map[string]any
			if json.Unmarshal(sc.Bytes(), &m) == nil {
				frames <- m
			}
		}
		close(frames)
	}()

	write := func(v any) {
		b, _ := json.Marshal(v)
		if _, werr := inW.Write(append(b, '\n')); werr != nil {
			t.Fatalf("write ACP frame: %v", werr)
		}
	}
	var updates []map[string]any
	next := func() map[string]any {
		select {
		case m, ok := <-frames:
			if !ok {
				t.Fatal("unexpected EOF reading ACP frames")
			}
			return m
		case <-time.After(10 * time.Second):
			t.Fatal("timeout waiting for ACP frame")
			return nil
		}
	}
	waitResponse := func(id float64) map[string]any {
		for {
			m := next()
			if m["method"] == "session/update" {
				updates = append(updates, m)
				continue
			}
			if rid, _ := m["id"].(float64); rid == id {
				return m
			}
			t.Fatalf("unexpected frame while waiting for response id %v: %+v", id, m)
		}
	}

	write(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{}})
	_ = waitResponse(1)
	write(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "session/new", "params": map[string]any{"cwd": tmp}})
	newRes := waitResponse(2)
	sid, _ := newRes["result"].(map[string]any)["sessionId"].(string)
	write(map[string]any{
		"jsonrpc": "2.0", "id": 3, "method": "session/prompt",
		"params": map[string]any{
			"sessionId": sid,
			"prompt":    []map[string]any{{"type": "text", "text": "read both files"}},
		},
	})
	res := waitResponse(3)
	if r, _ := res["result"].(map[string]any); r == nil || r["stopReason"] != "end_turn" {
		t.Fatalf("expected stopReason=end_turn, got %+v", res)
	}

	calls := map[string]map[string]any{}
	results := map[string]map[string]any{}
	for _, u := range updates {
		upd, _ := u["params"].(map[string]any)["update"].(map[string]any)
		if upd == nil {
			continue
		}
		switch upd["sessionUpdate"] {
		case "tool_call":
			id, _ := upd["toolCallId"].(string)
			if id == "" {
				t.Fatalf("tool_call missing toolCallId: %+v", upd)
			}
			calls[id] = upd
		case "tool_call_update":
			id, _ := upd["toolCallId"].(string)
			if id == "" {
				t.Fatalf("tool_call_update missing toolCallId (progress must not emit malformed updates): %+v", upd)
			}
			if upd["status"] == "completed" {
				results[id] = upd
			}
		}
	}
	if len(calls) != 2 || calls["r1"] == nil || calls["r2"] == nil {
		t.Fatalf("calls = %+v, want r1 and r2", calls)
	}
	if calls["r1"]["title"] != "a.txt" || calls["r2"]["title"] != "b.txt" {
		t.Fatalf("titles = %v / %v, want a.txt / b.txt", calls["r1"]["title"], calls["r2"]["title"])
	}
	if len(results) != 2 {
		t.Fatalf("completed results = %+v, want 2", results)
	}
	if out, _ := results["r1"]["rawOutput"].(string); !strings.Contains(out, "alpha") {
		t.Fatalf("r1 rawOutput = %q, want alpha", out)
	}
	if out, _ := results["r2"]["rawOutput"].(string); !strings.Contains(out, "beta") {
		t.Fatalf("r2 rawOutput = %q, want beta", out)
	}
}
