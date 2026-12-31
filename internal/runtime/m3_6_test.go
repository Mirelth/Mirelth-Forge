package runtime

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/team"
)

func TestRoleRoutingCompactionMemoryAndVerifier(t *testing.T) {
	mainHits := atomic.Int32{}
	mainSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mainHits.Add(1)
		http.Error(w, "main endpoint must not be used", http.StatusInternalServerError)
	}))
	defer mainSrv.Close()

	roleHits := atomic.Int32{}
	roleSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		roleHits.Add(1)
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), `"stream":true`) {
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprint(w, "data: {\"model\":\"gpt-4o\",\"choices\":[{\"delta\":{\"content\":\"VERDICT: PASS\\nREASON: ok\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":10,\"completion_tokens\":5,\"total_tokens\":15}}\n\n")
			fmt.Fprint(w, "data: [DONE]\n\n")
			return
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"message":{"content":"role summary ok"}}],"usage":{"prompt_tokens":100,"completion_tokens":10,"total_tokens":110}}`)
	}))
	defer roleSrv.Close()

	cfg := config.Load(config.Overrides{
		Provider: "openai", Model: "gpt-4o-mini", APIKey: "sk-test",
		BaseURL: mainSrv.URL + "/v1", Cwd: t.TempDir(), DataDir: t.TempDir(),
		Mode: config.ModeBuild, Yes: true,
	})
	cfg.AgentModels = map[string]config.ModelRoute{
		"compaction":        {Model: "gpt-4o", BaseURL: roleSrv.URL + "/v1"},
		"memory_extraction": {Model: "gpt-4o", BaseURL: roleSrv.URL + "/v1"},
		"verifier":          {Model: "gpt-4o", BaseURL: roleSrv.URL + "/v1"},
		"explorer":          {Provider: "openai", Model: "gpt-4o"},
	}
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	mainHits.Store(0)
	roleHits.Store(0)

	if summary, err := eng.compactionCompletion(context.Background(), "gpt-4o-mini", "transcript", ""); err != nil || summary != "role summary ok" {
		t.Fatalf("compactionCompletion = %q err=%v", summary, err)
	}
	if mainHits.Load() != 0 || roleHits.Load() == 0 {
		t.Fatalf("compaction did not use role route: main=%d role=%d", mainHits.Load(), roleHits.Load())
	}

	// Memory extraction completer also uses the role route.
	before := roleHits.Load()
	complete, ok := eng.memoryCompleter()
	if !ok {
		t.Fatal("memoryCompleter unavailable")
	}
	if out, err := complete(context.Background(), "sys", "user"); err != nil || out != "role summary ok" {
		t.Fatalf("memory completer = %q err=%v", out, err)
	}
	if roleHits.Load() <= before || mainHits.Load() != 0 {
		t.Fatalf("memory extraction did not use role route: role=%d main=%d", roleHits.Load(), mainHits.Load())
	}

	// Verifier uses the verifier role route and reports PASS.
	if res, _, err := eng.runCleanVerifier(context.Background(), "check", verifyArtifacts{Modified: true, Status: "a.go"}, &verifyLoopState{}); err != nil || res == nil || !res.Passed {
		t.Fatalf("verifier role route result = %+v err=%v", res, err)
	}
	if mainHits.Load() != 0 {
		t.Fatalf("main endpoint was unexpectedly called: %d", mainHits.Load())
	}

	// Subagent tasks inherit role routes (explorer).
	routed := eng.applyRoleRoutesToTasks([]team.SubagentTask{{Name: "ex", Role: "explorer", Task: "look"}, {Name: "w", Role: "worker", Task: "work"}})
	if routed[0].Provider != "openai" || routed[0].Model != "gpt-4o" {
		t.Fatalf("explorer task not routed: %+v", routed[0])
	}
	if routed[1].Provider != "" || routed[1].Model != "" {
		t.Fatalf("worker task should stay on main model: %+v", routed[1])
	}
}

func TestEscalationOnContextOverflow(t *testing.T) {
	var mainHits, escHits atomic.Int32
	mainSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mainHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprint(w, `{"error":{"message":"context_length_exceeded: maximum context length"}}`)
	}))
	defer mainSrv.Close()
	escSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		escHits.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"model\":\"gpt-4o\",\"choices\":[{\"delta\":{\"content\":\"escalated ok\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":2,\"total_tokens\":7}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer escSrv.Close()
	cfg := config.Load(config.Overrides{
		Provider: "openai", Model: "gpt-4o-mini", APIKey: "sk-test",
		BaseURL: mainSrv.URL + "/v1", Cwd: t.TempDir(), DataDir: t.TempDir(),
		Mode: config.ModeBuild, Yes: true, AutoVerify: "off",
	})
	cfg.FallbackChain = []config.ModelRoute{{Provider: "openai", Model: "gpt-4o", BaseURL: escSrv.URL + "/v1"}}
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	out, err := eng.RunTurn(context.Background(), "hello", nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if !strings.Contains(out.Answer, "escalated ok") {
		t.Fatalf("answer = %q", out.Answer)
	}
	if eng.Cfg.Model != "gpt-4o" || eng.escalationStep != 1 {
		t.Fatalf("engine did not escalate: model=%q step=%d", eng.Cfg.Model, eng.escalationStep)
	}
	if mainHits.Load() == 0 || escHits.Load() == 0 {
		t.Fatalf("hits main=%d esc=%d", mainHits.Load(), escHits.Load())
	}
}

func TestRetryableErrorClassification(t *testing.T) {
	for _, msg := range []string{"HTTP 429 rate limit", "503 service unavailable", "Provider 529 overloaded", "bad gateway 502"} {
		if !isRetryableProviderError(fmt.Errorf("%s", msg)) {
			t.Fatalf("%q should be retryable", msg)
		}
	}
	if isRetryableProviderError(fmt.Errorf("invalid api key")) {
		t.Fatal("auth error should not be retryable")
	}
}
