package runtime

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeReplayFile(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestReplayDiffEventsJSONLFirstForkAndCost(t *testing.T) {
	dir := t.TempDir()
	runA := writeReplayFile(t, dir, "a/events.jsonl", strings.Join([]string{
		`{"seq":1,"type":"init","data":{"id":"sess-a"}}`,
		`{"seq":2,"type":"node","data":{"id":"n1","role":"assistant","content":"go","toolCalls":[{"id":"c1","name":"read_file","arguments":{"path":"a.go"}},{"id":"c2","name":"grep","arguments":{"pattern":"x"}}]}}`,
		`{"seq":3,"type":"usage","data":{"input":100,"output":20,"costUsd":0.12}}`,
	}, "\n")+"\n")
	runB := writeReplayFile(t, dir, "b/events.jsonl", strings.Join([]string{
		`{"seq":1,"type":"init","data":{"id":"sess-b"}}`,
		`{"seq":2,"type":"node","data":{"id":"n1","role":"assistant","content":"go","toolCalls":[{"id":"c1","name":"read_file","arguments":{"path":"a.go"}},{"id":"c2","name":"grep","arguments":{"pattern":"y"}},{"id":"c3","name":"read_file","arguments":{"path":"b.go"}}]}}`,
		`{"seq":3,"type":"usage","data":{"input":150,"output":30,"costUsd":0.30}}`,
	}, "\n")+"\n")
	diff, err := ReplayDiffRuns(runA, runB)
	if err != nil {
		t.Fatal(err)
	}
	if diff.FirstFork == nil || diff.FirstFork.Step != 2 || diff.FirstFork.Kind != "arguments_changed" {
		t.Fatalf("first fork = %+v, want step 2 arguments_changed", diff.FirstFork)
	}
	if diff.SharedPrefix != 1 {
		t.Fatalf("shared prefix = %d, want 1", diff.SharedPrefix)
	}
	if diff.CostDeltaUSD < 0.179 || diff.CostDeltaUSD > 0.181 {
		t.Fatalf("cost delta = %v, want ~0.18", diff.CostDeltaUSD)
	}
	if diff.InputDelta != 50 || diff.OutputDelta != 10 {
		t.Fatalf("token deltas = %d/%d", diff.InputDelta, diff.OutputDelta)
	}
	text := diff.RenderText()
	for _, want := range []string{"first fork: step 2", "arguments changed for grep", "cost delta: +0.1800 USD", "shared prefix"} {
		if want == "shared prefix" {
			if !strings.Contains(text, "A: grep") {
				t.Fatalf("render missing call diff:\n%s", text)
			}
			continue
		}
		if !strings.Contains(text, want) {
			t.Fatalf("render missing %q:\n%s", want, text)
		}
	}
}

func TestReplayDiffATIFAndIdenticalRuns(t *testing.T) {
	dir := t.TempDir()
	atA := map[string]any{
		"schema_version": "ATIF-v1.5",
		"session_id":     "a",
		"steps": []any{
			map[string]any{"step_id": 1, "source": "agent", "tool_calls": []any{
				map[string]any{"tool_call_id": "1", "function_name": "read_file", "arguments": map[string]any{"path": "a.go"}},
			}},
		},
		"final_metrics": map[string]any{"total_cost_usd": 0.10, "total_prompt_tokens": 10, "total_completion_tokens": 5},
	}
	raw, _ := json.Marshal(atA)
	pA := writeReplayFile(t, dir, "a.json", string(raw))
	pB := writeReplayFile(t, dir, "b.json", string(raw))
	diff, err := ReplayDiffRuns(pA, pB)
	if err != nil {
		t.Fatal(err)
	}
	if diff.FirstFork != nil {
		t.Fatalf("identical runs forked: %+v", diff.FirstFork)
	}
	if diff.CostDeltaUSD != 0 || diff.SharedPrefix != 1 || diff.RunA.Format != "atif" {
		t.Fatalf("unexpected diff: %+v", diff)
	}
	if !strings.Contains(diff.RenderText(), "first fork: none") {
		t.Fatalf("render = %s", diff.RenderText())
	}
}

func TestReplayDiffDirResolutionAndExtraCall(t *testing.T) {
	dir := t.TempDir()
	runA := filepath.Join(dir, "runA")
	runB := filepath.Join(dir, "runB")
	_ = os.MkdirAll(runA, 0o755)
	_ = os.MkdirAll(runB, 0o755)
	_ = os.WriteFile(filepath.Join(runA, "events.jsonl"), []byte(`{"seq":1,"type":"node","data":{"id":"1","role":"assistant","toolCalls":[]}}`+"\n"), 0o600)
	_ = os.WriteFile(filepath.Join(runB, "events.jsonl"), []byte(`{"seq":1,"type":"node","data":{"id":"1","role":"assistant","toolCalls":[{"id":"x","name":"bash","arguments":"{\"cmd\":\"ls\"}"}]}}`+"\n"), 0o600)
	diff, err := ReplayDiffRuns(runA, runB)
	if err != nil {
		t.Fatal(err)
	}
	if diff.FirstFork == nil || diff.FirstFork.Kind != "extra" || diff.FirstFork.Step != 1 {
		t.Fatalf("first fork = %+v, want extra at step 1", diff.FirstFork)
	}
}
