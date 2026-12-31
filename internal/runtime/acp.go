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
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/mcpext"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
	"github.com/Mirelth/Mirelth-Forge/internal/snapshot"
	"github.com/Mirelth/Mirelth-Forge/internal/team"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
	forgeversion "github.com/Mirelth/Mirelth-Forge/internal/version"
)

// acpToolCallTracker correlates pre-emitted parallel tool call events with
// their ordered results by ToolCallID while keeping the sequential fallback
// used by providers that omit ids.
type acpToolCallTracker struct {
	activeID string
	diffs    map[string][]map[string]any
	order    []string
	seq      int
}

func (t *acpToolCallTracker) start(id string, makeDiff func() []map[string]any) string {
	id = strings.TrimSpace(id)
	if id == "" {
		t.seq++
		id = fmt.Sprintf("tc-%d", t.seq)
	}
	if t.diffs == nil {
		t.diffs = map[string][]map[string]any{}
	}
	t.activeID = id
	t.diffs[id] = makeDiff()
	t.order = append(t.order, id)
	return id
}

func (t *acpToolCallTracker) finish(id string) (string, []map[string]any) {
	id = strings.TrimSpace(id)
	if id == "" {
		if len(t.order) > 0 {
			id = t.order[0]
		} else {
			id = t.activeID
		}
	}
	var diff []map[string]any
	if id != "" {
		diff = t.diffs[id]
		delete(t.diffs, id)
		for i, pending := range t.order {
			if pending == id {
				t.order = append(t.order[:i], t.order[i+1:]...)
				break
			}
		}
	}
	if t.activeID == id {
		t.activeID = ""
	}
	return id, diff
}

func (t *acpToolCallTracker) reset() {
	t.activeID = ""
	t.diffs = map[string][]map[string]any{}
	t.order = nil
}

// Session-level timeouts for server-initiated client requests.
var (
	acpPermissionTimeout = 5 * time.Minute
	acpAskTimeout        = 5 * time.Minute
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
	stopCron := startHeadlessCronTicker(ctx, eng, nil)
	defer stopCron()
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

type acpKV struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

type acpMCPServer struct {
	Type    string   `json:"type,omitempty"`
	Name    string   `json:"name"`
	Command string   `json:"command,omitempty"`
	Args    []string `json:"args,omitempty"`
	Env     []acpKV  `json:"env,omitempty"`
	URL     string   `json:"url,omitempty"`
	Headers []acpKV  `json:"headers,omitempty"`
}

func acpInjectMCPServers(ctx context.Context, eng *Engine, servers []acpMCPServer) (bool, []error) {
	if eng == nil || eng.MCP == nil || len(servers) == 0 {
		return false, nil
	}
	added := false
	var errs []error
	for _, s := range servers {
		if strings.TrimSpace(s.Name) == "" {
			continue
		}
		sc := mcpext.ServerConfig{
			Command: s.Command,
			Args:    s.Args,
			URL:     s.URL,
			Trust:   "read",
		}
		if len(s.Env) > 0 {
			sc.Env = make(map[string]string, len(s.Env))
			for _, kv := range s.Env {
				if kv.Name != "" {
					sc.Env[kv.Name] = kv.Value
				}
			}
		}
		if len(s.Headers) > 0 {
			sc.Headers = make(map[string]string, len(s.Headers))
			for _, kv := range s.Headers {
				if kv.Name != "" {
					sc.Headers[kv.Name] = kv.Value
				}
			}
		}
		cCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		err := eng.MCP.AddServer(cCtx, s.Name, sc)
		cancel()
		if err != nil {
			errs = append(errs, fmt.Errorf("MCP %s: %w", s.Name, err))
			continue
		}
		added = true
	}
	return added, errs
}

func acpConfigOptionsPayload(cfg config.Config) []map[string]any {
	mode := cfg.Mode
	if !mode.IsValid() {
		mode = config.ModeBuild
	}
	effort := cfg.ThinkingEffort
	if _, ok := config.ParseThinkingEffort(string(effort)); !ok {
		effort = config.ThinkingMedium
	}
	curModel := strings.TrimSpace(cfg.Model)
	if curModel == "" {
		curModel = "synth-demo"
	}
	seen := map[string]bool{curModel: true}
	modelOptions := []map[string]any{
		{"value": curModel, "name": curModel},
	}
	for _, m := range config.SearchCatalog("", cfg.Provider, 24) {
		if m.ID == "" || seen[m.ID] {
			continue
		}
		seen[m.ID] = true
		label := m.Name
		if strings.TrimSpace(label) == "" {
			label = m.ID
		}
		modelOptions = append(modelOptions, map[string]any{"value": m.ID, "name": label})
	}
	return []map[string]any{
		{
			"id":           "mode",
			"name":         "Mode",
			"category":     "mode",
			"type":         "select",
			"currentValue": string(mode),
			"options": []map[string]any{
				{"value": string(config.ModeBuild), "name": "Build"},
				{"value": string(config.ModePlan), "name": "Plan"},
				{"value": string(config.ModeAsk), "name": "Ask"},
				{"value": string(config.ModeAuto), "name": "Auto"},
			},
		},
		{
			"id":           "model",
			"name":         "Model",
			"category":     "model",
			"type":         "select",
			"currentValue": curModel,
			"options":      modelOptions,
		},
		{
			"id":           "thought_level",
			"name":         "Thinking Level",
			"category":     "thought_level",
			"type":         "select",
			"currentValue": string(effort),
			"options": []map[string]any{
				{"value": string(config.ThinkingOff), "name": "Off"},
				{"value": string(config.ThinkingLow), "name": "Low"},
				{"value": string(config.ThinkingMedium), "name": "Medium"},
				{"value": string(config.ThinkingHigh), "name": "High"},
			},
		},
	}
}

func acpToolKind(name string) string {
	low := strings.ToLower(strings.TrimSpace(name))
	switch {
	case strings.Contains(low, "read") || low == "cat" || low == "stat" || low == "list_dir":
		return "read"
	case strings.Contains(low, "write") || strings.Contains(low, "edit") || strings.Contains(low, "patch") || strings.Contains(low, "apply"):
		return "edit"
	case strings.Contains(low, "delete") || strings.Contains(low, "remove") || low == "rm":
		return "delete"
	case low == "bash" || low == "shell" || low == "exec" || low == "run_code" || strings.Contains(low, "terminal"):
		return "execute"
	case strings.Contains(low, "search") || strings.Contains(low, "grep") || strings.Contains(low, "glob") || strings.Contains(low, "find"):
		return "search"
	case strings.Contains(low, "fetch") || strings.Contains(low, "browser") || strings.Contains(low, "http"):
		return "fetch"
	case strings.Contains(low, "plan") || strings.Contains(low, "think"):
		return "think"
	default:
		return "other"
	}
}

func acpToolLocations(kind string, rawInput map[string]any, cwd string) []map[string]any {
	switch kind {
	case "read", "edit", "delete":
	default:
		return nil
	}
	if len(rawInput) == 0 {
		return nil
	}
	p, ok := acpArgString(rawInput, "path", "file_path")
	if !ok {
		return nil
	}
	p = strings.TrimSpace(p)
	if p == "" || strings.ContainsAny(p, "\r\n") {
		return nil
	}
	return []map[string]any{{"path": acpAbsPath(cwd, p)}}
}

// acpEditDiffContent builds the ACP diff content block for file-editing tool
// calls. edit_file carries old_str/new_str directly; write_file's old text is
// read from the file's current on-disk state (null when the file does not
// exist yet, which clients render as a creation).
func acpEditDiffContent(cwd, kind string, rawInput map[string]any) []map[string]any {
	if kind != "edit" || len(rawInput) == 0 {
		return nil
	}
	path, ok := acpArgString(rawInput, "path", "file_path")
	if !ok {
		return nil
	}
	path = strings.TrimSpace(path)
	if path == "" || strings.ContainsAny(path, "\r\n") {
		return nil
	}
	newText, hasNew := acpArgString(rawInput, "new_str", "content")
	if !hasNew {
		return nil
	}
	var oldText any
	if old, present := rawInput["old_str"]; present {
		s, isStr := old.(string)
		if !isStr {
			return nil
		}
		oldText = acpTruncateRunes(s, acpDiffMaxRunes)
	} else if abs, err := security.ResolveWithin(cwd, path); err == nil {
		if text, ok := acpReadTextPrefix(abs, acpDiffMaxRunes); ok {
			oldText = text
		}
	}
	return []map[string]any{{
		"type":    "diff",
		"path":    acpAbsPath(cwd, path),
		"oldText": oldText,
		"newText": acpTruncateRunes(newText, acpDiffMaxRunes),
	}}
}

func acpArgString(rawInput map[string]any, keys ...string) (string, bool) {
	for _, k := range keys {
		if v, ok := rawInput[k]; ok {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				return s, true
			}
		}
	}
	return "", false
}

func acpAbsPath(cwd, p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	if abs, err := security.ResolveWithin(cwd, p); err == nil {
		return abs
	}
	return filepath.Clean(filepath.Join(cwd, p))
}

func acpTruncateRunes(s string, maxRunes int) string {
	rs := []rune(s)
	if len(rs) <= maxRunes {
		return s
	}
	return string(rs[:maxRunes]) + "…"
}

// acpReadTextPrefix reads at most maxRunes runes from the start of a file
// without loading the whole file into memory. It reports false when the file
// cannot be opened (callers treat that as "no previous content"), and marks
// over-cap content with a trailing ellipsis.
func acpReadTextPrefix(path string, maxRunes int) (string, bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", false
	}
	defer f.Close()
	maxBytes := int64(maxRunes)*4 + 8
	raw, rerr := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if rerr != nil {
		return "", false
	}
	truncated := len(raw) > int(maxBytes)
	if truncated {
		raw = raw[:maxBytes]
	}
	s := acpTruncateRunes(string(raw), maxRunes)
	if truncated && !strings.HasSuffix(s, "…") {
		s += "…"
	}
	return s, true
}

func acpSanitizeRawInput(rawInput map[string]any) map[string]any {
	if len(rawInput) == 0 {
		return nil
	}
	out := make(map[string]any, len(rawInput))
	for k, v := range rawInput {
		if s, ok := v.(string); ok {
			out[k] = acpTruncateRunes(s, acpRawInputValueMaxRunes)
			continue
		}
		out[k] = v
	}
	return out
}

const (
	acpDiffMaxRunes          = 128 * 1024
	acpRawOutputMaxRunes     = 32 * 1024
	acpRawInputValueMaxRunes = 4 * 1024
)

func acpQuotaMeta(st UsageStats, model string) map[string]any {
	total := st.InputTokens + st.OutputTokens
	tc := map[string]any{
		"totalTokens":       total,
		"inputTokens":       st.InputTokens,
		"cachedInputTokens": st.CacheReadTokens,
		"outputTokens":      st.OutputTokens,
	}
	return map[string]any{
		"token_count": tc,
		"model_usage": []map[string]any{
			{"model": model, "token_count": map[string]any{"totalTokens": total}},
		},
	}
}

// acpReplaySessionUpdates replays a loaded session's history as
// session/update notifications on its own sessionId. Tern clears its
// transcript before session/load and rebuilds it from these notifications
// (forked sessions reopen through the same path), so user and assistant text
// must arrive in active-path order; tool nodes replay as completed cards
// when they carry data.
func acpReplaySessionUpdates(sid string, t *session.Tree, send func(string, map[string]any)) {
	for _, n := range t.ActivePath() {
		switch strings.TrimSpace(n.Role) {
		case "user":
			if text := strings.TrimSpace(n.Content); text != "" {
				send(sid, map[string]any{
					"sessionUpdate": "user_message_chunk",
					"content":       map[string]any{"type": "text", "text": text},
				})
			}
		case "assistant":
			if thought := strings.TrimSpace(n.Reasoning); thought != "" {
				send(sid, map[string]any{
					"sessionUpdate": "agent_thought_chunk",
					"content":       map[string]any{"type": "text", "text": thought},
				})
			}
			if text := strings.TrimSpace(n.Content); text != "" {
				send(sid, map[string]any{
					"sessionUpdate": "agent_message_chunk",
					"content":       map[string]any{"type": "text", "text": text},
				})
			}
		case "tool":
			text := strings.TrimSpace(n.Content)
			if text == "" {
				continue
			}
			title := strings.TrimSpace(strings.SplitN(text, "\n", 2)[0])
			if title == "" {
				title = "tool"
			}
			if rs := []rune(title); len(rs) > 80 {
				title = string(rs[:79]) + "…"
			}
			send(sid, map[string]any{
				"sessionUpdate": "tool_call",
				"toolCallId":    fmt.Sprintf("tc-replay-%s", n.ID),
				"title":         title,
				"kind":          "other",
				"status":        "completed",
				"rawOutput":     acpTruncateRunes(text, acpRawOutputMaxRunes),
			})
		}
	}
}

func acpModeSwitch(eng *Engine, next config.Mode) {
	eng.metaMu.Lock()
	defer eng.metaMu.Unlock()
	prevMode := eng.Cfg.Mode
	eng.Cfg.Mode = next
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
		supportsAsk       bool
		toolState         acpToolCallTracker
		seenSubagents     = map[string]team.WorkerStatus{}
		readerClosed      bool
		activeTurnWG      sync.WaitGroup
	)
	eofCh := make(chan struct{})

	eng.SetOnToolEvent(func(ev ToolEvent) {
		cwd := eng.Cfg.Cwd
		stateMu.Lock()
		sid := activeSessionID
		switch ev.Phase {
		case "call":
			tk := acpToolKind(ev.Name)
			// The diff snapshot is taken before the tool executes, so
			// write_file's old text is the file's current on-disk state.
			// Parallel read-only batches pre-emit several calls, so keep each
			// call's diff keyed by ToolCallID for the matching result.
			id := toolState.start(ev.ToolCallID, func() []map[string]any {
				return acpEditDiffContent(cwd, tk, ev.RawInput)
			})
			stateMu.Unlock()
			title := strings.TrimSpace(ev.Detail)
			if title == "" {
				title = ev.Name
			}
			update := map[string]any{
				"sessionUpdate": "tool_call",
				"toolCallId":    id,
				"title":         title,
				"kind":          tk,
				"status":        "in_progress",
			}
			if sanitized := acpSanitizeRawInput(ev.RawInput); sanitized != nil {
				update["rawInput"] = sanitized
			}
			if locs := acpToolLocations(tk, ev.RawInput, cwd); len(locs) > 0 {
				update["locations"] = locs
			}
			sendSessionUpdate(sid, update)
		case "result":
			id, diff := toolState.finish(ev.ToolCallID)
			stateMu.Unlock()
			if id == "" {
				return
			}
			status := "completed"
			if ev.IsError {
				status = "failed"
			}
			update := map[string]any{
				"sessionUpdate": "tool_call_update",
				"toolCallId":    id,
				"status":        status,
			}
			if out := strings.TrimSpace(ev.RawOutput); out != "" {
				update["rawOutput"] = acpTruncateRunes(out, acpRawOutputMaxRunes)
			}
			if len(diff) > 0 {
				update["content"] = diff
			}
			sendSessionUpdate(sid, update)
		case "progress":
			// Per-tool completion progress arrives before the ordered result
			// batch; ACP cards update on the matching "result" event.
			stateMu.Unlock()
		default:
			stateMu.Unlock()
		}
	})
	defer eng.SetOnToolEvent(nil)

	if eng.TeamBoard != nil {
		eng.TeamBoard.SetOnUpdate(func(snap team.BoardSnapshot) {
			type pendingSub struct {
				event string
				w     team.WorkerState
			}
			var events []pendingSub
			stateMu.Lock()
			sid := activeSessionID
			for _, w := range snap.Workers {
				prev, seen := seenSubagents[w.ID]
				if !seen {
					seenSubagents[w.ID] = w.Status
					events = append(events, pendingSub{event: "spawned", w: w})
					if w.Status == team.StatusCompleted || w.Status == team.StatusFailed || w.Status == team.StatusCancelled {
						events = append(events, pendingSub{event: "state", w: w})
					}
					continue
				}
				if prev != w.Status {
					seenSubagents[w.ID] = w.Status
					if w.Status == team.StatusCompleted || w.Status == team.StatusFailed || w.Status == team.StatusCancelled {
						events = append(events, pendingSub{event: "state", w: w})
					}
				}
			}
			stateMu.Unlock()
			for _, ev := range events {
				if ev.event == "spawned" {
					sendSessionUpdate(sid, map[string]any{
						"sessionUpdate":     "subagent_spawned",
						"subagentSessionId": ev.w.ID,
						"name":              ev.w.Name,
						"task":              ev.w.Task,
					})
				} else {
					state := string(ev.w.Status)
					sendSessionUpdate(sid, map[string]any{
						"sessionUpdate":     "subagent_state_update",
						"subagentSessionId": ev.w.ID,
						"state":             state,
					})
				}
			}
		})
		defer eng.TeamBoard.SetOnUpdate(nil)
	}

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
			tcID := toolState.activeID
			stateMu.Unlock()
			if tcID == "" {
				return
			}
			sendSessionUpdate(sid, map[string]any{
				"sessionUpdate": "tool_call_update",
				"toolCallId":    tcID,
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

			timer := time.NewTimer(acpPermissionTimeout)
			defer timer.Stop()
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
			case <-timer.C:
				cleanup()
				return tools.ChoiceNo
			}
		}
		origAskUser := eng.Guard.AskUser
		eng.Guard.AskUser = func(actx context.Context, req tools.AskUserRequest) (tools.AskUserResponse, error) {
			unavailable := tools.AskUserResponse{SelectedIndex: -1}
			stateMu.Lock()
			if readerClosed || !supportsAsk {
				stateMu.Unlock()
				return unavailable, tools.ErrAskUserUnavailable
			}
			clientReqSeq++
			reqID := fmt.Sprintf("acp-ask-%d", clientReqSeq)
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
			sendJSON(rpcServerRequest{
				JSONRPC: "2.0",
				ID:      reqID,
				Method:  "session/request_ask_user",
				Params: map[string]any{
					"sessionId":     sid,
					"question":      req.Question,
					"options":       req.Options,
					"allowFreeText": req.AllowFreeText,
				},
			})
			timer := time.NewTimer(acpAskTimeout)
			defer timer.Stop()
			select {
			case resp, ok := <-ch:
				if !ok || resp.Error != nil {
					return unavailable, fmt.Errorf("ACP ask_user failed")
				}
				var out tools.AskUserResponse
				if err := json.Unmarshal(resp.Result, &out); err != nil {
					return unavailable, fmt.Errorf("ACP ask_user response invalid: %v", err)
				}
				return out, nil
			case <-abortCh:
				cleanup()
				return unavailable, fmt.Errorf("ACP turn cancelled while waiting for ask_user")
			case <-eofCh:
				cleanup()
				return unavailable, fmt.Errorf("ACP client disconnected while waiting for ask_user")
			case <-actx.Done():
				cleanup()
				return unavailable, actx.Err()
			case <-timer.C:
				cleanup()
				return unavailable, fmt.Errorf("timed out after %s waiting for the ACP ask_user response", acpAskTimeout)
			}
		}
		defer func() {
			eng.Guard.Confirm = origConfirm
			eng.Guard.OnShellOutput = origShellOut
			eng.Guard.AskUser = origAskUser
		}()
	}

	rejectIfBusy := func(id any, method string) bool {
		stateMu.Lock()
		busy := activeTurnCancel != nil
		stateMu.Unlock()
		if !busy {
			return false
		}
		// JSON-RPC 2.0: never send a response (with id:null) to a notification.
		if id != nil {
			sendJSON(rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{
				Code:    -32001,
				Message: "cannot handle " + method + " while a prompt turn is active",
			}})
		}
		return true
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
			var initParams struct {
				ClientCapabilities struct {
					AskUser  bool `json:"askUser"`
					AskUser2 bool `json:"ask_user"`
				} `json:"clientCapabilities"`
			}
			if len(frame.Params) > 0 {
				_ = json.Unmarshal(frame.Params, &initParams)
			}
			stateMu.Lock()
			supportsAsk = initParams.ClientCapabilities.AskUser || initParams.ClientCapabilities.AskUser2
			stateMu.Unlock()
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
						// Tern filters HTTP/SSE MCP servers by these
						// capabilities (mcp_for); the client speaks streamable
						// HTTP (SSE response parsing included) but has no
						// legacy SSE transport, so sse stays false.
						"mcpCapabilities": map[string]any{
							"http": true,
							"sse":  false,
						},
						"sessionCapabilities": map[string]any{
							"list": map[string]any{},
							"fork": map[string]any{},
						},
						"promptCapabilities": map[string]any{
							"image":           true,
							"embeddedContext": true,
						},
					},
					"_meta": map[string]any{
						"steering": map[string]any{
							"supported": true,
						},
						"forge": map[string]any{
							"commands": true,
							"status":   true,
							"colony":   true,
						},
					},
				},
			})
		case "session/new":
			if rejectIfBusy(frame.ID, "session/new") {
				continue
			}
			var p struct {
				Cwd        string         `json:"cwd"`
				MCPServers []acpMCPServer `json:"mcpServers"`
			}
			if len(frame.Params) > 0 {
				_ = json.Unmarshal(frame.Params, &p)
			}
			rebuild := false
			if cw := strings.TrimSpace(p.Cwd); cw != "" && filepath.Clean(cw) != filepath.Clean(eng.Cfg.Cwd) {
				eng.metaMu.Lock()
				eng.Cfg.Cwd = cw
				newTree := session.NewTree(cw)
				eng.Tree = newTree
				eng.Snapshots = snapshot.NewStore(cw, eng.Cfg.DataDir, newTree.ID)
				if eng.Guard != nil {
					eng.Guard.Snapshots = eng.Snapshots
					eng.Guard.ResetTaint()
				}
				eng.metaMu.Unlock()
				rebuild = true
			}
			if injected, mcpErrs := acpInjectMCPServers(ctx, eng, p.MCPServers); injected {
				rebuild = true
			} else if len(mcpErrs) > 0 {
				for _, merr := range mcpErrs {
					fmt.Fprintf(os.Stderr, "[acp] %v\n", merr)
				}
			}
			if rebuild {
				_ = eng.RebuildAgent()
			}
			stateMu.Lock()
			activeSessionID = eng.Tree.ID
			sid := activeSessionID
			stateMu.Unlock()
			sendSessionUpdate(sid, map[string]any{
				"sessionUpdate":     "available_commands_update",
				"availableCommands": acpAvailableCommands(eng),
			})
			cfgSnap := acpCfgSnapshot(eng)
			sendJSON(rpcResponse{
				JSONRPC: "2.0",
				ID:      frame.ID,
				Result: map[string]any{
					"sessionId":     sid,
					"modes":         acpModesPayload(cfgSnap.Mode),
					"configOptions": acpConfigOptionsPayload(cfgSnap),
				},
			})
		case "session/list":
			var p struct {
				Cwd    string `json:"cwd"`
				Cursor string `json:"cursor"`
			}
			if len(frame.Params) > 0 {
				_ = json.Unmarshal(frame.Params, &p)
			}
			list, lerr := session.ListSessions(eng.Cfg.DataDir, p.Cwd, 0)
			if lerr != nil {
				sendJSON(rpcResponse{JSONRPC: "2.0", ID: frame.ID, Error: &rpcError{Code: -32000, Message: lerr.Error()}})
				continue
			}
			const pageSize = 50
			offset := 0
			if strings.TrimSpace(p.Cursor) != "" {
				if parsed, perr := strconv.Atoi(strings.TrimSpace(p.Cursor)); perr == nil && parsed >= 0 {
					offset = parsed
				}
			}
			if offset > len(list) {
				offset = len(list)
			}
			end := offset + pageSize
			nextCursor := ""
			if end < len(list) {
				nextCursor = strconv.Itoa(end)
			} else {
				end = len(list)
			}
			items := make([]map[string]any, 0, end-offset)
			for _, s := range list[offset:end] {
				item := map[string]any{
					"sessionId": s.ID,
					"cwd":       s.Cwd,
					"title":     s.Title,
				}
				if s.UpdatedAt > 0 {
					item["updatedAt"] = time.UnixMilli(s.UpdatedAt).UTC().Format(time.RFC3339)
				}
				items = append(items, item)
			}
			res := map[string]any{"sessions": items}
			if nextCursor != "" {
				res["nextCursor"] = nextCursor
			}
			sendJSON(rpcResponse{JSONRPC: "2.0", ID: frame.ID, Result: res})
		case "session/fork":
			if rejectIfBusy(frame.ID, "session/fork") {
				continue
			}
			var p struct {
				SessionID  string         `json:"sessionId"`
				Cwd        string         `json:"cwd"`
				MCPServers []acpMCPServer `json:"mcpServers"`
			}
			if len(frame.Params) > 0 {
				_ = json.Unmarshal(frame.Params, &p)
			}
			src := eng.Tree
			if sid := strings.TrimSpace(p.SessionID); sid != "" && sid != eng.Tree.ID {
				loaded, lerr := session.Load(eng.Cfg.DataDir, sid)
				if lerr != nil {
					sendJSON(rpcResponse{JSONRPC: "2.0", ID: frame.ID, Error: &rpcError{Code: -32002, Message: lerr.Error()}})
					continue
				}
				src = loaded
			}
			targetCwd := strings.TrimSpace(p.Cwd)
			if targetCwd == "" {
				targetCwd = eng.Cfg.Cwd
			}
			// CloneActiveToNewSession deep-copies the parent's active path
			// into an independent session under a fresh id; the parent tree
			// is never mutated or saved, so repeated forks leave no
			// acp-fork-* branches and never flip its CurrentBranch.
			forked := src.CloneActiveToNewSession(targetCwd)
			if serr := forked.Save(eng.Cfg.DataDir); serr != nil {
				sendJSON(rpcResponse{JSONRPC: "2.0", ID: frame.ID, Error: &rpcError{Code: -32000, Message: serr.Error()}})
				continue
			}
			if targetCwd != "" && filepath.Clean(targetCwd) != filepath.Clean(eng.Cfg.Cwd) {
				eng.metaMu.Lock()
				eng.Cfg.Cwd = targetCwd
				eng.metaMu.Unlock()
			}
			if _, mcpErrs := acpInjectMCPServers(ctx, eng, p.MCPServers); len(mcpErrs) > 0 {
				for _, merr := range mcpErrs {
					fmt.Fprintf(os.Stderr, "[acp] %v\n", merr)
				}
			}
			if rerr := eng.ResumeSession(ctx, forked); rerr != nil {
				sendJSON(rpcResponse{JSONRPC: "2.0", ID: frame.ID, Error: &rpcError{Code: -32000, Message: rerr.Error()}})
				continue
			}
			stateMu.Lock()
			activeSessionID = forked.ID
			stateMu.Unlock()
			sendSessionUpdate(forked.ID, map[string]any{
				"sessionUpdate":     "available_commands_update",
				"availableCommands": acpAvailableCommands(eng),
			})
			cfgSnap := acpCfgSnapshot(eng)
			sendJSON(rpcResponse{
				JSONRPC: "2.0",
				ID:      frame.ID,
				Result: map[string]any{
					"sessionId":     forked.ID,
					"modes":         acpModesPayload(cfgSnap.Mode),
					"configOptions": acpConfigOptionsPayload(cfgSnap),
				},
			})
		case "session/load":
			if rejectIfBusy(frame.ID, "session/load") {
				continue
			}
			var p struct {
				SessionID  string         `json:"sessionId"`
				Cwd        string         `json:"cwd"`
				MCPServers []acpMCPServer `json:"mcpServers"`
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
			// Honor the caller's workspace the same way session/new does:
			// retarget the loaded session and the engine cwd before the
			// resume rebuilds snapshots and the agent from the new cwd.
			if cw := strings.TrimSpace(p.Cwd); cw != "" {
				if strings.TrimSpace(loaded.Cwd) != cw {
					loaded.SetCwd(cw)
					// Persist the retarget right away: the journal emits a cwd
					// event, so session/list filtering by the new cwd sees it
					// even though no node has been appended yet.
					_ = loaded.Save(eng.Cfg.DataDir)
				}
				if filepath.Clean(cw) != filepath.Clean(eng.Cfg.Cwd) {
					eng.metaMu.Lock()
					eng.Cfg.Cwd = cw
					eng.metaMu.Unlock()
				}
			}
			if _, mcpErrs := acpInjectMCPServers(ctx, eng, p.MCPServers); len(mcpErrs) > 0 {
				for _, merr := range mcpErrs {
					fmt.Fprintf(os.Stderr, "[acp] %v\n", merr)
				}
			}
			if rerr := eng.ResumeSession(ctx, loaded); rerr != nil {
				sendJSON(rpcResponse{JSONRPC: "2.0", ID: frame.ID, Error: &rpcError{Code: -32000, Message: rerr.Error()}})
				continue
			}
			stateMu.Lock()
			activeSessionID = loaded.ID
			stateMu.Unlock()
			// Tern clears its transcript before session/load and rebuilds it
			// from session/update notifications (forked sessions reopen
			// through the same path), so replay the loaded history on the
			// loaded sessionId before answering.
			acpReplaySessionUpdates(loaded.ID, loaded, sendSessionUpdate)
			sendSessionUpdate(loaded.ID, map[string]any{
				"sessionUpdate":     "available_commands_update",
				"availableCommands": acpAvailableCommands(eng),
			})
			cfgSnap := acpCfgSnapshot(eng)
			sendJSON(rpcResponse{
				JSONRPC: "2.0",
				ID:      frame.ID,
				Result: map[string]any{
					"sessionId":     loaded.ID,
					"modes":         acpModesPayload(cfgSnap.Mode),
					"configOptions": acpConfigOptionsPayload(cfgSnap),
				},
			})
		case "session/set_mode":
			if rejectIfBusy(frame.ID, "session/set_mode") {
				continue
			}
			var p struct {
				SessionID string `json:"sessionId"`
				ModeID    string `json:"modeId"`
			}
			_ = json.Unmarshal(frame.Params, &p)
			if !config.Mode(p.ModeID).IsValid() {
				sendJSON(rpcResponse{JSONRPC: "2.0", ID: frame.ID, Error: &rpcError{Code: -32602, Message: "invalid modeId"}})
				continue
			}
			acpModeSwitch(eng, config.Mode(p.ModeID))
			_ = eng.RebuildAgent()
			sid := eng.Tree.ID
			if p.SessionID != "" {
				sid = p.SessionID
			}
			sendSessionUpdate(sid, map[string]any{
				"sessionUpdate": "current_mode_update",
				"currentModeId": p.ModeID,
			})
			sendSessionUpdate(sid, map[string]any{
				"sessionUpdate": "config_option_update",
				"configOptions": acpConfigOptionsPayload(acpCfgSnapshot(eng)),
			})
			sendJSON(rpcResponse{JSONRPC: "2.0", ID: frame.ID, Result: map[string]any{}})
		case "session/set_config_option":
			if rejectIfBusy(frame.ID, "session/set_config_option") {
				continue
			}
			var p struct {
				SessionID string `json:"sessionId"`
				ConfigID  string `json:"configId"`
				Value     string `json:"value"`
			}
			_ = json.Unmarshal(frame.Params, &p)
			sid := eng.Tree.ID
			if p.SessionID != "" {
				sid = p.SessionID
			}
			switch p.ConfigID {
			case "mode":
				if !config.Mode(p.Value).IsValid() {
					sendJSON(rpcResponse{JSONRPC: "2.0", ID: frame.ID, Error: &rpcError{Code: -32602, Message: "invalid mode value"}})
					continue
				}
				acpModeSwitch(eng, config.Mode(p.Value))
				_ = eng.RebuildAgent()
				sendSessionUpdate(sid, map[string]any{
					"sessionUpdate": "current_mode_update",
					"currentModeId": p.Value,
				})
			case "model":
				if strings.TrimSpace(p.Value) == "" {
					sendJSON(rpcResponse{JSONRPC: "2.0", ID: frame.ID, Error: &rpcError{Code: -32602, Message: "empty model value"}})
					continue
				}
				if serr := eng.SetProviderAndModel("", p.Value); serr != nil {
					sendJSON(rpcResponse{JSONRPC: "2.0", ID: frame.ID, Error: &rpcError{Code: -32000, Message: serr.Error()}})
					continue
				}
			case "thought_level":
				effort, ok := config.ParseThinkingEffort(p.Value)
				if !ok {
					sendJSON(rpcResponse{JSONRPC: "2.0", ID: frame.ID, Error: &rpcError{Code: -32602, Message: "invalid thought_level value"}})
					continue
				}
				eng.metaMu.Lock()
				eng.Cfg.ThinkingEffort = effort
				eng.metaMu.Unlock()
				_ = eng.RebuildAgent()
			default:
				sendJSON(rpcResponse{JSONRPC: "2.0", ID: frame.ID, Error: &rpcError{Code: -32602, Message: "unknown configId: " + p.ConfigID}})
				continue
			}
			opts := acpConfigOptionsPayload(acpCfgSnapshot(eng))
			sendSessionUpdate(sid, map[string]any{
				"sessionUpdate": "config_option_update",
				"configOptions": opts,
			})
			sendJSON(rpcResponse{JSONRPC: "2.0", ID: frame.ID, Result: map[string]any{"configOptions": opts}})
		case "session/set_model":
			if rejectIfBusy(frame.ID, "session/set_model") {
				continue
			}
			var p struct {
				SessionID string `json:"sessionId"`
				ModelID   string `json:"modelId"`
			}
			_ = json.Unmarshal(frame.Params, &p)
			if strings.TrimSpace(p.ModelID) == "" {
				sendJSON(rpcResponse{JSONRPC: "2.0", ID: frame.ID, Error: &rpcError{Code: -32602, Message: "empty modelId"}})
				continue
			}
			if serr := eng.SetProviderAndModel("", p.ModelID); serr != nil {
				sendJSON(rpcResponse{JSONRPC: "2.0", ID: frame.ID, Error: &rpcError{Code: -32000, Message: serr.Error()}})
				continue
			}
			sid := eng.Tree.ID
			if p.SessionID != "" {
				sid = p.SessionID
			}
			sendSessionUpdate(sid, map[string]any{
				"sessionUpdate": "config_option_update",
				"configOptions": acpConfigOptionsPayload(acpCfgSnapshot(eng)),
			})
			sendJSON(rpcResponse{JSONRPC: "2.0", ID: frame.ID, Result: map[string]any{}})
		case "_session/steering":
			var p struct {
				SessionID string            `json:"sessionId"`
				Prompt    []acpContentBlock `json:"prompt"`
			}
			_ = json.Unmarshal(frame.Params, &p)
			text, _, cleanup := acpExtractPrompt(p.Prompt, filepath.Join(eng.Cfg.DataDir, "acp-tmp"))
			for _, fp := range cleanup {
				_ = os.Remove(fp)
			}
			if text == "" {
				sendJSON(rpcResponse{JSONRPC: "2.0", ID: frame.ID, Result: map[string]any{"outcome": "failed"}})
				continue
			}
			stateMu.Lock()
			running := activeTurnCancel != nil
			stateMu.Unlock()
			if !running {
				sendJSON(rpcResponse{JSONRPC: "2.0", ID: frame.ID, Result: map[string]any{"outcome": "promptRequired"}})
				continue
			}
			eng.InterruptToolAndSteer(text)
			sendJSON(rpcResponse{JSONRPC: "2.0", ID: frame.ID, Result: map[string]any{"outcome": "injected"}})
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
			if promptText == "" && len(imgPaths) == 0 {
				for _, fp := range cleanupImgs {
					_ = os.Remove(fp)
				}
				sendJSON(rpcResponse{JSONRPC: "2.0", ID: frame.ID, Error: &rpcError{Code: -32602, Message: "empty prompt"}})
				continue
			}
			if promptText == "" {
				promptText = "Please inspect the attached image(s)."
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
			if want := strings.TrimSpace(p.SessionID); want != "" && want != sid {
				activeTurnCancel = nil
				activeTurnAbort = nil
				turnCancel()
				stateMu.Unlock()
				for _, fp := range cleanupImgs {
					_ = os.Remove(fp)
				}
				sendJSON(rpcResponse{JSONRPC: "2.0", ID: frame.ID, Error: &rpcError{Code: -32002, Message: "unknown session: " + want}})
				continue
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
					nil,
				)
				stateMu.Lock()
				toolState.reset()
				stateMu.Unlock()
				cancelled := turnCtx.Err() != nil
				if cancelled {
					sendFinalResponse(rpcResponse{JSONRPC: "2.0", ID: reqID, Result: map[string]any{"stopReason": "cancelled"}})
					return
				}
				if err != nil {
					sendFinalResponse(rpcResponse{JSONRPC: "2.0", ID: reqID, Error: &rpcError{Code: -32000, Message: err.Error()}})
					return
				}
				st := eng.UsageSnapshot()
				if st.ContextLimit > 0 {
					usageUpdate := map[string]any{
						"sessionUpdate": "usage_update",
						"used":          st.ContextTokens,
						"size":          st.ContextLimit,
					}
					if st.CostUSD > 0 {
						usageUpdate["cost"] = map[string]any{"amount": st.CostUSD, "currency": "USD"}
					}
					sendSessionUpdate(sid, usageUpdate)
				}
				sendFinalResponse(rpcResponse{
					JSONRPC: "2.0",
					ID:      reqID,
					Result: map[string]any{
						"stopReason": "end_turn",
						"_meta": map[string]any{
							"quota": acpQuotaMeta(st, eng.Cfg.Model),
						},
					},
				})
			}()
		case "_forge/command":
			// Forge extension: execute a slash command without starting a model
			// turn. Runs in the same single-flight slot as session/prompt so
			// long-running commands (e.g. /colony <goal>, /compact) stay
			// cancellable through session/cancel and cannot race other mutating
			// requests.
			if rejectIfBusy(frame.ID, "_forge/command") {
				continue
			}
			if frame.ID == nil {
				continue
			}
			var p struct {
				SessionID string `json:"sessionId"`
				Command   string `json:"command"`
			}
			if len(frame.Params) > 0 {
				_ = json.Unmarshal(frame.Params, &p)
			}
			cmd := strings.TrimSpace(p.Command)
			if cmd == "" {
				sendJSON(rpcResponse{JSONRPC: "2.0", ID: frame.ID, Error: &rpcError{Code: -32602, Message: "missing command"}})
				continue
			}
			if !strings.HasPrefix(cmd, "/") {
				cmd = "/" + cmd
			}
			stateMu.Lock()
			sid := activeSessionID
			if want := strings.TrimSpace(p.SessionID); want != "" && want != sid {
				stateMu.Unlock()
				sendJSON(rpcResponse{JSONRPC: "2.0", ID: frame.ID, Error: &rpcError{Code: -32002, Message: "unknown session: " + want}})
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
				finish := func() {
					finishOnce.Do(func() {
						turnCancel()
						releaseTurnSlot()
					})
				}
				defer finish()

				modeBefore := acpCfgSnapshot(eng).Mode
				// Stream Colony progress as session updates while a /colony goal
				// runs, and keep those lines in the final command output.
				var streamed strings.Builder
				emitChunk := func(line string) {
					if line == "" {
						return
					}
					streamed.WriteString(line)
					sendSessionUpdate(sid, map[string]any{
						"sessionUpdate": "_forge_command_output",
						"command":       cmd,
						"chunk":         line,
					})
				}
				var colonyTickerStop chan struct{}
				var colonyTickerWG sync.WaitGroup
				if acpColonyRunGoal(cmd) {
					emitChunk("[colony] 启动蚁群协作…\n")
					baseline := eng.TeamBoard.Snapshot()
					seenWorkers := map[string]string{}
					for _, w := range baseline.Workers {
						key := w.ID
						if key == "" {
							key = w.Name
						}
						seenWorkers[key] = string(w.Status)
					}
					seenMessages := map[string]bool{}
					for _, m := range baseline.Messages {
						seenMessages[m.Timestamp.UTC().Format(time.RFC3339Nano)+"|"+m.From+"|"+m.To+"|"+m.Content] = true
					}
					colonyTickerStop = make(chan struct{})
					colonyTickerWG.Add(1)
					go func() {
						defer colonyTickerWG.Done()
						t := time.NewTicker(300 * time.Millisecond)
						defer t.Stop()
						for {
							select {
							case <-colonyTickerStop:
								return
							case <-turnCtx.Done():
								return
							case <-t.C:
								lines := acpColonyStreamDelta(seenWorkers, seenMessages, eng.TeamBoard.Snapshot())
								if len(lines) > 0 {
									emitChunk(strings.Join(lines, "\n") + "\n")
								}
							}
						}
					}()
				}
				out, quit := ExecuteSlash(turnCtx, eng, cmd, nil)
				if colonyTickerStop != nil {
					close(colonyTickerStop)
					colonyTickerWG.Wait()
				}
				if s := strings.TrimRight(streamed.String(), "\n"); s != "" {
					if strings.TrimSpace(out) == "" {
						out = s
					} else {
						out = s + "\n\n" + out
					}
				}
				cancelled := turnCtx.Err() != nil
				cfgNow := acpCfgSnapshot(eng)
				configOptions := acpConfigOptionsPayload(cfgNow)
				if cfgNow.Mode != modeBefore {
					sendSessionUpdate(sid, map[string]any{
						"sessionUpdate": "current_mode_update",
						"currentModeId": string(cfgNow.Mode),
					})
				}
				sendSessionUpdate(sid, map[string]any{
					"sessionUpdate": "config_option_update",
					"configOptions": configOptions,
				})
				resp := rpcResponse{JSONRPC: "2.0", ID: reqID, Result: map[string]any{
					"output":    out,
					"quit":      quit,
					"cancelled": cancelled,
				}}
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
		case "_forge/commands":
			if frame.ID == nil {
				continue
			}
			var p struct {
				SessionID string `json:"sessionId"`
			}
			if len(frame.Params) > 0 {
				_ = json.Unmarshal(frame.Params, &p)
			}
			stateMu.Lock()
			sid := activeSessionID
			stateMu.Unlock()
			if want := strings.TrimSpace(p.SessionID); want != "" && want != sid {
				sendJSON(rpcResponse{JSONRPC: "2.0", ID: frame.ID, Error: &rpcError{Code: -32002, Message: "unknown session: " + want}})
				continue
			}
			sendJSON(rpcResponse{JSONRPC: "2.0", ID: frame.ID, Result: map[string]any{
				"commands": acpAvailableCommands(eng),
			}})
		case "_forge/status":
			if frame.ID == nil {
				continue
			}
			var p struct {
				SessionID string `json:"sessionId"`
			}
			if len(frame.Params) > 0 {
				_ = json.Unmarshal(frame.Params, &p)
			}
			stateMu.Lock()
			sid := activeSessionID
			stateMu.Unlock()
			if want := strings.TrimSpace(p.SessionID); want != "" && want != sid {
				sendJSON(rpcResponse{JSONRPC: "2.0", ID: frame.ID, Error: &rpcError{Code: -32002, Message: "unknown session: " + want}})
				continue
			}
			res := acpForgeStatus(eng)
			res["sessionId"] = sid
			sendJSON(rpcResponse{JSONRPC: "2.0", ID: frame.ID, Result: res})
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
