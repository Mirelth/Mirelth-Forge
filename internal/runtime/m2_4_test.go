package runtime

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func readTraceSpans(t *testing.T, dataDir string) []TraceSpan {
	t.Helper()
	f, err := os.Open(filepath.Join(dataDir, "traces.jsonl"))
	if err != nil {
		t.Fatalf("open traces.jsonl: %v", err)
	}
	defer f.Close()
	var out []TraceSpan
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		var sp TraceSpan
		if json.Unmarshal(sc.Bytes(), &sp) == nil {
			out = append(out, sp)
		}
	}
	return out
}

func TestTraceSpanTreeWithTTFTAndRetryAttributes(t *testing.T) {
	tmp := t.TempDir()
	_ = os.WriteFile(filepath.Join(tmp, "note.txt"), []byte("hello"), 0o644)
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_STREAM_RETRIES", "3")
	var reqs atomic.Int32
	var failStep atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := reqs.Add(1)
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), "read note") {
			step := failStep.Add(1)
			if step == 1 {
				w.WriteHeader(http.StatusTooManyRequests)
				_, _ = w.Write([]byte(`{"error":{"message":"rate limited"}}`))
				return
			}
			if step == 2 {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"error":{"message":"transient 500"}}`))
				return
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("x-request-id", fmt.Sprintf("req-%d", n))
		if !strings.Contains(string(body), `"role":"tool"`) {
			fmt.Fprint(w, "data: {\"model\":\"gpt-4o-mini-2024\",\"choices\":[{\"delta\":{\"content\":\"reading\"}}]}\n\n")
			fmt.Fprint(w, "data: {\"model\":\"gpt-4o-mini-2024\",\"choices\":[{\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"tc-1\",\"function\":{\"name\":\"read_file\",\"arguments\":\"{\\\"path\\\":\\\"note.txt\\\"}\"}}]},\"finish_reason\":\"tool_calls\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":2,\"total_tokens\":12}}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
			return
		}
		fmt.Fprint(w, "data: {\"model\":\"gpt-4o-mini-2024\",\"choices\":[{\"delta\":{\"content\":\"done\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":15,\"completion_tokens\":1,\"total_tokens\":16}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()
	cfg := config.Load(config.Overrides{
		Provider: "openai", Model: "gpt-4o-mini", APIKey: "sk-test", BaseURL: srv.URL + "/v1",
		Cwd: tmp, DataDir: tmp, Mode: config.ModeBuild, Yes: true, ToolProfile: config.ToolProfileFull,
	})
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	if _, err := eng.RunTurn(context.Background(), "read note", nil, nil, nil, nil); err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	spans := readTraceSpans(t, tmp)
	var turn, firstLLM, tool *TraceSpan
	for i := range spans {
		sp := &spans[i]
		switch sp.Name {
		case "turn.run":
			turn = sp
		case "llm.round":
			if firstLLM == nil {
				firstLLM = sp
			}
		case "tool.exec":
			if sp.Attributes["tool"] == "read_file" {
				tool = sp
			}
		}
	}
	if turn == nil || firstLLM == nil || tool == nil {
		t.Fatalf("missing spans turn=%v llm=%v tool=%v; spans=%+v", turn != nil, firstLLM != nil, tool != nil, spans)
	}
	if turn.ParentSpanID != "" || turn.TraceID == "" {
		t.Fatalf("turn span root invalid: %+v", turn)
	}
	if firstLLM.ParentSpanID != turn.SpanID || firstLLM.TraceID != turn.TraceID {
		t.Fatalf("llm span parent/trace wrong: llm=%+v turn=%+v", firstLLM, turn)
	}
	if tool.ParentSpanID != firstLLM.SpanID || tool.TraceID != turn.TraceID {
		t.Fatalf("tool span parent/trace wrong: tool=%+v llm=%+v", tool, firstLLM)
	}
	for _, key := range []string{"ttftMs", "retries", "retry5xx", "requestId", "responseModel", "finishReason", "promptTemplateHash", "temperature", "maxTokens"} {
		if _, ok := firstLLM.Attributes[key]; !ok {
			t.Fatalf("llm.round missing attr %q: %+v", key, firstLLM.Attributes)
		}
	}
	if v, _ := firstLLM.Attributes["retry5xx"].(float64); v < 1 {
		t.Fatalf("retry5xx = %v, want >= 1; attrs=%+v", firstLLM.Attributes["retry5xx"], firstLLM.Attributes)
	}
	if v, _ := firstLLM.Attributes["retry429"].(float64); v < 1 {
		t.Fatalf("retry429 = %v, want >= 1; attrs=%+v", firstLLM.Attributes["retry429"], firstLLM.Attributes)
	}
	if v, _ := firstLLM.Attributes["ttftMs"].(float64); v < 0 {
		t.Fatalf("ttftMs = %v, want >= 0", v)
	}
	if rm, _ := firstLLM.Attributes["responseModel"].(string); !strings.Contains(rm, "gpt-4o-mini") {
		t.Fatalf("responseModel = %q", rm)
	}
	if tool.Status != "ok" {
		t.Fatalf("tool span status = %q, want ok", tool.Status)
	}
	if got, _ := tool.Attributes["argsValid"].(bool); !got {
		t.Fatalf("tool argsValid = %v", tool.Attributes["argsValid"])
	}
	// Every span of one turn shares the turn TraceID.
	for _, sp := range spans {
		if sp.TraceID != turn.TraceID {
			t.Fatalf("span %s has trace %s, want %s", sp.Name, sp.TraceID, turn.TraceID)
		}
	}
}

type blockingWriteTool struct{}

func (blockingWriteTool) Name() string                { return "write_file" }
func (blockingWriteTool) Description() string         { return "blocking write" }
func (blockingWriteTool) Parameters() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (blockingWriteTool) Execute(ctx context.Context, _ json.RawMessage) (*synth.ToolResult, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestToolExecTimeoutWriteMarksStatusUnknown(t *testing.T) {
	tmp := t.TempDir()
	eng := &Engine{Cfg: config.Config{DataDir: tmp, Cwd: tmp}, Trace: NewTraceRecorder(tmp)}
	reg := synth.NewToolRegistry()
	if err := reg.Register(blockingWriteTool{}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	results := eng.executeNativeToolRound(ctx, reg, []synth.FunctionCall{{ID: "w1", Name: "write_file", Arguments: `{"path":"x"}`}}, nil)
	if len(results) != 1 || results[0] == nil {
		t.Fatalf("results = %+v", results)
	}
	spans := readTraceSpans(t, tmp)
	var tool *TraceSpan
	for i := range spans {
		if spans[i].Name == "tool.exec" {
			tool = &spans[i]
		}
	}
	if tool == nil {
		t.Fatalf("no tool.exec span: %+v", spans)
	}
	if tool.Status != "unknown" {
		t.Fatalf("timed-out write status = %q, want unknown", tool.Status)
	}
}

func TestTraceRedactionRotationAndSamplingDecoupledFromBilling(t *testing.T) {
	tmp := t.TempDir()
	tr := NewTraceRecorder(tmp)
	tr.SetSampleRate(0)
	if err := tr.Record(TraceSpan{Name: "turn.run"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(tmp, "traces.jsonl")); err == nil {
		t.Fatal("sampled-out trace should not create traces.jsonl")
	}
	tr.SetSampleRate(1)
	secret := "sk-ant-abcdefghijklmnopqrstuvwxyz0123456789"
	if err := tr.Record(TraceSpan{
		Name:       "llm.round",
		Status:     "error",
		Error:      "authorization: Bearer " + secret,
		Attributes: map[string]any{"apiKey": secret, "note": "token " + secret, "tokens": 42},
	}); err != nil {
		t.Fatal(err)
	}
	raw, _ := os.ReadFile(filepath.Join(tmp, "traces.jsonl"))
	if strings.Contains(string(raw), secret) {
		t.Fatalf("secret leaked into trace: %s", raw)
	}
	if !strings.Contains(string(raw), "[REDACTED]") && !strings.Contains(string(raw), "REDACTED") {
		t.Fatalf("trace missing redaction marker: %s", raw)
	}

	rotDir := t.TempDir()
	t.Setenv("FORGE_TRACE_MAX_BYTES", "80")
	rtr := NewTraceRecorder(rotDir)
	for i := 0; i < 3; i++ {
		if err := rtr.Record(TraceSpan{Name: "turn.run", Attributes: map[string]any{"pad": strings.Repeat("x", 60)}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(filepath.Join(rotDir, "traces.jsonl.1")); err != nil {
		t.Fatalf("expected rotated traces.jsonl.1: %v", err)
	}

	// Sampling never affects billing: trace sampling 0 still records CostTracker.
	sampleDir := t.TempDir()
	t.Setenv("FORGE_TRACE_SAMPLE_RATE", "0")
	t.Setenv("FORGE_TRACE_MAX_BYTES", "")
	cfg := config.Load(config.Overrides{
		Provider: "openai", Model: "gpt-4o-mini", APIKey: "sk-test", BaseURL: "http://127.0.0.1:1/v1",
		Cwd: sampleDir, DataDir: sampleDir, Mode: config.ModeBuild, Yes: true,
	})
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	usage := synth.Usage{PromptTokens: 1000, CompletionTokens: 100, TotalTokens: 1100}
	eng.Provider = &usageOnlyProvider{usage: usage}
	eng.Cfg.Provider = "openai"
	if err := eng.RebuildAgent(); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.RunTurn(context.Background(), "hi", nil, nil, nil, nil); err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if len(eng.Cost.Records()) == 0 {
		t.Fatal("billing not recorded when trace sampling is 0")
	}
	if _, err := os.Stat(filepath.Join(sampleDir, "traces.jsonl")); err == nil {
		t.Fatal("trace sampling 0 still wrote traces.jsonl")
	}
}

type usageOnlyProvider struct{ usage synth.Usage }

func (p *usageOnlyProvider) Complete(_ context.Context, _ *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	u := p.usage
	return &synth.CompletionResponse{Content: "ok", Usage: u}, nil
}
func (p *usageOnlyProvider) Stream(_ context.Context, _ *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	ch := make(chan synth.Chunk, 2)
	ch <- synth.Chunk{Content: "ok"}
	u := p.usage
	ch <- synth.Chunk{Done: true, Usage: &u}
	close(ch)
	return ch, nil
}
func (p *usageOnlyProvider) CallTools(_ context.Context, _ *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	u := p.usage
	return &synth.ToolCallResponse{Content: "ok", Usage: u}, nil
}
func (p *usageOnlyProvider) Info() synth.ModelInfo {
	return synth.ModelInfo{Name: "gpt-4o-mini", Provider: "openai"}
}
