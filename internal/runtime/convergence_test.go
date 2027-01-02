package runtime

import (
	"fmt"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/tools"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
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
				!strings.Contains(m.Content, budgetReminderTag) && !strings.Contains(m.Content, reflectionInterruptionTag) &&
				!strings.Contains(m.Content, "<exploration-funnel>") {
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

func TestBashPhaseClassificationReadOnlyCompounds(t *testing.T) {
	cwd := t.TempDir()
	cases := []string{
		"cd src && ls",
		"rg foo | head",
		"ls 2>&1",
		"find . -name '*.go' | head",
		"git diff | head",
		"ls >/dev/null 2>&1",
		"FOO=bar cat file",
		"cd src && rg foo | head",
	}
	for _, cmd := range cases {
		cls := classifyGuardCall("bash", map[string]any{"command": cmd}, cwd)
		if cls.mutating || cls.editsWorkspace || cls.verify {
			t.Errorf("command %q classified mutating=%v edits=%v verify=%v, want read-only",
				cmd, cls.mutating, cls.editsWorkspace, cls.verify)
		}
		prog := scanGuardProgress([]synth.ChatMessage{
			obsTestCall("c1", "bash", map[string]any{"command": cmd}),
			obsTestResult("c1", "ok", false),
		}, cwd)
		if prog.hasMutatingCall || prog.editsCount != 0 || prog.readOnlyStreak != 1 || prog.hasVerifyAfterEdit {
			t.Errorf("command %q progress mutating=%v edits=%d streak=%d verify=%v",
				cmd, prog.hasMutatingCall, prog.editsCount, prog.readOnlyStreak, prog.hasVerifyAfterEdit)
		}
	}
}

func TestBashPhaseClassificationCompoundEditAndVerify(t *testing.T) {
	cwd := t.TempDir()
	cases := []struct {
		name     string
		cmd      string
		wantPath string
	}{
		{"sed then test", "sed -i 's/a/b/' src/calc.go && go test ./...", "src/calc.go"},
		{"python then test", "python patch.py && go test ./...", "patch.py"},
		{"heredoc then test", "cat > src/calc.go <<'EOF'\npackage calc\n// sed -i inside heredoc is data\nexit 1\nEOF\ngo test ./...\n", "src/calc.go"},
		{"chained heredoc", "cat <<'EOF' > src/calc.go && go test ./...\npackage calc\nEOF\n", "src/calc.go"},
	}
	for _, tc := range cases {
		cls := classifyGuardCall("bash", map[string]any{"command": tc.cmd}, cwd)
		if !cls.mutating || !cls.editsWorkspace || !cls.verify || !cls.verifyAfterEdit {
			t.Errorf("%s: class = mutating:%v edits:%v verify:%v verifyAfter:%v",
				tc.name, cls.mutating, cls.editsWorkspace, cls.verify, cls.verifyAfterEdit)
		}
		foundPath := false
		for _, p := range cls.modifiedPaths {
			if strings.HasSuffix(strings.ReplaceAll(p, "\\", "/"), tc.wantPath) {
				foundPath = true
			}
		}
		if !foundPath {
			t.Errorf("%s: modifiedPaths = %v, want %q", tc.name, cls.modifiedPaths, tc.wantPath)
		}
		prog := scanGuardProgress([]synth.ChatMessage{
			obsTestCall("c1", "bash", map[string]any{"command": tc.cmd}),
			obsTestResult("c1", "ok", false),
		}, cwd)
		if !prog.hasMutatingCall || prog.editsCount != 1 || !prog.hasVerifyAfterEdit || prog.readOnlyStreak != 0 {
			t.Errorf("%s: progress mutating=%v edits=%d verify=%v streak=%d",
				tc.name, prog.hasMutatingCall, prog.editsCount, prog.hasVerifyAfterEdit, prog.readOnlyStreak)
		}
		norm := normalizeGuardPath(tc.wantPath, cwd)
		if _, ok := prog.modifiedFiles[norm]; !ok {
			t.Errorf("%s: modifiedFiles = %v, want %q", tc.name, prog.modifiedFiles, norm)
		}
	}

	// Verify-before-edit order must not count as verification after the edit.
	cmd := "go test ./... && sed -i 's/a/b/' src/calc.go"
	cls := classifyGuardCall("bash", map[string]any{"command": cmd}, cwd)
	if !cls.mutating || !cls.verify || cls.verifyAfterEdit {
		t.Fatalf("verify-before-edit class = mutating:%v verify:%v verifyAfter:%v", cls.mutating, cls.verify, cls.verifyAfterEdit)
	}
	prog := scanGuardProgress([]synth.ChatMessage{
		obsTestCall("c1", "bash", map[string]any{"command": cmd}),
		obsTestResult("c1", "ok", false),
	}, cwd)
	if prog.hasVerifyAfterEdit {
		t.Fatal("verify before edit must leave hasVerifyAfterLastEdit false")
	}
}

func TestBashReadOnlyCompoundsKeepCheckpointAndAvoidVerifyReminder(t *testing.T) {
	state := newPromptGuardState(128)
	state.reset(128)
	msgs := p2BaseMessages()
	readOnlyCmds := []string{"cd src && ls", "rg foo | head", "ls 2>&1", "cd src && ls", "rg foo | head", "ls 2>&1"}
	for round := 1; round <= 6; round++ {
		if out := state.prepare(msgs); hasTag(out, editCheckpointTag) != 0 || hasTag(out, verifyBeforeFinishTag) != 0 {
			t.Fatalf("round %d: read-only compound exploration triggered a reminder", round)
		}
		id := fmt.Sprintf("ro-%d", round)
		msgs = append(msgs,
			obsTestCall(id, "bash", map[string]any{"command": readOnlyCmds[round-1]}),
			obsTestResult(id, "ok", false),
		)
	}
	out := state.prepare(msgs)
	if hasTag(out, editCheckpointTag) != 1 {
		t.Fatalf("read-only compound exploration should trigger edit-checkpoint, got %d", hasTag(out, editCheckpointTag))
	}
	if hasTag(out, verifyBeforeFinishTag) != 0 {
		t.Fatal("read-only compound exploration must not trigger verify-before-finish")
	}
	// Compound edit+verify implements the edit and verification in one call.
	msgs = append(msgs,
		obsTestCall("edit-1", "bash", map[string]any{"command": "sed -i 's/a/b/' src/calc.go && go test ./..."}),
		obsTestResult("edit-1", "ok", false),
	)
	out = state.prepare(msgs)
	if hasTag(out, editCheckpointTag) != 0 {
		t.Fatal("edit-checkpoint repeated after compound edit")
	}
	if hasTag(out, verifyBeforeFinishTag) != 0 {
		t.Fatal("compound edit+verify should satisfy verify-before-finish")
	}
	if state.editsCount != 1 || !state.hasMutatingCall || !state.hasVerifyAfterLastEdit {
		t.Fatalf("state after compound edit+verify = edits:%d mutating:%v verify:%v",
			state.editsCount, state.hasMutatingCall, state.hasVerifyAfterLastEdit)
	}
}

func TestApplyPatchUnifiedDiffRecordsModifiedPaths(t *testing.T) {
	cwd := t.TempDir()
	unified := "--- a/src/app.go\n+++ b/src/app.go\n@@ -1,2 +1,2 @@\n-old\n+new\n"
	cls := classifyGuardCall("apply_patch", map[string]any{"patch": unified}, cwd)
	if !cls.mutating || !cls.editsWorkspace {
		t.Fatalf("apply_patch unified diff class = mutating:%v edits:%v", cls.mutating, cls.editsWorkspace)
	}
	found := false
	for _, p := range cls.modifiedPaths {
		if strings.HasSuffix(strings.ReplaceAll(p, "\\", "/"), "src/app.go") {
			found = true
		}
	}
	if !found {
		t.Fatalf("apply_patch unified diff modifiedPaths = %v, want src/app.go", cls.modifiedPaths)
	}
	prog := scanGuardProgress([]synth.ChatMessage{
		obsTestCall("p1", "apply_patch", map[string]any{"patch": unified}),
		obsTestResult("p1", "patched", false),
	}, cwd)
	if prog.editsCount != 1 || !prog.hasMutatingCall {
		t.Fatalf("apply_patch progress edits=%d mutating=%v", prog.editsCount, prog.hasMutatingCall)
	}
	if _, ok := prog.modifiedFiles["src/app.go"]; !ok {
		t.Fatalf("apply_patch modifiedFiles = %v, want src/app.go", prog.modifiedFiles)
	}
	// The *** Update File: format remains supported.
	markerPatch := "*** Begin Patch\n*** Update File: src/other.go\n@@\n-a\n+b\n*** End Patch\n"
	cls = classifyGuardCall("apply_patch", map[string]any{"patch": markerPatch}, cwd)
	markerOK := false
	for _, p := range cls.modifiedPaths {
		if strings.HasSuffix(strings.ReplaceAll(p, "\\", "/"), "src/other.go") {
			markerOK = true
		}
	}
	if !markerOK {
		t.Fatalf("apply_patch marker modifiedPaths = %v, want src/other.go", cls.modifiedPaths)
	}
	// Plain unified-diff headers without a/ or b/ prefixes are also accepted.
	plain := "--- src/plain.go\n+++ src/plain.go\n@@ -1 +1 @@\n-old\n+new\n"
	cls = classifyGuardCall("apply_patch", map[string]any{"patch": plain}, cwd)
	plainOK := false
	for _, p := range cls.modifiedPaths {
		if strings.HasSuffix(strings.ReplaceAll(p, "\\", "/"), "src/plain.go") {
			plainOK = true
		}
	}
	if !plainOK {
		t.Fatalf("apply_patch plain unified diff modifiedPaths = %v, want src/plain.go", cls.modifiedPaths)
	}
	prog = scanGuardProgress([]synth.ChatMessage{
		obsTestCall("p2", "apply_patch", map[string]any{"patch": plain}),
		obsTestResult("p2", "patched", false),
	}, cwd)
	if _, ok := prog.modifiedFiles["src/plain.go"]; !ok {
		t.Fatalf("apply_patch plain modifiedFiles = %v, want src/plain.go", prog.modifiedFiles)
	}
}

func TestBashPhaseClassificationSkipsCommentSegments(t *testing.T) {
	cwd := t.TempDir()
	readOnly := []string{
		"# inspect repo\ncd src && ls",
		"# don't run edits\nrg foo | head",
		"ls 2>&1 # trailing comment with && and quotes '",
		"cd src && ls\n# comment line only",
		"# only a comment",
	}
	for _, cmd := range readOnly {
		cls := classifyGuardCall("bash", map[string]any{"command": cmd}, cwd)
		if cls.mutating || cls.editsWorkspace || cls.verify {
			t.Errorf("commented read-only %q classified mutating=%v edits=%v verify=%v",
				cmd, cls.mutating, cls.editsWorkspace, cls.verify)
		}
	}
	prog := scanGuardProgress([]synth.ChatMessage{
		obsTestCall("c1", "bash", map[string]any{"command": "# inspect\ncd src && ls"}),
		obsTestResult("c1", "ok", false),
		obsTestCall("c2", "bash", map[string]any{"command": "# notes\nrg foo | head"}),
		obsTestResult("c2", "ok", false),
	}, cwd)
	if prog.hasMutatingCall || prog.editsCount != 0 || prog.readOnlyStreak != 2 || prog.hasVerifyAfterEdit {
		t.Fatalf("commented read-only progress mutating=%v edits=%d streak=%d verify=%v",
			prog.hasMutatingCall, prog.editsCount, prog.readOnlyStreak, prog.hasVerifyAfterEdit)
	}

	cmd := "# inspect state\nsed -i 's/a/b/' src/calc.go && go test ./... # run tests\n"
	cls := classifyGuardCall("bash", map[string]any{"command": cmd}, cwd)
	if !cls.mutating || !cls.editsWorkspace || !cls.verify || !cls.verifyAfterEdit {
		t.Fatalf("commented edit+verify class = mutating:%v edits:%v verify:%v verifyAfter:%v",
			cls.mutating, cls.editsWorkspace, cls.verify, cls.verifyAfterEdit)
	}
	pathOK := false
	for _, p := range cls.modifiedPaths {
		if strings.HasSuffix(strings.ReplaceAll(p, "\\", "/"), "src/calc.go") {
			pathOK = true
		}
	}
	if !pathOK {
		t.Fatalf("commented edit+verify modifiedPaths = %v, want src/calc.go", cls.modifiedPaths)
	}
	prog = scanGuardProgress([]synth.ChatMessage{
		obsTestCall("c1", "bash", map[string]any{"command": cmd}),
		obsTestResult("c1", "ok", false),
	}, cwd)
	if !prog.hasMutatingCall || prog.editsCount != 1 || !prog.hasVerifyAfterEdit {
		t.Fatalf("commented edit+verify progress mutating=%v edits=%d verify=%v",
			prog.hasMutatingCall, prog.editsCount, prog.hasVerifyAfterEdit)
	}
}

func TestBashPhaseClassificationCommandSubstitutions(t *testing.T) {
	cwd := t.TempDir()
	readOnly := classifyGuardCall("bash", map[string]any{"command": `echo "$(ls)"`}, cwd)
	if readOnly.mutating || readOnly.verify {
		t.Fatalf("read-only substitution classified mutating=%v verify=%v", readOnly.mutating, readOnly.verify)
	}
	edit := classifyGuardCall("bash", map[string]any{"command": `echo "$(sed -i 's/a/b/' src/calc.go)"`}, cwd)
	if !edit.mutating || !edit.editsWorkspace {
		t.Fatalf("edit substitution classified mutating=%v edits=%v", edit.mutating, edit.editsWorkspace)
	}
	pathOK := false
	for _, p := range edit.modifiedPaths {
		if strings.HasSuffix(strings.ReplaceAll(p, "\\", "/"), "src/calc.go") {
			pathOK = true
		}
	}
	if !pathOK {
		t.Fatalf("edit substitution modifiedPaths = %v, want src/calc.go", edit.modifiedPaths)
	}
}

func TestBashPhaseClassificationPhaseLocalReadOnlyAndSyntax(t *testing.T) {
	cwd := t.TempDir()
	readOnlyCases := []string{
		"grep -rn foo .",
		"go list ./...",
		"go env GOPATH",
		"go doc fmt.Println",
		"go version",
		"sort file.txt",
		"diff a.txt b.txt",
		"tree -L 2",
		"uniq file.txt",
		"cut -d: -f1 file",
		"tr a-z A-Z",
		"nl file.txt",
		"for f in *.go; do grep -rn foo \"$f\"; done",
		"if grep -q foo file; then echo ok; fi",
		"(cd src && grep foo .)",
		"{ grep foo .; }",
		"echo $((1+2))",
		"env FOO=1 grep foo .",
		"command grep foo .",
	}
	for _, cmd := range readOnlyCases {
		cls := classifyGuardCall("bash", map[string]any{"command": cmd}, cwd)
		if cls.mutating || cls.editsWorkspace || cls.verify {
			t.Errorf("read-only/syntax cmd %q classified mutating=%v edits=%v verify=%v",
				cmd, cls.mutating, cls.editsWorkspace, cls.verify)
		}
		prog := scanGuardProgress([]synth.ChatMessage{
			obsTestCall("c1", "bash", map[string]any{"command": cmd}),
			obsTestResult("c1", "ok", false),
		}, cwd)
		if prog.hasMutatingCall || prog.editsCount != 0 || prog.readOnlyStreak != 1 || prog.hasVerifyAfterEdit {
			t.Errorf("cmd %q progress mutating=%v edits=%d streak=%d verify=%v",
				cmd, prog.hasMutatingCall, prog.editsCount, prog.readOnlyStreak, prog.hasVerifyAfterEdit)
		}
	}

	verifyCases := []string{
		"if grep -q foo file; then go test ./...; fi",
		"time go test ./...",
		"env FOO=1 go test ./...",
		"command go test ./...",
	}
	for _, cmd := range verifyCases {
		cls := classifyGuardCall("bash", map[string]any{"command": cmd}, cwd)
		if !cls.verify || cls.mutating || cls.editsWorkspace {
			t.Errorf("verify syntax cmd %q classified verify=%v mutating=%v edits=%v",
				cmd, cls.verify, cls.mutating, cls.editsWorkspace)
		}
	}

	// sort -o writes a file and must remain an edit.
	sortOut := classifyGuardCall("bash", map[string]any{"command": "sort -o out.txt file.txt"}, cwd)
	if !sortOut.mutating || !sortOut.editsWorkspace {
		t.Fatalf("sort -o classified mutating=%v edits=%v, want edit", sortOut.mutating, sortOut.editsWorkspace)
	}

	// Wrapper prefixes must not hide a compound edit followed by verify.
	compound := classifyGuardCall("bash", map[string]any{"command": "env FOO=1 sed -i 's/a/b/' src/calc.go && go test ./..."}, cwd)
	if !compound.mutating || !compound.editsWorkspace || !compound.verify || !compound.verifyAfterEdit {
		t.Fatalf("wrapped edit+verify class = mutating:%v edits:%v verify:%v verifyAfter:%v",
			compound.mutating, compound.editsWorkspace, compound.verify, compound.verifyAfterEdit)
	}
}

func TestGuardBatchReadIsReadOnly(t *testing.T) {
	if !guardReadOnlyTools["batch_read"] {
		t.Fatal("guardReadOnlyTools must include batch_read")
	}
	cwd := t.TempDir()
	cls := classifyGuardCall("batch_read", map[string]any{
		"requests": []any{map[string]any{"path": "src/app.go", "offset": 1, "limit": 20}},
	}, cwd)
	if cls.mutating || cls.editsWorkspace || cls.verify {
		t.Fatalf("batch_read class = mutating:%v edits:%v verify:%v, want read-only",
			cls.mutating, cls.editsWorkspace, cls.verify)
	}
	prog := scanGuardProgress([]synth.ChatMessage{
		obsTestCall("br1", "batch_read", map[string]any{"requests": []any{}}),
		obsTestResult("br1", "ok", false),
	}, cwd)
	if prog.hasMutatingCall || prog.editsCount != 0 || prog.readOnlyStreak != 1 || prog.hasVerifyAfterEdit {
		t.Fatalf("batch_read progress mutating=%v edits=%d streak=%d verify=%v",
			prog.hasMutatingCall, prog.editsCount, prog.readOnlyStreak, prog.hasVerifyAfterEdit)
	}
}

func TestBashPhaseClassificationOneLineCaseAndFunction(t *testing.T) {
	cwd := t.TempDir()
	readOnlyCases := []string{
		`case x in a) grep -q foo file ;; esac`,
		`case "$x" in *.go) ls src ;; esac`,
		`function f { grep -q foo file; }`,
		`function scan() { grep -q foo file; }`,
		`scan() { grep -q foo file; }`,
		`scan () { grep -q foo file; }`,
	}
	for _, cmd := range readOnlyCases {
		cls := classifyGuardCall("bash", map[string]any{"command": cmd}, cwd)
		if cls.mutating || cls.editsWorkspace || cls.verify {
			t.Errorf("one-line case/function read-only %q classified mutating=%v edits=%v verify=%v",
				cmd, cls.mutating, cls.editsWorkspace, cls.verify)
		}
	}

	mutating := []struct {
		name     string
		cmd      string
		wantPath string
	}{
		{"case edit", `case x in a) sed -i 's/a/b/' src/calc.go ;; esac`, "src/calc.go"},
		{"case function edit", `case x in a) function f { rm -f src/x.go; } ;; esac`, "src/x.go"},
		{"function edit", `function f { sed -i 's/a/b/' src/calc.go; }`, "src/calc.go"},
		{"function paren edit", `function f() { sed -i 's/a/b/' src/calc.go; }`, "src/calc.go"},
		{"compact function edit", `f(){ sed -i 's/a/b/' src/calc.go; }`, "src/calc.go"},
		{"spaced function edit", `f () { sed -i 's/a/b/' src/calc.go; }`, "src/calc.go"},
	}
	for _, tc := range mutating {
		cls := classifyGuardCall("bash", map[string]any{"command": tc.cmd}, cwd)
		if !cls.mutating || !cls.editsWorkspace {
			t.Errorf("%s: class mutating=%v edits=%v, want edit", tc.name, cls.mutating, cls.editsWorkspace)
			continue
		}
		found := false
		for _, p := range cls.modifiedPaths {
			if strings.HasSuffix(strings.ReplaceAll(p, "\\", "/"), tc.wantPath) {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: modifiedPaths = %v, want %q", tc.name, cls.modifiedPaths, tc.wantPath)
		}
	}
}

func TestBashPhaseClassificationSedUniqXxdOutputs(t *testing.T) {
	cwd := t.TempDir()
	readOnlyCases := []string{
		`sed -n '1,20p' src/calc.go`,
		`sed -n 's/a/b/p' src/calc.go`,
		`sed 's/a/b/' src/calc.go`,
		`sed -e 's/a/b/' src/calc.go`,
		`sed --quiet -f script.sed src/calc.go`,
		`uniq file.txt`,
		`uniq -c file.txt`,
		`uniq -f 1 -s 2 file.txt`,
		`xxd file.bin`,
		`xxd -l 16 file.bin`,
		`xxd -p file.bin`,
		`xxd -c 16 -g 2 file.bin`,
	}
	for _, cmd := range readOnlyCases {
		cls := classifyGuardCall("bash", map[string]any{"command": cmd}, cwd)
		if cls.mutating || cls.editsWorkspace || cls.verify {
			t.Errorf("read-only cmd %q classified mutating=%v edits=%v verify=%v",
				cmd, cls.mutating, cls.editsWorkspace, cls.verify)
		}
	}

	mutating := []struct {
		name     string
		cmd      string
		wantPath string
	}{
		{"sed in-place", `sed -i 's/a/b/' src/calc.go`, "src/calc.go"},
		{"sed combined in-place", `sed -ni 's/a/b/p' src/calc.go`, "src/calc.go"},
		{"sed long in-place", `sed --in-place=.bak 's/a/b/' src/calc.go`, "src/calc.go"},
		{"uniq positional output", `uniq in.txt out.txt`, "out.txt"},
		{"uniq flags output", `uniq -c -f 1 in.txt out.txt`, "out.txt"},
		{"xxd positional output", `xxd in.bin out.txt`, "out.txt"},
		{"xxd flags output", `xxd -l 16 in.bin out.txt`, "out.txt"},
	}
	for _, tc := range mutating {
		cls := classifyGuardCall("bash", map[string]any{"command": tc.cmd}, cwd)
		if !cls.mutating || !cls.editsWorkspace {
			t.Errorf("%s: class mutating=%v edits=%v, want edit", tc.name, cls.mutating, cls.editsWorkspace)
			continue
		}
		found := false
		for _, p := range cls.modifiedPaths {
			if strings.HasSuffix(strings.ReplaceAll(p, "\\", "/"), tc.wantPath) {
				found = true
			}
		}
		if !found {
			t.Errorf("%s: modifiedPaths = %v, want %q", tc.name, cls.modifiedPaths, tc.wantPath)
		}
	}
}
