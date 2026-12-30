package runtime

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// ReplayToolCall is one normalized tool invocation extracted from a persisted
// run (session events.jsonl, snapshot.json or an ATIF trajectory).
type ReplayToolCall struct {
	Step      int    `json:"step"`
	ID        string `json:"id,omitempty"`
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// ReplayRun is the read-only projection of one persisted run: its ordered tool
// calls and billing totals. Loading a run never executes tools or issues model
// requests.
type ReplayRun struct {
	Path      string           `json:"path"`
	SessionID string           `json:"sessionId,omitempty"`
	Format    string           `json:"format"`
	ToolCalls []ReplayToolCall `json:"toolCalls"`
	CostUSD   float64          `json:"costUsd"`
	CostKnown bool             `json:"costKnown"`
	InputTok  int              `json:"inputTokens"`
	OutputTok int              `json:"outputTokens"`
	StepCount int              `json:"stepCount"`
}

// ReplayDivergence describes the first tool-call fork between two runs.
type ReplayDivergence struct {
	Step   int             `json:"step"`
	Kind   string          `json:"kind"` // missing | extra | name_changed | arguments_changed | none
	Detail string          `json:"detail"`
	A      *ReplayToolCall `json:"a,omitempty"`
	B      *ReplayToolCall `json:"b,omitempty"`
}

// ReplayDiff is the offline comparison of two persisted runs.
type ReplayDiff struct {
	RunA         ReplayRun         `json:"runA"`
	RunB         ReplayRun         `json:"runB"`
	FirstFork    *ReplayDivergence `json:"firstFork,omitempty"`
	CostDeltaUSD float64           `json:"costDeltaUsd"`
	InputDelta   int               `json:"inputTokenDelta"`
	OutputDelta  int               `json:"outputTokenDelta"`
	SharedPrefix int               `json:"sharedPrefixCalls"`
}

// LoadReplayRun loads one run from a file or a run directory. Recognized
// formats are session events.jsonl, session snapshot.json and ATIF JSON.
func LoadReplayRun(path string) (*ReplayRun, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	candidates := []string{path}
	if info.IsDir() {
		candidates = []string{
			filepath.Join(path, "events.jsonl"),
			filepath.Join(path, "trajectory.json"),
			filepath.Join(path, "snapshot.json"),
			filepath.Join(path, "session.json"),
		}
	}
	var chosen string
	for _, c := range candidates {
		if st, serr := os.Stat(c); serr == nil && !st.IsDir() {
			chosen = c
			break
		}
	}
	if chosen == "" {
		return nil, fmt.Errorf("no events.jsonl, trajectory.json or snapshot.json found under %s", path)
	}
	raw, err := os.ReadFile(chosen)
	if err != nil {
		return nil, err
	}
	run, err := parseReplayRun(raw, chosen)
	if err != nil {
		return nil, err
	}
	run.Path = path
	return run, nil
}

func parseReplayRun(raw []byte, path string) (*ReplayRun, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" {
		return nil, fmt.Errorf("empty run file: %s", path)
	}
	if trimmed[0] == '{' {
		// A single JSON object may be ATIF, a snapshot/tree, or a one-line
		// events.jsonl file. Classify by its keys.
		var obj map[string]json.RawMessage
		if err := json.Unmarshal([]byte(trimmed), &obj); err == nil {
			if _, ok := obj["steps"]; ok {
				if _, hasSchema := obj["schema_version"]; hasSchema {
					return parseATIFRun([]byte(trimmed), path)
				}
			}
			if _, ok := obj["nodes"]; ok {
				return parseSnapshotRun([]byte(trimmed), path)
			}
			if strings.HasSuffix(path, ".jsonl") || (obj["seq"] != nil && obj["type"] != nil) {
				return parseEventsRun([]byte(trimmed), path)
			}
			// Fallback: if it has session metadata but no nodes/steps, still
			// parse events if it has seq/type; otherwise unsupported.
			if _, ok := obj["events"]; ok {
				return parseEventsRun([]byte(trimmed), path)
			}
			return nil, fmt.Errorf("unsupported run JSON format: %s", path)
		}
	}
	return parseEventsRun(raw, path)
}

func replayJSONNumber(m map[string]any, keys ...string) (float64, bool) {
	for _, k := range keys {
		v, ok := m[k]
		if !ok || v == nil {
			continue
		}
		switch n := v.(type) {
		case float64:
			return n, true
		case int:
			return float64(n), true
		case json.Number:
			if f, err := n.Float64(); err == nil {
				return f, true
			}
		case string:
			if f, err := strconv.ParseFloat(strings.TrimSpace(n), 64); err == nil {
				return f, true
			}
		}
	}
	return 0, false
}

func replayNormalizeArgumentString(v any) string {
	switch val := v.(type) {
	case nil:
		return "{}"
	case string:
		s := strings.TrimSpace(val)
		if s == "" {
			return "{}"
		}
		var parsed any
		if json.Unmarshal([]byte(s), &parsed) == nil {
			if canon, err := json.Marshal(parsed); err == nil {
				return string(canon)
			}
		}
		return s
	default:
		if canon, err := json.Marshal(val); err == nil {
			return string(canon)
		}
		return fmt.Sprintf("%v", val)
	}
}

func replayExtractCalls(value any) []ReplayToolCall {
	list, ok := value.([]any)
	if !ok {
		return nil
	}
	var out []ReplayToolCall
	for _, item := range list {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		name := ""
		if s, _ := m["name"].(string); s != "" {
			name = s
		}
		if s, _ := m["function_name"].(string); s != "" {
			name = s
		}
		if fn, ok := m["function"].(map[string]any); ok {
			if s, _ := fn["name"].(string); s != "" {
				name = s
			}
			if args, exists := fn["arguments"]; exists {
				if _, has := m["arguments"]; !has {
					m["arguments"] = args
				}
			}
		}
		if name == "" {
			continue
		}
		id := ""
		for _, k := range []string{"id", "tool_call_id", "toolCallId", "callId", "call_id"} {
			if s, _ := m[k].(string); s != "" {
				id = s
				break
			}
		}
		args := replayNormalizeArgumentString(m["arguments"])
		out = append(out, ReplayToolCall{ID: id, Name: name, Arguments: args})
	}
	return out
}

func appendReplayCall(run *ReplayRun, call ReplayToolCall) {
	call.Step = len(run.ToolCalls) + 1
	run.ToolCalls = append(run.ToolCalls, call)
}

func parseEventsRun(raw []byte, path string) (*ReplayRun, error) {
	run := &ReplayRun{Format: "events.jsonl"}
	sc := bufio.NewScanner(strings.NewReader(string(raw)))
	sc.Buffer(make([]byte, 64*1024), 8*1024*1024)
	parsedAny := false
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var ev map[string]any
		if err := json.Unmarshal([]byte(line), &ev); err != nil {
			continue
		}
		parsedAny = true
		evType, _ := ev["type"].(string)
		data, _ := ev["data"].(map[string]any)
		if data == nil {
			data = ev
		}
		switch evType {
		case "init":
			if id, _ := data["id"].(string); id != "" {
				run.SessionID = id
			}
			run.StepCount++
		case "usage":
			if c, ok := replayJSONNumber(data, "costUsd", "cost_usd", "cost"); ok {
				run.CostUSD += c
				run.CostKnown = true
			}
			if v, ok := replayJSONNumber(data, "input", "inputTokens", "input_tokens"); ok {
				run.InputTok += int(v)
			}
			if v, ok := replayJSONNumber(data, "output", "outputTokens", "output_tokens"); ok {
				run.OutputTok += int(v)
			}
		case "node":
			run.StepCount++
			rawCalls := data["toolCalls"]
			if rawCalls == nil {
				rawCalls = data["tool_calls"]
			}
			for _, c := range replayExtractCalls(rawCalls) {
				appendReplayCall(run, c)
			}
			if c, ok := replayJSONNumber(data, "costUsd", "cost_usd"); ok {
				run.CostUSD += c
				run.CostKnown = true
			}
		default:
			if strings.HasPrefix(evType, "tool") {
				// Forward-compatible with dedicated tool_call events.
				if c := replayExtractCalls([]any{data}); len(c) > 0 {
					appendReplayCall(run, c[0])
				}
			}
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if !parsedAny {
		return nil, fmt.Errorf("no valid events in %s", path)
	}
	return run, nil
}

func parseSnapshotRun(raw []byte, path string) (*ReplayRun, error) {
	var snap struct {
		ID          string         `json:"id"`
		UsageInput  int            `json:"usageInput"`
		UsageOutput int            `json:"usageOutput"`
		CostUSD     float64        `json:"costUsd"`
		Order       []string       `json:"order"`
		Nodes       map[string]any `json:"nodes"`
		Tree        *struct {
			ID          string         `json:"id"`
			UsageInput  int            `json:"usageInput"`
			UsageOutput int            `json:"usageOutput"`
			CostUSD     float64        `json:"costUsd"`
			Order       []string       `json:"order"`
			Nodes       map[string]any `json:"nodes"`
		} `json:"tree"`
	}
	if err := json.Unmarshal(raw, &snap); err != nil {
		return nil, err
	}
	run := &ReplayRun{Format: "snapshot.json", SessionID: snap.ID, CostUSD: snap.CostUSD, CostKnown: true, InputTok: snap.UsageInput, OutputTok: snap.UsageOutput}
	order, nodes := snap.Order, snap.Nodes
	if snap.Tree != nil {
		order, nodes = snap.Tree.Order, snap.Tree.Nodes
		if run.SessionID == "" {
			run.SessionID = snap.Tree.ID
		}
	}
	if len(order) == 0 {
		keys := make([]string, 0, len(nodes))
		for k := range nodes {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		order = keys
	}
	for _, id := range order {
		n, _ := nodes[id].(map[string]any)
		if n == nil {
			continue
		}
		run.StepCount++
		rawCalls := n["toolCalls"]
		if rawCalls == nil {
			rawCalls = n["tool_calls"]
		}
		for _, c := range replayExtractCalls(rawCalls) {
			appendReplayCall(run, c)
		}
	}
	return run, nil
}

func parseATIFRun(raw []byte, path string) (*ReplayRun, error) {
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	run := &ReplayRun{Format: "atif"}
	if id, _ := doc["session_id"].(string); id != "" {
		run.SessionID = id
	}
	steps, _ := doc["steps"].([]any)
	for _, s := range steps {
		step, ok := s.(map[string]any)
		if !ok {
			continue
		}
		run.StepCount++
		for _, c := range replayExtractCalls(step["tool_calls"]) {
			appendReplayCall(run, c)
		}
		if metrics, ok := step["metrics"].(map[string]any); ok {
			if c, ok := replayJSONNumber(metrics, "cost_usd"); ok {
				run.CostUSD += c
				run.CostKnown = true
			}
			if v, ok := replayJSONNumber(metrics, "prompt_tokens"); ok {
				run.InputTok += int(v)
			}
			if v, ok := replayJSONNumber(metrics, "completion_tokens"); ok {
				run.OutputTok += int(v)
			}
		}
	}
	if fm, ok := doc["final_metrics"].(map[string]any); ok {
		if c, ok := replayJSONNumber(fm, "total_cost_usd"); ok {
			// final_metrics is the authoritative total; avoid double counting
			// step metrics when both exist.
			run.CostUSD = c
			run.CostKnown = true
		}
		if v, ok := replayJSONNumber(fm, "total_prompt_tokens"); ok && run.InputTok == 0 {
			run.InputTok = int(v)
		}
		if v, ok := replayJSONNumber(fm, "total_completion_tokens"); ok && run.OutputTok == 0 {
			run.OutputTok = int(v)
		}
	}
	return run, nil
}

// ReplayDiffRuns loads two persisted runs and computes the deterministic
// divergence and billing delta without re-executing any tool or model call.
func ReplayDiffRuns(pathA, pathB string) (*ReplayDiff, error) {
	a, err := LoadReplayRun(pathA)
	if err != nil {
		return nil, fmt.Errorf("runA (%s): %w", pathA, err)
	}
	b, err := LoadReplayRun(pathB)
	if err != nil {
		return nil, fmt.Errorf("runB (%s): %w", pathB, err)
	}
	diff := &ReplayDiff{
		RunA:         *a,
		RunB:         *b,
		CostDeltaUSD: b.CostUSD - a.CostUSD,
		InputDelta:   b.InputTok - a.InputTok,
		OutputDelta:  b.OutputTok - a.OutputTok,
	}
	n := len(a.ToolCalls)
	if len(b.ToolCalls) < n {
		n = len(b.ToolCalls)
	}
	shared := 0
	for i := 0; i < n; i++ {
		ca, cb := a.ToolCalls[i], b.ToolCalls[i]
		if ca.Name != cb.Name {
			diff.FirstFork = &ReplayDivergence{
				Step: i + 1, Kind: "name_changed",
				Detail: fmt.Sprintf("tool name changed: %s -> %s", ca.Name, cb.Name),
				A:      &a.ToolCalls[i], B: &b.ToolCalls[i],
			}
			break
		}
		if ca.Arguments != cb.Arguments {
			diff.FirstFork = &ReplayDivergence{
				Step: i + 1, Kind: "arguments_changed",
				Detail: fmt.Sprintf("arguments changed for %s", ca.Name),
				A:      &a.ToolCalls[i], B: &b.ToolCalls[i],
			}
			break
		}
		shared++
	}
	if diff.FirstFork == nil && shared < len(a.ToolCalls) {
		i := shared
		diff.FirstFork = &ReplayDivergence{
			Step: i + 1, Kind: "missing",
			Detail: fmt.Sprintf("tool call %s present only in runA", a.ToolCalls[i].Name),
			A:      &a.ToolCalls[i],
		}
	} else if diff.FirstFork == nil && shared < len(b.ToolCalls) {
		i := shared
		diff.FirstFork = &ReplayDivergence{
			Step: i + 1, Kind: "extra",
			Detail: fmt.Sprintf("tool call %s present only in runB", b.ToolCalls[i].Name),
			B:      &b.ToolCalls[i],
		}
	}
	diff.SharedPrefix = shared
	return diff, nil
}

// RenderText renders the human-readable replay diff report.
func (d *ReplayDiff) RenderText() string {
	if d == nil {
		return ""
	}
	var sb strings.Builder
	fmt.Fprintf(&sb, "replay-diff: %s vs %s\n", d.RunA.Path, d.RunB.Path)
	fmt.Fprintf(&sb, "runA: session=%s format=%s calls=%d cost=%s\n",
		optionalReplayString(d.RunA.SessionID), d.RunA.Format, len(d.RunA.ToolCalls), formatReplayCost(d.RunA))
	fmt.Fprintf(&sb, "runB: session=%s format=%s calls=%d cost=%s\n",
		optionalReplayString(d.RunB.SessionID), d.RunB.Format, len(d.RunB.ToolCalls), formatReplayCost(d.RunB))
	if d.FirstFork == nil {
		fmt.Fprintf(&sb, "first fork: none (shared prefix %d tool calls)\n", d.SharedPrefix)
	} else {
		f := d.FirstFork
		fmt.Fprintf(&sb, "first fork: step %d [%s] %s\n", f.Step, f.Kind, f.Detail)
		if f.A != nil {
			fmt.Fprintf(&sb, "  A: %s %s\n", f.A.Name, f.A.Arguments)
		}
		if f.B != nil {
			fmt.Fprintf(&sb, "  B: %s %s\n", f.B.Name, f.B.Arguments)
		}
	}
	fmt.Fprintf(&sb, "cost delta: %+.4f USD (A=%s B=%s)\n", d.CostDeltaUSD, formatReplayCost(d.RunA), formatReplayCost(d.RunB))
	fmt.Fprintf(&sb, "token delta: input %+d output %+d\n", d.InputDelta, d.OutputDelta)
	return sb.String()
}

func optionalReplayString(s string) string {
	if strings.TrimSpace(s) == "" {
		return "-"
	}
	return s
}

func formatReplayCost(r ReplayRun) string {
	if !r.CostKnown {
		return "unknown"
	}
	return fmt.Sprintf("$%.4f", r.CostUSD)
}
