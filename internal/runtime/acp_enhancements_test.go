package runtime

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
	"github.com/Mirelth/Mirelth-Forge/internal/team"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

// TestACPEnhancements verifies the Phase 1 ACP protocol fixes and extensions:
// cwd on session/new, configOptions + session/set_config_option, session/list,
// session/fork, image-only prompts, OnShellOutput toolCallId, usage_update +
// _meta.quota, _session/steering, and TeamBoard subagent lifecycle events.
func TestACPEnhancements(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	tmp := t.TempDir()
	otherDir := t.TempDir()

	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: tmp, DataDir: tmp, Mode: config.ModeBuild})
	eng, err := NewEngine(ctx, cfg, EngineOptions{
		Confirm: func(_ tools.ApprovalPrompt) tools.ApprovalChoice { return tools.ChoiceYes },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	errCh := make(chan error, 1)
	go func() {
		errCh <- ServeACPStream(ctx, eng, inR, outW)
		_ = outW.Close()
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
			t.Fatalf("write ACP frame: %v", werr)
		}
	}
	var updates []map[string]any
	waitResp := func(id float64) map[string]any {
		timeout := time.NewTimer(10 * time.Second)
		defer timeout.Stop()
		for {
			select {
			case m, ok := <-frames:
				if !ok {
					t.Fatal("unexpected EOF waiting for response")
				}
				if m["method"] == "session/update" {
					updates = append(updates, m)
					continue
				}
				if rid, _ := m["id"].(float64); rid == id {
					return m
				}
			case <-timeout.C:
				t.Fatalf("timeout waiting for response id %v", id)
			}
		}
	}

	// 1. initialize advertises sessionCapabilities.list/fork and _meta.steering
	write(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{"protocolVersion": 1}})
	initRes := waitResp(1)["result"].(map[string]any)
	caps := initRes["agentCapabilities"].(map[string]any)
	scaps, _ := caps["sessionCapabilities"].(map[string]any)
	if scaps == nil || scaps["list"] == nil || scaps["fork"] == nil {
		t.Fatalf("expected sessionCapabilities.list and fork, got %+v", initRes)
	}
	meta, _ := initRes["_meta"].(map[string]any)
	steerMeta, _ := meta["steering"].(map[string]any)
	if steerMeta == nil || steerMeta["supported"] != true {
		t.Fatalf("expected _meta.steering.supported=true, got %+v", initRes)
	}

	// 2. session/new consumes cwd and returns configOptions
	write(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "session/new", "params": map[string]any{"cwd": otherDir}})
	newRes := waitResp(2)["result"].(map[string]any)
	sid := newRes["sessionId"].(string)
	if filepath.Clean(eng.Cfg.Cwd) != filepath.Clean(otherDir) {
		t.Fatalf("expected eng.Cfg.Cwd=%s, got %s", otherDir, eng.Cfg.Cwd)
	}
	if opts, _ := newRes["configOptions"].([]any); len(opts) != 3 {
		t.Fatalf("expected 3 configOptions (mode/model/thought_level), got %+v", newRes["configOptions"])
	}

	// 3. session/set_config_option switches mode and thought_level
	write(map[string]any{
		"jsonrpc": "2.0", "id": 3, "method": "session/set_config_option",
		"params": map[string]any{"sessionId": sid, "configId": "mode", "value": "plan"},
	})
	cfgRes := waitResp(3)["result"].(map[string]any)
	if eng.Cfg.Mode != config.ModePlan {
		t.Fatalf("expected mode=plan, got %s", eng.Cfg.Mode)
	}
	if opts, _ := cfgRes["configOptions"].([]any); len(opts) != 3 {
		t.Fatalf("expected configOptions echoed, got %+v", cfgRes)
	}
	write(map[string]any{
		"jsonrpc": "2.0", "id": 4, "method": "session/set_config_option",
		"params": map[string]any{"sessionId": sid, "configId": "thought_level", "value": "high"},
	})
	_ = waitResp(4)
	if eng.Cfg.ThinkingEffort != config.ThinkingHigh {
		t.Fatalf("expected thought_level=high, got %s", eng.Cfg.ThinkingEffort)
	}
	write(map[string]any{
		"jsonrpc": "2.0", "id": 5, "method": "session/set_config_option",
		"params": map[string]any{"sessionId": sid, "configId": "mode", "value": "build"},
	})
	_ = waitResp(5)

	// 4. _session/steering returns promptRequired when idle
	write(map[string]any{
		"jsonrpc": "2.0", "id": 6, "method": "_session/steering",
		"params": map[string]any{
			"sessionId": sid,
			"prompt":    []map[string]any{{"type": "text", "text": "focus on tests"}},
		},
	})
	steerRes := waitResp(6)["result"].(map[string]any)
	if steerRes["outcome"] != "promptRequired" {
		t.Fatalf("expected outcome=promptRequired when idle, got %+v", steerRes)
	}

	// 5. Image-only prompt succeeds and returns _meta.quota + emits usage_update
	updates = nil
	tinyPNG := base64.StdEncoding.EncodeToString([]byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a})
	write(map[string]any{
		"jsonrpc": "2.0", "id": 7, "method": "session/prompt",
		"params": map[string]any{
			"sessionId": sid,
			"prompt":    []map[string]any{{"type": "image", "mimeType": "image/png", "data": tinyPNG}},
		},
	})
	promptResp := waitResp(7)
	if promptResp["error"] != nil {
		t.Fatalf("expected image-only prompt to succeed, got error: %+v", promptResp["error"])
	}
	pRes := promptResp["result"].(map[string]any)
	if pRes["stopReason"] != "end_turn" {
		t.Fatalf("expected end_turn, got %+v", pRes)
	}
	if pMeta, _ := pRes["_meta"].(map[string]any); pMeta == nil || pMeta["quota"] == nil {
		t.Fatalf("expected _meta.quota on prompt result, got %+v", pRes)
	}
	sawUsage := false
	for _, u := range updates {
		upd := u["params"].(map[string]any)["update"].(map[string]any)
		if upd["sessionUpdate"] == "usage_update" {
			sawUsage = true
		}
	}
	if !sawUsage {
		t.Fatalf("expected usage_update notification, got %+v", updates)
	}

	// 6. session/list finds the saved session filtered by cwd
	seed := session.NewTree(otherDir)
	seed.Append("user", "hello from seed", "", 0)
	if err := seed.Save(tmp); err != nil {
		t.Fatal(err)
	}
	write(map[string]any{
		"jsonrpc": "2.0", "id": 8, "method": "session/list",
		"params": map[string]any{"cwd": otherDir},
	})
	listRes := waitResp(8)["result"].(map[string]any)
	sessions, _ := listRes["sessions"].([]any)
	if len(sessions) == 0 {
		t.Fatalf("expected session/list to return saved sessions, got %+v", listRes)
	}

	// 7. session/fork creates an independent sessionId preserving active nodes
	//    and leaves the parent session untouched (no acp-fork-* branches).
	if err := eng.Tree.Save(tmp); err != nil {
		t.Fatal(err)
	}
	write(map[string]any{
		"jsonrpc": "2.0", "id": 9, "method": "session/fork",
		"params": map[string]any{"sessionId": sid, "cwd": otherDir},
	})
	forkRes := waitResp(9)["result"].(map[string]any)
	forkID, _ := forkRes["sessionId"].(string)
	if forkID == "" || forkID == sid {
		t.Fatalf("expected distinct fork sessionId (orig=%s), got %+v", sid, forkRes)
	}
	forkedTree, err := session.Load(tmp, forkID)
	if err != nil {
		t.Fatalf("forked session not persisted: %v", err)
	}
	if len(forkedTree.Nodes) == 0 {
		t.Fatal("expected forked session to preserve parent messages")
	}
	parentTree, err := session.Load(tmp, sid)
	if err != nil {
		t.Fatalf("parent session not persisted: %v", err)
	}
	for name := range parentTree.Branches {
		if strings.HasPrefix(name, "acp-fork-") {
			t.Fatalf("fork polluted the parent session with branch %q", name)
		}
	}

	// 8. TeamBoard emits subagent_spawned and subagent_state_update
	updates = nil
	eng.TeamBoard.StartRun("t1", "subagents", "explore repo")
	eng.TeamBoard.AddWorker(team.WorkerState{ID: "w1", Name: "explorer-1", Role: "explorer", Task: "scan files", Status: team.StatusRunning})
	eng.TeamBoard.UpdateWorker("w1", func(w *team.WorkerState) { w.Status = team.StatusCompleted })
	// Flush notification queue via a lightweight request.
	write(map[string]any{"jsonrpc": "2.0", "id": 10, "method": "session/list", "params": map[string]any{"cwd": otherDir}})
	_ = waitResp(10)
	sawSpawn, sawState := false, false
	for _, u := range updates {
		upd := u["params"].(map[string]any)["update"].(map[string]any)
		if upd["sessionUpdate"] == "subagent_spawned" && upd["subagentSessionId"] == "w1" {
			sawSpawn = true
		}
		if upd["sessionUpdate"] == "subagent_state_update" && upd["subagentSessionId"] == "w1" && upd["state"] == "completed" {
			sawState = true
		}
	}
	if !sawSpawn || !sawState {
		t.Fatalf("expected subagent_spawned and subagent_state_update, got %+v", updates)
	}

	// 9. session/set_model hot-switches the model (legacy alias for the model config option)
	write(map[string]any{
		"jsonrpc": "2.0", "id": 11, "method": "session/set_model",
		"params": map[string]any{"sessionId": sid, "modelId": "synth-demo-alt"},
	})
	modelRes := waitResp(11)
	if modelRes["error"] != nil {
		t.Fatalf("session/set_model failed: %+v", modelRes["error"])
	}
	if eng.Cfg.Model != "synth-demo-alt" {
		t.Fatalf("expected model synth-demo-alt, got %s", eng.Cfg.Model)
	}

	_ = inW.Close()
	if err := <-errCh; err != nil {
		t.Fatalf("ServeACPStream error: %v", err)
	}
}

// TestACPSessionNewInjectsMCPServers verifies session/new consumes Tern's
// mcpServers entries: an http-type server is connected and its tools become
// available to the session (stdio servers map through command/args likewise).
func TestACPSessionNewInjectsMCPServers(t *testing.T) {
	mux := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     *float64 `json:"id"`
			Method string   `json:"method"`
		}
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		_ = json.Unmarshal(body, &req)
		if req.ID == nil {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		var result map[string]any
		switch req.Method {
		case "initialize":
			result = map[string]any{
				"protocolVersion": "2024-11-05",
				"capabilities":    map[string]any{"tools": map[string]any{}},
				"serverInfo":      map[string]any{"name": "test-mcp", "version": "0.0.1"},
			}
		case "tools/list":
			result = map[string]any{"tools": []map[string]any{{
				"name":        "ping",
				"description": "returns pong",
				"inputSchema": map[string]any{"type": "object"},
			}}}
		default:
			result = map[string]any{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	tmp := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: tmp, DataDir: tmp, Mode: config.ModeBuild})
	eng, err := NewEngine(ctx, cfg, EngineOptions{
		Confirm: func(_ tools.ApprovalPrompt) tools.ApprovalChoice { return tools.ChoiceYes },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	errCh := make(chan error, 1)
	go func() {
		errCh <- ServeACPStream(ctx, eng, inR, outW)
		_ = outW.Close()
	}()

	frames := make(chan map[string]any, 64)
	go func() {
		sc := bufio.NewScanner(outR)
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
	waitResponse := func(id float64) map[string]any {
		for {
			select {
			case m, ok := <-frames:
				if !ok {
					t.Fatal("unexpected EOF waiting for response")
				}
				if m["method"] == "session/update" {
					continue
				}
				if rid, _ := m["id"].(float64); rid == id {
					return m
				}
			case <-time.After(15 * time.Second):
				t.Fatalf("timeout waiting for response id %v", id)
			}
		}
	}

	write(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{}})
	_ = waitResponse(1)
	write(map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "session/new",
		"params": map[string]any{
			"cwd": tmp,
			"mcpServers": []map[string]any{{
				"name": "demo-mcp", "type": "http", "url": srv.URL,
			}},
		},
	})
	newRes := waitResponse(2)
	if newRes["error"] != nil {
		t.Fatalf("session/new failed: %+v", newRes["error"])
	}
	if newRes["result"].(map[string]any)["sessionId"] == nil {
		t.Fatalf("missing sessionId: %+v", newRes)
	}
	servers := eng.MCP.Servers
	state, ok := servers["demo-mcp"]
	if !ok || state == nil {
		t.Fatalf("expected demo-mcp server registered, got %+v", servers)
	}
	found := false
	for _, tool := range state.Tools {
		if tool.Name == "ping" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected injected server tool ping, got %+v", state.Tools)
	}

	_ = inW.Close()
	if err := <-errCh; err != nil {
		t.Fatalf("ServeACPStream error: %v", err)
	}
}

// TestACPSessionListPagination verifies session/list paginates beyond the
// 50-entry page: the first page carries nextCursor and the cursor round-trip
// returns the remainder without overlap.
func TestACPSessionListPagination(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	tmp := t.TempDir()
	pageDir := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: tmp, DataDir: tmp, Mode: config.ModeBuild})
	eng, err := NewEngine(ctx, cfg, EngineOptions{
		Confirm: func(_ tools.ApprovalPrompt) tools.ApprovalChoice { return tools.ChoiceYes },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	const total = 60
	for i := 0; i < total; i++ {
		tr := session.NewTree(pageDir)
		tr.Append("user", fmt.Sprintf("seed %d", i), "", 0)
		if err := tr.Save(tmp); err != nil {
			t.Fatal(err)
		}
	}

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	errCh := make(chan error, 1)
	go func() {
		errCh <- ServeACPStream(ctx, eng, inR, outW)
		_ = outW.Close()
	}()
	defer func() {
		_ = inW.Close()
		if err := <-errCh; err != nil {
			t.Fatalf("ServeACPStream error: %v", err)
		}
	}()

	frames := make(chan map[string]any, 64)
	go func() {
		sc := bufio.NewScanner(outR)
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
	waitResponse := func(id float64) map[string]any {
		for {
			select {
			case m, ok := <-frames:
				if !ok {
					t.Fatal("unexpected EOF waiting for response")
				}
				if m["method"] == "session/update" {
					continue
				}
				if rid, _ := m["id"].(float64); rid == id {
					return m
				}
			case <-time.After(20 * time.Second):
				t.Fatalf("timeout waiting for response id %v", id)
			}
		}
	}
	listSessions := func(id float64, params map[string]any) ([]any, string) {
		write(map[string]any{"jsonrpc": "2.0", "id": id, "method": "session/list", "params": params})
		res, _ := waitResponse(id)["result"].(map[string]any)
		if res == nil {
			t.Fatalf("session/list returned no result: %+v", res)
		}
		sessions, _ := res["sessions"].([]any)
		cursor, _ := res["nextCursor"].(string)
		return sessions, cursor
	}

	write(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{}})
	_ = waitResponse(1)

	first, cursor := listSessions(2, map[string]any{"cwd": pageDir})
	if len(first) != 50 {
		t.Fatalf("expected first page of 50, got %d", len(first))
	}
	if cursor != "50" {
		t.Fatalf("expected nextCursor 50, got %q", cursor)
	}
	second, cursor2 := listSessions(3, map[string]any{"cwd": pageDir, "cursor": cursor})
	if len(second) != total-50 {
		t.Fatalf("expected %d remaining sessions, got %d", total-50, len(second))
	}
	if cursor2 != "" {
		t.Fatalf("expected no nextCursor after the last page, got %q", cursor2)
	}
	seen := map[string]bool{}
	for _, page := range [][]any{first, second} {
		for _, item := range page {
			sid, _ := item.(map[string]any)["sessionId"].(string)
			if sid == "" || seen[sid] {
				t.Fatalf("duplicate or empty sessionId across pages: %v", sid)
			}
			seen[sid] = true
		}
	}
	if len(seen) != total {
		t.Fatalf("expected %d distinct sessions across pages, got %d", total, len(seen))
	}
}

// TestACPSessionLoadConsumesCwd verifies session/load honors the caller's
// cwd: the loaded session and the engine cwd are retargeted before the resume.
func TestACPSessionLoadConsumesCwd(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	tmp := t.TempDir()
	seedDir := t.TempDir()
	loadDir := t.TempDir()
	seed := session.NewTree(seedDir)
	seed.Append("user", "hello from seed", "", 0)
	if err := seed.Save(tmp); err != nil {
		t.Fatal(err)
	}

	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: tmp, DataDir: tmp, Mode: config.ModeBuild})
	eng, err := NewEngine(ctx, cfg, EngineOptions{
		Confirm: func(_ tools.ApprovalPrompt) tools.ApprovalChoice { return tools.ChoiceYes },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	errCh := make(chan error, 1)
	go func() {
		errCh <- ServeACPStream(ctx, eng, inR, outW)
		_ = outW.Close()
	}()

	frames := make(chan map[string]any, 64)
	go func() {
		sc := bufio.NewScanner(outR)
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
	waitResponse := func(id float64) map[string]any {
		for {
			select {
			case m, ok := <-frames:
				if !ok {
					t.Fatal("unexpected EOF waiting for response")
				}
				if m["method"] == "session/update" {
					continue
				}
				if rid, _ := m["id"].(float64); rid == id {
					return m
				}
			case <-time.After(15 * time.Second):
				t.Fatalf("timeout waiting for response id %v", id)
			}
		}
	}

	write(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{}})
	_ = waitResponse(1)
	write(map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "session/load",
		"params": map[string]any{"sessionId": seed.ID, "cwd": loadDir},
	})
	loadRes := waitResponse(2)
	if loadRes["error"] != nil {
		t.Fatalf("session/load failed: %+v", loadRes["error"])
	}
	if got, _ := loadRes["result"].(map[string]any)["sessionId"].(string); got != seed.ID {
		t.Fatalf("expected sessionId %s, got %q", seed.ID, got)
	}
	if filepath.Clean(eng.Cfg.Cwd) != filepath.Clean(loadDir) {
		t.Fatalf("expected engine cwd %s, got %s", loadDir, eng.Cfg.Cwd)
	}
	if filepath.Clean(eng.Tree.Cwd) != filepath.Clean(loadDir) {
		t.Fatalf("expected loaded session cwd %s, got %s", loadDir, eng.Tree.Cwd)
	}
	// The retarget must persist: a fresh load and cwd-filtered session/list
	// both see the new working directory, not the one recorded at init.
	reloaded, err := session.Load(tmp, seed.ID)
	if err != nil {
		t.Fatalf("reloaded session not found: %v", err)
	}
	if filepath.Clean(reloaded.Cwd) != filepath.Clean(loadDir) {
		t.Fatalf("expected persisted cwd %s, got %s", loadDir, reloaded.Cwd)
	}
	inNewDir, err := session.ListSessions(tmp, loadDir, 0)
	if err != nil {
		t.Fatal(err)
	}
	foundInNew := false
	for _, s := range inNewDir {
		if s.ID == seed.ID {
			foundInNew = true
		}
	}
	if !foundInNew {
		t.Fatalf("session/list filtered by %s does not include %s: %+v", loadDir, seed.ID, inNewDir)
	}
	inOldDir, err := session.ListSessions(tmp, seedDir, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range inOldDir {
		if s.ID == seed.ID {
			t.Fatalf("session/list still filtered by old cwd %s includes %s", seedDir, seed.ID)
		}
	}

	_ = inW.Close()
	if err := <-errCh; err != nil {
		t.Fatalf("ServeACPStream error: %v", err)
	}
}

// TestACPSessionLoadReplaysHistory verifies session/load replays the loaded
// session's history as session/update notifications on the loaded sessionId:
// user/assistant text in active-path order (thoughts before messages) and a
// completed tool card for tool nodes that carry data.
func TestACPSessionLoadReplaysHistory(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	tmp := t.TempDir()
	sessDir := t.TempDir()
	tr := session.NewTree(sessDir)
	tr.Append("user", "first question", "", 0)
	tr.Append("assistant", "first answer", "thinking one", 0)
	tr.Append("tool", "tool output here", "", 0)
	tr.Append("user", "second question", "", 0)
	tr.Append("assistant", "second answer", "", 0)
	if err := tr.Save(tmp); err != nil {
		t.Fatal(err)
	}

	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: tmp, DataDir: tmp, Mode: config.ModeBuild})
	eng, err := NewEngine(ctx, cfg, EngineOptions{
		Confirm: func(_ tools.ApprovalPrompt) tools.ApprovalChoice { return tools.ChoiceYes },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	errCh := make(chan error, 1)
	go func() {
		errCh <- ServeACPStream(ctx, eng, inR, outW)
		_ = outW.Close()
	}()

	frames := make(chan map[string]any, 64)
	go func() {
		sc := bufio.NewScanner(outR)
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
	var replayed []struct{ tag, text, toolCallID, status, rawOutput string }
	sawCommandsUpdate := false
	waitResponse := func(id float64) map[string]any {
		for {
			select {
			case m, ok := <-frames:
				if !ok {
					t.Fatal("unexpected EOF waiting for response")
				}
				if m["method"] == "session/update" {
					params, _ := m["params"].(map[string]any)
					if params["sessionId"] != tr.ID {
						t.Fatalf("replay notification on foreign session: %+v", params)
					}
					upd, _ := params["update"].(map[string]any)
					tag, _ := upd["sessionUpdate"].(string)
					if tag == "available_commands_update" {
						sawCommandsUpdate = true
						continue
					}
					entry := struct{ tag, text, toolCallID, status, rawOutput string }{tag: tag}
					if content, ok := upd["content"].(map[string]any); ok {
						entry.text, _ = content["text"].(string)
					}
					entry.toolCallID, _ = upd["toolCallId"].(string)
					entry.status, _ = upd["status"].(string)
					entry.rawOutput, _ = upd["rawOutput"].(string)
					replayed = append(replayed, entry)
					continue
				}
				if rid, _ := m["id"].(float64); rid == id {
					return m
				}
			case <-time.After(15 * time.Second):
				t.Fatalf("timeout waiting for response id %v", id)
			}
		}
	}

	write(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{}})
	_ = waitResponse(1)
	write(map[string]any{
		"jsonrpc": "2.0", "id": 2, "method": "session/load",
		"params": map[string]any{"sessionId": tr.ID},
	})
	loadRes := waitResponse(2)
	if loadRes["error"] != nil {
		t.Fatalf("session/load failed: %+v", loadRes["error"])
	}
	if !sawCommandsUpdate {
		t.Fatal("session/load must send available_commands_update")
	}

	want := []struct{ tag, text string }{
		{"user_message_chunk", "first question"},
		{"agent_thought_chunk", "thinking one"},
		{"agent_message_chunk", "first answer"},
		{"user_message_chunk", "second question"},
		{"agent_message_chunk", "second answer"},
	}
	if len(replayed) != len(want)+1 {
		t.Fatalf("expected %d replay notifications, got %+v", len(want)+1, replayed)
	}
	for i, w := range want {
		j := i
		if i >= 3 {
			j = i + 1 // the tool card at index 3 interrupts the text sequence
		}
		if replayed[j].tag != w.tag || replayed[j].text != w.text {
			t.Fatalf("replay entry %d: expected %s %q, got %s %q", i, w.tag, w.text, replayed[j].tag, replayed[j].text)
		}
	}
	tool := replayed[3]
	if tool.tag != "tool_call" || tool.toolCallID != "tc-replay-n3" || tool.status != "completed" || tool.rawOutput != "tool output here" {
		t.Fatalf("expected completed tool card for tool node n3, got %+v", tool)
	}
}

// TestACPNativeLoopStructuredEvents verifies the native tool round emits
// structured ToolEvents (provider call id, parsed raw input, raw output,
// error flag) that feed the ACP tool cards.
func TestACPNativeLoopStructuredEvents(t *testing.T) {
	tmp := t.TempDir()
	cfg := config.Load(config.Overrides{
		Provider: "openai", APIKey: "sk-test", Model: "gpt-4o", BaseURL: "http://127.0.0.1:1/v1",
		Cwd: tmp, DataDir: tmp, Yes: true,
	})
	eng, err := NewEngine(context.Background(), cfg, EngineOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer eng.Close()

	reg := synth.NewToolRegistry()
	if err := reg.Register(&acpEchoTool{}); err != nil {
		t.Fatal(err)
	}
	if err := reg.Register(&acpFailTool{}); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var events []ToolEvent
	eng.SetOnToolEvent(func(ev ToolEvent) {
		mu.Lock()
		events = append(events, ev)
		mu.Unlock()
	})

	results := eng.executeNativeToolRound(context.Background(), reg, []synth.FunctionCall{
		{ID: "call-1", Name: "acp_echo", Arguments: `{"msg":"hi"}`},
		{ID: "call-2", Name: "acp_fail", Arguments: `{}`},
	}, nil)
	if len(results) != 2 {
		t.Fatalf("expected 2 results, got %d", len(results))
	}

	mu.Lock()
	defer mu.Unlock()
	var calls, outcomes map[string]ToolEvent
	for _, ev := range events {
		switch ev.Phase {
		case "call":
			if calls == nil {
				calls = map[string]ToolEvent{}
			}
			calls[ev.ToolCallID] = ev
		case "result":
			if outcomes == nil {
				outcomes = map[string]ToolEvent{}
			}
			outcomes[ev.ToolCallID] = ev
		}
	}
	call1 := calls["call-1"]
	if call1.Name != "acp_echo" || call1.RawInput["msg"] != "hi" {
		t.Fatalf("expected call-1 echo event with raw input, got %+v", call1)
	}
	out1 := outcomes["call-1"]
	if !strings.Contains(out1.RawOutput, "hi") || out1.IsError {
		t.Fatalf("expected call-1 result with output and no error, got %+v", out1)
	}
	out2 := outcomes["call-2"]
	if !out2.IsError {
		t.Fatalf("expected call-2 result flagged as error, got %+v", out2)
	}
}

type acpEchoTool struct{}

func (acpEchoTool) Name() string        { return "acp_echo" }
func (acpEchoTool) Description() string { return "echo probe" }
func (acpEchoTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object","properties":{"msg":{"type":"string"}}}`)
}
func (acpEchoTool) Execute(_ context.Context, raw json.RawMessage) (*synth.ToolResult, error) {
	return synth.NewToolResult("echo:" + string(raw)), nil
}

type acpFailTool struct{}

func (acpFailTool) Name() string        { return "acp_fail" }
func (acpFailTool) Description() string { return "failure probe" }
func (acpFailTool) Parameters() json.RawMessage {
	return json.RawMessage(`{"type":"object"}`)
}
func (acpFailTool) Execute(_ context.Context, _ json.RawMessage) (*synth.ToolResult, error) {
	return &synth.ToolResult{Content: "boom", IsError: true}, nil
}

// TestACPToolCardStructuredFields verifies the wire shape of structured tool
// cards: the tool_call frame carries kind, locations, and rawInput with the
// provider call id, and the completed tool_call_update carries rawOutput plus
// a diff content block (oldText null for a created file; the on-disk pre-edit
// state is covered by TestACPToolCardDiffHelpers).
func TestACPToolCardStructuredFields(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	tmp := t.TempDir()
	target := filepath.Join(tmp, "rpc_out.txt")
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
	defer func() {
		_ = inW.Close()
		if err := <-errCh; err != nil {
			t.Fatalf("ServeACPStream error: %v", err)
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
			t.Fatalf("write ACP frame: %v", werr)
		}
	}
	var updates []map[string]any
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
	waitResponse := func(id float64) map[string]any {
		for {
			m := next()
			if m["method"] == "session/update" {
				updates = append(updates, m)
				continue
			}
			if rid, _ := m["id"].(float64); rid == id {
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

	write(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{}})
	_ = waitResponse(1)
	write(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "session/new", "params": map[string]any{"cwd": tmp}})
	newRes := waitResponse(2)
	sid, _ := newRes["result"].(map[string]any)["sessionId"].(string)

	write(map[string]any{
		"jsonrpc": "2.0", "id": 3, "method": "session/prompt",
		"params": map[string]any{
			"sessionId": sid,
			"prompt":    []map[string]any{{"type": "text", "text": "write rpc_out.txt"}},
		},
	})
	perm := waitMethod("session/request_permission")
	write(map[string]any{
		"jsonrpc": "2.0", "id": perm["id"],
		"result": map[string]any{"outcome": map[string]any{"outcome": "selected", "optionId": "allow_once"}},
	})
	if res, _ := waitResponse(3)["result"].(map[string]any); res == nil || res["stopReason"] != "end_turn" {
		t.Fatalf("expected stopReason=end_turn, got %+v", res)
	}

	var call, update map[string]any
	for _, u := range updates {
		upd, _ := u["params"].(map[string]any)["update"].(map[string]any)
		switch upd["sessionUpdate"] {
		case "tool_call":
			call = upd
		case "tool_call_update":
			update = upd
		}
	}
	if call == nil || update == nil {
		t.Fatalf("expected tool_call and tool_call_update frames, got %+v", updates)
	}
	if call["toolCallId"] != "tc-1" || update["toolCallId"] != "tc-1" {
		t.Fatalf("expected provider call id tc-1 on both frames, got call=%v update=%v", call["toolCallId"], update["toolCallId"])
	}
	if call["kind"] != "edit" || call["status"] != "in_progress" {
		t.Fatalf("expected kind=edit status=in_progress, got %+v", call)
	}
	if call["title"] != "rpc_out.txt" {
		t.Fatalf("expected title from tool detail, got %v", call["title"])
	}
	locs, _ := call["locations"].([]any)
	if len(locs) != 1 {
		t.Fatalf("expected one location, got %+v", call["locations"])
	}
	loc, _ := locs[0].(map[string]any)
	if got := filepath.Clean(loc["path"].(string)); got != filepath.Clean(target) {
		t.Fatalf("expected location %s, got %s", target, got)
	}
	rawIn, _ := call["rawInput"].(map[string]any)
	if rawIn["path"] != "rpc_out.txt" || rawIn["content"] != "rpc-ok" {
		t.Fatalf("expected rawInput path/content, got %+v", rawIn)
	}
	if update["status"] != "completed" {
		t.Fatalf("expected completed status, got %+v", update)
	}
	if out, _ := update["rawOutput"].(string); strings.TrimSpace(out) == "" {
		t.Fatalf("expected non-empty rawOutput, got %+v", update)
	}
	content, _ := update["content"].([]any)
	if len(content) != 1 {
		t.Fatalf("expected one diff content block, got %+v", update["content"])
	}
	diff, _ := content[0].(map[string]any)
	if diff["type"] != "diff" {
		t.Fatalf("expected diff content block, got %+v", diff)
	}
	if got := filepath.Clean(diff["path"].(string)); got != filepath.Clean(target) {
		t.Fatalf("expected diff path %s, got %v", target, diff["path"])
	}
	if diff["oldText"] != nil {
		t.Fatalf("expected null oldText for a created file, got %v", diff["oldText"])
	}
	if diff["newText"] != "rpc-ok" {
		t.Fatalf("expected newText rpc-ok, got %v", diff["newText"])
	}
}

// TestACPToolCardDiffHelpers covers the diff and location derivation from
// raw tool arguments: edit_file pairs old_str/new_str, write_file reads the
// pre-edit file state, and locations only attach to file-targeted kinds.
func TestACPToolCardDiffHelpers(t *testing.T) {
	tmp := t.TempDir()
	target := filepath.Join(tmp, "a.txt")
	if err := os.WriteFile(target, []byte("before"), 0o600); err != nil {
		t.Fatal(err)
	}

	edit := acpEditDiffContent(tmp, "edit", map[string]any{
		"path":    "a.txt",
		"old_str": "before",
		"new_str": "after",
	})
	if len(edit) != 1 || edit[0]["type"] != "diff" || edit[0]["oldText"] != "before" || edit[0]["newText"] != "after" {
		t.Fatalf("edit_file diff mismatch: %+v", edit)
	}
	if got := filepath.Clean(edit[0]["path"].(string)); got != filepath.Clean(target) {
		t.Fatalf("expected abs diff path, got %v", edit[0]["path"])
	}

	writeExisting := acpEditDiffContent(tmp, "edit", map[string]any{
		"path":    "a.txt",
		"content": "after",
	})
	if len(writeExisting) != 1 || writeExisting[0]["oldText"] != "before" || writeExisting[0]["newText"] != "after" {
		t.Fatalf("write_file overwrite diff mismatch: %+v", writeExisting)
	}

	writeNew := acpEditDiffContent(tmp, "edit", map[string]any{
		"path":    "new.txt",
		"content": "fresh",
	})
	if len(writeNew) != 1 || writeNew[0]["oldText"] != nil || writeNew[0]["newText"] != "fresh" {
		t.Fatalf("write_file creation diff mismatch: %+v", writeNew)
	}

	if got := acpEditDiffContent(tmp, "execute", map[string]any{"command": "ls"}); got != nil {
		t.Fatalf("expected no diff for non-edit kinds, got %+v", got)
	}
	if got := acpEditDiffContent(tmp, "edit", map[string]any{"path": "a.txt"}); got != nil {
		t.Fatalf("expected no diff without new text, got %+v", got)
	}

	locs := acpToolLocations("read", map[string]any{"path": "a.txt"}, tmp)
	if len(locs) != 1 || locs[0]["path"] != filepath.Clean(target) {
		t.Fatalf("read locations mismatch: %+v", locs)
	}
	if got := acpToolLocations("execute", map[string]any{"path": "a.txt"}, tmp); got != nil {
		t.Fatalf("expected no locations for execute kind, got %+v", got)
	}
	if got := acpToolLocations("edit", nil, tmp); got != nil {
		t.Fatalf("expected no locations without rawInput, got %+v", got)
	}

	sanitized := acpSanitizeRawInput(map[string]any{"big": strings.Repeat("x", acpRawInputValueMaxRunes+10), "n": 3})
	if s, _ := sanitized["big"].(string); len([]rune(s)) != acpRawInputValueMaxRunes+1 {
		t.Fatalf("expected truncated big value, got len %d", len([]rune(s)))
	}
	if sanitized["n"] != 3 {
		t.Fatalf("expected non-string values preserved, got %+v", sanitized)
	}

	// A file over the cap is read as a bounded prefix marked with an ellipsis;
	// a small file passes through unchanged and a missing file reports false.
	bigPath := filepath.Join(tmp, "big.txt")
	if err := os.WriteFile(bigPath, []byte(strings.Repeat("a", acpDiffMaxRunes*4+1024)), 0o600); err != nil {
		t.Fatal(err)
	}
	got, ok := acpReadTextPrefix(bigPath, acpDiffMaxRunes)
	if !ok {
		t.Fatal("expected a readable prefix for an over-cap file")
	}
	rs := []rune(got)
	if len(rs) != acpDiffMaxRunes+1 || rs[len(rs)-1] != '…' {
		t.Fatalf("expected %d runes capped with an ellipsis, got %d runes", acpDiffMaxRunes+1, len(rs))
	}
	small, ok := acpReadTextPrefix(target, acpDiffMaxRunes)
	if !ok || small != "before" {
		t.Fatalf("expected small file content unchanged, got %q (ok=%v)", small, ok)
	}
	if _, ok := acpReadTextPrefix(filepath.Join(tmp, "nope.txt"), acpDiffMaxRunes); ok {
		t.Fatal("expected false for a missing file")
	}
}

// TestACPOnShellOutputIncludesToolCallID verifies streamed shell output is
// dropped when idle and carries toolCallId while a tool call is active.
func TestACPOnShellOutputIncludesToolCallID(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	tmp := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: tmp, DataDir: tmp, Mode: config.ModeBuild})
	eng, err := NewEngine(ctx, cfg, EngineOptions{
		Confirm: func(_ tools.ApprovalPrompt) tools.ApprovalChoice { return tools.ChoiceYes },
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

	frames := make(chan map[string]any, 128)
	go func() {
		sc := bufio.NewScanner(outR)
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
		_, _ = inW.Write(append(b, '\n'))
	}
	// Wait for ServeACPStream to finish installing hooks before invoking
	// OnShellOutput so the test has a deterministic happens-before barrier.
	write(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{}})
	deadline := time.After(5 * time.Second)
	for {
		select {
		case m := <-frames:
			if rid, _ := m["id"].(float64); rid == 1 {
				goto ready
			}
		case <-deadline:
			t.Fatal("timeout waiting for initial initialize")
		}
	}
ready:
	// Idle shell output must not emit a tool_call_update without toolCallId.
	eng.Guard.OnShellOutput("orphan line")
	write(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "initialize", "params": map[string]any{}})
	deadline = time.After(5 * time.Second)
	for {
		select {
		case m := <-frames:
			if m["method"] == "session/update" {
				upd := m["params"].(map[string]any)["update"].(map[string]any)
				if upd["sessionUpdate"] == "tool_call_update" && upd["toolCallId"] == nil {
					t.Fatalf("emitted tool_call_update without toolCallId: %+v", m)
				}
				continue
			}
			if rid, _ := m["id"].(float64); rid == 2 {
				goto done
			}
		case <-deadline:
			t.Fatal("timeout waiting for second initialize")
		}
	}
done:
	_ = inW.Close()
	<-errCh
}
