package runtime

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/tools"
	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

func p2BaseMessages() []synth.ChatMessage {
	return []synth.ChatMessage{
		{Role: "system", Content: "static system prefix bytes"},
		{Role: "user", Content: "fix the bug"},
	}
}

func TestEditCheckpointTriggersAtHalfOfMaxTurns16(t *testing.T) {
	state := newPromptGuardState(16)
	state.reset(16)
	msgs := p2BaseMessages()
	for round := 1; round <= 10; round++ {
		out := state.prepare(msgs)
		got := hasTag(out, editCheckpointTag)
		want := 0
		if round == 8 {
			want = 1
		}
		if got != want {
			t.Fatalf("round %d edit-checkpoint tags = %d, want %d", round, got, want)
		}
		// Append the completed round: a single read_file at round 1 keeps
		// hasAnyToolCall true while later text-only rounds break the streak,
		// isolating the 50% time trigger.
		if round == 1 {
			call, result := obsTestReadRound(1)
			msgs = append(msgs, call, result)
		} else {
			msgs = append(msgs, synth.ChatMessage{Role: "assistant", Content: fmt.Sprintf("thinking %d", round)})
		}
	}
}

func TestEditCheckpointTriggersAtHalfOfMaxTurns128(t *testing.T) {
	state := newPromptGuardState(128)
	state.reset(128)
	msgs := p2BaseMessages()
	for round := 1; round <= 66; round++ {
		out := state.prepare(msgs)
		got := hasTag(out, editCheckpointTag)
		want := 0
		if round == 64 {
			want = 1
		}
		if got != want {
			t.Fatalf("round %d edit-checkpoint tags = %d, want %d", round, got, want)
		}
		if round%5 == 1 {
			call, result := obsTestReadRound(round)
			msgs = append(msgs, call, result)
		} else {
			msgs = append(msgs, synth.ChatMessage{Role: "assistant", Content: fmt.Sprintf("thinking %d", round)})
		}
	}
}

func TestEditCheckpointTriggersOnReadOnlyStreak(t *testing.T) {
	state := newPromptGuardState(128)
	state.reset(128)
	msgs := p2BaseMessages()
	for round := 1; round <= 10; round++ {
		out := state.prepare(msgs)
		got := hasTag(out, editCheckpointTag)
		want := 0
		if round == 7 {
			want = 1
		}
		if got != want {
			t.Fatalf("round %d edit-checkpoint tags = %d, want %d", round, got, want)
		}
		if round == 7 {
			if state.editsCount != 0 || state.hasMutatingCall || state.hasVerifyAfterLastEdit || state.readOnlyStreak != 6 {
				t.Fatalf("unexpected phase state at checkpoint: edits=%d mutating=%v verify=%v streak=%d",
					state.editsCount, state.hasMutatingCall, state.hasVerifyAfterLastEdit, state.readOnlyStreak)
			}
			last := out[len(out)-1]
			if last.Role != "system" || !strings.Contains(last.Content, editCheckpointTag) {
				t.Fatalf("edit-checkpoint must be a trailing system message, got %+v", last)
			}
		}
		call, result := obsTestReadRound(round)
		msgs = append(msgs, call, result)
	}
}

func TestVerifyBeforeFinishReminderAndNoRepeatAfterEdit(t *testing.T) {
	state := newPromptGuardState(128)
	state.reset(128)
	msgs := p2BaseMessages()
	for round := 1; round <= 6; round++ {
		if out := state.prepare(msgs); hasTag(out, editCheckpointTag) != 0 {
			t.Fatalf("edit-checkpoint fired before 6 read-only rounds completed (round %d)", round)
		}
		call, result := obsTestReadRound(round)
		msgs = append(msgs, call, result)
	}
	// Round 7: six read-only rounds completed -> checkpoint fires.
	out := state.prepare(msgs)
	if hasTag(out, editCheckpointTag) != 1 {
		t.Fatalf("expected edit-checkpoint on round 7, got %d", hasTag(out, editCheckpointTag))
	}
	// Append an edit round; next request should carry verify-before-finish, not
	// a repeated edit-checkpoint.
	msgs = append(msgs,
		obsTestCall("edit-1", "edit_file", map[string]any{"path": "src/app.go", "old": "a", "new": "b"}),
		obsTestResult("edit-1", "updated src/app.go", false),
	)
	out = state.prepare(msgs)
	if got := hasTag(out, editCheckpointTag); got != 0 {
		t.Fatalf("edit-checkpoint repeated after edit: %d", got)
	}
	if got := hasTag(out, verifyBeforeFinishTag); got != 1 {
		t.Fatalf("verify-before-finish tags after edit = %d, want 1", got)
	}
	if state.editsCount != 1 || !state.hasMutatingCall || state.hasVerifyAfterLastEdit {
		t.Fatalf("phase state after edit = edits:%d mutating:%v verify:%v",
			state.editsCount, state.hasMutatingCall, state.hasVerifyAfterLastEdit)
	}
	last := out[len(out)-1]
	if last.Role != "system" || !strings.Contains(last.Content, verifyBeforeFinishTag) {
		t.Fatalf("verify-before-finish must be appended at tail, got %+v", last)
	}
	// A read-only round without any verification keeps the reminder.
	call, result := obsTestReadRound(7)
	msgs = append(msgs, call, result)
	out = state.prepare(msgs)
	if hasTag(out, editCheckpointTag) != 0 {
		t.Fatal("edit-checkpoint repeated after edit on read-only round")
	}
	if got := hasTag(out, verifyBeforeFinishTag); got != 1 {
		t.Fatalf("verify-before-finish tags before verify = %d, want 1", got)
	}
	// Running a targeted test after the edit clears the reminder.
	msgs = append(msgs,
		obsTestCall("test-1", "bash", map[string]any{"command": "go test ./..."}),
		obsTestResult("test-1", "ok  github.com/example/pkg", false),
	)
	out = state.prepare(msgs)
	if got := hasTag(out, verifyBeforeFinishTag); got != 0 {
		t.Fatalf("verify-before-finish remained after targeted test: %d", got)
	}
	if got := hasTag(out, editCheckpointTag); got != 0 {
		t.Fatalf("edit-checkpoint reappeared: %d", got)
	}
	if !state.hasVerifyAfterLastEdit {
		t.Fatal("hasVerifyAfterLastEdit should be true after test command")
	}
	// A second edit invalidates verification again.
	msgs = append(msgs,
		obsTestCall("edit-2", "edit_file", map[string]any{"path": "src/app.go", "old": "b", "new": "c"}),
		obsTestResult("edit-2", "updated src/app.go", false),
	)
	out = state.prepare(msgs)
	if state.hasVerifyAfterLastEdit {
		t.Fatal("second edit must reset hasVerifyAfterLastEdit")
	}
	if got := hasTag(out, verifyBeforeFinishTag); got != 1 {
		t.Fatalf("verify-before-finish tags after second edit = %d, want 1", got)
	}
	if state.editsCount != 2 {
		t.Fatalf("editsCount = %d, want 2", state.editsCount)
	}
}

func TestGuardKeepsSystemPrefixStableWithMaskingAndReminders(t *testing.T) {
	t.Setenv("FORGE_OBS_MASK", "1")
	t.Setenv("FORGE_OBS_KEEP_RECENT", "5")
	t.Setenv("FORGE_OBS_MASK_BATCH", "8")
	t.Setenv("FORGE_OBS_FOLD_CHARS", "1500")
	state := newPromptGuardState(128)
	state.setOutputStore(tools.NewOutputStore(t.TempDir()))
	state.setCwd(t.TempDir())
	state.reset(128)
	base := p2BaseMessages()
	msgs := append([]synth.ChatMessage(nil), base...)
	verifySeen := false
	for round := 1; round <= 12; round++ {
		out := state.prepare(msgs)
		if len(out) < 2 || out[0].Role != base[0].Role || out[0].Content != base[0].Content ||
			out[1].Role != base[1].Role || out[1].Content != base[1].Content {
			t.Fatalf("round %d changed the system/user prefix bytes", round)
		}
		for i, m := range out {
			if i < 2 || m.Role != "system" {
				continue
			}
			if !strings.Contains(m.Content, editCheckpointTag) && !strings.Contains(m.Content, verifyBeforeFinishTag) &&
				!strings.Contains(m.Content, budgetReminderTag) && !strings.Contains(m.Content, reflectionInterruptionTag) {
				t.Fatalf("round %d appended unexpected system message: %q", round, m.Content)
			}
			if strings.Contains(m.Content, verifyBeforeFinishTag) {
				verifySeen = true
			}
		}
		switch round {
		case 5:
			msgs = append(msgs,
				obsTestCall("edit-1", "edit_file", map[string]any{"path": "src/app.go", "old": "a", "new": "b"}),
				obsTestResult("edit-1", "updated src/app.go", false),
			)
		case 8:
			msgs = append(msgs,
				obsTestCall("test-1", "bash", map[string]any{"command": "go test ./..."}),
				obsTestResult("test-1", "ok", false),
			)
		default:
			call, result := obsTestReadRound(round)
			msgs = append(msgs, call, result)
		}
	}
	if !verifySeen {
		t.Fatal("expected verify-before-finish reminder to appear at least once")
	}
}
