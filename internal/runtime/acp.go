package runtime

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
	forgeversion "github.com/Mirelth/Mirelth-Forge/internal/version"
)

// ServeACP runs a standard Agent Client Protocol (ACP) JSON-RPC 2.0 server over stdio
// compatible with Zed, JetBrains, Neovim, and external ACP orchestrators.
func ServeACP(ctx context.Context, cfg config.Config) int {
	cfg.PromptSurface = "acp"
	eng, err := NewEngine(ctx, cfg, EngineOptions{
		Confirm: func(_ tools.ApprovalPrompt) tools.ApprovalChoice { return tools.ChoiceNo },
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "ACP 初始化失败：%v\n", err)
		return 1
	}
	defer eng.Close()
	if err := ServeACPStream(ctx, eng, os.Stdin, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "ACP 错误：%v\n", err)
		return 1
	}
	return 0
}

type acpContentBlock struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	Data     string `json:"data,omitempty"`
	MimeType string `json:"mimeType,omitempty"`
	URI      string `json:"uri,omitempty"`
	Name     string `json:"name,omitempty"`
	Resource *struct {
		URI  string `json:"uri,omitempty"`
		Text string `json:"text,omitempty"`
	} `json:"resource,omitempty"`
}

func acpExtractPrompt(blocks []acpContentBlock, tempDir string) (promptText string, imagePaths []string, tempCleanup []string) {
	var parts []string
	for i, b := range blocks {
		switch b.Type {
		case "text":
			if strings.TrimSpace(b.Text) != "" {
				parts = append(parts, b.Text)
			}
		case "resource":
			if b.Resource != nil && strings.TrimSpace(b.Resource.Text) != "" {
				parts = append(parts, fmt.Sprintf("<resource uri=%q>\n%s\n</resource>", b.Resource.URI, b.Resource.Text))
			} else if b.URI != "" {
				parts = append(parts, fmt.Sprintf("[resource: %s]", b.URI))
			}
		case "resource_link":
			if b.URI != "" {
				parts = append(parts, fmt.Sprintf("[resource: %s (%s)]", b.Name, b.URI))
			}
		case "image":
			if b.Data != "" {
				ext := ".png"
				switch strings.ToLower(b.MimeType) {
				case "image/jpeg", "image/jpg":
					ext = ".jpg"
				case "image/webp":
					ext = ".webp"
				case "image/gif":
					ext = ".gif"
				}
				if raw, err := base64.StdEncoding.DecodeString(b.Data); err == nil && len(raw) > 0 {
					_ = os.MkdirAll(tempDir, 0o700)
					dst := filepath.Join(tempDir, fmt.Sprintf("acp-img-%d-%d%s", time.Now().UnixNano(), i, ext))
					if os.WriteFile(dst, raw, 0o600) == nil {
						imagePaths = append(imagePaths, dst)
						tempCleanup = append(tempCleanup, dst)
					}
				}
			}
		}
	}
	return strings.TrimSpace(strings.Join(parts, "\n\n")), imagePaths, tempCleanup
}

func acpModesPayload(mode config.Mode) map[string]any {
	return map[string]any{
		"currentModeId": string(mode),
		"availableModes": []map[string]any{
			{"id": string(config.ModeBuild), "name": "Build", "description": "Full read/write & tool execution with snapshots"},
			{"id": string(config.ModePlan), "name": "Plan", "description": "Read-only analysis and planning mode"},
			{"id": string(config.ModeAsk), "name": "Ask", "description": "Read-only Q&A mode"},
			{"id": string(config.ModeAuto), "name": "Auto", "description": "Autonomous read/write mode with auto-approved tools and snapshots"},
		},
	}
}

// ServeACPStream serves full-duplex ACP JSON-RPC 2.0 over arbitrary reader/writer streams.
func ServeACPStream(ctx context.Context, eng *Engine, r io.Reader, w io.Writer) error {
	var writeMu sync.Mutex
	sendJSON := func(v any) {
		b, err := json.Marshal(v)
		if err != nil {
			return
		}
		writeMu.Lock()
		_, _ = w.Write(append(b, '\n'))
		writeMu.Unlock()
	}
	sendSessionUpdate := func(sessionID string, update map[string]any) {
		sendJSON(rpcNotification{
			JSONRPC: "2.0",
			Method:  "session/update",
			Params: map[string]any{
				"sessionId": sessionID,
				"update":    update,
			},
		})
	}

	var (
		stateMu           sync.Mutex
		clientReqSeq      int
		pendingClientReqs = map[string]chan rpcFrame{}
		activeTurnCancel  context.CancelFunc
		activeTurnAbort   chan struct{}
		activeTurnSeq     int
		activeSessionID   = eng.Tree.ID
		readerClosed      bool
		activeTurnWG      sync.WaitGroup
	)
	eofCh := make(chan struct{})

	closePending := func(cancelActive bool) {
		stateMu.Lock()
		if !readerClosed {
			readerClosed = true
			close(eofCh)
		}
		for id, ch := range pendingClientReqs {
			close(ch)
			delete(pendingClientReqs, id)
		}
		cancel := activeTurnCancel
		if cancelActive && activeTurnAbort != nil {
			close(activeTurnAbort)
			activeTurnAbort = nil
		}
		stateMu.Unlock()
		if cancelActive && cancel != nil {
			cancel()
		}
	}

	var origConfirm tools.ConfirmFunc
	var origShellOut func(string)
	if eng.Guard != nil {
		origConfirm = eng.Guard.Confirm
		origShellOut = eng.Guard.OnShellOutput
		eng.Guard.OnShellOutput = func(line string) {
			stateMu.Lock()
			sid := activeSessionID
			stateMu.Unlock()
			sendSessionUpdate(sid, map[string]any{
				"sessionUpdate": "tool_call_update",
				"status":        "in_progress",
				"content": []map[string]any{{
					"type":    "content",
					"content": map[string]any{"type": "text", "text": line},
				}},
			})
		}
		eng.Guard.Confirm = func(req tools.ApprovalPrompt) tools.ApprovalChoice {
			stateMu.Lock()
			if readerClosed {
				stateMu.Unlock()
				return tools.ChoiceNo
			}
			clientReqSeq++
			reqID := fmt.Sprintf("acp-perm-%d", clientReqSeq)
			ch := make(chan rpcFrame, 1)
			pendingClientReqs[reqID] = ch
			abortCh := activeTurnAbort
			sid := activeSessionID
			stateMu.Unlock()

			cleanup := func() {
				stateMu.Lock()
				delete(pendingClientReqs, reqID)
				stateMu.Unlock()
			}

			kind := "edit"
			if req.ToolName == "bash" {
				kind = "execute"
			}
			sendJSON(rpcServerRequest{
				JSONRPC: "2.0",
				ID:      reqID,
				Method:  "session/request_permission",
				Params: map[string]any{
					"sessionId": sid,
					"toolCall": map[string]any{
						"toolCallId": reqID,
						"title":      fmt.Sprintf("%s %s", req.ToolName, req.Detail),
						"kind":       kind,
						"status":     "pending",
						"rawInput":   map[string]any{"tool": req.ToolName, "detail": req.Detail, "preview": req.Preview},
					},
					"options": []map[string]any{
						{"optionId": "allow_once", "name": "Allow once", "kind": "allow_once"},
						{"optionId": "allow_always", "name": "Always allow", "kind": "allow_always"},
						{"optionId": "reject_once", "name": "Reject", "kind": "reject_once"},
					},
				},
			})

			select {
			case resp, ok := <-ch:
				if !ok || resp.Error != nil {
					return tools.ChoiceNo
				}
				var res struct {
					Outcome struct {
						Outcome  string `json:"outcome"`
						OptionID string `json:"optionId"`
					} `json:"outcome"`
				}
				if json.Unmarshal(resp.Result, &res) != nil {
					return tools.ChoiceNo
				}
				if res.Outcome.Outcome == "cancelled" {
					return tools.ChoiceNo
				}
				switch res.Outcome.OptionID {
				case "allow_once":
					return tools.ChoiceYes
				case "allow_always":
					return tools.ChoiceAlways
				default:
					return tools.ChoiceNo
				}
			case <-abortCh:
				cleanup()
				return tools.ChoiceNo
			case <-eofCh:
				cleanup()
				return tools.ChoiceNo
			case <-ctx.Done():
				cleanup()
				return tools.ChoiceNo
			}
		}
		defer func() {
			eng.Guard.Confirm = origConfirm
			eng.Guard.OnShellOutput = origShellOut
		}()
	}

	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for sc.Scan() {
		if ctx.Err() != nil {
			break
		}
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var frame rpcFrame
		if err := json.Unmarshal([]byte(line), &frame); err != nil {
			sendJSON(rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: -32700, Message: "invalid JSON: " + err.Error()}})
			continue
		}

		// Client response to session/request_permission
		if frame.Method == "" && frame.ID != nil {
			key := fmt.Sprintf("%v", frame.ID)
			stateMu.Lock()
			ch := pendingClientReqs[key]
			if ch != nil {
				delete(pendingClientReqs, key)
			}
			stateMu.Unlock()
			if ch != nil {
				ch <- frame
				close(ch)
			}
			continue
		}

		switch frame.Method {
		case "initialize":
			sendJSON(rpcResponse{
				JSONRPC: "2.0",
				ID:      frame.ID,
				Result: map[string]any{
					"protocolVersion": 1,
					"agentInfo": map[string]any{
						"name":    "forge",
						"title":   "Forge (Mirelth-Synth v8.0)",
						"version": forgeversion.Get(),
					},
					"agentCapabilities": map[string]any{
						"loadSession": true,
						"promptCapabilities": map[string]any{
							"image":           true,
							"embeddedContext": true,
						},
					},
				},
			})
		case "session/new":
			stateMu.Lock()
			activeSessionID = eng.Tree.ID
			sid := activeSessionID
			stateMu.Unlock()
			sendJSON(rpcResponse{
				JSONRPC: "2.0",
				ID:      frame.ID,
				Result: map[string]any{
					"sessionId": sid,
					"modes":     acpModesPayload(eng.Cfg.Mode),
				},
			})
		case "session/load":
			var p struct {
				SessionID string `json:"sessionId"`
			}
			_ = json.Unmarshal(frame.Params, &p)
			if strings.TrimSpace(p.SessionID) == "" {
				sendJSON(rpcResponse{JSONRPC: "2.0", ID: frame.ID, Error: &rpcError{Code: -32602, Message: "missing sessionId"}})
				continue
			}
			loaded, lerr := session.Load(eng.Cfg.DataDir, p.SessionID)
			if lerr != nil {
				sendJSON(rpcResponse{JSONRPC: "2.0", ID: frame.ID, Error: &rpcError{Code: -32002, Message: lerr.Error()}})
				continue
			}
			if rerr := eng.ResumeSession(ctx, loaded); rerr != nil {
				sendJSON(rpcResponse{JSONRPC: "2.0", ID: frame.ID, Error: &rpcError{Code: -32000, Message: rerr.Error()}})
				continue
			}
			stateMu.Lock()
			activeSessionID = loaded.ID
			stateMu.Unlock()
			sendJSON(rpcResponse{
				JSONRPC: "2.0",
				ID:      frame.ID,
				Result: map[string]any{
					"sessionId": loaded.ID,
					"modes":     acpModesPayload(eng.Cfg.Mode),
				},
			})
		case "session/set_mode":
			var p struct {
				SessionID string `json:"sessionId"`
				ModeID    string `json:"modeId"`
			}
			_ = json.Unmarshal(frame.Params, &p)
			if !config.Mode(p.ModeID).IsValid() {
				sendJSON(rpcResponse{JSONRPC: "2.0", ID: frame.ID, Error: &rpcError{Code: -32602, Message: "invalid modeId"}})
				continue
			}
			prevMode := eng.Cfg.Mode
			eng.Cfg.Mode = config.Mode(p.ModeID)
			if eng.Cfg.Mode == config.ModeAuto {
				if eng.Guard != nil && eng.Guard.Policy != nil {
					eng.Guard.Policy.SetMode(config.ApprovalNever)
					eng.Cfg.Approval = eng.Guard.Policy.Mode()
				} else {
					eng.Cfg.Approval = config.ApprovalNever
				}
			} else if prevMode == config.ModeAuto {
				if eng.Guard != nil && eng.Guard.Policy != nil {
					eng.Guard.Policy.SetMode(config.ApprovalWrites)
					eng.Cfg.Approval = eng.Guard.Policy.Mode()
				} else {
					eng.Cfg.Approval = config.ApprovalWrites
				}
			}
			_ = eng.RebuildAgent()
			sid := eng.Tree.ID
			if p.SessionID != "" {
				sid = p.SessionID
			}
			sendSessionUpdate(sid, map[string]any{
				"sessionUpdate": "current_mode_update",
				"currentModeId": p.ModeID,
			})
			sendJSON(rpcResponse{JSONRPC: "2.0", ID: frame.ID, Result: map[string]any{}})
		case "session/cancel":
			stateMu.Lock()
			cancel := activeTurnCancel
			if activeTurnAbort != nil {
				close(activeTurnAbort)
				activeTurnAbort = nil
			}
			for id, ch := range pendingClientReqs {
				close(ch)
				delete(pendingClientReqs, id)
			}
			stateMu.Unlock()
			if cancel != nil {
				cancel()
			}
			if frame.ID != nil {
				sendJSON(rpcResponse{JSONRPC: "2.0", ID: frame.ID, Result: map[string]any{}})
			}
		case "session/prompt":
			var p struct {
				SessionID string            `json:"sessionId"`
				Prompt    []acpContentBlock `json:"prompt"`
			}
			_ = json.Unmarshal(frame.Params, &p)
			promptText, imgPaths, cleanupImgs := acpExtractPrompt(p.Prompt, filepath.Join(eng.Cfg.DataDir, "acp-tmp"))
			if promptText == "" {
				for _, fp := range cleanupImgs {
					_ = os.Remove(fp)
				}
				sendJSON(rpcResponse{JSONRPC: "2.0", ID: frame.ID, Error: &rpcError{Code: -32602, Message: "empty prompt"}})
				continue
			}
			stateMu.Lock()
			if activeTurnCancel != nil {
				stateMu.Unlock()
				for _, fp := range cleanupImgs {
					_ = os.Remove(fp)
				}
				sendJSON(rpcResponse{JSONRPC: "2.0", ID: frame.ID, Error: &rpcError{Code: -32001, Message: "a prompt turn is already active"}})
				continue
			}
			turnCtx, turnCancel := context.WithCancel(ctx)
			abortCh := make(chan struct{})
			activeTurnSeq++
			turnSeq := activeTurnSeq
			activeTurnCancel = turnCancel
			activeTurnAbort = abortCh
			sid := activeSessionID
			if p.SessionID != "" {
				sid = p.SessionID
				activeSessionID = sid
			}
			activeTurnWG.Add(1)
			stateMu.Unlock()

			reqID := frame.ID
			go func() {
				defer activeTurnWG.Done()
				// releaseTurnSlot frees the single active-turn slot so the client may
				// start the next prompt. It must happen before the terminal response is
				// written: clients (and tests) may send the next prompt as soon as they
				// observe the response, which would otherwise be rejected as
				// "a prompt turn is already active". The sequence guard keeps a finished
				// turn from clearing the state of a turn that already replaced it.
				releaseTurnSlot := func() {
					stateMu.Lock()
					if activeTurnSeq == turnSeq {
						activeTurnCancel = nil
						if activeTurnAbort == abortCh {
							close(abortCh)
						}
						activeTurnAbort = nil
					}
					stateMu.Unlock()
				}
				var finishOnce sync.Once
				finishTurn := func() {
					finishOnce.Do(func() {
						for _, fp := range cleanupImgs {
							_ = os.Remove(fp)
						}
						turnCancel()
						releaseTurnSlot()
					})
				}
				defer finishTurn()

				// sendFinalResponse releases the turn slot and writes the terminal frame
				// under writeMu, so the response is ordered before any notification of a
				// turn that starts immediately afterwards.
				sendFinalResponse := func(v any) {
					b, merr := json.Marshal(v)
					if merr != nil {
						finishTurn()
						return
					}
					writeMu.Lock()
					releaseTurnSlot()
					_, _ = w.Write(append(b, '\n'))
					writeMu.Unlock()
				}

				toolSeq := 0
				_, err := eng.RunTurn(config.WithLiveStream(turnCtx, true), promptText, imgPaths,
					func(tok string) {
						sendSessionUpdate(sid, map[string]any{
							"sessionUpdate": "agent_message_chunk",
							"content":       map[string]any{"type": "text", "text": tok},
						})
					},
					func(th string) {
						sendSessionUpdate(sid, map[string]any{
							"sessionUpdate": "agent_thought_chunk",
							"content":       map[string]any{"type": "text", "text": th},
						})
					},
					func(kind, detail string) {
						if kind == "call" {
							toolSeq++
							sendSessionUpdate(sid, map[string]any{
								"sessionUpdate": "tool_call",
								"toolCallId":    fmt.Sprintf("tc-%d", toolSeq),
								"title":         detail,
								"status":        "in_progress",
							})
						} else if kind == "result" {
							sendSessionUpdate(sid, map[string]any{
								"sessionUpdate": "tool_call_update",
								"toolCallId":    fmt.Sprintf("tc-%d", toolSeq),
								"status":        "completed",
							})
						}
					},
				)
				cancelled := turnCtx.Err() != nil
				if cancelled {
					sendFinalResponse(rpcResponse{JSONRPC: "2.0", ID: reqID, Result: map[string]any{"stopReason": "cancelled"}})
					return
				}
				if err != nil {
					sendFinalResponse(rpcResponse{JSONRPC: "2.0", ID: reqID, Error: &rpcError{Code: -32000, Message: err.Error()}})
					return
				}
				sendFinalResponse(rpcResponse{JSONRPC: "2.0", ID: reqID, Result: map[string]any{"stopReason": "end_turn"}})
			}()
		default:
			if frame.ID != nil {
				sendJSON(rpcResponse{JSONRPC: "2.0", ID: frame.ID, Error: &rpcError{Code: -32601, Message: "method not found: " + frame.Method}})
			}
		}
	}
	closePending(true)
	activeTurnWG.Wait()
	return sc.Err()
}
