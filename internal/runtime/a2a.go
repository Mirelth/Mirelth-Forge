package runtime

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	forgeversion "github.com/Mirelth/Mirelth-Forge/internal/version"
)

// A2AAgentCard is the Agent2Agent discovery document exposed next to AG-UI.
type A2AAgentCard struct {
	Name               string           `json:"name"`
	Description        string           `json:"description"`
	Version            string           `json:"version"`
	URL                string           `json:"url"`
	PreferredTransport string           `json:"preferredTransport"`
	Capabilities       map[string]any   `json:"capabilities"`
	DefaultInputModes  []string         `json:"defaultInputModes"`
	DefaultOutputModes []string         `json:"defaultOutputModes"`
	Skills             []map[string]any `json:"skills"`
}

// A2ATaskRequest is the lightweight task delegation contract. Prompt or the
// last user message is executed through Engine.RunTurn.
type A2ATaskRequest struct {
	TaskID    string `json:"taskId,omitempty"`
	ContextID string `json:"contextId,omitempty"`
	Prompt    string `json:"prompt,omitempty"`
	Messages  []struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	} `json:"messages,omitempty"`
}

// A2ATaskResponse reports the delegated task outcome.
type A2ATaskResponse struct {
	TaskID string         `json:"taskId"`
	Status string         `json:"status"` // completed | failed
	Output string         `json:"output,omitempty"`
	Error  string         `json:"error,omitempty"`
	Usage  map[string]any `json:"usage,omitempty"`
}

func (e *Engine) a2aAgentCard(baseURL string) A2AAgentCard {
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if base == "" {
		base = "http://localhost"
	}
	return A2AAgentCard{
		Name:               "forge",
		Description:        "Mirelth Forge coding agent (AG-UI + A2A)",
		Version:            forgeversion.Get(),
		URL:                base + "/a2a/tasks",
		PreferredTransport: "JSONRPC",
		Capabilities: map[string]any{
			"streaming":              true,
			"pushNotifications":      false,
			"stateTransitionHistory": true,
		},
		DefaultInputModes:  []string{"text/plain"},
		DefaultOutputModes: []string{"text/plain"},
		Skills: []map[string]any{
			{"id": "coding", "name": "Coding", "description": "Read, edit and verify a workspace with Forge tools"},
		},
	}
}

func (e *Engine) serveA2AAgentCard(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	base := scheme + "://" + r.Host
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(e.a2aAgentCard(base))
}

func (e *Engine) serveA2ATask(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if e == nil || e.Guard == nil {
		http.Error(w, "engine not configured", http.StatusInternalServerError)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, aguiMaxBodyBytes()+1))
	if err != nil {
		http.Error(w, "failed to read request body", http.StatusBadRequest)
		return
	}
	if int64(len(body)) > aguiMaxBodyBytes() {
		http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
		return
	}
	var req A2ATaskRequest
	if err := json.Unmarshal(body, &req); err != nil {
		http.Error(w, "invalid JSON payload", http.StatusBadRequest)
		return
	}
	prompt := strings.TrimSpace(req.Prompt)
	if prompt == "" {
		for i := len(req.Messages) - 1; i >= 0; i-- {
			if strings.EqualFold(req.Messages[i].Role, "user") && strings.TrimSpace(req.Messages[i].Content) != "" {
				prompt = strings.TrimSpace(req.Messages[i].Content)
				break
			}
		}
	}
	if prompt == "" {
		http.Error(w, "prompt or user message is required", http.StatusBadRequest)
		return
	}
	taskID := strings.TrimSpace(req.TaskID)
	if taskID == "" {
		taskID = fmt.Sprintf("task-%d", time.Now().UnixNano())
	}
	e.aguiMu.Lock()
	out, runErr := e.RunTurn(config.WithLiveStream(r.Context(), true), prompt, nil, nil, nil, nil)
	e.aguiMu.Unlock()
	resp := A2ATaskResponse{TaskID: taskID, Status: "completed"}
	if out != nil {
		resp.Output = out.Answer
	}
	if runErr != nil {
		resp.Status = "failed"
		resp.Error = runErr.Error()
	}
	st := e.UsageSnapshot()
	resp.Usage = map[string]any{
		"inputTokens":  st.InputTokens,
		"outputTokens": st.OutputTokens,
		"costUsd":      st.CostUSD,
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

func (e *Engine) registerA2ARoutes(mux *http.ServeMux) {
	mux.HandleFunc("/.well-known/agent.json", e.serveA2AAgentCard)
	mux.HandleFunc("/a2a/agent-card", e.serveA2AAgentCard)
	mux.HandleFunc("/a2a/tasks", e.serveA2ATask)
	mux.HandleFunc("/a2a", e.serveA2ATask)
}
