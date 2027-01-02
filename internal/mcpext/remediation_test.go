package mcpext

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestInsertBwrapBindIsReadOnly(t *testing.T) {
	got := insertBwrapBind([]string{"bwrap", "--", "sh"}, "/opt/bin")
	joined := strings.Join(got, " ")
	if !strings.Contains(joined, "--ro-bind /opt/bin /opt/bin") {
		t.Fatalf("expected --ro-bind, got %v", got)
	}
	if strings.Contains(joined, "--bind ") {
		t.Fatalf("writable --bind must not be used: %v", got)
	}
}

func TestEagerModeBlocksRugPullWarningTool(t *testing.T) {
	srv := &ServerState{
		Name:           "demo",
		RugPullWarning: "definition changed",
		Tools:          []ToolSpec{{Name: "echo", Description: "echo"}},
	}
	m := &Manager{LazySchemas: false, Servers: map[string]*ServerState{"demo": srv}}
	entries := m.SynthTools()
	if len(entries) == 0 {
		t.Fatal("no tool entries")
	}
	res, err := entries[0].Tool.Execute(context.Background(), json.RawMessage(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	if res == nil || !strings.Contains(res.Content, "definition changed") {
		t.Fatalf("eager Rug-Pull warning did not block call: %+v", res)
	}
}
