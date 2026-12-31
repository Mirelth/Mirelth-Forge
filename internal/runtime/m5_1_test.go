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
)

func TestPreSendRedactionScrubsSecretsBeforeCloudRequest(t *testing.T) {
	var captured atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		captured.Store(string(raw))
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"model\":\"gpt-4o-mini\",\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":1,\"total_tokens\":6}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()
	cfg := config.Load(config.Overrides{
		Provider: "openai", Model: "gpt-4o-mini", APIKey: "sk-test", BaseURL: srv.URL + "/v1",
		Cwd: t.TempDir(), DataDir: t.TempDir(), Mode: config.ModeBuild, Yes: true, AutoVerify: "off",
	})
	cfg.PreSendRedact = true
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	secret := "sk-ant-abcdefghijklmnopqrstuvwxyz0123456789"
	if _, err := eng.RunTurn(context.Background(), "please use key "+secret, nil, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	raw, _ := captured.Load().(string)
	if strings.Contains(raw, secret) {
		t.Fatalf("secret leaked to outbound provider request: %s", raw)
	}
	if !strings.Contains(raw, "[REDACTED:API_KEY]") {
		t.Fatalf("redaction placeholder missing from request: %s", raw)
	}
}

func TestSensitiveContextAutoRoutesToZDREndpoint(t *testing.T) {
	var mainHits, zdrHits atomic.Int32
	mainSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mainHits.Add(1)
		http.Error(w, "main must not receive sensitive context", http.StatusInternalServerError)
	}))
	defer mainSrv.Close()
	zdrSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		zdrHits.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"model\":\"gpt-4o-mini\",\"choices\":[{\"delta\":{\"content\":\"zdr ok\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":5,\"completion_tokens\":1,\"total_tokens\":6}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer zdrSrv.Close()
	cfg := config.Load(config.Overrides{
		Provider: "openai", Model: "gpt-4o-mini", APIKey: "sk-test", BaseURL: mainSrv.URL + "/v1",
		Cwd: t.TempDir(), DataDir: t.TempDir(), Mode: config.ModeBuild, Yes: true, AutoVerify: "off",
	})
	cfg.ZDREndpoint = zdrSrv.URL + "/v1"
	cfg.PreSendRedact = true
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{AllowUnconfigured: true})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	mainHits.Store(0)
	zdrHits.Store(0)
	secret := "sk-ant-abcdefghijklmnopqrstuvwxyz0123456789"
	out, err := eng.RunTurn(context.Background(), "use secret "+secret, nil, nil, nil, nil)
	if err != nil {
		t.Fatalf("RunTurn: %v", err)
	}
	if !strings.Contains(out.Answer, "zdr ok") {
		t.Fatalf("answer = %q", out.Answer)
	}
	if mainHits.Load() != 0 || zdrHits.Load() == 0 {
		t.Fatalf("sensitive routing hits main=%d zdr=%d", mainHits.Load(), zdrHits.Load())
	}
	if !strings.HasPrefix(eng.Cfg.BaseURL, zdrSrv.URL) {
		t.Fatalf("engine not routed to ZDR endpoint: %s", eng.Cfg.BaseURL)
	}
}

func TestTaintedContextRoutesAndLocalOllamaOption(t *testing.T) {
	cfg := config.Load(config.Overrides{Provider: "openai", Model: "gpt-4o-mini", APIKey: "sk-test", Cwd: t.TempDir(), DataDir: t.TempDir()})
	cfg.ZDREndpoint = "https://zdr.example/v1"
	eng := &Engine{Cfg: cfg}
	if sensitive, reason := eng.contextHasSensitiveData("normal prompt"); sensitive {
		t.Fatalf("clean prompt flagged sensitive: %s", reason)
	}
	cfg2 := cfg
	cfg2.ZDREndpoint = ""
	cfg2.SensitiveRoute = config.ModelRoute{}
	t.Setenv("FORGE_SENSITIVE_ROUTING", "1")
	t.Setenv("FORGE_LOCAL_BASE_URL", "http://127.0.0.1:11434/v1")
	t.Setenv("FORGE_LOCAL_MODEL", "qwen2.5-coder:7b")
	route, ok := cfg2.SensitiveRouteFor()
	if !ok || route.Provider != "ollama" || route.Model != "qwen2.5-coder:7b" || !strings.Contains(route.BaseURL, "11434") {
		t.Fatalf("local sensitive route = %+v ok=%v", route, ok)
	}
}
