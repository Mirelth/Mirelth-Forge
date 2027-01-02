package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

type mcpTestTool struct {
	name string
	fn   func(ctx context.Context, args json.RawMessage) (*synth.ToolResult, error)
}

func (t *mcpTestTool) Name() string                { return t.name }
func (t *mcpTestTool) Description() string         { return "test tool " + t.name }
func (t *mcpTestTool) Parameters() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (t *mcpTestTool) Execute(ctx context.Context, args json.RawMessage) (*synth.ToolResult, error) {
	return t.fn(ctx, args)
}

func mcpResponseByID(t *testing.T, out string, id float64) map[string]any {
	t.Helper()
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) != nil {
			continue
		}
		if fid, ok := m["id"].(float64); ok && fid == id {
			return m
		}
	}
	t.Fatalf("no response for id %v in:\n%s", id, out)
	return nil
}

func TestMCPStreamConcurrentRequestsAndOrdering(t *testing.T) {
	eng := mcpTestEngine(t)
	var active, maxActive atomic.Int32
	if err := eng.Registry.Register(&mcpTestTool{name: "conc_tool", fn: func(ctx context.Context, _ json.RawMessage) (*synth.ToolResult, error) {
		n := active.Add(1)
		for {
			m := maxActive.Load()
			if n <= m || maxActive.CompareAndSwap(m, n) {
				break
			}
		}
		time.Sleep(60 * time.Millisecond)
		active.Add(-1)
		return synth.NewToolResult("ok"), nil
	}}); err != nil {
		t.Fatal(err)
	}
	input := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"conc_tool","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"conc_tool","arguments":{}}}`,
	}, "\n") + "\n"
	var out bytes.Buffer
	start := time.Now()
	if err := ServeMCPStream(context.Background(), eng, strings.NewReader(input), &out); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 110*time.Millisecond {
		t.Fatalf("requests did not run concurrently: %s", elapsed)
	}
	if maxActive.Load() < 2 {
		t.Fatalf("max concurrent tools = %d, want >= 2", maxActive.Load())
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("responses = %d, want 2:\n%s", len(lines), out.String())
	}
	var first, second map[string]any
	_ = json.Unmarshal([]byte(lines[0]), &first)
	_ = json.Unmarshal([]byte(lines[1]), &second)
	if first["id"] != float64(1) || second["id"] != float64(2) {
		t.Fatalf("responses not in request order: %s", out.String())
	}
}

func TestMCPStreamNotificationCancelAndPolicyAndImageContent(t *testing.T) {
	eng := mcpTestEngine(t)
	cancelled := make(chan struct{}, 1)
	started := make(chan struct{}, 1)
	if err := eng.Registry.Register(&mcpTestTool{name: "slow_tool", fn: func(ctx context.Context, _ json.RawMessage) (*synth.ToolResult, error) {
		select {
		case started <- struct{}{}:
		default:
		}
		select {
		case <-ctx.Done():
			select {
			case cancelled <- struct{}{}:
			default:
			}
			return nil, ctx.Err()
		case <-time.After(5 * time.Second):
			return synth.NewToolResult("too slow"), nil
		}
	}}); err != nil {
		t.Fatal(err)
	}
	if err := eng.Registry.Register(&mcpTestTool{name: "img_tool", fn: func(context.Context, json.RawMessage) (*synth.ToolResult, error) {
		return synth.NewToolResult("data:image/png;base64,AAAA"), nil
	}}); err != nil {
		t.Fatal(err)
	}
	pr, pw := io.Pipe()
	var out bytes.Buffer
	errCh := make(chan error, 1)
	start := time.Now()
	go func() { errCh <- ServeMCPStream(context.Background(), eng, pr, &out) }()
	_, _ = pw.Write([]byte(`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"slow_tool","arguments":{}}}` + "\n"))
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("slow_tool did not start")
	}
	_, _ = pw.Write([]byte(`{"jsonrpc":"2.0","method":"notifications/cancelled","params":{"requestId":7}}` + "\n"))
	_, _ = pw.Write([]byte(`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"img_tool","arguments":{}}}` + "\n"))
	_ = pw.Close()
	if err := <-errCh; err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > 1*time.Second {
		t.Fatalf("cancelled request took too long: %s", elapsed)
	}
	select {
	case <-cancelled:
	case <-time.After(time.Second):
		t.Fatal("slow_tool did not observe cancellation")
	}
	cancelResp := mcpResponseByID(t, out.String(), 7)
	errObj, _ := cancelResp["error"].(map[string]any)
	if errObj == nil || errObj["code"] != float64(-32800) {
		t.Fatalf("cancelled response = %+v, want -32800", cancelResp)
	}
	imgResp := mcpResponseByID(t, out.String(), 8)
	res := imgResp["result"].(map[string]any)
	content := res["content"].([]any)[0].(map[string]any)
	if content["type"] != "image" || content["mimeType"] != "image/png" || content["data"] != "AAAA" {
		t.Fatalf("image content = %+v", content)
	}

	// Fine-grained policy denies tools before execution.
	policyOut := &bytes.Buffer{}
	req := `{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"img_tool","arguments":{}}}` + "\n"
	if err := ServeMCPStreamWithOptions(context.Background(), eng, strings.NewReader(req), policyOut, MCPStreamOptions{
		AllowTools: map[string]bool{"read_file": true},
	}); err != nil {
		t.Fatal(err)
	}
	policyResp := mcpResponseByID(t, policyOut.String(), 9)
	if pe, _ := policyResp["error"].(map[string]any); pe == nil || pe["code"] != float64(-32003) {
		t.Fatalf("policy response = %+v, want -32003", policyResp)
	}
}

func TestExecutionBackendsLocalHTTPAndFactory(t *testing.T) {
	local := LocalExecutionBackend{}
	res, err := local.Run(context.Background(), ExecutionRequest{Command: "echo hello-backend", Shell: true, Cwd: t.TempDir()})
	if err != nil || res == nil || res.ExitCode != 0 || !strings.Contains(res.Stdout, "hello-backend") {
		t.Fatalf("local run = %+v err=%v", res, err)
	}
	res, err = local.Run(context.Background(), ExecutionRequest{Command: "/bin/sh", Args: []string{"-c", "echo out; echo err >&2; exit 3"}, Cwd: t.TempDir()})
	if runtime.GOOS == "windows" {
		res, err = local.Run(context.Background(), ExecutionRequest{Command: "cmd", Args: []string{"/C", "echo out & exit 3"}, Cwd: t.TempDir()})
	}
	if err != nil || res.ExitCode != 3 || !strings.Contains(res.Stdout, "out") {
		t.Fatalf("local argv run = %+v err=%v", res, err)
	}

	var gotReq ExecutionRequest
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		_ = json.NewDecoder(r.Body).Decode(&gotReq)
		_ = json.NewEncoder(w).Encode(ExecutionResult{ExitCode: 0, Stdout: "remote-ok"})
	}))
	defer srv.Close()
	remote := &HTTPExecutionBackend{BackendName: "daytona", Endpoint: srv.URL, APIKey: "tok"}
	res, err = remote.Run(context.Background(), ExecutionRequest{Command: "pwd", Shell: true, Workspace: "/workspace"})
	if err != nil || res.Stdout != "remote-ok" || res.Backend != "daytona" {
		t.Fatalf("remote run = %+v err=%v", res, err)
	}
	if gotAuth != "Bearer tok" || gotReq.Command != "pwd" || !gotReq.Shell || gotReq.Workspace != "/workspace" {
		t.Fatalf("remote request = %+v auth=%q", gotReq, gotAuth)
	}
	t.Setenv("FORGE_EXEC_BACKEND", "daytona")
	t.Setenv("FORGE_DAYTONA_URL", srv.URL)
	backend, err := ResolveExecutionBackend()
	if err != nil || backend.Name() != "daytona" {
		t.Fatalf("factory backend = %v err=%v", backend, err)
	}
	t.Setenv("FORGE_EXEC_BACKEND", "docker")
	dockerBackend, err := ResolveExecutionBackend()
	if err != nil || dockerBackend.Name() != "docker" {
		t.Fatalf("docker factory = %v err=%v", dockerBackend, err)
	}
	if _, err := (&DockerExecutionBackend{}).Run(context.Background(), ExecutionRequest{Command: "true", Shell: true}); err == nil {
		t.Fatal("docker backend without image should fail")
	}
}

func TestA2AAgentCardAndTaskDelegation(t *testing.T) {
	eng, _ := newDemoEngine(t, EngineOptions{})
	mux := eng.NewAGUIMux()
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/.well-known/agent.json", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("agent card status = %d", rec.Code)
	}
	var card map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &card); err != nil {
		t.Fatal(err)
	}
	if card["name"] != "forge" || card["url"] == nil || card["skills"] == nil {
		t.Fatalf("agent card = %+v", card)
	}
	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/a2a/tasks", strings.NewReader(`{"taskId":"t1","prompt":"hello a2a"}`))
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("a2a task status = %d body=%s", rec.Code, rec.Body.String())
	}
	var tr A2ATaskResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &tr); err != nil {
		t.Fatal(err)
	}
	if tr.TaskID != "t1" || tr.Status != "completed" || strings.TrimSpace(tr.Output) == "" {
		t.Fatalf("a2a response = %+v", tr)
	}

	auth := eng.NewAGUIMuxWithAuth("tok")
	unauth := httptest.NewRequest(http.MethodGet, "/.well-known/agent.json", nil)
	unauthRec := httptest.NewRecorder()
	auth.ServeHTTP(unauthRec, unauth)
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("a2a auth card status = %d, want 401", unauthRec.Code)
	}
	okReq := httptest.NewRequest(http.MethodGet, "/.well-known/agent.json", nil)
	okReq.Header.Set("Authorization", "Bearer tok")
	okRec := httptest.NewRecorder()
	auth.ServeHTTP(okRec, okReq)
	if okRec.Code != http.StatusOK {
		t.Fatalf("authorized a2a card status = %d", okRec.Code)
	}
}

var _ = os.WriteFile
var _ = filepath.Join
