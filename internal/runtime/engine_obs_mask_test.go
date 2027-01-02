package runtime

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Mirelth/Mirelth-Forge/internal/tools"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func obsTestCall(id, name string, args map[string]any) synth.ChatMessage {
	raw, _ := json.Marshal(args)
	return synth.ChatMessage{
		Role:      "assistant",
		ToolCalls: []synth.FunctionCall{{ID: id, Name: name, Arguments: string(raw)}},
	}
}

func obsTestResult(id, content string, isErr bool) synth.ChatMessage {
	return synth.ChatMessage{Role: "tool", ToolCallID: id, Content: content, IsToolError: isErr}
}

func obsTestReadRound(i int) (synth.ChatMessage, synth.ChatMessage) {
	id := fmt.Sprintf("call-%02d", i)
	call := obsTestCall(id, "read_file", map[string]any{"path": fmt.Sprintf("src/file-%02d.go", i)})
	return call, obsTestResult(id, obsLongOutput(i), false)
}

func obsLongOutput(round int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "building target %02d\n", round)
	if round == 2 {
		b.WriteString("src/app.go:12:5: error: undefined: foo\n")
	}
	line := fmt.Sprintf("compile log padding round-%02d abcdefghijklmnopqrstuvwxyz0123456789\n", round)
	for b.Len() < 4000 {
		b.WriteString(line)
	}
	if round == 2 {
		b.WriteString("exit status 1\n")
	} else {
		b.WriteString("exit status 0\n")
	}
	return b.String()
}

func obsTestRequestChars(msgs []synth.ChatMessage) int {
	total := 0
	for _, m := range msgs {
		total += utf8.RuneCountInString(m.Content)
		total += utf8.RuneCountInString(m.Role)
		total += utf8.RuneCountInString(m.ToolCallID)
		for _, tc := range m.ToolCalls {
			total += utf8.RuneCountInString(tc.ID) + utf8.RuneCountInString(tc.Name) + utf8.RuneCountInString(tc.Arguments)
		}
	}
	return total
}

func newObsMaskTestState(t *testing.T, maxTurns int) (*promptGuardState, *tools.OutputStore) {
	t.Helper()
	t.Setenv("FORGE_OBS_MASK", "1")
	t.Setenv("FORGE_OBS_KEEP_RECENT", "5")
	t.Setenv("FORGE_OBS_MASK_BATCH", "8")
	t.Setenv("FORGE_OBS_FOLD_CHARS", "1500")
	store := tools.NewOutputStore(t.TempDir())
	state := newPromptGuardState(maxTurns)
	state.setOutputStore(store)
	state.setCwd(t.TempDir())
	state.reset(maxTurns)
	return state, store
}

func TestObservationMasking20RoundsCutsRequestCharsAndKeepsRecent(t *testing.T) {
	state, store := newObsMaskTestState(t, 64)
	msgs := []synth.ChatMessage{
		{Role: "system", Content: "static system prefix"},
		{Role: "user", Content: "fix the build"},
	}
	var projected []synth.ChatMessage
	for round := 1; round <= 20; round++ {
		call, result := obsTestReadRound(round)
		msgs = append(msgs, call, result)
		// prepare returns a non-destructive projection; the raw conversation
		// (our simulated session memory) must never be mutated.
		before := append([]synth.ChatMessage(nil), msgs...)
		projected = state.prepare(msgs)
		if !sameMessages(msgs, before) {
			t.Fatalf("round %d: prepare mutated the source conversation", round)
		}
	}

	rawChars := obsTestRequestChars(msgs)
	projChars := obsTestRequestChars(projected)
	if projChars*2 > rawChars {
		t.Fatalf("request chars did not drop >=50%%: raw=%d projected=%d", rawChars, projChars)
	}

	toolMsgs := 0
	for _, m := range projected {
		if m.Role != "tool" {
			continue
		}
		toolMsgs++
	}
	if toolMsgs != 20 {
		t.Fatalf("projected tool messages = %d, want 20", toolMsgs)
	}
	// Latest K=5 rounds (16..20) stay byte-identical and carry no mask marker.
	rawTool := []string{}
	projTool := []string{}
	for _, m := range msgs {
		if m.Role == "tool" {
			rawTool = append(rawTool, m.Content)
		}
	}
	for _, m := range projected {
		if m.Role == "tool" {
			projTool = append(projTool, m.Content)
		}
	}
	for i := 15; i < 20; i++ {
		if projTool[i] != rawTool[i] {
			t.Fatalf("recent round %d was modified by masking", i+1)
		}
		if strings.Contains(projTool[i], obsMaskTag) {
			t.Fatalf("recent round %d unexpectedly masked", i+1)
		}
	}
	// Old rounds folded with summary, exit code, first error line and output id.
	if !strings.Contains(projTool[0], obsMaskTag) {
		t.Fatalf("round 1 was not folded: %q", projTool[0])
	}
	if !strings.Contains(projTool[1], obsMaskTag) {
		t.Fatalf("round 2 was not folded: %q", projTool[1])
	}
	if !strings.Contains(projTool[0], "exit=0") {
		t.Fatalf("summary missing exit code: %q", projTool[0])
	}
	if !strings.Contains(projTool[1], "exit=1") || !strings.Contains(projTool[1], "undefined: foo") {
		t.Fatalf("summary lost exit code/first error line: %q", projTool[1])
	}
	id := tools.InlineOutputID(projTool[1])
	if id == "" {
		t.Fatalf("summary missing output_store id: %q", projTool[1])
	}
	page, err := store.Read(id, 1, 20, "undefined: foo")
	if err != nil || !strings.Contains(page, "undefined: foo") {
		t.Fatalf("masked full output not readable from store: err=%v page=%q", err, page)
	}
}

func TestObservationMaskingPreservesCriticalFrameForModifiedFile(t *testing.T) {
	state, store := newObsMaskTestState(t, 64)
	msgs := []synth.ChatMessage{
		{Role: "system", Content: "static system prefix"},
		{Role: "user", Content: "fix calc"},
	}
	for round := 1; round <= 20; round++ {
		id := fmt.Sprintf("call-%02d", round)
		if round == 2 {
			call := obsTestCall(id, "bash", map[string]any{"command": "go build ./..."})
			var b strings.Builder
			b.WriteString("src/calc.go:7:2: error: cannot find symbol add\n")
			for i := 0; i < 8; i++ {
				b.WriteString("nearby context line 0123456789 abcdefghijklmnopqrstuvwxyz\n")
			}
			b.WriteString("FAR_MIDDLE_FILLER_MARKER not part of the critical frame\n")
			for b.Len() < 4000 {
				b.WriteString("build log filler line 0123456789 abcdefghijklmnopqrstuvwxyz\n")
			}
			b.WriteString("exit status 1\n")
			msgs = append(msgs, call, obsTestResult(id, b.String(), true))
			continue
		}
		if round == 19 {
			call := obsTestCall(id, "edit_file", map[string]any{"path": "src/calc.go", "old": "a", "new": "b"})
			msgs = append(msgs, call, obsTestResult(id, "patched src/calc.go", false))
			continue
		}
		call, result := obsTestReadRound(round)
		msgs = append(msgs, call, result)
	}
	out := state.prepare(msgs)
	var toolContents []string
	for _, m := range out {
		if m.Role == "tool" {
			toolContents = append(toolContents, m.Content)
		}
	}
	if len(toolContents) != 20 {
		t.Fatalf("tool messages = %d, want 20", len(toolContents))
	}
	if !strings.Contains(toolContents[1], "src/calc.go:7:2: error") {
		t.Fatalf("critical error frame for recently modified file was lost: %q", toolContents[1])
	}
	if !strings.Contains(toolContents[1], obsMaskCriticalTag) {
		t.Fatalf("critical frame should be folded into a bounded excerpt: %q", toolContents[1])
	}
	if strings.Contains(toolContents[1], "FAR_MIDDLE_FILLER_MARKER") {
		t.Fatal("critical excerpt retained unbounded middle filler")
	}
	if len(toolContents[1]) >= 1500 {
		t.Fatalf("critical excerpt not bounded: %d chars", len(toolContents[1]))
	}
	if !strings.Contains(toolContents[1], "nearby context line") {
		t.Fatalf("critical excerpt lost bounded context: %q", toolContents[1])
	}
	id := tools.InlineOutputID(toolContents[1])
	if id == "" {
		t.Fatalf("critical excerpt missing output_store id: %q", toolContents[1])
	}
	if page, err := store.Read(id, 1, 1000, "FAR_MIDDLE_FILLER_MARKER"); err != nil || !strings.Contains(page, "FAR_MIDDLE_FILLER_MARKER") {
		t.Fatalf("full critical output not retrievable: err=%v page=%q", err, page)
	}
	if !strings.Contains(toolContents[0], obsMaskTag) {
		t.Fatalf("old non-critical output should still fold: %q", toolContents[0])
	}
}

func TestObservationMaskingWatermarkAdvancesInBatches(t *testing.T) {
	state, _ := newObsMaskTestState(t, 128)
	msgs := []synth.ChatMessage{
		{Role: "system", Content: "static system prefix"},
		{Role: "user", Content: "explore"},
	}
	var prev []synth.ChatMessage
	for round := 1; round <= 20; round++ {
		call, result := obsTestReadRound(round)
		msgs = append(msgs, call, result)
		out := state.prepare(msgs)
		switch round {
		case 8:
			if state.obsMaskWatermark != 3 {
				t.Fatalf("watermark after 8 rounds = %d, want 3", state.obsMaskWatermark)
			}
		case 15:
			if state.obsMaskWatermark != 3 {
				t.Fatalf("watermark after 15 rounds = %d, want 3 (batched)", state.obsMaskWatermark)
			}
			if len(out) < len(prev) {
				t.Fatalf("projected history shrank")
			}
			// Prefix through round 15 stays byte-identical between rounds 14 and 15.
			if !sameMessages(out[:len(msgs)-2], prev[:len(msgs)-2]) {
				t.Fatal("masked prefix changed between batch advances")
			}
		case 16:
			if state.obsMaskWatermark != 11 {
				t.Fatalf("watermark after 16 rounds = %d, want 11", state.obsMaskWatermark)
			}
		case 20:
			if state.obsMaskWatermark != 11 {
				t.Fatalf("watermark after 20 rounds = %d, want 11 (batched)", state.obsMaskWatermark)
			}
		}
		prev = out
	}
}

func TestObservationMaskingDisabledByEnvFallback(t *testing.T) {
	t.Setenv("FORGE_OBS_MASK", "0")
	store := tools.NewOutputStore(t.TempDir())
	state := newPromptGuardState(64)
	state.setOutputStore(store)
	state.reset(64)
	msgs := []synth.ChatMessage{
		{Role: "system", Content: "prefix"},
		{Role: "user", Content: "task"},
	}
	for round := 1; round <= 20; round++ {
		call, result := obsTestReadRound(round)
		msgs = append(msgs, call, result)
	}
	out := state.prepare(msgs)
	if !sameMessages(out[:len(msgs)], msgs) {
		t.Fatal("FORGE_OBS_MASK=0 must leave tool outputs untouched")
	}
	for _, m := range out {
		if strings.Contains(m.Content, obsMaskTag) {
			t.Fatalf("mask marker present while disabled: %q", m.Content)
		}
	}
	if state.obsCfg.enabled {
		t.Fatal("masking config should report disabled")
	}
}

func TestObservationMaskingKeepRecentEnvOverride(t *testing.T) {
	t.Setenv("FORGE_OBS_MASK", "1")
	t.Setenv("FORGE_OBS_KEEP_RECENT", "2")
	t.Setenv("FORGE_OBS_MASK_BATCH", "8")
	store := tools.NewOutputStore(t.TempDir())
	state := newPromptGuardState(128)
	state.setOutputStore(store)
	state.reset(128)
	msgs := []synth.ChatMessage{{Role: "system", Content: "p"}, {Role: "user", Content: "u"}}
	for round := 1; round <= 20; round++ {
		call, result := obsTestReadRound(round)
		msgs = append(msgs, call, result)
	}
	out := state.prepare(msgs)
	var toolContents []string
	for _, m := range out {
		if m.Role == "tool" {
			toolContents = append(toolContents, m.Content)
		}
	}
	for i := 18; i < 20; i++ {
		if strings.Contains(toolContents[i], obsMaskTag) {
			t.Fatalf("round %d must stay intact with FORGE_OBS_KEEP_RECENT=2", i+1)
		}
	}
	if !strings.Contains(toolContents[17], obsMaskTag) {
		t.Fatalf("round 18 should be folded with keep recent=2, got %q", toolContents[17])
	}
}

func TestObservationMaskingExtractsTaskOutputExitEquals(t *testing.T) {
	content := "[bg-1 | exited | exit=7] go test ./...\nok  \tgithub.com/example/pkg\t0.1s\n"
	for strings.Count(content, "\n") < 60 {
		content += "background task output padding line 0123456789 abcdefghijklmnopqrstuvwxyz\n"
	}
	if got := obsExtractExitCode(content, false); got != "7" {
		t.Fatalf("obsExtractExitCode(task_output exit=7) = %q, want 7", got)
	}
	state, _ := newObsMaskTestState(t, 128)
	msgs := []synth.ChatMessage{{Role: "system", Content: "p"}, {Role: "user", Content: "u"}}
	for round := 1; round <= 15; round++ {
		id := fmt.Sprintf("call-%02d", round)
		if round == 1 {
			msgs = append(msgs,
				obsTestCall(id, "task_output", map[string]any{"id": "bg-1"}),
				obsTestResult(id, content, false),
			)
			continue
		}
		call, result := obsTestReadRound(round)
		msgs = append(msgs, call, result)
	}
	out := state.prepare(msgs)
	var firstTool string
	for _, m := range out {
		if m.Role == "tool" {
			firstTool = m.Content
			break
		}
	}
	if !strings.Contains(firstTool, obsMaskTag) || !strings.Contains(firstTool, "exit=7") {
		t.Fatalf("task_output summary missing exit=7: %q", firstTool)
	}
}

func TestObservationMaskingSkipsFoldWithoutOutputStore(t *testing.T) {
	t.Setenv("FORGE_OBS_MASK", "1")
	t.Setenv("FORGE_OBS_KEEP_RECENT", "5")
	t.Setenv("FORGE_OBS_MASK_BATCH", "8")
	t.Setenv("FORGE_OBS_FOLD_CHARS", "1500")
	state := newPromptGuardState(128)
	state.reset(128)
	msgs := []synth.ChatMessage{{Role: "system", Content: "p"}, {Role: "user", Content: "u"}}
	for round := 1; round <= 20; round++ {
		call, result := obsTestReadRound(round)
		msgs = append(msgs, call, result)
	}
	out := state.prepare(msgs)
	if !sameMessages(out[:len(msgs)], msgs) {
		t.Fatal("without an OutputStore, masking must keep original observations")
	}
	for _, m := range out {
		if strings.Contains(m.Content, "output_id=none") {
			t.Fatalf("unexpected output_id=none emitted: %q", m.Content)
		}
	}
}

func TestObservationMaskingCacheUpgradesAndExpiresCriticalFramesIncrementally(t *testing.T) {
	state, store := newObsMaskTestState(t, 256)
	msgs := []synth.ChatMessage{{Role: "system", Content: "p"}, {Role: "user", Content: "u"}}
	toolContents := func(all []synth.ChatMessage) []string {
		var out []string
		for _, m := range all {
			if m.Role == "tool" {
				out = append(out, m.Content)
			}
		}
		return out
	}
	var critContent, plainContent, critID, plainID string
	for round := 1; round <= 40; round++ {
		out := state.prepare(msgs)
		switch round {
		case 20:
			toolMsgs := toolContents(out)
			critContent = toolMsgs[1]
			if !strings.Contains(critContent, obsMaskCriticalTag) || !strings.Contains(critContent, "src/calc.go:7:2: error") {
				t.Fatalf("round 20 round-2 output should upgrade to critical excerpt: %q", critContent)
			}
			if strings.Contains(critContent, "FAR_MIDDLE_FILLER_MARKER") {
				t.Fatal("incremental critical excerpt retained unbounded filler")
			}
			critID = tools.InlineOutputID(critContent)
		case 37:
			toolMsgs := toolContents(out)
			plainContent = toolMsgs[1]
			if strings.Contains(plainContent, obsMaskCriticalTag) {
				t.Fatalf("round 37 critical excerpt should expire once edit leaves recent window: %q", plainContent)
			}
			if !strings.Contains(plainContent, obsMaskTag) || !strings.Contains(plainContent, "exit=1") {
				t.Fatalf("round 37 should be a plain summary: %q", plainContent)
			}
			plainID = tools.InlineOutputID(plainContent)
		}
		id := fmt.Sprintf("call-%02d", round)
		switch round {
		case 2:
			var b strings.Builder
			b.WriteString("src/calc.go:7:2: error: cannot find symbol add\n")
			for i := 0; i < 8; i++ {
				b.WriteString("nearby context line 0123456789 abcdefghijklmnopqrstuvwxyz\n")
			}
			b.WriteString("FAR_MIDDLE_FILLER_MARKER not part of the critical frame\n")
			for b.Len() < 4000 {
				b.WriteString("build log filler line 0123456789 abcdefghijklmnopqrstuvwxyz\n")
			}
			b.WriteString("exit status 1\n")
			msgs = append(msgs,
				obsTestCall(id, "bash", map[string]any{"command": "go build ./..."}),
				obsTestResult(id, b.String(), true),
			)
		case 19:
			msgs = append(msgs,
				obsTestCall(id, "apply_patch", map[string]any{"patch": "--- a/src/calc.go\n+++ b/src/calc.go\n@@ -1 +1 @@\n-old\n+new\n"}),
				obsTestResult(id, "patched src/calc.go", false),
			)
		default:
			call, result := obsTestReadRound(round)
			msgs = append(msgs, call, result)
		}
	}
	if critContent == "" || plainContent == "" {
		t.Fatalf("incremental projections not captured (crit=%d plain=%d)", len(critContent), len(plainContent))
	}
	if critID == "" || critID != plainID {
		t.Fatalf("output id changed across critical upgrade/expiry: crit=%q plain=%q", critID, plainID)
	}
	if page, err := store.Read(critID, 1, 0, "FAR_MIDDLE_FILLER_MARKER"); err != nil || !strings.Contains(page, "FAR_MIDDLE_FILLER_MARKER") {
		t.Fatalf("full output not readable after cache transitions: err=%v page=%q", err, page)
	}
}
