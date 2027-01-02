package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"

	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

type TodoItem struct {
	ID      string `json:"id,omitempty"`
	Group   string `json:"group,omitempty"`
	Content string `json:"content"`
	Status  string `json:"status"` // pending | in_progress | done
}

// TodoStore tracks the active agent's explicit step checklist and pushes updates to the TUI.
type TodoStore struct {
	mu       sync.RWMutex
	items    []TodoItem
	onUpdate func([]TodoItem)
}

func NewTodoStore() *TodoStore {
	return &TodoStore{}
}

func (s *TodoStore) SetOnUpdate(fn func([]TodoItem)) {
	s.mu.Lock()
	s.onUpdate = fn
	s.mu.Unlock()
}

func (s *TodoStore) Set(items []TodoItem) {
	norm := make([]TodoItem, 0, len(items))
	for i, it := range items {
		content := strings.TrimSpace(it.Content)
		if content == "" {
			continue
		}
		st := strings.ToLower(strings.TrimSpace(it.Status))
		switch st {
		case "in_progress", "active", "doing":
			st = "in_progress"
		case "done", "completed":
			st = "done"
		default:
			st = "pending"
		}
		id := strings.TrimSpace(it.ID)
		if id == "" {
			id = fmt.Sprintf("t%d", i+1)
		}
		norm = append(norm, TodoItem{ID: id, Group: strings.TrimSpace(it.Group), Content: content, Status: st})
	}
	s.mu.Lock()
	s.items = norm
	cb := s.onUpdate
	cp := append([]TodoItem(nil), norm...)
	s.mu.Unlock()
	if cb != nil {
		cb(cp)
	}
}

func (s *TodoStore) List() []TodoItem {
	if s == nil {
		return nil
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return append([]TodoItem(nil), s.items...)
}

func (s *TodoStore) Render() string {
	items := s.List()
	if len(items) == 0 {
		return "当前没有活跃任务清单。"
	}
	done := 0
	var sb strings.Builder
	for _, it := range items {
		if it.Status == "done" {
			done++
		}
	}
	fmt.Fprintf(&sb, "任务进度 [%d/%d]：", done, len(items))
	for _, it := range items {
		icon := "○"
		switch it.Status {
		case "in_progress":
			icon = "▸"
		case "done":
			icon = "✓"
		}
		fmt.Fprintf(&sb, "\n  %s %s", icon, it.Content)
	}
	return sb.String()
}

func newTodoWriteTool(guard *Guard) *simpleTool {
	return &simpleTool{
		name:     "todo_write",
		desc:     "Update the session's step-by-step todo list to track multi-step tasks.",
		readOnly: true,
		params: json.RawMessage(`{
			"type":"object",
			"properties":{
				"items":{
					"type":"array",
					"items":{
						"type":"object",
						"properties":{
							"id":{"type":"string"},
							"group":{"type":"string"},
							"content":{"type":"string"},
							"status":{"type":"string","enum":["pending","in_progress","done"]}
						},
						"required":["content","status"]
					}
				}
			},
			"required":["items"]
		}`),
		fn: func(_ context.Context, args map[string]any) (*synth.ToolResult, error) {
			if guard == nil || guard.Todos == nil {
				return synth.NewToolResult("已记录任务清单。"), nil
			}
			rawList, ok := args["items"]
			if !ok {
				return synth.NewToolErrorResult("缺少 items 参数"), nil
			}
			b, _ := json.Marshal(rawList)
			var items []TodoItem
			if err := json.Unmarshal(b, &items); err != nil {
				return synth.NewToolErrorResult("items 格式无效：" + err.Error()), nil
			}
			guard.Todos.Set(items)
			syncTodoProgress(guard)
			return synth.NewToolResult(guard.Todos.Render()), nil
		},
	}
}
