package runtime

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

type rpcFrame struct {
	JSONRPC string          `json:"jsonrpc,omitempty"`
	ID      any             `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

type rpcResponse struct {
	JSONRPC string    `json:"jsonrpc"`
	ID      any       `json:"id,omitempty"`
	Result  any       `json:"result,omitempty"`
	Error   *rpcError `json:"error,omitempty"`
}

type rpcServerRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      string `json:"id"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcNotification struct {
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

// ServeRPC runs a headless newline-delimited JSON-RPC 2.0 server over stdio so
// editors (Neovim, VSCode, Zed) and outer orchestrators can drive Forge without ports.
func ServeRPC(ctx context.Context, cfg config.Config) int {
	eng, err := NewEngine(ctx, cfg, EngineOptions{
		Confirm: func(_ tools.ApprovalPrompt) tools.ApprovalChoice { return tools.ChoiceNo },
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "RPC 初始化失败：%v\n", err)
		return 1
	}
	defer eng.Close()
	if err := ServeRPCStream(ctx, eng, os.Stdin, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "RPC 错误：%v\n", err)
		return 1
	}
	return 0
}

// ServeRPCStream serves full-duplex JSON-RPC 2.0 requests over arbitrary reader/writer
// pairs, supporting streaming events, bidirectional approval/request, and cancel.
func ServeRPCStream(ctx context.Context, eng *Engine, r io.Reader, w io.Writer) error {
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
	notify := func(event string, data any) {
		sendJSON(rpcNotification{
			JSONRPC: "2.0",
			Method:  "event",
			Params: map[string]any{
				"type": event,
				"data": data,
			},
		})
	}

	var (
		stateMu                sync.Mutex
		clientSupportsApproval bool
		clientReqSeq           int
		pendingClientReqs      = map[string]chan rpcFrame{}
		activeTurnCancel       context.CancelFunc
		activeTurnAbort        chan struct{}
		activeTurnSeq          int
		readerClosed           bool
		activeTurnWG           sync.WaitGroup
	)
	quitCh := make(chan struct{})
	var quitOnce sync.Once
	requestQuit := func() { quitOnce.Do(func() { close(quitCh) }) }
	eofCh := make(chan struct{})

	closePendingClientReqs := func(cancelActive bool) {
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
			notify("shell_output", map[string]any{"line": line})
		}
		eng.Guard.Confirm = func(req tools.ApprovalPrompt) tools.ApprovalChoice {
			stateMu.Lock()
			enabled := clientSupportsApproval && !readerClosed
			if !enabled {
				stateMu.Unlock()
				if origConfirm != nil {
					return origConfirm(req)
				}
				return tools.ChoiceNo
			}
			clientReqSeq++
			reqID := fmt.Sprintf("approval-%d", clientReqSeq)
			ch := make(chan rpcFrame, 1)
			pendingClientReqs[reqID] = ch
			abortCh := activeTurnAbort
			stateMu.Unlock()

			cleanup := func() {
				stateMu.Lock()
				delete(pendingClientReqs, reqID)
				stateMu.Unlock()
			}

			var rulePayload any
			if req.Rule != nil {
				rulePayload = map[string]any{
					"tool":    req.Rule.Tool,
					"pattern": req.Rule.Pattern,
					"label":   req.Rule.Label,
				}
			}
			sendJSON(rpcServerRequest{
				JSONRPC: "2.0",
				ID:      reqID,
				Method:  "approval/request",
				Params: map[string]any{
					"tool":    req.ToolName,
					"detail":  req.Detail,
					"preview": req.Preview,
					"rule":    rulePayload,
				},
			})

			select {
			case resp, ok := <-ch:
				if !ok {
					return tools.ChoiceNo
				}
				if resp.Error != nil {
					return tools.ChoiceNo
				}
				var res struct {
					Choice string `json:"choice"`
				}
				if json.Unmarshal(resp.Result, &res) != nil {
					return tools.ChoiceNo
				}
				switch strings.ToLower(strings.TrimSpace(res.Choice)) {
				case "y", "yes":
					return tools.ChoiceYes
				case "a", "always":
					return tools.ChoiceAlways
				case "s", "save", "persist":
					return tools.ChoicePersist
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

	eng.SetHeadlessNotifier(func(notice string) {
		if strings.TrimSpace(notice) != "" {
			notify("notification", map[string]any{"text": notice})
		}
	})
	defer eng.SetHeadlessNotifier(nil)

	var pendingImages []string
	var imgMu sync.Mutex
	lineCh := make(chan string)
	scanDone := make(chan error, 1)
	go func() {
		defer close(lineCh)
		sc := bufio.NewScanner(r)
		sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
		for sc.Scan() {
			select {
			case lineCh <- sc.Text():
			case <-quitCh:
				scanDone <- sc.Err()
				return
			case <-ctx.Done():
				scanDone <- sc.Err()
				return
			}
		}
		scanDone <- sc.Err()
	}()
	closeScannerReader := func() {
		if c, ok := r.(io.Closer); ok && r != os.Stdin {
			_ = c.Close()
		}
	}
	for {
		var text string
		select {
		case <-quitCh:
			closeScannerReader()
			closePendingClientReqs(true)
			activeTurnWG.Wait()
			return nil
		case <-ctx.Done():
			closeScannerReader()
			closePendingClientReqs(true)
			activeTurnWG.Wait()
			return nil
		case line, ok := <-lineCh:
			if !ok {
				closePendingClientReqs(true)
				activeTurnWG.Wait()
				return <-scanDone
			}
			text = line
		}
		if ctx.Err() != nil {
			break
		}
		line := strings.TrimSpace(text)
		if line == "" {
			continue
		}
		var frame rpcFrame
		if err := json.Unmarshal([]byte(line), &frame); err != nil {
			sendJSON(rpcResponse{JSONRPC: "2.0", Error: &rpcError{Code: -32700, Message: "invalid JSON: " + err.Error()}})
			continue
		}

		// Client response to a server-initiated request (e.g. approval/request)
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
			var p struct {
				Capabilities struct {
					Approval bool `json:"approval"`
				} `json:"capabilities"`
				MaxTurns int `json:"maxTurns"`
			}
			if len(frame.Params) > 0 {
				_ = json.Unmarshal(frame.Params, &p)
			}
			stateMu.Lock()
			if p.Capabilities.Approval {
				clientSupportsApproval = true
			}
			stateMu.Unlock()
			if p.MaxTurns > 0 {
				n := p.MaxTurns
				if n > 500 {
					n = 500
				}
				eng.Cfg.MaxTurns = n
				_ = eng.RebuildAgent()
			}
			sendJSON(rpcResponse{
				JSONRPC: "2.0",
				ID:      frame.ID,
				Result: map[string]any{
					"service":      "forge",
					"synthVersion": synth.Version,
					"provider":     eng.Cfg.Provider,
					"model":        eng.Cfg.Model,
					"mode":         eng.Cfg.Mode,
					"maxTurns":     eng.Cfg.MaxTurns,
					"sessionId":    eng.Tree.ID,
					"branch":       eng.Tree.CurrentBranch,
					"cwd":          eng.Cfg.Cwd,
					"capabilities": map[string]any{
						"bidirectionalApproval": true,
						"cancel":                true,
						"streaming":             true,
					},
				},
			})
		case "status":
			sid, branch, head := eng.Tree.SnapshotMeta()
			u := eng.UsageSnapshot()
			sendJSON(rpcResponse{
				JSONRPC: "2.0",
				ID:      frame.ID,
				Result: map[string]any{
					"sessionId": sid,
					"branch":    branch,
					"headId":    head,
					"mode":      eng.Cfg.Mode,
					"usage":     u,
					"todos":     eng.Todos.List(),
					"tasks":     eng.Tasks.List(),
				},
			})
		case "steer", "_session/steering":
			var p struct {
				Text string `json:"text"`
			}
			_ = json.Unmarshal(frame.Params, &p)
			if strings.TrimSpace(p.Text) == "" {
				sendJSON(rpcResponse{JSONRPC: "2.0", ID: frame.ID, Error: &rpcError{Code: -32602, Message: "missing params.text"}})
				continue
			}
			stateMu.Lock()
			running := activeTurnCancel != nil
			stateMu.Unlock()
			if !running {
				sendJSON(rpcResponse{JSONRPC: "2.0", ID: frame.ID, Result: map[string]any{"outcome": "promptRequired"}})
				continue
			}
			eng.InterruptToolAndSteer(p.Text)
			sendJSON(rpcResponse{JSONRPC: "2.0", ID: frame.ID, Result: map[string]any{"outcome": "injected"}})
		case "cancel":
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
			cancelled := false
			if cancel != nil {
				cancel()
				cancelled = true
			}
			sendJSON(rpcResponse{
				JSONRPC: "2.0",
				ID:      frame.ID,
				Result:  map[string]any{"cancelled": cancelled},
			})
		case "prompt":
			var p struct {
				Text   string   `json:"text"`
				Images []string `json:"images"`
			}
			_ = json.Unmarshal(frame.Params, &p)
			if strings.TrimSpace(p.Text) == "" {
				sendJSON(rpcResponse{JSONRPC: "2.0", ID: frame.ID, Error: &rpcError{Code: -32602, Message: "missing params.text"}})
				continue
			}
			stateMu.Lock()
			if activeTurnCancel != nil {
				stateMu.Unlock()
				sendJSON(rpcResponse{JSONRPC: "2.0", ID: frame.ID, Error: &rpcError{Code: -32001, Message: "a prompt turn is already in progress"}})
				continue
			}
			turnCtx, turnCancel := context.WithCancel(ctx)
			abortCh := make(chan struct{})
			activeTurnSeq++
			turnSeq := activeTurnSeq
			activeTurnCancel = turnCancel
			activeTurnAbort = abortCh
			activeTurnWG.Add(1)
			stateMu.Unlock()

			reqID := frame.ID
			go func() {
				defer activeTurnWG.Done()
				var finishOnce sync.Once
				finish := func() {
					finishOnce.Do(func() {
						turnCancel()
						stateMu.Lock()
						if activeTurnSeq == turnSeq {
							activeTurnCancel = nil
							if activeTurnAbort == abortCh {
								close(abortCh)
								activeTurnAbort = nil
							}
						}
						stateMu.Unlock()
					})
				}
				defer finish()

				out, err := eng.RunTurn(turnCtx, p.Text, p.Images,
					func(tok string) { notify("token", map[string]any{"text": tok}) },
					func(th string) { notify("thought", map[string]any{"text": th}) },
					func(kind, detail string) { notify("tool_"+kind, map[string]any{"detail": detail}) },
				)
				// Release the busy flag before replying so a client that sends
				// the next prompt immediately after reading the response does
				// not race with this goroutine's cleanup.
				finish()
				if err != nil {
					data := map[string]any{"truncated": true, "reason": err.Error()}
					if out != nil {
						data["answer"] = out.Answer
						data["reasoning"] = out.Reasoning
						data["toolCalls"] = out.ToolCalls
						data["snapshotId"] = out.SnapshotID
					}
					sendJSON(rpcResponse{JSONRPC: "2.0", ID: reqID, Error: &rpcError{Code: -32000, Message: err.Error(), Data: data}})
					return
				}
				sendJSON(rpcResponse{
					JSONRPC: "2.0",
					ID:      reqID,
					Result: map[string]any{
						"answer":     out.Answer,
						"reasoning":  out.Reasoning,
						"snapshotId": out.SnapshotID,
						"toolCalls":  out.ToolCalls,
						"usage":      eng.UsageSnapshot(),
					},
				})
			}()
		case "slash":
			stateMu.Lock()
			if activeTurnCancel != nil {
				stateMu.Unlock()
				if frame.ID != nil {
					sendJSON(rpcResponse{JSONRPC: "2.0", ID: frame.ID, Error: &rpcError{Code: -32001, Message: "cannot run slash while a prompt turn is in progress"}})
				}
				continue
			}
			var p struct {
				Command string `json:"command"`
			}
			_ = json.Unmarshal(frame.Params, &p)
			turnCtx, turnCancel := context.WithCancel(ctx)
			abortCh := make(chan struct{})
			activeTurnSeq++
			turnSeq := activeTurnSeq
			activeTurnCancel = turnCancel
			activeTurnAbort = abortCh
			activeTurnWG.Add(1)
			stateMu.Unlock()

			reqID := frame.ID
			go func() {
				defer activeTurnWG.Done()
				releaseTurnSlot := func() {
					stateMu.Lock()
					if activeTurnSeq == turnSeq {
						activeTurnCancel = nil
						if activeTurnAbort == abortCh {
							close(abortCh)
							activeTurnAbort = nil
						}
					}
					stateMu.Unlock()
				}
				var finishOnce sync.Once
				finish := func() {
					finishOnce.Do(func() {
						turnCancel()
						releaseTurnSlot()
					})
				}
				defer finish()
				imgMu.Lock()
				out, quit := ExecuteSlash(turnCtx, eng, p.Command, &pendingImages)
				imgMu.Unlock()
				b, merr := json.Marshal(rpcResponse{
					JSONRPC: "2.0",
					ID:      reqID,
					Result:  map[string]any{"output": out, "quit": quit},
				})
				if merr != nil {
					finish()
					return
				}
				writeMu.Lock()
				releaseTurnSlot()
				_, _ = w.Write(append(b, '\n'))
				writeMu.Unlock()
				if quit {
					requestQuit()
				}
			}()
		case "compact":
			stateMu.Lock()
			if activeTurnCancel != nil {
				stateMu.Unlock()
				if frame.ID != nil {
					sendJSON(rpcResponse{JSONRPC: "2.0", ID: frame.ID, Error: &rpcError{Code: -32001, Message: "cannot compact while a prompt turn is in progress"}})
				}
				continue
			}
			var p struct {
				Focus string `json:"focus"`
			}
			_ = json.Unmarshal(frame.Params, &p)
			turnCtx, turnCancel := context.WithCancel(ctx)
			abortCh := make(chan struct{})
			activeTurnSeq++
			turnSeq := activeTurnSeq
			activeTurnCancel = turnCancel
			activeTurnAbort = abortCh
			activeTurnWG.Add(1)
			stateMu.Unlock()

			reqID := frame.ID
			go func() {
				defer activeTurnWG.Done()
				releaseTurnSlot := func() {
					stateMu.Lock()
					if activeTurnSeq == turnSeq {
						activeTurnCancel = nil
						if activeTurnAbort == abortCh {
							close(abortCh)
							activeTurnAbort = nil
						}
					}
					stateMu.Unlock()
				}
				var finishOnce sync.Once
				finish := func() {
					finishOnce.Do(func() {
						turnCancel()
						releaseTurnSlot()
					})
				}
				defer finish()
				summary, n, saved, err := eng.Compact(turnCtx, p.Focus)
				resp := rpcResponse{JSONRPC: "2.0", ID: reqID}
				if err != nil {
					resp.Error = &rpcError{Code: -32000, Message: err.Error()}
				} else {
					resp.Result = map[string]any{"summary": summary, "compactedNodes": n, "savedTokens": saved}
				}
				b, merr := json.Marshal(resp)
				if merr != nil {
					finish()
					return
				}
				writeMu.Lock()
				releaseTurnSlot()
				_, _ = w.Write(append(b, '\n'))
				writeMu.Unlock()
			}()
		case "shutdown":
			closePendingClientReqs(true)
			activeTurnWG.Wait()
			_ = eng.Tree.Save(eng.Cfg.DataDir)
			sendJSON(rpcResponse{JSONRPC: "2.0", ID: frame.ID, Result: map[string]any{"ok": true}})
			return nil
		default:
			sendJSON(rpcResponse{JSONRPC: "2.0", ID: frame.ID, Error: &rpcError{Code: -32601, Message: "unknown method: " + frame.Method}})
		}
	}
	closePendingClientReqs(true)
	activeTurnWG.Wait()
	return nil
}
