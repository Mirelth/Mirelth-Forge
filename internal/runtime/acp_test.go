package runtime

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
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

// TestACPProtocolGoldenFrames locks the externally visible JSON-RPC contract of
// the ACP server: initialize, the interactive permission boundary, tool-call
// notifications and cancellation. Frames are normalized only for volatile
// values (session ids, request ids, temp paths, version) so any change to the
// wire shape, field names or status vocabulary shows up as a golden diff.
//
// Run with UPDATE_GOLDEN=1 to regenerate testdata/golden/*.json after an
// intentional protocol change.
func TestACPProtocolGoldenFrames(t *testing.T) {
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
	serveErr := make(chan error, 1)
	go func() {
		serveErr <- ServeACPStream(ctx, eng, inR, outW)
		_ = outW.Close()
	}()
	defer func() {
		_ = inW.Close()
		select {
		case <-serveErr:
		case <-time.After(5 * time.Second):
			t.Errorf("ServeACPStream did not exit after stdin EOF")
		}
	}()

	frames := make(chan map[string]any, 256)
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
			t.Fatalf("write request: %v", werr)
		}
	}
	next := func() map[string]any {
		select {
		case m, ok := <-frames:
			if !ok {
				t.Fatal("unexpected EOF reading ACP frames")
			}
			return m
		case <-time.After(10 * time.Second):
			t.Fatal("timeout waiting for ACP frame")
			return nil
		}
	}

	var updates []map[string]any
	waitResponse := func(id float64) map[string]any {
		for {
			m := next()
			if m["method"] == "session/update" {
				updates = append(updates, m)
				continue
			}
			rid, _ := m["id"].(float64)
			if rid == id {
				return m
			}
			t.Fatalf("unexpected frame while waiting for response id %v: %+v", id, m)
		}
	}
	waitMethod := func(method string) map[string]any {
		for {
			m := next()
			if m["method"] == method {
				return m
			}
			if m["method"] == "session/update" {
				updates = append(updates, m)
				continue
			}
			t.Fatalf("unexpected frame while waiting for %s: %+v", method, m)
		}
	}

	// initialize
	write(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{"protocolVersion": 1}})
	assertGoldenFrame(t, "acp_initialize_response.json", waitResponse(1), tmp)

	// session/new
	write(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "session/new", "params": map[string]any{"cwd": tmp}})
	newResp := waitResponse(2)
	assertGoldenFrame(t, "acp_session_new_response.json", newResp, tmp)
	sid, _ := newResp["result"].(map[string]any)["sessionId"].(string)
	if sid == "" {
		t.Fatalf("missing sessionId: %+v", newResp)
	}

	// prompt -> permission boundary, then tool_call / tool_call_update frames
	updates = nil
	write(map[string]any{
		"jsonrpc": "2.0", "id": 3, "method": "session/prompt",
		"params": map[string]any{
			"sessionId": sid,
			"prompt":    []map[string]any{{"type": "text", "text": "write rpc_out.txt"}},
		},
	})
	perm := waitMethod("session/request_permission")
	assertGoldenFrame(t, "acp_permission_request.json", perm, tmp)
	write(map[string]any{
		"jsonrpc": "2.0", "id": perm["id"],
		"result": map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": "allow_once"}},
	})
	promptResp := waitResponse(3)
	if res, _ := promptResp["result"].(map[string]any); res == nil || res["stopReason"] != "end_turn" {
		t.Fatalf("expected stopReason=end_turn, got %+v", promptResp)
	}
	assertGoldenFrame(t, "acp_tool_call_updates.json", filterGoldenToolUpdates(updates), tmp)

	// second prompt cancelled while the permission request is pending
	updates = nil
	write(map[string]any{
		"jsonrpc": "2.0", "id": 4, "method": "session/prompt",
		"params": map[string]any{
			"sessionId": sid,
			"prompt":    []map[string]any{{"type": "text", "text": "write again"}},
		},
	})
	_ = waitMethod("session/request_permission")
	write(map[string]any{"jsonrpc": "2.0", "method": "session/cancel", "params": map[string]any{"sessionId": sid}})
	cancelResp := waitResponse(4)
	assertGoldenFrame(t, "acp_cancel_response.json", cancelResp, tmp)
}

// TestRPCAskUserGoldenFrame locks the ask_user/request frame emitted by the
// RPC bridge that mirrors ACP's interactive surfaces. The ACP server itself
// routes interactive approval through session/request_permission (locked
// above); the structured ask_user tool uses this RPC bridge.
func TestRPCAskUserGoldenFrame(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	tmp := t.TempDir()

	inR, inW := io.Pipe()
	out := make(chan []byte, 4)
	x := newRPCAskIO(inR, goldenChanWriter{ch: out})
	defer func() {
		x.close()
		_ = inW.Close()
	}()
	go func() { _, _ = io.Copy(io.Discard, x.reader) }()

	initFrame, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": 1, "method": "initialize",
		"params": map[string]any{"capabilities": map[string]any{"askUser": true}},
	})
	if _, err := inW.Write(append(initFrame, '\n')); err != nil {
		t.Fatalf("write initialize: %v", err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		x.mu.Lock()
		supported := x.supportsAsk
		x.mu.Unlock()
		if supported {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("initialize capabilities were not observed")
		}
		time.Sleep(time.Millisecond)
	}

	type askOutcome struct {
		resp tools.AskUserResponse
		err  error
	}
	done := make(chan askOutcome, 1)
	go func() {
		resp, err := x.ask(ctx, tools.AskUserRequest{
			Question:      "Which release channel?",
			Options:       []tools.AskUserOption{{Label: "stable", Description: "Production"}, {Label: "beta", Description: "Preview"}},
			AllowFreeText: true,
		})
		done <- askOutcome{resp: resp, err: err}
	}()

	var raw []byte
	select {
	case raw = <-out:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for ask_user/request frame")
	}
	var frame map[string]any
	if err := json.Unmarshal(raw, &frame); err != nil {
		t.Fatalf("decode ask_user/request: %v", err)
	}
	assertGoldenFrame(t, "rpc_ask_user_request.json", frame, tmp)

	id, _ := frame["id"].(string)
	reply, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0", "id": id,
		"result": map[string]any{"answer": "stable", "selectedIndex": 0, "freeText": false},
	})
	if _, err := inW.Write(append(reply, '\n')); err != nil {
		t.Fatalf("write ask_user response: %v", err)
	}
	select {
	case got := <-done:
		if got.err != nil {
			t.Fatalf("ask returned error: %v", got.err)
		}
		if got.resp.Answer != "stable" || got.resp.SelectedIndex != 0 {
			t.Fatalf("unexpected ask response: %+v", got.resp)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for ask_user response")
	}
}

type goldenChanWriter struct{ ch chan []byte }

func (w goldenChanWriter) Write(p []byte) (int, error) {
	w.ch <- append([]byte(nil), p...)
	return len(p), nil
}

// filterGoldenToolUpdates keeps only tool_call / tool_call_update
// notifications, dropping model token chunks that are timing dependent.
func filterGoldenToolUpdates(frames []map[string]any) []any {
	out := make([]any, 0, len(frames))
	for _, frame := range frames {
		params, _ := frame["params"].(map[string]any)
		update, _ := params["update"].(map[string]any)
		switch update["sessionUpdate"] {
		case "tool_call", "tool_call_update":
			out = append(out, frame)
		}
	}
	return out
}

func assertGoldenFrame(t *testing.T, name string, value any, tmpDir string) {
	t.Helper()
	normalized := normalizeGoldenValue(value, "", tmpDir)
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(normalized); err != nil {
		t.Fatalf("marshal golden %s: %v", name, err)
	}
	b := buf.Bytes()
	path := filepath.Join("testdata", "golden", name)
	if os.Getenv("UPDATE_GOLDEN") == "1" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatalf("create golden dir: %v", err)
		}
		if err := os.WriteFile(path, b, 0o644); err != nil {
			t.Fatalf("update golden %s: %v", path, err)
		}
		t.Logf("updated golden %s", path)
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden %s: %v (run UPDATE_GOLDEN=1 go test ./internal/runtime -run Golden)", path, err)
	}
	if string(want) != string(b) {
		t.Fatalf("golden mismatch for %s\n--- got ---\n%s\n--- want ---\n%s", name, b, want)
	}
}

func normalizeGoldenValue(v any, path, tmpDir string) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			child := k
			if path != "" {
				child = path + "." + k
			}
			switch {
			case k == "sessionId":
				out[k] = "<SESSION_ID>"
			case child == "result.agentInfo.version":
				out[k] = "<FORGE_VERSION>"
			default:
				out[k] = normalizeGoldenValue(val, child, tmpDir)
				if k == "path" {
					// File paths carry platform separators; normalize to
					// forward slashes so goldens match on every OS.
					if s, ok := out[k].(string); ok {
						out[k] = strings.ReplaceAll(s, `\`, "/")
					}
				}
			}
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			out[i] = normalizeGoldenValue(item, path, tmpDir)
		}
		return out
	case string:
		return normalizeGoldenString(x, tmpDir)
	default:
		return v
	}
}

func normalizeGoldenString(s, tmpDir string) string {
	switch {
	case strings.HasPrefix(s, "acp-perm-"):
		return "<PERMISSION_ID>"
	case strings.HasPrefix(s, "ask-user-"):
		return "<ASK_USER_ID>"
	case strings.HasPrefix(s, "tc-"):
		return "<TOOL_CALL_ID>"
	}
	if tmpDir == "" {
		return s
	}
	for _, candidate := range []string{tmpDir, filepath.ToSlash(tmpDir), strings.ReplaceAll(tmpDir, `\`, `\\`)} {
		if candidate != "" {
			s = strings.ReplaceAll(s, candidate, "<TMPDIR>")
		}
	}
	return s
}
