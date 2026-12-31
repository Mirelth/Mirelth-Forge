package runtime

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
	"github.com/Mirelth/Mirelth-Forge/internal/team"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
)

// TestACPForgeExtensions verifies the Forge-specific ACP surface used by
// Forge Studio: available_commands_update, _forge/command and _forge/status.
func TestACPForgeExtensions(t *testing.T) {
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
	frames := make(chan map[string]any, 512)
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
	nextFrame := func() map[string]any {
		select {
		case m, ok := <-frames:
			if !ok {
				t.Fatal("unexpected EOF waiting for ACP frame")
			}
			return m
		case <-time.After(10 * time.Second):
			t.Fatal("timeout waiting for ACP frame")
			return nil
		}
	}
	waitResp := func(id float64) map[string]any {
		for {
			m := nextFrame()
			if m["method"] == "session/update" {
				updates = append(updates, m)
				continue
			}
			if rid, _ := m["id"].(float64); rid == id {
				return m
			}
		}
	}
	updateOf := func(frame map[string]any) (map[string]any, bool) {
		if frame["method"] != "session/update" {
			return nil, false
		}
		params, _ := frame["params"].(map[string]any)
		upd, _ := params["update"].(map[string]any)
		return upd, upd != nil
	}
	waitUpdate := func(label string, pred func(upd map[string]any) bool) map[string]any {
		for i, m := range updates {
			if upd, ok := updateOf(m); ok && pred(upd) {
				updates = append(updates[:i], updates[i+1:]...)
				return upd
			}
		}
		deadline := time.After(10 * time.Second)
		for {
			select {
			case m, ok := <-frames:
				if !ok {
					t.Fatalf("EOF waiting for update %s", label)
				}
				if upd, ok := updateOf(m); ok && pred(upd) {
					return upd
				}
				if _, ok := updateOf(m); ok {
					updates = append(updates, m)
				}
			case <-deadline:
				t.Fatalf("timeout waiting for update %s", label)
			}
		}
	}

	// 1. initialize advertises the forge extension capabilities.
	write(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": map[string]any{"protocolVersion": 1}})
	initRes := waitResp(1)["result"].(map[string]any)
	meta, _ := initRes["_meta"].(map[string]any)
	forgeMeta, _ := meta["forge"].(map[string]any)
	if forgeMeta == nil || forgeMeta["commands"] != true || forgeMeta["status"] != true {
		t.Fatalf("expected _meta.forge.commands/status=true, got %+v", meta)
	}

	// 2. session/new + _forge/commands advertise the slash-command palette.
	write(map[string]any{"jsonrpc": "2.0", "id": 2, "method": "session/new", "params": map[string]any{"cwd": tmp}})
	newRes := waitResp(2)["result"].(map[string]any)
	sid := newRes["sessionId"].(string)
	cmdUpdate := waitUpdate("available_commands_update after session/new", func(upd map[string]any) bool {
		return upd["sessionUpdate"] == "available_commands_update"
	})
	if adv, _ := cmdUpdate["availableCommands"].([]any); len(adv) == 0 {
		t.Fatalf("available_commands_update must carry the command palette, got %+v", cmdUpdate)
	}
	if acpColonyRunGoal("/colony steer explorer 改方向") {
		t.Fatal("/colony steer must not be treated as a goal launch")
	}
	if acpColonyRunGoal("/colony fix failing tests") != true {
		t.Fatal("/colony <goal> must be treated as a goal launch")
	}
	write(map[string]any{"jsonrpc": "2.0", "id": 20, "method": "_forge/commands", "params": map[string]any{"sessionId": sid}})
	cmdRes := waitResp(20)["result"].(map[string]any)
	names := map[string]bool{}
	if arr, ok := cmdRes["commands"].([]any); ok {
		for _, item := range arr {
			if m, ok := item.(map[string]any); ok {
				if name, ok := m["name"].(string); ok {
					names[name] = true
				}
			}
		}
	}
	for _, want := range []string{"colony", "progress", "compact", "help"} {
		if !names[want] {
			t.Fatalf("_forge/commands missing %q; got keys=%v", want, names)
		}
	}

	// 3. _forge/command runs /help and returns its output.
	write(map[string]any{"jsonrpc": "2.0", "id": 3, "method": "_forge/command", "params": map[string]any{"sessionId": sid, "command": "/help"}})
	helpRes := waitResp(3)["result"].(map[string]any)
	if out, _ := helpRes["output"].(string); strings.TrimSpace(out) == "" {
		t.Fatalf("expected non-empty /help output, got %+v", helpRes)
	}
	if helpRes["quit"] == true {
		t.Fatalf("/help must not request quit: %+v", helpRes)
	}
	waitUpdate("config_option_update after command", func(upd map[string]any) bool {
		return upd["sessionUpdate"] == "config_option_update"
	})

	// 3b. /colony goal streams progress chunks before the final response.
	write(map[string]any{"jsonrpc": "2.0", "id": 30, "method": "_forge/command", "params": map[string]any{"sessionId": sid, "command": "/colony demo streaming goal"}})
	colonyRes := waitResp(30)["result"].(map[string]any)
	colonyOut, _ := colonyRes["output"].(string)
	if !strings.Contains(colonyOut, "启动蚁群协作") {
		t.Fatalf("expected colony streamed start line in output, got %q", colonyOut)
	}
	foundStartChunk := false
	for i, m := range updates {
		params, _ := m["params"].(map[string]any)
		upd, _ := params["update"].(map[string]any)
		if upd != nil && upd["sessionUpdate"] == "_forge_command_output" {
			chunk, _ := upd["chunk"].(string)
			if strings.Contains(chunk, "启动蚁群协作") {
				foundStartChunk = true
				updates = append(updates[:i], updates[i+1:]...)
				break
			}
		}
	}
	if !foundStartChunk {
		t.Fatalf("expected forge_command_output chunk before colony response, updates=%v", updates)
	}

	// 4. /plan switches mode and emits current_mode_update.
	write(map[string]any{"jsonrpc": "2.0", "id": 4, "method": "_forge/command", "params": map[string]any{"sessionId": sid, "command": "/plan"}})
	waitResp(4)
	if eng.Cfg.Mode != config.ModePlan {
		t.Fatalf("expected mode=plan after /plan, got %s", eng.Cfg.Mode)
	}
	modeUpdate := waitUpdate("current_mode_update", func(upd map[string]any) bool {
		return upd["sessionUpdate"] == "current_mode_update"
	})
	if modeUpdate["currentModeId"] != "plan" {
		t.Fatalf("expected currentModeId=plan, got %+v", modeUpdate)
	}

	// 5. Unknown command returns output instead of crashing the server.
	write(map[string]any{"jsonrpc": "2.0", "id": 5, "method": "_forge/command", "params": map[string]any{"sessionId": sid, "command": "/zzz-no-such-command"}})
	unknownRes := waitResp(5)["result"].(map[string]any)
	if out, _ := unknownRes["output"].(string); strings.TrimSpace(out) == "" {
		t.Fatalf("expected unknown-command feedback, got %+v", unknownRes)
	}

	// 6. _forge/status reports progress ledger, colony board and usage.
	goal := "完成 Forge ACP 扩展"
	if _, err := session.UpdateProgress(eng.Cfg.DataDir, eng.Cfg.Cwd, session.ProgressPatch{
		ActiveGoal: &goal,
		Checklist: []session.ProgressChecklistItem{
			{State: "done", ID: "t1", Text: "接入 _forge/command"},
			{State: "doing", ID: "t2", Text: "接入 _forge/status"},
		},
		AddFindings: []string{"命令面板可用"},
		Status:      "active",
		Trail:       "开始联调",
		Session:     "acp-ext-test",
	}, session.ProgressOptions{}); err != nil {
		t.Fatalf("UpdateProgress: %v", err)
	}
	eng.TeamBoard.StartRun("team-1", "team", "联调扩展")
	eng.TeamBoard.AddWorker(team.WorkerState{ID: "w1", Name: "explorer", Role: "explorer", Task: "扫描仓库", Status: team.StatusRunning})
	eng.TeamBoard.Post("coordinator", "all", "report", "扫描完成")

	write(map[string]any{"jsonrpc": "2.0", "id": 6, "method": "_forge/status", "params": map[string]any{"sessionId": sid}})
	status := waitResp(6)["result"].(map[string]any)
	if status["sessionId"] != sid {
		t.Fatalf("status sessionId mismatch: %+v", status)
	}
	progress, _ := status["progress"].(map[string]any)
	if progress == nil {
		t.Fatalf("expected progress section, got %+v", status)
	}
	if items, _ := progress["checklist"].([]any); len(items) != 2 {
		t.Fatalf("expected 2 checklist items, got %+v", progress["checklist"])
	}
	if goals, _ := progress["activeGoal"].([]any); len(goals) == 0 || goals[0] != goal {
		t.Fatalf("expected activeGoal %q, got %+v", goal, progress["activeGoal"])
	}
	colony, _ := status["colony"].(map[string]any)
	if colony == nil {
		t.Fatalf("expected colony section, got %+v", status)
	}
	if workers, _ := colony["workers"].([]any); len(workers) != 1 {
		t.Fatalf("expected 1 colony worker, got %+v", colony["workers"])
	}
	if msgs, _ := colony["messages"].([]any); len(msgs) != 1 {
		t.Fatalf("expected 1 colony message, got %+v", colony["messages"])
	}
	if usage, _ := status["usage"].(map[string]any); usage == nil || usage["contextLimit"] == nil {
		t.Fatalf("expected usage section, got %+v", status)
	}

	// 7. _forge/status for a wrong sessionId fails with -32002.
	write(map[string]any{"jsonrpc": "2.0", "id": 7, "method": "_forge/status", "params": map[string]any{"sessionId": "no-such-session"}})
	bad := waitResp(7)
	if bad["error"] == nil {
		t.Fatalf("expected error for Unknown sessionId, got %+v", bad)
	}

	// 8. session/prompt must reject an unknown sessionId instead of adopting it.
	write(map[string]any{"jsonrpc": "2.0", "id": 8, "method": "session/prompt", "params": map[string]any{
		"sessionId": "no-such-session",
		"prompt":    []map[string]any{{"type": "text", "text": "hi"}},
	}})
	promptBad := waitResp(8)
	if promptBad["error"] == nil {
		t.Fatalf("expected session/prompt with unknown sessionId to fail, got %+v", promptBad)
	}
	// Notifications without an id must not produce a response frame.
	write(map[string]any{"jsonrpc": "2.0", "method": "_forge/status", "params": map[string]any{"sessionId": sid}})
	write(map[string]any{"jsonrpc": "2.0", "id": 9, "method": "_forge/status", "params": map[string]any{"sessionId": sid}})
	next := waitResp(9)
	if rid, _ := next["id"].(float64); rid != 9 {
		t.Fatalf("expected response id 9, got %+v", next)
	}
}
