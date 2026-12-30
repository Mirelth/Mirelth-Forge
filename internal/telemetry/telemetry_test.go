package telemetry

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestTelemetryDisabledByDefault(t *testing.T) {
	t.Setenv("FORGE_TELEMETRY", "")
	dir := t.TempDir()
	if Enabled(dir) {
		t.Fatal("telemetry should be off by default")
	}
	if err := Record(dir, "turn", map[string]any{"durationMs": 5}); err != nil {
		t.Fatalf("Record: %v", err)
	}
	if _, err := os.Stat(eventPath(dir)); !os.IsNotExist(err) {
		t.Fatalf("disabled telemetry wrote a file: %v", err)
	}
}

func TestTelemetryOptInRecordsSanitizedEvents(t *testing.T) {
	t.Setenv("FORGE_TELEMETRY", "")
	dir := t.TempDir()
	if err := SetEnabled(dir, true); err != nil {
		t.Fatalf("SetEnabled: %v", err)
	}
	if !Enabled(dir) {
		t.Fatal("expected telemetry enabled")
	}
	err := Record(dir, "turn", map[string]any{
		"durationMs": 42,
		"toolCalls":  3,
		"status":     "ok",
		"prompt":     "secret user prompt",
		"path":       "/home/u/project",
		"content":    "file body",
		"model":      "claude-sonnet-4-5",
	})
	if err != nil {
		t.Fatalf("Record: %v", err)
	}
	events, err := ReadAll(dir)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if len(events) != 1 {
		t.Fatalf("events = %d, want 1", len(events))
	}
	ev := events[0]
	if ev.Event != "turn" || ev.Version == "" || ev.OS == "" || ev.Arch == "" {
		t.Errorf("incomplete event: %+v", ev)
	}
	if ev.Fields["durationMs"] != float64(42) {
		t.Errorf("durationMs = %v", ev.Fields["durationMs"])
	}
	for _, banned := range []string{"prompt", "path", "content"} {
		if _, ok := ev.Fields[banned]; ok {
			t.Errorf("sensitive field %q leaked", banned)
		}
	}
	if ev.Fields["model"] != "claude-sonnet-4-5" {
		t.Errorf("model = %v", ev.Fields["model"])
	}
	raw, _ := os.ReadFile(eventPath(dir))
	if strings.Contains(string(raw), "secret user prompt") || strings.Contains(string(raw), "file body") {
		t.Fatal("raw event file contains turn content")
	}
}

func TestTelemetryEnvOverrideAndExport(t *testing.T) {
	dir := t.TempDir()
	if err := SetEnabled(dir, false); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FORGE_TELEMETRY", "1")
	if !Enabled(dir) {
		t.Fatal("env should override persisted setting")
	}
	if err := Record(dir, "tool", map[string]any{"toolCalls": 1}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("FORGE_TELEMETRY", "0")
	if Enabled(dir) {
		t.Fatal("env 0 should disable")
	}
	events, bytes, err := Summary(dir)
	if err != nil || events != 1 || bytes <= 0 {
		t.Fatalf("Summary = (%d,%d,%v), want (1,>0,nil)", events, bytes, err)
	}
	out := filepath.Join(t.TempDir(), "export.json")
	if err := Export(dir, out); err != nil {
		t.Fatalf("Export: %v", err)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var parsed []Event
	if err := json.Unmarshal(raw, &parsed); err != nil || len(parsed) != 1 {
		t.Fatalf("export parse = %d events, err=%v", len(parsed), err)
	}
}

func TestDecidedAndFirstRunAsk(t *testing.T) {
	t.Setenv("FORGE_TELEMETRY", "")
	dir := t.TempDir()
	if Decided(dir) {
		t.Fatal("fresh install should be undecided")
	}

	var out strings.Builder
	if asked := AskFirstRun(strings.NewReader("n\n"), &out, dir); !asked {
		t.Fatal("first call should ask")
	}
	if Enabled(dir) {
		t.Fatal("declining must keep telemetry off")
	}
	if !Decided(dir) {
		t.Fatal("declining must still be persisted as a decision")
	}
	out.Reset()
	if asked := AskFirstRun(strings.NewReader("y\n"), &out, dir); asked {
		t.Fatal("must not ask twice")
	}
}

func TestFirstRunAskAcceptsYes(t *testing.T) {
	t.Setenv("FORGE_TELEMETRY", "")
	dir := t.TempDir()
	var out strings.Builder
	if !AskFirstRun(strings.NewReader("y\n"), &out, dir) {
		t.Fatal("expected a question")
	}
	if !Enabled(dir) {
		t.Fatal("accepting should enable telemetry")
	}
	if !strings.Contains(out.String(), "绝不上传") {
		t.Fatalf("ask should explain local-only behaviour: %q", out.String())
	}
}

func TestFirstRunAskDefaultsToOffOnEOF(t *testing.T) {
	t.Setenv("FORGE_TELEMETRY", "")
	dir := t.TempDir()
	if !AskFirstRun(strings.NewReader(""), io.Discard, dir) {
		t.Fatal("expected a question")
	}
	if Enabled(dir) {
		t.Fatal("empty answer should default to off")
	}
	if !Decided(dir) {
		t.Fatal("decision should be recorded")
	}
}

func TestDecidedHonoursEnvOverride(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("FORGE_TELEMETRY", "0")
	if !Decided(dir) {
		t.Fatal("env override should count as decided")
	}
}

func TestFirstRunAskSkipsWithoutDataDir(t *testing.T) {
	t.Setenv("FORGE_TELEMETRY", "")
	if AskFirstRun(strings.NewReader("y\n"), io.Discard, "") {
		t.Fatal("no data dir means nowhere to persist a choice")
	}
}

func TestH17TokenCountFieldsAndSecretTokenFiltering(t *testing.T) {
	t.Setenv("FORGE_TELEMETRY", "")
	dir := t.TempDir()
	if err := SetEnabled(dir, true); err != nil {
		t.Fatal(err)
	}
	if err := Record(dir, "turn", map[string]any{
		"tokens":             120,
		"input_tokens":       80,
		"cache_read_tokens":  40,
		"tokenCount":         7,
		"token":              "sk-secretvalue",
		"access_token":       99,
		"api_token":          "abc",
		"secret":             "nope",
	}); err != nil {
		t.Fatal(err)
	}
	events, err := ReadAll(dir)
	if err != nil || len(events) != 1 {
		t.Fatalf("events=%d err=%v", len(events), err)
	}
	f := events[0].Fields
	for _, k := range []string{"tokens", "input_tokens", "cache_read_tokens", "tokenCount"} {
		if _, ok := f[k]; !ok {
			t.Errorf("numeric token count %q should be allowed, fields=%v", k, f)
		}
	}
	for _, k := range []string{"token", "access_token", "api_token", "secret"} {
		if _, ok := f[k]; ok {
			t.Errorf("secret-like field %q must be dropped, fields=%v", k, f)
		}
	}
}

func TestH17ConcurrentRecordRace(t *testing.T) {
	t.Setenv("FORGE_TELEMETRY", "1")
	dir := t.TempDir()
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				_ = Record(dir, "concurrent", map[string]any{"toolCalls": i*20 + j, "tokens": 10})
				_ = Enabled(dir)
			}
		}(i)
	}
	wg.Wait()
	events, err := ReadAll(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 16*20 {
		t.Fatalf("recorded %d events, want %d", len(events), 16*20)
	}
}
