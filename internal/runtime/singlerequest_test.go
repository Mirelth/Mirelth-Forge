package runtime

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
)

// TestEngineUsesSingleRequestPerTurn proves the StreamToolCalls replacement
// end-to-end: one streaming request carries the tool schemas, and the
// follow-up CallTools is served from the captured stream instead of a second
// HTTP call.
func TestEngineUsesSingleRequestPerTurn(t *testing.T) {
	t.Setenv("FORGE_STREAM_TOOLS", "")
	t.Setenv("FORGE_AUTO_MEMORY", "0")

	var requests atomic.Int32
	var sawTools atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Startup model-metadata probing (GET /models) is not part of a turn.
		if r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/models") {
			_, _ = w.Write([]byte(`{"data":[{"id":"gpt-4o-mini","context_length":128000}]}`))
			return
		}
		requests.Add(1)
		if r.Header.Get("Authorization") != "Bearer sk-test" {
			t.Errorf("missing bearer token: %q", r.Header.Get("Authorization"))
		}
		body, _ := io.ReadAll(io.LimitReader(r.Body, 4<<20))
		if bodyHasTools(body) {
			sawTools.Store(true)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hello from fake\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":2,\"total_tokens\":5}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	root := t.TempDir()
	cwd := filepath.Join(root, "work")
	home := filepath.Join(root, "home")
	_ = os.MkdirAll(cwd, 0o755)
	_ = os.MkdirAll(home, 0o755)

	cfg := config.Load(config.Overrides{
		Provider: "openai",
		BaseURL:  srv.URL + "/v1",
		APIKey:   "sk-test",
		Model:    "gpt-4o-mini",
		Cwd:      cwd,
		DataDir:  home,
		Mode:     config.ModeBuild,
		Yes:      true,
	})
	ctx := context.Background()
	eng, err := NewEngine(ctx, cfg, EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatalf("NewEngine: %v", err)
	}
	defer eng.Close()

	out, err := eng.RunTurn(ctx, "hello", nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if out == nil || out.Answer == "" {
		t.Fatalf("empty answer: %+v", out)
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("LLM HTTP requests = %d, want exactly 1 (two-request fallback is still active)", got)
	}
	if !sawTools.Load() {
		t.Fatal("the single streaming request did not carry tool schemas")
	}
}

// bodyHasTools is a deliberately loose check: the JSON body contains the
// "tools" key when the provider attached schemas.
func bodyHasTools(b []byte) bool {
	for i := 0; i+7 <= len(b); i++ {
		if string(b[i:i+7]) == `"tools"` {
			return true
		}
	}
	return false
}
