package runtime

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"sync"
	"testing"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

// blockingCompleteProvider blocks inside Complete until its context is
// canceled, letting tests prove that the RPC/ACP read loops keep serving
// cancel/status frames while a slash command (e.g. /compact) is running.
type blockingCompleteProvider struct {
	started chan struct{}
	once    sync.Once
}

func (p *blockingCompleteProvider) Complete(ctx context.Context, _ *synth.CompletionRequest) (*synth.CompletionResponse, error) {
	p.once.Do(func() { close(p.started) })
	<-ctx.Done()
	return nil, ctx.Err()
}

func (p *blockingCompleteProvider) Stream(_ context.Context, _ *synth.CompletionRequest) (<-chan synth.Chunk, error) {
	ch := make(chan synth.Chunk)
	close(ch)
	return ch, nil
}

func (p *blockingCompleteProvider) CallTools(_ context.Context, _ *synth.ToolCallRequest) (*synth.ToolCallResponse, error) {
	return &synth.ToolCallResponse{Content: "ok"}, nil
}

func (p *blockingCompleteProvider) Info() synth.ModelInfo {
	return synth.ModelInfo{Name: "blocking", Provider: "mock"}
}

func newAsyncRPCTestEngine(t *testing.T, provider synth.Provider) *Engine {
	t.Helper()
	ctx := context.Background()
	tmp := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: tmp, DataDir: tmp, Mode: config.ModeBuild})
	eng, err := NewEngine(ctx, cfg, EngineOptions{
		Confirm: func(_ tools.ApprovalPrompt) tools.ApprovalChoice { return tools.ChoiceNo },
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(eng.Close)
	eng.Tree.Append("user", "long question one", "", 0)
	eng.Tree.Append("assistant", "long answer one", "", 0)
	eng.Tree.Append("user", "long question two", "", 0)
	eng.Tree.Append("assistant", "long answer two", "", 0)
	// Compaction only consults the provider when the configured provider is not
	// the offline demo/mock one; point the config at a real provider name while
	// keeping the blocking mock instance as the engine provider.
	eng.metaMu.Lock()
	eng.Cfg.Provider = "openai"
	eng.metaMu.Unlock()
	eng.Provider = provider
	return eng
}

func readRPCResponseMatching(t *testing.T, frames <-chan map[string]any, id float64) map[string]any {
	t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case m, ok := <-frames:
			if !ok {
				t.Fatal("unexpected EOF waiting for RPC response")
			}
			if m["method"] == "event" {
				continue
			}
			if rid, _ := m["id"].(float64); rid == id {
				return m
			}
		case <-deadline:
			t.Fatalf("timeout waiting for RPC response id %v", id)
		}
	}
}

func TestRPCCancelServesWhileCompactRunning(t *testing.T) {
	provider := &blockingCompleteProvider{started: make(chan struct{})}
	eng := newAsyncRPCTestEngine(t, provider)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	errCh := make(chan error, 1)
	go func() {
		errCh <- ServeRPCStream(ctx, eng, inR, outW)
		_ = outW.Close()
	}()
	frames := make(chan map[string]any, 64)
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
			t.Fatalf("write RPC frame: %v", werr)
		}
	}

	write(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "compact", "params": map[string]any{"focus": "test"}})
	select {
	case <-provider.started:
	case <-time.After(5 * time.Second):
		t.Fatal("compact never reached the provider")
	}
	// The read loop must still serve cancel while compact blocks the goroutine.
	write(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "cancel"})
	cancelResp := readRPCResponseMatching(t, frames, 2)
	if res, _ := cancelResp["result"].(map[string]any); res == nil || res["cancelled"] != true {
		t.Fatalf("expected cancel to report cancelled=true, got %+v", cancelResp)
	}
	compactResp := readRPCResponseMatching(t, frames, 1)
	if compactResp == nil {
		t.Fatal("missing compact response after cancel")
	}
	write(map[string]any{"jsonrpc": "2.0", "id": 3, "method": "shutdown"})
	_ = readRPCResponseMatching(t, frames, 3)
	_ = inW.Close()
	if err := <-errCh; err != nil {
		t.Fatalf("ServeRPCStream error: %v", err)
	}
}

func TestACPStatusConcurrentWithRunningCompact(t *testing.T) {
	provider := &blockingCompleteProvider{started: make(chan struct{})}
	eng := newAsyncRPCTestEngine(t, provider)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	errCh := make(chan error, 1)
	go func() {
		errCh <- ServeACPStream(ctx, eng, inR, outW)
		_ = outW.Close()
	}()
	frames := make(chan map[string]any, 128)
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
	waitID := func(id float64) map[string]any {
		t.Helper()
		deadline := time.After(10 * time.Second)
		for {
			select {
			case m, ok := <-frames:
				if !ok {
					t.Fatal("unexpected EOF waiting for ACP frame")
				}
				if rid, _ := m["id"].(float64); rid == id {
					return m
				}
			case <-deadline:
				t.Fatalf("timeout waiting for ACP response id %v", id)
			}
		}
	}

	write(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "session/new", "params": map[string]any{"cwd": eng.Cfg.Cwd}})
	newRes := waitID(1)["result"].(map[string]any)
	sid := newRes["sessionId"].(string)
	write(map[string]any{"jsonrpc": "2.0", "id": 10, "method": "_forge/command", "params": map[string]any{"sessionId": sid, "command": "/compact test"}})
	select {
	case <-provider.started:
	case <-time.After(5 * time.Second):
		t.Fatal("ACP compact never reached the provider")
	}
	write(map[string]any{"jsonrpc": "2.0", "id": 11, "method": "_forge/status", "params": map[string]any{"sessionId": sid}})
	status := waitID(11)
	if status["error"] != nil {
		t.Fatalf("_forge/status failed during compact: %+v", status)
	}
	write(map[string]any{"jsonrpc": "2.0", "id": 12, "method": "session/cancel"})
	if cancelResp := waitID(12); cancelResp["error"] != nil {
		t.Fatalf("session/cancel failed: %+v", cancelResp)
	}
	compactResp := waitID(10)
	if compactResp["error"] != nil {
		t.Fatalf("compact response error: %+v", compactResp)
	}
	write(map[string]any{"jsonrpc": "2.0", "id": 13, "method": "session/cancel"})
	_ = waitID(13)
	_ = inW.Close()
	_ = ctx.Err()
	if err := <-errCh; err != nil {
		t.Fatalf("ServeACPStream error: %v", err)
	}
}
