package ternui

import (
	"testing"

	"github.com/stencil-hq/tern/sdk/go/tern/ui"
)

func TestHandleToolEventParallelCadence(t *testing.T) {
	a := &chatApp{}
	a.messages = []chatMessage{{key: "m1", streaming: true}}

	a.handleToolEventLocked(0, "m1", "call", "read_file")
	a.handleToolEventLocked(0, "m1", "call", "grep")
	a.handleToolEventLocked(0, "m1", "progress", "grep")
	a.handleToolEventLocked(0, "m1", "unknown", "ignored")

	tools := a.messages[0].tools
	if len(tools) != 2 {
		t.Fatalf("expected 2 tool cards, got %+v", tools)
	}
	for i, tc := range tools {
		if tc.status != ui.Running {
			t.Fatalf("progress/unknown events must not finalize card %d: %+v", i, tc)
		}
	}

	a.handleToolEventLocked(0, "m1", "result", "first-result")
	if tools[0].status != ui.Done || tools[0].output != "first-result" {
		t.Fatalf("first result must attach to earliest call card: %+v", tools[0])
	}
	if tools[1].status != ui.Running {
		t.Fatalf("second card must stay running until its result: %+v", tools[1])
	}
	a.handleToolEventLocked(0, "m1", "result", "second-result")
	if tools[1].status != ui.Done || tools[1].output != "second-result" {
		t.Fatalf("second result must attach to second call card: %+v", tools[1])
	}
	if tools[0].key == tools[1].key {
		t.Fatalf("cards must keep distinct keys: %+v", tools)
	}
}
