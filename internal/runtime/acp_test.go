package runtime

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
)

func TestServeACPLifecyclePermissionAndCancel(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	tmp := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: tmp, DataDir: tmp, Mode: config.ModeBuild})
	eng, err := NewEngine(ctx, cfg, EngineOptions{
		Confirm: func(_ tools.ApprovalPrompt) tools.ApprovalChoice { return tools.ChoiceNo },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()
	eng.Provider = &scriptedRPCProvider{}
	if err := eng.RebuildAgent(); err != nil {
		t.Fatal(err)
	}

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	errCh := make(chan error, 1)
	go func() {
		errCh <- ServeACPStream(ctx, eng, inR, outW)
		_ = outW.Close()
	}()

	writeMsg := func(v any) {
		b, _ := json.Marshal(v)
		_, _ = inW.Write(append(b, '\n'))
	}

	// The reader must never block on unread notifications: outR is an unbuffered
	// pipe, so a stalled reader stalls ServeACPStream's stdout writes and delays
	// response frames. Frames are queued under a mutex and the test is woken up.
	var (
		frameMu    sync.Mutex
		frameWake  = make(chan struct{}, 1)
		pending    []map[string]any
		updates    []map[string]any
		readerDone bool
		readerErr  error
	)
	wake := func() {
		select {
		case frameWake <- struct{}{}:
		default:
		}
	}
	go func() {
		sc := bufio.NewScanner(outR)
		for sc.Scan() {
			var m map[string]any
			if json.Unmarshal(sc.Bytes(), &m) != nil {
				continue
			}
			frameMu.Lock()
			if m["method"] == "session/update" {
				updates = append(updates, m)
			} else {
				pending = append(pending, m)
			}
			frameMu.Unlock()
			wake()
		}
		frameMu.Lock()
		readerDone = true
		readerErr = sc.Err()
		frameMu.Unlock()
		wake()
	}()

	nextFrame := func() map[string]any {
		timeout := time.NewTimer(10 * time.Second) // tolerate heavy parallel package load
		defer timeout.Stop()
		for {
			frameMu.Lock()
			if len(pending) > 0 {
				m := pending[0]
				pending = pending[1:]
				frameMu.Unlock()
				return m
			}
			done, rerr := readerDone, readerErr
			frameMu.Unlock()
			if done {
				if rerr != nil {
					t.Fatalf("unexpected EOF reading ACP frames: %v", rerr)
				}
				t.Fatal("unexpected EOF reading ACP frames")
			}
			select {
			case <-frameWake:
			case <-timeout.C:
				t.Fatal("timeout waiting for ACP frame")
			}
		}
	}

	updateCount := func() int {
		frameMu.Lock()
		defer frameMu.Unlock()
		return len(updates)
	}

	// 1. initialize
	writeMsg(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{"protocolVersion": 1}})
	initResp := nextFrame()
	if res, _ := initResp["result"].(map[string]any); res == nil || res["protocolVersion"] != float64(1) {
		t.Fatalf("unexpected ACP initialize response: %+v", initResp)
	}

	// 2. session/new
	writeMsg(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "session/new", "params": map[string]any{"cwd": tmp}})
	newResp := nextFrame()
	sid, _ := newResp["result"].(map[string]any)["sessionId"].(string)
	if sid == "" {
		t.Fatalf("missing sessionId in session/new: %+v", newResp)
	}

	// 3. session/set_mode -> plan -> build
	writeMsg(map[string]any{"jsonrpc": "2.0", "id": 3, "method": "session/set_mode", "params": map[string]any{"sessionId": sid, "modeId": "plan"}})
	_ = nextFrame()
	writeMsg(map[string]any{"jsonrpc": "2.0", "id": 4, "method": "session/set_mode", "params": map[string]any{"sessionId": sid, "modeId": "build"}})
	_ = nextFrame()

	// 4. session/prompt triggers permission request -> allow_once -> file written + end_turn
	writeMsg(map[string]any{
		"jsonrpc": "2.0", "id": 5, "method": "session/prompt",
		"params": map[string]any{
			"sessionId": sid,
			"prompt":    []map[string]any{{"type": "text", "text": "write rpc_out.txt"}},
		},
	})
	permReq := nextFrame()
	if permReq["method"] != "session/request_permission" {
		t.Fatalf("expected session/request_permission, got %+v", permReq)
	}
	writeMsg(map[string]any{
		"jsonrpc": "2.0", "id": permReq["id"],
		"result": map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": "allow_once"}},
	})
	pResp := nextFrame()
	if res, _ := pResp["result"].(map[string]any); res == nil || res["stopReason"] != "end_turn" {
		t.Fatalf("expected stopReason=end_turn, got %+v", pResp)
	}
	if raw, rerr := os.ReadFile(filepath.Join(tmp, "rpc_out.txt")); rerr != nil || string(raw) != "rpc-ok" {
		t.Fatalf("expected rpc_out.txt created via ACP permission, got raw=%q err=%v", string(raw), rerr)
	}
	if updateCount() == 0 {
		t.Fatal("expected streaming session/update notifications")
	}

	// 5. session/cancel while permission pending unblocks cleanly with stopReason=cancelled
	_ = os.Remove(filepath.Join(tmp, "rpc_out.txt"))
	writeMsg(map[string]any{
		"jsonrpc": "2.0", "id": 6, "method": "session/prompt",
		"params": map[string]any{
			"sessionId": sid,
			"prompt":    []map[string]any{{"type": "text", "text": "write again"}},
		},
	})
	permReq2 := nextFrame() // permission request for the second prompt
	if permReq2["method"] != "session/request_permission" {
		t.Fatalf("expected session/request_permission for second prompt, got %+v", permReq2)
	}
	writeMsg(map[string]any{"jsonrpc": "2.0", "method": "session/cancel", "params": map[string]any{"sessionId": sid}})
	cResp := nextFrame()
	if res, _ := cResp["result"].(map[string]any); res == nil || res["stopReason"] != "cancelled" {
		t.Fatalf("expected stopReason=cancelled after session/cancel, got %+v", cResp)
	}

	_ = inW.Close()
	if err := <-errCh; err != nil {
		t.Fatalf("ServeACPStream returned error: %v", err)
	}
}
