package runtime

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

const defaultAGUIMaxBodyBytes = 1 << 20 // 1 MiB

func aguiMaxBodyBytes() int64 {
	if raw := strings.TrimSpace(os.Getenv("FORGE_AGUI_MAX_BODY_BYTES")); raw != "" {
		if n, err := strconv.ParseInt(raw, 10, 64); err == nil && n > 0 {
			return n
		}
	}
	return defaultAGUIMaxBodyBytes
}

// aguiAllowedOrigins returns the configured CORS allow-list. The default keeps
// loopback-only browser origins; FORGE_AGUI_ALLOW_ORIGINS accepts a
// comma-separated list or "*" for explicitly exposed deployments.
func aguiAllowedOrigins() []string {
	raw := strings.TrimSpace(os.Getenv("FORGE_AGUI_ALLOW_ORIGINS"))
	if raw == "" {
		return nil
	}
	var out []string
	for _, part := range strings.Split(raw, ",") {
		if p := strings.TrimSpace(part); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func aguiOriginAllowed(origin string) bool {
	origin = strings.TrimSpace(origin)
	if origin == "" {
		return true
	}
	if isLoopbackOrigin(origin) {
		return true
	}
	for _, allowed := range aguiAllowedOrigins() {
		if allowed == "*" || strings.EqualFold(allowed, origin) {
			return true
		}
	}
	return false
}

func writeAGUIEvent(w http.ResponseWriter, flusher http.Flusher, ev synth.AGUIEvent) {
	if ev.Timestamp == 0 {
		ev.Timestamp = time.Now().UnixMilli()
	}
	data, err := json.Marshal(ev)
	if err != nil {
		return
	}
	_, _ = fmt.Fprintf(w, "data: %s\n\n", data)
	if flusher != nil {
		flusher.Flush()
	}
}

// serveAGUI implements the AG-UI SSE endpoint by driving Engine.RunTurn instead
// of bypassing the engine through synth.NewAGUIHandler(e.Agent). Going through
// RunTurn keeps policy, snapshots, session tree, progress ledger, cost and
// telemetry consistent with every other Forge surface.
func (e *Engine) serveAGUI(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if e == nil || e.Guard == nil {
		http.Error(w, "engine not configured", http.StatusInternalServerError)
		return
	}

	limit := aguiMaxBodyBytes()
	body, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		http.Error(w, "failed to read request body", http.StatusBadRequest)
		return
	}
	if int64(len(body)) > limit {
		http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
		return
	}
	var req synth.AGUIRequest
	if err := json.Unmarshal(body, &req); err != nil {
		http.Error(w, "invalid JSON payload", http.StatusBadRequest)
		return
	}
	userContent := ""
	for i := len(req.Messages) - 1; i >= 0; i-- {
		if strings.EqualFold(req.Messages[i].Role, "user") && strings.TrimSpace(req.Messages[i].Content) != "" {
			userContent = req.Messages[i].Content
			break
		}
	}
	if userContent == "" {
		http.Error(w, "messages must contain at least one non-empty user message", http.StatusBadRequest)
		return
	}
	threadID := req.ThreadID
	if threadID == "" {
		threadID = fmt.Sprintf("thread-%d", time.Now().UnixNano())
	}
	runID := req.RunID
	if runID == "" {
		runID = fmt.Sprintf("run-%d", time.Now().UnixNano())
	}

	// Engine state is shared, so AG-UI turns serialize like interactive turns.
	e.aguiMu.Lock()
	defer e.aguiMu.Unlock()

	flusher, _ := w.(http.Flusher)
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)

	writeAGUIEvent(w, flusher, synth.AGUIEvent{
		Type:     synth.AGUIEventRunStarted,
		ThreadID: threadID,
		RunID:    runID,
	})

	msgID := ""
	emittedText := false
	closeTextIfOpen := func() {
		if msgID != "" {
			writeAGUIEvent(w, flusher, synth.AGUIEvent{
				Type:      synth.AGUIEventTextMessageEnd,
				MessageID: msgID,
			})
			msgID = ""
		}
	}
	emitText := func(text string) {
		if text == "" {
			return
		}
		if msgID == "" {
			msgID = fmt.Sprintf("msg-%d", time.Now().UnixNano())
			writeAGUIEvent(w, flusher, synth.AGUIEvent{
				Type:      synth.AGUIEventTextMessageStart,
				MessageID: msgID,
				Role:      "assistant",
			})
		}
		emittedText = true
		writeAGUIEvent(w, flusher, synth.AGUIEvent{
			Type:      synth.AGUIEventTextMessageContent,
			MessageID: msgID,
			Delta:     text,
		})
	}

	prevToolEvent := e.currentToolEventHandler()
	callSeq := 0
	e.SetOnToolEvent(func(ev ToolEvent) {
		switch ev.Phase {
		case "call":
			closeTextIfOpen()
			callID := ev.ToolCallID
			if callID == "" {
				callSeq++
				callID = fmt.Sprintf("tc-%d", callSeq)
			}
			writeAGUIEvent(w, flusher, synth.AGUIEvent{
				Type:         synth.AGUIEventToolCallStart,
				ThreadID:     threadID,
				RunID:        runID,
				ToolCallID:   callID,
				ToolCallName: ev.Name,
			})
			args := ev.Detail
			if len(ev.RawInput) > 0 {
				if raw, merr := json.Marshal(ev.RawInput); merr == nil {
					args = string(raw)
				}
			}
			writeAGUIEvent(w, flusher, synth.AGUIEvent{
				Type:       synth.AGUIEventToolCallArgs,
				ToolCallID: callID,
				Delta:      args,
			})
			writeAGUIEvent(w, flusher, synth.AGUIEvent{
				Type:       synth.AGUIEventToolCallEnd,
				ToolCallID: callID,
			})
		case "result":
			callID := ev.ToolCallID
			if callID == "" {
				callID = fmt.Sprintf("tc-%d", callSeq)
			}
			writeAGUIEvent(w, flusher, synth.AGUIEvent{
				Type:       synth.AGUIEventToolCallResult,
				ToolCallID: callID,
				Content:    ev.RawOutput,
			})
		}
	})
	defer e.SetOnToolEvent(prevToolEvent)

	out, doneErr := e.RunTurn(config.WithLiveStream(r.Context(), true), userContent, nil, emitText, nil, nil)
	closeTextIfOpen()
	if doneErr != nil {
		writeAGUIEvent(w, flusher, synth.AGUIEvent{
			Type:     synth.AGUIEventRunError,
			ThreadID: threadID,
			RunID:    runID,
			Message:  doneErr.Error(),
		})
		return
	}
	result := ""
	if out != nil {
		result = out.Answer
	}
	if !emittedText && result != "" {
		emitText(result)
		closeTextIfOpen()
	}
	writeAGUIEvent(w, flusher, synth.AGUIEvent{
		Type:     synth.AGUIEventRunFinished,
		ThreadID: threadID,
		RunID:    runID,
		Result:   result,
	})
}

func (e *Engine) currentToolEventHandler() func(ToolEvent) {
	if e == nil {
		return nil
	}
	e.metaMu.RLock()
	defer e.metaMu.RUnlock()
	return e.onToolEvent
}

func (e *Engine) aguiHandler() http.Handler {
	return http.HandlerFunc(e.serveAGUI)
}
