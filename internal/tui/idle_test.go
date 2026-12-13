package tui

import (
	"strings"
	"testing"
)

func TestCanStartIdleTurnGuards(t *testing.T) {
	m := NewModel(80, 24)
	if !m.CanStartIdleTurn() {
		t.Fatal("a fresh idle model should allow an idle turn")
	}

	m.Streaming = true
	if m.CanStartIdleTurn() {
		t.Fatal("a streaming turn must block idle starts")
	}
	m.Streaming = false

	m.IntroActive = true
	if m.CanStartIdleTurn() {
		t.Fatal("the intro splash must block idle starts")
	}
	m.IntroActive = false

	m.Modal = &ApprovalState{}
	if m.CanStartIdleTurn() {
		t.Fatal("an approval modal must block idle starts")
	}
	m.Modal = nil

	m.Picker = &PickerState{Kind: "model"}
	if m.CanStartIdleTurn() {
		t.Fatal("a picker must block idle starts")
	}
	m.Picker = nil

	m.Setup = &SetupState{}
	if m.CanStartIdleTurn() {
		t.Fatal("the setup wizard must block idle starts")
	}
	m.Setup = nil

	m.Input.InsertString("half-typed prompt")
	if m.CanStartIdleTurn() {
		t.Fatal("a draft the user is typing must block idle starts")
	}
	m.Input.Clear()

	m.PendingImages = []string{"shot.png"}
	if m.CanStartIdleTurn() {
		t.Fatal("image attachments waiting to be sent must block idle starts")
	}
	m.PendingImages = nil

	if !m.CanStartIdleTurn() {
		t.Fatal("clearing the draft and attachments should re-enable idle turns")
	}
}

func TestCanWakeIdleHonoursPlanMode(t *testing.T) {
	m := NewModel(80, 24)
	if !CanWakeIdle(m, false) {
		t.Fatal("Build mode with a free UI should allow an idle wake")
	}
	if CanWakeIdle(m, true) {
		t.Fatal("Plan mode must not auto-start idle turns")
	}
}

func TestIdleNoticeSummaryCountsSources(t *testing.T) {
	block := strings.Join([]string{
		"<background-task-completed>",
		"id: bg-1",
		"</background-task-completed>",
		"---",
		"<background-task-completed>",
		"id: bg-2",
		"</background-task-completed>",
		"<scheduled-task>",
		"id: cron-1",
		"</scheduled-task>",
	}, "\n")

	title, summary, ok := IdleNoticeSummary(block)
	if !ok || title == "" {
		t.Fatalf("expected a summary, got ok=%v title=%q", ok, title)
	}
	for _, want := range []string{"2", "1"} {
		if !strings.Contains(summary, want) {
			t.Fatalf("summary %q missing count %q", summary, want)
		}
	}
	if _, _, ok := IdleNoticeSummary("plain text without tags"); ok {
		t.Fatal("a block without notification tags must not produce a summary")
	}
}

func TestDecideIdleTurn(t *testing.T) {
	block := "<scheduled-task>\nid: cron-1\nprompt: nightly build\n</scheduled-task>"

	decision := DecideIdleTurn(NewModel(80, 24), false, block)
	if !decision.Start {
		t.Fatal("an idle UI with notifications should start a turn")
	}
	if decision.Block != block || decision.Title == "" || decision.Summary == "" {
		t.Fatalf("unexpected decision: %+v", decision)
	}

	if DecideIdleTurn(NewModel(80, 24), false, "   ").Start {
		t.Fatal("an empty block must not start a turn")
	}

	busy := NewModel(80, 24)
	busy.Streaming = true
	if DecideIdleTurn(busy, false, block).Start {
		t.Fatal("a streaming UI must not start an idle turn")
	}

	draft := NewModel(80, 24)
	draft.Input.InsertString("typing")
	if DecideIdleTurn(draft, false, block).Start {
		t.Fatal("a draft must not be preempted by an idle turn")
	}

	attached := NewModel(80, 24)
	attached.PendingImages = []string{"shot.png"}
	if DecideIdleTurn(attached, false, block).Start {
		t.Fatal("pending image attachments must not be consumed by an idle turn")
	}

	if DecideIdleTurn(NewModel(80, 24), true, block).Start {
		t.Fatal("Plan mode must not start an idle turn")
	}

	untagged := DecideIdleTurn(NewModel(80, 24), false, "background output without tags")
	if !untagged.Start || untagged.Block != "background output without tags" {
		t.Fatalf("untagged payloads must still be delivered: %+v", untagged)
	}
}
