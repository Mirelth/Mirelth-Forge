package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

// TestPTCUsageSeparatesModelAndBridgeCalls locks the two-layer metric: one
// model-issued run_code program that fans out through tools.parallel must
// report 1 run_code call and N bridge calls, while a program that only does
// script work reports 0 bridge calls.
func TestPTCUsageSeparatesModelAndBridgeCalls(t *testing.T) {
	cfg := runCodeTestConfig(t, config.ApprovalWrites)
	for name, content := range map[string]string{"a.txt": "A", "b.txt": "B", "c.txt": "C"} {
		if err := os.WriteFile(filepath.Join(cfg.Cwd, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	guard := runCodeTestGuard(&cfg, func(ApprovalPrompt) ApprovalChoice { return ChoiceYes })
	exec := newPTCExecutor(&cfg, guard)

	res := runJSPTC(context.Background(), `
tools.parallel([
  {tool: "read_file", args: {path: "a.txt"}},
  {tool: "read_file", args: {path: "b.txt"}},
  {tool: "read_file", args: {path: "c.txt"}},
]).join("")
`, 10, exec)
	if res.IsError || !strings.Contains(res.Content, "| A") || !strings.Contains(res.Content, "| B") || !strings.Contains(res.Content, "| C") {
		t.Fatalf("parallel batch failed: %+v", res)
	}
	if !strings.Contains(res.Content, "run_code 第 1 次") ||
		!strings.Contains(res.Content, "内部桥接调用 3 次") ||
		!strings.Contains(res.Content, "parallel 1 批") {
		t.Fatalf("result header does not separate model and bridge calls: %s", res.Content)
	}
	snap := exec.UsageSnapshot()
	if snap.RunCodeCalls != 1 || snap.BridgedCalls != 3 || snap.FailedBridgedCalls != 0 || snap.ParallelBatches != 1 {
		t.Fatalf("unexpected usage after batch: %+v", snap)
	}

	res = runJSPTC(context.Background(), `try { tools.read_file({path: "missing.txt"}); } catch (e) { "caught" }`, 10, exec)
	if res.IsError || !strings.Contains(res.Content, "caught") {
		t.Fatalf("caught bridge error failed the program: %+v", res)
	}
	if !strings.Contains(res.Content, "run_code 第 2 次") || !strings.Contains(res.Content, "失败 1") {
		t.Fatalf("failed bridge call not reported: %s", res.Content)
	}
	snap = exec.UsageSnapshot()
	if snap.RunCodeCalls != 2 || snap.BridgedCalls != 4 || snap.FailedBridgedCalls != 1 || snap.ParallelBatches != 1 {
		t.Fatalf("unexpected usage after failure: %+v", snap)
	}

	// Pure computation is still one model run_code call with zero bridge calls.
	res = runJSPTC(context.Background(), `1 + 1`, 10, exec)
	if res.IsError || !strings.Contains(res.Content, "内部桥接调用 0 次") {
		t.Fatalf("pure program must report zero bridge calls: %+v", res)
	}
	if snap = exec.UsageSnapshot(); snap.RunCodeCalls != 3 || snap.BridgedCalls != 4 {
		t.Fatalf("pure program inflated bridge calls: %+v", snap)
	}
}

// ptcSampleMetrics is the per-task accounting an offline A/B run reports.
// RoundTrips counts model-visible tool calls (native calls or run_code
// programs); RunCodeCalls and BridgedCalls are the two PTC layers.
type ptcSampleMetrics struct {
	RoundTrips         int
	RunCodeCalls       int
	BridgedCalls       int
	FailedBridgedCalls int
	ParallelBatches    int
	OutputBytes        int
	Errors             int
}

// TestOfflinePTCABComparisonN3 is the reproducible offline A/B harness. It
// samples three times (N=3) over the same multi-file task and compares:
//
//	native      : one read_file call per file (baseline),
//	single-step : one run_code program per read_file call (the observed
//	              "single-step wrapper" degradation pattern),
//	batch       : one run_code program that fans out with tools.parallel and
//	              returns only the aggregate,
//	syntax-trial: one malformed program followed by native fallback (the
//	              observed "syntax trial" degradation pattern).
//
// No API key or model is involved; the policies are scripted, results are
// deterministic, and the table below is the evidence to compare against a real
// model A/B (which remains unverified on this host).
func TestOfflinePTCABComparisonN3(t *testing.T) {
	cfg := runCodeTestConfig(t, config.ApprovalWrites)

	files := []string{"svc-a.log", "svc-b.log", "svc-c.log", "svc-d.log", "svc-e.log", "svc-f.log"}
	const errorFiles = 4
	for i, name := range files {
		var sb strings.Builder
		for line := 0; line < 200; line++ {
			fmt.Fprintf(&sb, "line %03d ok\n", line)
		}
		if i < errorFiles {
			sb.WriteString("ERROR: upstream timeout\n")
		}
		if err := os.WriteFile(filepath.Join(cfg.Cwd, name), []byte(sb.String()), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	quoted := make([]string, len(files))
	for i, name := range files {
		quoted[i] = fmt.Sprintf("%q", name)
	}

	newGuard := func() *Guard {
		return runCodeTestGuard(&cfg, func(ApprovalPrompt) ApprovalChoice { return ChoiceYes })
	}

	nativeTask := func() ptcSampleMetrics {
		read := newReadFileTool(cfg.Cwd, newGuard())
		m := ptcSampleMetrics{}
		for _, name := range files {
			raw, _ := json.Marshal(map[string]any{"path": name})
			res, err := read.Execute(context.Background(), raw)
			if err != nil || res == nil {
				t.Fatalf("native read %s: err=%v res=%v", name, err, res)
			}
			m.RoundTrips++
			m.OutputBytes += len(res.Content)
			if res.IsError {
				m.Errors++
			}
		}
		return m
	}

	singleStepTask := func() ptcSampleMetrics {
		exec := newPTCExecutor(&cfg, newGuard())
		m := ptcSampleMetrics{}
		for _, name := range files {
			res := runJSPTC(context.Background(), fmt.Sprintf(`tools.read_file({path: %q})`, name), 10, exec)
			m.RoundTrips++
			m.OutputBytes += len(res.Content)
			if res.IsError {
				m.Errors++
			}
		}
		snap := exec.UsageSnapshot()
		m.RunCodeCalls = snap.RunCodeCalls
		m.BridgedCalls = snap.BridgedCalls
		m.FailedBridgedCalls = snap.FailedBridgedCalls
		m.ParallelBatches = snap.ParallelBatches
		return m
	}

	batchTask := func() ptcSampleMetrics {
		exec := newPTCExecutor(&cfg, newGuard())
		code := fmt.Sprintf(`
const files = [%s];
const rs = tools.parallel(files.map(f => ({tool: "read_file", args: {path: f}})));
let hits = 0;
for (const r of rs) {
  if (r && r.error) throw new Error(r.error);
  hits += (String(r).match(/ERROR/g) || []).length;
}
"error_hits=" + hits
`, strings.Join(quoted, ","))
		res := runJSPTC(context.Background(), code, 10, exec)
		if res.IsError || !strings.Contains(res.Content, fmt.Sprintf("error_hits=%d", errorFiles)) {
			t.Fatalf("batch aggregation failed: %+v", res)
		}
		m := ptcSampleMetrics{RoundTrips: 1, OutputBytes: len(res.Content)}
		snap := exec.UsageSnapshot()
		m.RunCodeCalls = snap.RunCodeCalls
		m.BridgedCalls = snap.BridgedCalls
		m.FailedBridgedCalls = snap.FailedBridgedCalls
		m.ParallelBatches = snap.ParallelBatches
		return m
	}

	syntaxTrialTask := func() ptcSampleMetrics {
		exec := newPTCExecutor(&cfg, newGuard())
		res := runJSPTC(context.Background(), fmt.Sprintf(`tools.read_file({path: %q}`, files[0]), 10, exec)
		if !res.IsError || !strings.Contains(res.Content, "SyntaxError") {
			t.Fatalf("malformed script must fail with a syntax error: %+v", res)
		}
		if !strings.Contains(res.Content, "不要反复试错") {
			t.Fatalf("syntax error must carry the fallback hint: %s", res.Content)
		}
		m := ptcSampleMetrics{RoundTrips: 1, Errors: 1, OutputBytes: len(res.Content)}
		snap := exec.UsageSnapshot()
		m.RunCodeCalls = snap.RunCodeCalls
		m.BridgedCalls = snap.BridgedCalls
		// The model falls back to native tools after the failed attempt.
		fallback := nativeTask()
		m.RoundTrips += fallback.RoundTrips
		m.OutputBytes += fallback.OutputBytes
		m.Errors += fallback.Errors
		return m
	}

	const samples = 3
	var native, single, batch, syntax []ptcSampleMetrics
	for i := 0; i < samples; i++ {
		native = append(native, nativeTask())
		single = append(single, singleStepTask())
		batch = append(batch, batchTask())
		syntax = append(syntax, syntaxTrialTask())
	}

	for i := 0; i < samples; i++ {
		if native[i].RoundTrips != len(files) {
			t.Fatalf("sample %d native round trips = %d, want %d", i, native[i].RoundTrips, len(files))
		}
		if single[i].RoundTrips != len(files) || single[i].RunCodeCalls != len(files) || single[i].BridgedCalls != len(files) {
			t.Fatalf("sample %d single-step metrics = %+v: one wrapper per native call must not reduce round trips or bridge calls", i, single[i])
		}
		if batch[i].RoundTrips != 1 || batch[i].RunCodeCalls != 1 || batch[i].BridgedCalls != len(files) ||
			batch[i].ParallelBatches != 1 || batch[i].FailedBridgedCalls != 0 {
			t.Fatalf("sample %d batch metrics = %+v", i, batch[i])
		}
		if syntax[i].RunCodeCalls != 1 || syntax[i].BridgedCalls != 0 || syntax[i].Errors != 1 ||
			syntax[i].RoundTrips != len(files)+1 {
			t.Fatalf("sample %d syntax-trial metrics = %+v", i, syntax[i])
		}
	}

	sum := func(rows []ptcSampleMetrics) (total ptcSampleMetrics) {
		for _, m := range rows {
			total.RoundTrips += m.RoundTrips
			total.RunCodeCalls += m.RunCodeCalls
			total.BridgedCalls += m.BridgedCalls
			total.FailedBridgedCalls += m.FailedBridgedCalls
			total.ParallelBatches += m.ParallelBatches
			total.OutputBytes += m.OutputBytes
			total.Errors += m.Errors
		}
		return total
	}
	avg := func(rows []ptcSampleMetrics, field func(ptcSampleMetrics) int) float64 {
		total := sum(rows)
		return float64(field(total)) / float64(len(rows))
	}

	t.Logf("offline PTC A/B, N=%d samples, task=%d files (%d with ERROR)", samples, len(files), errorFiles)
	t.Logf("%-13s %12s %15s %13s %16s %13s %7s", "policy", "round trips", "run_code calls", "bridge calls", "parallel batches", "output bytes", "errors")
	for _, row := range []struct {
		name string
		rows []ptcSampleMetrics
	}{
		{"native", native},
		{"single-step", single},
		{"batch", batch},
		{"syntax-trial", syntax},
	} {
		t.Logf("%-13s %12.1f %15.1f %13.1f %16.1f %13.1f %7.1f", row.name,
			avg(row.rows, func(m ptcSampleMetrics) int { return m.RoundTrips }),
			avg(row.rows, func(m ptcSampleMetrics) int { return m.RunCodeCalls }),
			avg(row.rows, func(m ptcSampleMetrics) int { return m.BridgedCalls }),
			avg(row.rows, func(m ptcSampleMetrics) int { return m.ParallelBatches }),
			avg(row.rows, func(m ptcSampleMetrics) int { return m.OutputBytes }),
			avg(row.rows, func(m ptcSampleMetrics) int { return m.Errors }))
	}

	// Positive benefit is limited to the batch policy: the same bridge work is
	// folded into one model round trip and the model sees only the aggregate.
	if avg(batch, func(m ptcSampleMetrics) int { return m.RoundTrips }) >= avg(native, func(m ptcSampleMetrics) int { return m.RoundTrips }) {
		t.Fatal("batch policy must use fewer model round trips than native calls")
	}
	if avg(batch, func(m ptcSampleMetrics) int { return m.OutputBytes }) >= avg(single, func(m ptcSampleMetrics) int { return m.OutputBytes }) {
		t.Fatal("batch policy must return fewer bytes than single-step wrappers")
	}
	if avg(single, func(m ptcSampleMetrics) int { return m.RoundTrips }) != avg(native, func(m ptcSampleMetrics) int { return m.RoundTrips }) {
		t.Fatal("single-step wrappers must not reduce round trips versus native calls")
	}
	if avg(single, func(m ptcSampleMetrics) int { return m.BridgedCalls }) != avg(batch, func(m ptcSampleMetrics) int { return m.BridgedCalls }) {
		t.Fatal("both PTC policies must execute the same number of bridge calls")
	}
	if avg(syntax, func(m ptcSampleMetrics) int { return m.RoundTrips }) <= avg(native, func(m ptcSampleMetrics) int { return m.RoundTrips }) {
		t.Fatal("syntax trial must cost at least one extra round trip")
	}
}

// TestOfflinePTCGrepComparisonN3 is the second scripted task type: pattern
// search across the same file set. It checks that the batch-only conclusion
// from the read_file task also holds for grep, another read-only retrieval
// primitive that tools.parallel is meant to aggregate.
func TestOfflinePTCGrepComparisonN3(t *testing.T) {
	cfg := runCodeTestConfig(t, config.ApprovalWrites)

	files := []string{"svc-a.log", "svc-b.log", "svc-c.log", "svc-d.log", "svc-e.log", "svc-f.log"}
	const errorFiles = 4
	for i, name := range files {
		var sb strings.Builder
		for line := 0; line < 200; line++ {
			fmt.Fprintf(&sb, "line %03d ok\n", line)
		}
		if i < errorFiles {
			sb.WriteString("ERROR: upstream timeout\n")
		}
		if err := os.WriteFile(filepath.Join(cfg.Cwd, name), []byte(sb.String()), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	quoted := make([]string, len(files))
	for i, name := range files {
		quoted[i] = fmt.Sprintf("%q", name)
	}

	newGuard := func() *Guard {
		return runCodeTestGuard(&cfg, func(ApprovalPrompt) ApprovalChoice { return ChoiceYes })
	}
	const samples = 3
	var native, single, batch []ptcSampleMetrics
	for i := 0; i < samples; i++ {
		nt := ptcSampleMetrics{}
		grep := newGrepTool(cfg.Cwd, newGuard())
		for _, name := range files {
			raw, _ := json.Marshal(map[string]any{"pattern": "ERROR", "path": name})
			res, err := grep.Execute(context.Background(), raw)
			if err != nil || res == nil {
				t.Fatalf("native grep %s: err=%v res=%v", name, err, res)
			}
			nt.RoundTrips++
			nt.OutputBytes += len(res.Content)
			if res.IsError {
				nt.Errors++
			}
		}
		native = append(native, nt)

		exec := newPTCExecutor(&cfg, newGuard())
		st := ptcSampleMetrics{}
		for _, name := range files {
			res := runJSPTC(context.Background(), fmt.Sprintf(`tools.grep({pattern: "ERROR", path: %q})`, name), 10, exec)
			st.RoundTrips++
			st.OutputBytes += len(res.Content)
			if res.IsError {
				st.Errors++
			}
		}
		snap := exec.UsageSnapshot()
		st.RunCodeCalls, st.BridgedCalls = snap.RunCodeCalls, snap.BridgedCalls
		st.FailedBridgedCalls, st.ParallelBatches = snap.FailedBridgedCalls, snap.ParallelBatches
		single = append(single, st)

		exec = newPTCExecutor(&cfg, newGuard())
		code := fmt.Sprintf(`
const files = [%s];
const rs = tools.parallel(files.map(f => ({tool: "grep", args: {pattern: "ERROR", path: f}})));
const hits = rs.filter(r => String(r).indexOf("ERROR") >= 0).length;
"matched_files=" + hits
`, strings.Join(quoted, ","))
		res := runJSPTC(context.Background(), code, 10, exec)
		if res.IsError || !strings.Contains(res.Content, fmt.Sprintf("matched_files=%d", errorFiles)) {
			t.Fatalf("batch grep failed: %+v", res)
		}
		bt := ptcSampleMetrics{RoundTrips: 1, OutputBytes: len(res.Content)}
		snap = exec.UsageSnapshot()
		bt.RunCodeCalls, bt.BridgedCalls = snap.RunCodeCalls, snap.BridgedCalls
		bt.FailedBridgedCalls, bt.ParallelBatches = snap.FailedBridgedCalls, snap.ParallelBatches
		batch = append(batch, bt)
	}

	for i := 0; i < samples; i++ {
		if batch[i].RunCodeCalls != 1 || batch[i].BridgedCalls != len(files) || batch[i].ParallelBatches != 1 || batch[i].Errors != 0 {
			t.Fatalf("sample %d grep batch metrics = %+v", i, batch[i])
		}
		if single[i].RoundTrips != len(files) || single[i].RunCodeCalls != len(files) ||
			single[i].BridgedCalls != len(files) || single[i].ParallelBatches != 0 {
			t.Fatalf("sample %d grep single-step metrics = %+v", i, single[i])
		}
	}

	sum := func(rows []ptcSampleMetrics) (total ptcSampleMetrics) {
		for _, m := range rows {
			total.RoundTrips += m.RoundTrips
			total.RunCodeCalls += m.RunCodeCalls
			total.BridgedCalls += m.BridgedCalls
			total.ParallelBatches += m.ParallelBatches
			total.OutputBytes += m.OutputBytes
			total.Errors += m.Errors
		}
		return total
	}
	avg := func(rows []ptcSampleMetrics, field func(ptcSampleMetrics) int) float64 {
		return float64(field(sum(rows))) / float64(len(rows))
	}

	t.Logf("offline PTC grep A/B, N=%d samples, task=%d files (%d match ERROR)", samples, len(files), errorFiles)
	t.Logf("%-13s %12s %15s %13s %16s %13s", "policy", "round trips", "run_code calls", "bridge calls", "parallel batches", "output bytes")
	for _, row := range []struct {
		name string
		rows []ptcSampleMetrics
	}{{"native", native}, {"single-step", single}, {"batch", batch}} {
		t.Logf("%-13s %12.1f %15.1f %13.1f %16.1f %13.1f", row.name,
			avg(row.rows, func(m ptcSampleMetrics) int { return m.RoundTrips }),
			avg(row.rows, func(m ptcSampleMetrics) int { return m.RunCodeCalls }),
			avg(row.rows, func(m ptcSampleMetrics) int { return m.BridgedCalls }),
			avg(row.rows, func(m ptcSampleMetrics) int { return m.ParallelBatches }),
			avg(row.rows, func(m ptcSampleMetrics) int { return m.OutputBytes }))
	}

	if avg(batch, func(m ptcSampleMetrics) int { return m.RoundTrips }) >= avg(native, func(m ptcSampleMetrics) int { return m.RoundTrips }) {
		t.Fatal("batch grep must use fewer model round trips than native calls")
	}
	if avg(batch, func(m ptcSampleMetrics) int { return m.OutputBytes }) >= avg(single, func(m ptcSampleMetrics) int { return m.OutputBytes }) {
		t.Fatal("batch grep must return fewer bytes than single-step wrappers")
	}
	if avg(single, func(m ptcSampleMetrics) int { return m.RoundTrips }) != avg(native, func(m ptcSampleMetrics) int { return m.RoundTrips }) {
		t.Fatal("single-step grep wrappers must not reduce round trips versus native calls")
	}
	if avg(single, func(m ptcSampleMetrics) int { return m.BridgedCalls }) != avg(batch, func(m ptcSampleMetrics) int { return m.BridgedCalls }) {
		t.Fatal("both grep policies must execute the same number of bridge calls")
	}
}

func hasToolName(names []string, want string) bool {
	for _, name := range names {
		if name == want {
			return true
		}
	}
	return false
}

// overridePTCBridgeTool replaces (or, with nil, removes) a registered optional
// bridge factory for one test and restores the previous state on cleanup.
func overridePTCBridgeTool(t *testing.T, name string, factory func(*config.Config, *Guard) *simpleTool) {
	t.Helper()
	ptcBridgeToolMu.Lock()
	prev, had := ptcBridgeToolFactories[name]
	if factory == nil {
		delete(ptcBridgeToolFactories, name)
	} else {
		ptcBridgeToolFactories[name] = factory
	}
	ptcBridgeToolMu.Unlock()
	t.Cleanup(func() {
		ptcBridgeToolMu.Lock()
		if had {
			ptcBridgeToolFactories[name] = prev
		} else {
			delete(ptcBridgeToolFactories, name)
		}
		ptcBridgeToolMu.Unlock()
	})
}

func TestPTCBridgeExposesBatchReadThroughGuard(t *testing.T) {
	cfg := runCodeTestConfig(t, config.ApprovalNever)
	for name, content := range map[string]string{"a.txt": "ALPHA", "b.txt": "BETA"} {
		if err := os.WriteFile(filepath.Join(cfg.Cwd, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	guard := runCodeTestGuard(&cfg, func(ApprovalPrompt) ApprovalChoice {
		t.Error("read-only batch_read bridge call must not require approval")
		return ChoiceNo
	})
	exec := newPTCExecutor(&cfg, guard)
	if !hasToolName(exec.Names(), "batch_read") {
		t.Fatalf("batch_read missing from PTC bridge: %v", exec.Names())
	}
	if !exec.ReadOnly("batch_read") {
		t.Fatal("batch_read must be allowed inside tools.parallel read-only batches")
	}

	res := runJSPTC(context.Background(), `tools.batch_read({requests:[{path:"a.txt"},{path:"b.txt"}]})`, 10, exec)
	if res.IsError || !strings.Contains(res.Content, "ALPHA") || !strings.Contains(res.Content, "BETA") {
		t.Fatalf("batch_read bridge failed: %+v", res)
	}
	res = runJSPTC(context.Background(), `tools.parallel([{tool:"batch_read",args:{requests:[{path:"a.txt"}]}}]).join("")`, 10, exec)
	if res.IsError || !strings.Contains(res.Content, "ALPHA") {
		t.Fatalf("batch_read in tools.parallel failed: %+v", res)
	}

	// The Guard boundary still applies inside the bridge: workspace escapes
	// must error out instead of leaking file contents.
	outside := filepath.Join(t.TempDir(), "outside.txt")
	if err := os.WriteFile(outside, []byte("OUTSIDE-SECRET"), 0o600); err != nil {
		t.Fatal(err)
	}
	res = runJSPTC(context.Background(), fmt.Sprintf(`tools.batch_read({requests:[{path:%q}]})`, outside), 10, exec)
	if strings.Contains(res.Content, "OUTSIDE-SECRET") || !strings.Contains(res.Content, "[error]") {
		t.Fatalf("batch_read bridge bypassed the workspace sandbox: %+v", res)
	}
}

func TestPTCBridgeProgressNoteSkipsWhenUnregistered(t *testing.T) {
	overridePTCBridgeTool(t, "progress_note", nil)
	cfg := runCodeTestConfig(t, config.ApprovalNever)
	guard := runCodeTestGuard(&cfg, func(ApprovalPrompt) ApprovalChoice {
		t.Error("unregistered progress_note must not reach approval")
		return ChoiceNo
	})
	exec := newPTCExecutor(&cfg, guard)
	if hasToolName(exec.Names(), "progress_note") {
		t.Fatalf("progress_note must be skipped when unregistered: %v", exec.Names())
	}
	res := runJSPTC(context.Background(), `typeof tools.progress_note`, 10, exec)
	if res.IsError || !strings.Contains(res.Content, "undefined") {
		t.Fatalf("unregistered progress_note must not be mounted: %+v", res)
	}
	direct := exec.Execute(context.Background(), "progress_note", map[string]any{"action": "read"})
	if !direct.IsError || !strings.Contains(direct.Content, "PTC 沙箱未挂载工具") {
		t.Fatalf("direct call to unregistered progress_note must fail closed: %+v", direct)
	}
}

func TestPTCBridgeProgressNoteRegisteredUsesGuardAndNestedLock(t *testing.T) {
	var calls []string
	factory := func(*config.Config, *Guard) *simpleTool {
		return &simpleTool{
			name:     "progress_note",
			desc:     "test progress note",
			readOnly: false,
			params: json.RawMessage(`{"type":"object","properties":{
				"action":{"type":"string"},
				"note":{"type":"string"}
			},"required":["action"]}`),
			fn: func(_ context.Context, args map[string]any) (*synth.ToolResult, error) {
				action, _ := strArg(args, "action")
				note, _ := strArg(args, "note")
				calls = append(calls, action+":"+note)
				return synth.NewToolResult("progress:" + action + ":" + note), nil
			},
		}
	}
	overridePTCBridgeTool(t, "progress_note", factory)

	cfg := runCodeTestConfig(t, config.ApprovalWrites)
	var prompts []string
	guard := runCodeTestGuard(&cfg, func(req ApprovalPrompt) ApprovalChoice {
		prompts = append(prompts, req.ToolName)
		return ChoiceYes
	})
	exec := newPTCExecutor(&cfg, guard)
	if !hasToolName(exec.Names(), "progress_note") {
		t.Fatalf("registered progress_note missing from PTC bridge: %v", exec.Names())
	}
	if exec.ReadOnly("progress_note") {
		t.Fatal("progress_note mutates the ledger and must not enter tools.parallel")
	}

	res := runJSPTC(context.Background(), `tools.progress_note({action:"update", note:"hello"})`, 10, exec)
	if res.IsError || !strings.Contains(res.Content, "progress:update:hello") {
		t.Fatalf("progress_note bridge failed: %+v", res)
	}
	if len(prompts) == 0 || prompts[0] != "progress_note" {
		t.Fatalf("progress_note must be approved through Guard, prompts=%v", prompts)
	}
	res = runJSPTC(context.Background(), `tools.parallel([{tool:"progress_note",args:{action:"read"}}])`, 10, exec)
	if !res.IsError || !strings.Contains(res.Content, "只读") {
		t.Fatalf("progress_note must be rejected inside tools.parallel: %+v", res)
	}

	// Denied writes still surface the Guard refusal.
	denied := runCodeTestGuard(&cfg, func(ApprovalPrompt) ApprovalChoice { return ChoiceNo })
	res = runJSPTC(context.Background(), `tools.progress_note({action:"update", note:"nope"})`, 10, newPTCExecutor(&cfg, denied))
	if !res.IsError || !strings.Contains(res.Content, "用户拒绝") {
		t.Fatalf("denied progress_note must surface the Guard refusal: %+v", res)
	}

	// A guarded run_code holds Guard.rwBarrier for the whole call; the nested
	// progress_note call (non-read-only) must not self-deadlock on it.
	nestedCfg := runCodeTestConfig(t, config.ApprovalWrites)
	var nestedPrompts []string
	nestedGuard := runCodeTestGuard(&nestedCfg, func(req ApprovalPrompt) ApprovalChoice {
		nestedPrompts = append(nestedPrompts, req.ToolName)
		return ChoiceYes
	})
	raw, _ := json.Marshal(map[string]any{
		"language": "javascript",
		"code":     `tools.progress_note({action:"checkpoint", note:"nested"})`,
	})
	nres := executeToolWithin(t, guardedRunCode(t, &nestedCfg, nestedGuard), raw, 10*time.Second)
	if nres.IsError || !strings.Contains(nres.Content, "progress:checkpoint:nested") {
		t.Fatalf("nested progress_note through locked run_code failed: %+v", nres)
	}
	found := false
	for _, name := range nestedPrompts {
		if name == "progress_note" {
			found = true
		}
	}
	if !found {
		t.Fatalf("nested progress_note bypassed Guard approval, prompts=%v", nestedPrompts)
	}
}
