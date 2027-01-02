package tools

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/snapshot"
	"github.com/Mirelth/Mirelth-Forge/internal/team"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func newTestExecutor(t *testing.T, mode config.Mode, yes bool, confirm ConfirmFunc, subRunner func(context.Context, []string) ([]string, error)) (*synth.ToolExecutor, *Guard, string, string) {
	t.Helper()
	root := t.TempDir()
	cwd := filepath.Join(root, "work")
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(cwd, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := config.Load(config.Overrides{
		Provider: "demo",
		Cwd:      cwd,
		DataDir:  home,
		Mode:     mode,
		Yes:      yes,
	})
	pol := security.NewPolicy(cfg.Approval)
	snaps := snapshot.NewStore(cwd, home, "test-sess")
	guard := &Guard{
		Cfg:            &cfg,
		Policy:         pol,
		Snapshots:      snaps,
		Locks:          synth.NewFileLockManager(),
		Confirm:        confirm,
		SubagentRunner: subRunner,
	}
	reg, err := RegisterAll(&cfg, guard, nil, nil)
	if err != nil {
		t.Fatalf("RegisterAll: %v", err)
	}
	return synth.NewToolExecutor(reg), guard, cwd, home
}

func mustExec(t *testing.T, exec *synth.ToolExecutor, name string, args map[string]any) *synth.ToolResult {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	res, err := exec.Execute(context.Background(), &synth.ToolFunctionCall{
		ID:   "call-" + name,
		Name: name,
		Args: string(raw),
	})
	if err != nil {
		t.Fatalf("Execute(%s) returned error: %v", name, err)
	}
	return res
}

func TestReadWriteAndListDir(t *testing.T) {
	exec, _, cwd, _ := newTestExecutor(t, config.ModeBuild, true, nil, nil)

	// write_file creates parent directories
	wres := mustExec(t, exec, "write_file", map[string]any{
		"path":    "sub/hello.txt",
		"content": "line1\nline2\nline3\nline4",
	})
	if wres.IsError || !strings.Contains(wres.Content, "已创建") {
		t.Fatalf("write_file failed: %+v", wres)
	}

	// overwrite reports 已覆盖
	wres2 := mustExec(t, exec, "write_file", map[string]any{
		"path":    "sub/hello.txt",
		"content": "line1\nline2\nline3\nline4",
	})
	if wres2.IsError || !strings.Contains(wres2.Content, "已覆盖") {
		t.Fatalf("write_file overwrite failed: %+v", wres2)
	}

	// read_file with offset/limit
	rres := mustExec(t, exec, "read_file", map[string]any{
		"path":   "sub/hello.txt",
		"offset": 2,
		"limit":  2,
	})
	if rres.IsError || !strings.Contains(rres.Content, "2 | line2") || !strings.Contains(rres.Content, "offset=4") {
		t.Fatalf("read_file slice unexpected: %+v", rres)
	}

	// binary file rejected
	_ = os.WriteFile(filepath.Join(cwd, "bin.dat"), []byte{0, 1, 2, 3, 0, 4}, 0o644)
	bres := mustExec(t, exec, "read_file", map[string]any{"path": "bin.dat"})
	if !bres.IsError || !strings.Contains(bres.Content, "二进制") {
		t.Fatalf("expected binary rejection, got %+v", bres)
	}

	// path traversal rejected
	tres := mustExec(t, exec, "read_file", map[string]any{"path": "../escape.txt"})
	if !tres.IsError {
		t.Fatalf("expected path escape error, got %+v", tres)
	}

	// list_dir lists directories before files
	lres := mustExec(t, exec, "list_dir", map[string]any{})
	if lres.IsError {
		t.Fatalf("list_dir failed: %+v", lres)
	}
	subIdx := strings.Index(lres.Content, "sub/")
	binIdx := strings.Index(lres.Content, "bin.dat")
	if subIdx < 0 || binIdx < 0 || subIdx > binIdx {
		t.Fatalf("expected directory before file in list_dir: %s", lres.Content)
	}
}

func TestEditFileExactCRLFAndFuzzy(t *testing.T) {
	exec, _, cwd, _ := newTestExecutor(t, config.ModeBuild, true, nil, nil)

	// 1. Exact single & multi-match guard
	p := filepath.Join(cwd, "a.go")
	_ = os.WriteFile(p, []byte("foo\nbar\nfoo\n"), 0o644)
	ambig := mustExec(t, exec, "edit_file", map[string]any{"path": "a.go", "old_str": "foo", "new_str": "baz"})
	if !ambig.IsError || !strings.Contains(ambig.Content, "replace_all=true") {
		t.Fatalf("expected ambiguity error, got %+v", ambig)
	}
	all := mustExec(t, exec, "edit_file", map[string]any{"path": "a.go", "old_str": "foo", "new_str": "baz", "replace_all": true})
	if all.IsError {
		t.Fatalf("replace_all failed: %+v", all)
	}
	got, _ := os.ReadFile(p)
	if string(got) != "baz\nbar\nbaz\n" {
		t.Fatalf("unexpected replace_all output: %q", string(got))
	}

	// 2. Pure CRLF file preserves CRLF when old_str uses LF
	pcrlf := filepath.Join(cwd, "win.txt")
	_ = os.WriteFile(pcrlf, []byte("alpha\r\nbeta\r\ngamma\r\n"), 0o644)
	cres := mustExec(t, exec, "edit_file", map[string]any{
		"path":    "win.txt",
		"old_str": "alpha\nbeta",
		"new_str": "ALPHA\nBETA",
	})
	if cres.IsError || !strings.Contains(cres.Content, "保留 CRLF") {
		t.Fatalf("expected CRLF-preserving edit, got %+v", cres)
	}
	gotCRLF, _ := os.ReadFile(pcrlf)
	if string(gotCRLF) != "ALPHA\r\nBETA\r\ngamma\r\n" {
		t.Fatalf("CRLF not preserved: %q", string(gotCRLF))
	}

	// 3. Fuzzy indentation match + fuzzy ambiguity rejection
	pfuzzy := filepath.Join(cwd, "ind.go")
	_ = os.WriteFile(pfuzzy, []byte("func a() {\n\t\treturn 1\n}\n"), 0o644)
	fres := mustExec(t, exec, "edit_file", map[string]any{
		"path":    "ind.go",
		"old_str": "return   1",
		"new_str": "\treturn 2",
	})
	if fres.IsError || !strings.Contains(fres.Content, "模糊匹配") {
		t.Fatalf("expected fuzzy match, got %+v", fres)
	}
	_ = os.WriteFile(pfuzzy, []byte("  x  =  1\n    x   =   1\n"), 0o644)
	famb := mustExec(t, exec, "edit_file", map[string]any{
		"path":    "ind.go",
		"old_str": "x = 1",
		"new_str": "x = 2",
	})
	if !famb.IsError || !strings.Contains(famb.Content, "模糊匹配") {
		t.Fatalf("expected fuzzy ambiguity error, got %+v", famb)
	}
}

func TestApplyPatchMultiFileAndAtomicity(t *testing.T) {
	exec, _, cwd, _ := newTestExecutor(t, config.ModeBuild, true, nil, nil)
	_ = os.WriteFile(filepath.Join(cwd, "keep.txt"), []byte("one\ntwo\nthree\n"), 0o644)
	_ = os.WriteFile(filepath.Join(cwd, "drop.txt"), []byte("bye\n"), 0o644)

	// 1. Failing second hunk aborts entire patch with zero changes
	badPatch := strings.Join([]string{
		"*** Begin Patch",
		"*** Update File: keep.txt",
		"@@ -1,3 +1,3 @@",
		" one",
		"-two",
		"+TWO",
		" three",
		"*** Update File: keep.txt",
		"@@ -1,2 +1,2 @@",
		"-does_not_exist",
		"+nope",
		"*** End Patch",
	}, "\n")
	bres := mustExec(t, exec, "apply_patch", map[string]any{"patch": badPatch})
	if !bres.IsError {
		t.Fatalf("expected apply_patch failure, got %+v", bres)
	}
	rawKeep, _ := os.ReadFile(filepath.Join(cwd, "keep.txt"))
	if string(rawKeep) != "one\ntwo\nthree\n" {
		t.Fatalf("keep.txt should remain unchanged after failed patch, got %q", string(rawKeep))
	}

	// 2. Valid multi-op patch: update + add + delete
	goodPatch := strings.Join([]string{
		"*** Begin Patch",
		"*** Update File: keep.txt",
		"@@ -1,3 +1,3 @@",
		" one",
		"-two",
		"+TWO",
		" three",
		"*** Add File: added/new.txt",
		"+hello",
		"+world",
		"*** Delete File: drop.txt",
		"*** End Patch",
	}, "\n")
	gres := mustExec(t, exec, "apply_patch", map[string]any{"patch": goodPatch})
	if gres.IsError {
		t.Fatalf("apply_patch failed: %+v", gres)
	}
	rawKeep, _ = os.ReadFile(filepath.Join(cwd, "keep.txt"))
	if string(rawKeep) != "one\nTWO\nthree\n" {
		t.Fatalf("unexpected updated keep.txt: %q", string(rawKeep))
	}
	rawNew, err := os.ReadFile(filepath.Join(cwd, "added/new.txt"))
	if err != nil || string(rawNew) != "hello\nworld" {
		t.Fatalf("unexpected added/new.txt: %q err=%v", string(rawNew), err)
	}
	if _, err := os.Stat(filepath.Join(cwd, "drop.txt")); !os.IsNotExist(err) {
		t.Fatalf("expected drop.txt to be deleted")
	}
}

func TestGlobGrepAndRepoMap(t *testing.T) {
	exec, _, cwd, _ := newTestExecutor(t, config.ModeBuild, true, nil, nil)
	_ = os.MkdirAll(filepath.Join(cwd, "pkg"), 0o755)
	_ = os.MkdirAll(filepath.Join(cwd, "node_modules/x"), 0o755)
	longChinese := "const msg = \"" + strings.Repeat("你好世界", 120) + "\""
	_ = os.WriteFile(filepath.Join(cwd, "pkg/sample.go"), []byte("package pkg\nfunc HelloWorld() {}\n"+longChinese+"\n"), 0o644)
	_ = os.WriteFile(filepath.Join(cwd, "node_modules/x/skip.go"), []byte("func Ignored() {}\n"), 0o644)

	// glob skips node_modules
	gl := mustExec(t, exec, "glob", map[string]any{"pattern": "**/*.go"})
	if gl.IsError || !strings.Contains(gl.Content, "pkg/sample.go") || strings.Contains(gl.Content, "node_modules") {
		t.Fatalf("unexpected glob result: %+v", gl)
	}

	// grep with long Chinese line produces valid UTF-8 truncation
	gr := mustExec(t, exec, "grep", map[string]any{"pattern": "你好世界", "glob": "*.go"})
	if gr.IsError || !strings.Contains(gr.Content, "pkg/sample.go:3:") {
		t.Fatalf("unexpected grep result: %+v", gr)
	}
	if !utf8.ValidString(gr.Content) {
		t.Fatalf("grep truncated Chinese line into invalid UTF-8: %q", gr.Content)
	}

	// repo_map extracts symbols
	rm := mustExec(t, exec, "repo_map", map[string]any{})
	if rm.IsError || !strings.Contains(rm.Content, "HelloWorld") {
		t.Fatalf("unexpected repo_map result: %+v", rm)
	}
}

func TestBashExecutionTimeoutAndUTF8Truncation(t *testing.T) {
	exec, _, _, _ := newTestExecutor(t, config.ModeBuild, true, nil, nil)

	// Normal command
	okRes := mustExec(t, exec, "bash", map[string]any{"command": "echo forge-ok"})
	if okRes.IsError || !strings.Contains(okRes.Content, "forge-ok") {
		t.Fatalf("bash echo failed: %+v", okRes)
	}

	// Non-zero exit returns IsError
	failCmd := "exit 7"
	if runtime.GOOS == "windows" && currentShell().Kind == "cmd" {
		failCmd = "exit /b 7"
	}
	errRes := mustExec(t, exec, "bash", map[string]any{"command": failCmd})
	if !errRes.IsError || !strings.Contains(errRes.Content, "[exit 7]") {
		t.Fatalf("expected exit 7 error, got %+v", errRes)
	}

	// Without a TaskManager the timeout falls back to killing the process tree
	sleepCmd := "sleep 10"
	if runtime.GOOS == "windows" && currentShell().Kind == "cmd" {
		sleepCmd = "ping -n 10 127.0.0.1 >nul"
	}
	toRes := mustExec(t, exec, "bash", map[string]any{"command": sleepCmd, "timeout": 1})
	if !toRes.IsError || !strings.Contains(toRes.Content, "超时") {
		t.Fatalf("expected timeout error, got %+v", toRes)
	}
}

func TestGuardApprovalChoicesAndSpawnAgentTool(t *testing.T) {
	var seenPrompts []ApprovalPrompt
	choice := ChoiceNo
	var gotSubTasks []string
	subErr := error(nil)

	exec, guard, _, _ := newTestExecutor(t, config.ModeBuild, false,
		func(req ApprovalPrompt) ApprovalChoice {
			seenPrompts = append(seenPrompts, req)
			return choice
		},
		func(_ context.Context, prompts []string) ([]string, error) {
			gotSubTasks = append([]string(nil), prompts...)
			if subErr != nil {
				return nil, subErr
			}
			out := make([]string, len(prompts))
			for i, p := range prompts {
				out[i] = "done:" + p
			}
			return out, nil
		},
	)

	// 1. Denied write_file does not execute
	resNo := mustExec(t, exec, "write_file", map[string]any{"path": "sub/a.txt", "content": "hi"})
	if !resNo.IsError || !strings.Contains(resNo.Content, "拒绝") || len(seenPrompts) != 1 {
		t.Fatalf("expected rejection prompt, got res=%+v prompts=%d", resNo, len(seenPrompts))
	}

	// 2. ChoiceAlways remembers directory rule so second write in same dir skips prompt
	choice = ChoiceAlways
	resYes := mustExec(t, exec, "write_file", map[string]any{"path": "sub/a.txt", "content": "hi"})
	if resYes.IsError || len(seenPrompts) != 2 {
		t.Fatalf("expected ChoiceAlways success, got res=%+v prompts=%d", resYes, len(seenPrompts))
	}
	resSkip := mustExec(t, exec, "write_file", map[string]any{"path": "sub/b.txt", "content": "hi2"})
	if resSkip.IsError || len(seenPrompts) != 2 {
		t.Fatalf("expected remembered rule to skip prompt, got res=%+v prompts=%d", resSkip, len(seenPrompts))
	}
	if len(guard.Policy.List()) == 0 {
		t.Fatalf("expected remembered policy rule")
	}

	// 3. spawn_agent works in Plan mode and caps to 6 tasks
	guard.Cfg.Mode = config.ModePlan
	sres := mustExec(t, exec, "spawn_agent", map[string]any{
		"tasks": []string{"t1", "t2", "t3", "t4", "t5", "t6", "t7"},
	})
	if sres.IsError || len(gotSubTasks) != 6 || !strings.Contains(sres.Content, "[subagent-6]\ndone:t6") {
		t.Fatalf("unexpected spawn_agent result: res=%+v tasks=%v", sres, gotSubTasks)
	}

	// 4. spawn_agent surfaces runner error
	subErr = errors.New("boom")
	serr := mustExec(t, exec, "spawn_agent", map[string]any{"task": "single"})
	if !serr.IsError || !strings.Contains(serr.Content, "boom") {
		t.Fatalf("expected spawn_agent error, got %+v", serr)
	}
}

func TestWebHelpersAndSSRFEdgeCases(t *testing.T) {
	// htmlToText strips script/style and decodes entities
	html := `<html><head><style>body{color:red}</style><script>alert(1)</script></head><body><h1>Hello &amp; Welcome</h1><p>Line &lt;1&gt;</p></body></html>`
	plain := htmlToText(html)
	if strings.Contains(plain, "alert") || strings.Contains(plain, "color:red") || !strings.Contains(plain, "Hello & Welcome") || !strings.Contains(plain, "Line <1>") {
		t.Fatalf("unexpected htmlToText: %q", plain)
	}

	// Blocked hosts & IPs
	for _, host := range []string{"localhost", "foo.localhost", "metadata.google.internal", "169.254.169.254", "0177.0.0.1", "2130706433", "[::1]", "[::ffff:127.0.0.1]", "[64:ff9b::10.0.0.1]"} {
		if !IsBlockedHost(host) {
			t.Fatalf("expected IsBlockedHost(%q) = true", host)
		}
	}
	if IsBlockedHost("example.com") {
		t.Fatalf("example.com should not be blocked")
	}
	if IsBlockedIP(net.ParseIP("93.184.216.34")) {
		t.Fatalf("public IP should not be blocked")
	}
	if !IsBlockedIP(net.ParseIP("10.0.0.5")) || !IsBlockedIP(net.ParseIP("100.64.0.1")) {
		t.Fatalf("private/CGNAT IPs should be blocked")
	}
	if _, err := SafeDialContext(context.Background(), "tcp", "127.0.0.1:8080"); err == nil {
		t.Fatal("expected SafeDialContext to reject loopback IP")
	}
	if _, err := SafeDialContext(context.Background(), "tcp", "localhost:8080"); err == nil {
		t.Fatal("expected SafeDialContext to reject localhost")
	}
}

func TestSpawnAgentApprovalAndWorktreeBashGating(t *testing.T) {
	prompts := 0
	var promptedTools []string
	choice := ChoiceNo
	exec, guard, cwd, _ := newTestExecutor(t, config.ModeBuild, false, func(req ApprovalPrompt) ApprovalChoice {
		prompts++
		promptedTools = append(promptedTools, req.ToolName)
		return choice
	}, func(_ context.Context, ps []string) ([]string, error) {
		return ps, nil
	})
	guard.SubagentDispatch = func(_ context.Context, tasks []team.SubagentTask) ([]team.SubagentResult, error) {
		out := make([]team.SubagentResult, len(tasks))
		for i, tk := range tasks {
			out[i] = team.SubagentResult{Name: "w", Role: tk.Role, Output: "ok"}
		}
		return out, nil
	}

	// Read-only role (explorer) skips approval under ApprovalWrites
	resRO := mustExec(t, exec, "spawn_agent", map[string]any{"role": "explorer", "task": "scan"})
	if resRO.IsError || prompts != 0 {
		t.Fatalf("expected explorer spawn_agent without prompt, res=%+v prompts=%d", resRO, prompts)
	}

	// Writable role (coder) requires approval and respects denial
	resDen := mustExec(t, exec, "spawn_agent", map[string]any{"role": "coder", "task": "edit code"})
	if !resDen.IsError || prompts != 1 {
		t.Fatalf("expected writable spawn_agent denial to fail and prompt once, res=%+v prompts=%d", resDen, prompts)
	}

	// Writable role succeeds once approved
	choice = ChoiceYes
	resOK := mustExec(t, exec, "spawn_agent", map[string]any{"role": "coder", "task": "edit code"})
	if resOK.IsError || prompts != 2 {
		t.Fatalf("expected approved coder spawn_agent to succeed, res=%+v prompts=%d", resOK, prompts)
	}

	// Writable role via resume_id (even without explicit role) must trigger approval & Plan gate
	guard.TeamBoard = team.NewBoard()
	guard.TeamBoard.StartRun("r1", "subagents", "test")
	guard.TeamBoard.AddWorker(team.WorkerState{ID: "w-1-coder-1", Name: "coder-1", Role: "coder", Status: team.StatusCompleted})

	choice = ChoiceNo
	resRes := mustExec(t, exec, "spawn_agent", map[string]any{"task": "continue edit", "resume_id": "coder-1"})
	if !resRes.IsError || prompts != 3 {
		t.Fatalf("expected resume_id=coder-1 without role to trigger approval, res=%+v prompts=%d", resRes, prompts)
	}
	guard.Cfg.Mode = config.ModePlan
	resPlanResume := mustExec(t, exec, "spawn_agent", map[string]any{"task": "continue edit", "resume_id": "coder-1"})
	if !resPlanResume.IsError || !strings.Contains(resPlanResume.Content, "Plan") {
		t.Fatalf("expected Plan mode to block resume_id=coder-1, got %+v", resPlanResume)
	}
	guard.Cfg.Mode = config.ModeAsk
	resAskResume := mustExec(t, exec, "spawn_agent", map[string]any{"task": "continue edit", "resume_id": "coder-1"})
	if !resAskResume.IsError || !strings.Contains(resAskResume.Content, "Ask") {
		t.Fatalf("expected Ask mode to block resume_id=coder-1, got %+v", resAskResume)
	}
	guard.Cfg.Mode = config.ModeBuild

	// 4. Stale-read guard blocks overwriting externally modified file
	stalePath := filepath.Join(cwd, "stale.txt")
	_ = os.WriteFile(stalePath, []byte("v1"), 0o644)
	guard.Files = NewFileReadTracker()
	guard.Outputs = NewOutputStore(t.TempDir())
	prevMode := guard.Policy.Mode()
	guard.Policy.SetMode(config.ApprovalNever)
	defer guard.Policy.SetMode(prevMode)
	execStale, err := RegisterAll(guard.Cfg, guard, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	se := synth.NewToolExecutor(execStale)
	if r := mustExec(t, se, "read_file", map[string]any{"path": "stale.txt"}); r.IsError {
		t.Fatalf("read_file failed: %+v", r)
	}
	_ = os.WriteFile(stalePath, []byte("external-v2"), 0o644)
	if w := mustExec(t, se, "edit_file", map[string]any{"path": "stale.txt", "old_str": "v1", "new_str": "v3"}); !w.IsError || !strings.Contains(w.Content, "外部修改") {
		t.Fatalf("expected stale-read conflict error, got %+v", w)
	}

	// 5. Notebook .ipynb reading extracts cell text cleanly
	_ = os.WriteFile(filepath.Join(cwd, "demo.ipynb"), []byte(`{"cells":[{"cell_type":"markdown","source":["# Title"]},{"cell_type":"code","source":["print(123)"]}],"nbformat":4}`), 0o644)
	if nb := mustExec(t, se, "read_file", map[string]any{"path": "demo.ipynb"}); nb.IsError || !strings.Contains(nb.Content, "Cell 2 (code)") || !strings.Contains(nb.Content, "print(123)") {
		t.Fatalf("expected notebook cells extracted, got %+v", nb)
	}

	// 6. .gitignore matcher supports negation & nested dirs
	_ = os.WriteFile(filepath.Join(cwd, ".gitignore"), []byte("*.log\n!keep.log\ngen/\n"), 0o644)
	_ = os.MkdirAll(filepath.Join(cwd, "gen"), 0o755)
	_ = os.WriteFile(filepath.Join(cwd, "skip.log"), []byte("ignore-me"), 0o644)
	_ = os.WriteFile(filepath.Join(cwd, "keep.log"), []byte("keep-me"), 0o644)
	_ = os.WriteFile(filepath.Join(cwd, "gen", "out.go"), []byte("package gen"), 0o644)
	ig := newGitIgnoreMatcher(cwd)
	if !ig.Match("skip.log", false) || ig.Match("keep.log", false) || !ig.Match("gen/out.go", false) {
		t.Fatalf("unexpected gitignore matching: skip=%v keep=%v gen=%v", ig.Match("skip.log", false), ig.Match("keep.log", false), ig.Match("gen/out.go", false))
	}

	// 7. OutputStore offloads large outputs and supports grep & pagination
	var big strings.Builder
	for i := 1; i <= 400; i++ {
		big.WriteString("line-" + string(rune('0'+i%10)) + " payload-data-padding-0123456789abcdef\n")
	}
	big.WriteString("NEEDLE_FAIL_AT_LINE_401\n")
	off := guard.Outputs.FormatOffloaded("bash", big.String(), 400)
	if !strings.Contains(off, "out-1") || !strings.Contains(off, "read_tool_output") {
		t.Fatalf("expected offload pointer in summary:\n%s", off)
	}
	ro := mustExec(t, se, "read_tool_output", map[string]any{"id": "out-1", "grep": "NEEDLE_FAIL"})
	if ro.IsError || !strings.Contains(ro.Content, "NEEDLE_FAIL_AT_LINE_401") {
		t.Fatalf("read_tool_output grep failed: %+v", ro)
	}

	// 8. Live Mid-turn Steering injects queued instruction into next completed tool result
	guard.PushSteer("请改用 sync.RWMutex 实现")
	_ = os.WriteFile(filepath.Join(cwd, "steer.txt"), []byte("hello"), 0o644)
	sRead := mustExec(t, se, "read_file", map[string]any{"path": "steer.txt"})
	if sRead.IsError || !strings.Contains(sRead.Content, "<user-steering-instruction>") || !strings.Contains(sRead.Content, "sync.RWMutex") {
		t.Fatalf("expected steering instruction injected into tool result, got %+v", sRead)
	}

	// Worktree ScopedSubagentTools auto-approves writes inside worktree, but still gates bash
	wtDir := t.TempDir()
	wtChoice := ChoiceNo
	wtPrompts := 0
	wtGuard := &Guard{
		Cfg:    guard.Cfg,
		Policy: security.NewPolicy(config.ApprovalWrites),
		Confirm: func(req ApprovalPrompt) ApprovalChoice {
			wtPrompts++
			return wtChoice
		},
	}
	subTools := ScopedSubagentTools(guard.Cfg, wtGuard, wtDir, false)
	subReg := synth.NewToolRegistry()
	for _, st := range subTools {
		_ = subReg.Register(st)
	}
	subExec := synth.NewToolExecutor(subReg)

	wres := mustExec(t, subExec, "write_file", map[string]any{"path": "a.txt", "content": "hi"})
	if wres.IsError || wtPrompts != 0 {
		t.Fatalf("expected worktree write_file auto-approved without prompt, res=%+v prompts=%d", wres, wtPrompts)
	}
	bres := mustExec(t, subExec, "bash", map[string]any{"command": "echo hi"})
	if !bres.IsError || wtPrompts != 1 {
		t.Fatalf("expected worktree bash to trigger approval and fail on ChoiceNo, res=%+v prompts=%d", bres, wtPrompts)
	}
	_ = cwd
	_ = exec.Execute
}

func TestWebSearchParserSkillsAndTrustGatedHooks(t *testing.T) {
	// 1. DuckDuckGo HTML parsing + uddg redirect unwrapping
	sampleHTML := `<div class="result">
		<a class="result__a" href="//duckduckgo.com/l/?uddg=https%3A%2F%2Fgo.dev%2Fdoc%2F">Go <b>Documentation</b></a>
		<a class="result__snippet">Official Go &amp; stdlib docs.</a>
	</div>`
	hits := ParseDuckDuckGo(sampleHTML)
	if len(hits) != 1 || hits[0].URL != "https://go.dev/doc/" || hits[0].Title != "Go Documentation" || !strings.Contains(hits[0].Snippet, "Official Go & stdlib") {
		t.Fatalf("unexpected ParseDuckDuckGo hits: %+v", hits)
	}

	// 2. Agent Skills: global + project override + bundled resource sandboxing
	exec, guard, cwd, home := newTestExecutor(t, config.ModeBuild, true, nil, nil)
	_ = os.MkdirAll(filepath.Join(home, "skills"), 0o755)
	_ = os.WriteFile(filepath.Join(home, "skills", "review.md"), []byte("---\nname: review\ndescription: global review\n---\nglobal body"), 0o644)
	_ = os.MkdirAll(filepath.Join(cwd, ".forge", "skills", "review", "refs"), 0o755)
	_ = os.WriteFile(filepath.Join(cwd, ".forge", "skills", "review", "SKILL.md"), []byte("---\nname: review\ndescription: project review\n---\nproject instructions"), 0o644)
	_ = os.WriteFile(filepath.Join(cwd, ".forge", "skills", "review", "refs", "checklist.txt"), []byte("check-1\ncheck-2"), 0o644)

	if !security.TrustProjectInstructions(config.Config{Cwd: cwd, DataDir: home}) {
		t.Fatal("TrustProjectInstructions failed")
	}
	skills := LoadSkills(cwd, home)
	var review *SkillSpec
	for i := range skills {
		if skills[i].Name == "review" {
			if review != nil {
				t.Fatalf("duplicate review skill loaded: %+v", skills)
			}
			review = &skills[i]
		}
	}
	if review == nil || review.Source != "project" || !strings.Contains(SkillIndexText(skills), "project review") {
		t.Fatalf("unexpected review skill loaded: %+v", review)
	}
	sres := mustExec(t, exec, "use_skill", map[string]any{"name": "review"})
	if sres.IsError || !strings.Contains(sres.Content, "project instructions") || !strings.Contains(sres.Content, "refs/checklist.txt") {
		t.Fatalf("use_skill body failed: %+v", sres)
	}
	rres := mustExec(t, exec, "use_skill", map[string]any{"name": "review", "resource": "refs/checklist.txt"})
	if rres.IsError || !strings.Contains(rres.Content, "check-1") {
		t.Fatalf("use_skill resource failed: %+v", rres)
	}
	escRes := mustExec(t, exec, "use_skill", map[string]any{"name": "review", "resource": "../../../etc/passwd"})
	if !escRes.IsError {
		t.Fatalf("expected resource path traversal error, got %+v", escRes)
	}

	// 3. Project hooks.json SHA-256 trust gate + PreToolUse block + PostToolUse note
	// Reset taint left by the project use_skill test above so this sub-test isolates hook gating.
	guard.ResetTaint()
	blockCmd := "echo blocked-by-hook >&2 && exit 1"
	postCmd := "echo post-hook-ran"
	if runtime.GOOS == "windows" {
		blockCmd = "echo blocked-by-hook 1>&2 & exit /b 1"
		postCmd = "echo post-hook-ran"
	}
	hooksJSON := `{"PreToolUse":[{"matcher":"write_file","command":` + string(mustJSON(blockCmd)) + `}],"PostToolUse":[{"matcher":"read_file","command":` + string(mustJSON(postCmd)) + `}]}`
	_ = os.MkdirAll(filepath.Join(cwd, ".forge"), 0o755)
	_ = os.WriteFile(filepath.Join(cwd, ".forge", "hooks.json"), []byte(hooksJSON), 0o644)
	_ = os.WriteFile(filepath.Join(cwd, "note.txt"), []byte("hello"), 0o644)

	// Untrusted project hooks must NOT execute
	if ProjectHooksTrusted(*guard.Cfg) {
		t.Fatalf("expected untrusted project hooks initially")
	}
	wUntrusted := mustExec(t, exec, "write_file", map[string]any{"path": "ok.txt", "content": "1"})
	if wUntrusted.IsError {
		t.Fatalf("untrusted hook should not block write_file: %+v", wUntrusted)
	}

	// Trust project hooks -> PreToolUse blocks write_file, PostToolUse annotates read_file
	if !TrustProjectHooks(*guard.Cfg) || !ProjectHooksTrusted(*guard.Cfg) {
		t.Fatalf("TrustProjectHooks failed")
	}
	wBlocked := mustExec(t, exec, "write_file", map[string]any{"path": "ok2.txt", "content": "2"})
	if !wBlocked.IsError || !strings.Contains(wBlocked.Content, "blocked-by-hook") {
		t.Fatalf("expected PreToolUse hook block, got %+v", wBlocked)
	}
	rPost := mustExec(t, exec, "read_file", map[string]any{"path": "note.txt"})
	if rPost.IsError || !strings.Contains(rPost.Content, "post-hook-ran") {
		t.Fatalf("expected PostToolUse annotation, got %+v", rPost)
	}

	// Tampering hooks.json invalidates trust automatically
	_ = os.WriteFile(filepath.Join(cwd, ".forge", "hooks.json"), []byte(hooksJSON+"\n "), 0o644)
	if ProjectHooksTrusted(*guard.Cfg) {
		t.Fatalf("tampered hooks.json should invalidate trust")
	}
}

func TestGuardGlobalAndPathLockMutualExclusion(t *testing.T) {
	cwd := t.TempDir()
	cfg := config.Load(config.Overrides{
		Provider: "demo",
		Cwd:      cwd,
		DataDir:  cwd,
		Mode:     config.ModeBuild,
		Yes:      true,
	})
	guard := &Guard{
		Cfg:    &cfg,
		Policy: security.NewPolicy(cfg.Approval),
		Locks:  synth.NewFileLockManager(),
	}

	var pathActive int32
	var globalActive int32
	var overlapErr atomic.Value

	pathTool := &guardedTool{
		readOnly: false,
		guard:    guard,
		inner: &simpleTool{
			name:     "write_file",
			readOnly: false,
			fn: func(_ context.Context, _ map[string]any) (*synth.ToolResult, error) {
				atomic.AddInt32(&pathActive, 1)
				defer atomic.AddInt32(&pathActive, -1)
				if atomic.LoadInt32(&globalActive) != 0 {
					overlapErr.Store("path write overlapped with global op")
				}
				time.Sleep(15 * time.Millisecond)
				if atomic.LoadInt32(&globalActive) != 0 {
					overlapErr.Store("path write overlapped with global op after sleep")
				}
				return synth.NewToolResult("ok"), nil
			},
		},
	}

	globalTool := &guardedTool{
		readOnly: false,
		guard:    guard,
		inner: &simpleTool{
			name:     "global_mutator",
			readOnly: false,
			fn: func(_ context.Context, _ map[string]any) (*synth.ToolResult, error) {
				cur := atomic.AddInt32(&globalActive, 1)
				defer atomic.AddInt32(&globalActive, -1)
				if cur != 1 || atomic.LoadInt32(&pathActive) != 0 {
					overlapErr.Store("global op overlapped with another op")
				}
				time.Sleep(15 * time.Millisecond)
				if atomic.LoadInt32(&globalActive) != 1 || atomic.LoadInt32(&pathActive) != 0 {
					overlapErr.Store("global op overlapped after sleep")
				}
				return synth.NewToolResult("ok"), nil
			},
		},
	}

	var wg sync.WaitGroup
	for round := 0; round < 3; round++ {
		for _, p := range []string{"a.txt", "b.txt"} {
			pathArg := p
			wg.Add(1)
			go func() {
				defer wg.Done()
				raw, _ := json.Marshal(map[string]any{"path": pathArg, "content": "x"})
				if _, err := pathTool.Execute(context.Background(), raw); err != nil {
					overlapErr.Store(err.Error())
				}
			}()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := globalTool.Execute(context.Background(), json.RawMessage(`{}`)); err != nil {
				overlapErr.Store(err.Error())
			}
		}()
	}
	wg.Wait()
	if v := overlapErr.Load(); v != nil {
		t.Fatal(v)
	}
}

func TestBGTasksTodoMemoryAndOutputStore(t *testing.T) {
	exec, guard, cwd, home := newTestExecutor(t, config.ModeBuild, true, nil, nil)
	guard.Tasks = NewTaskManager()
	guard.Todos = NewTodoStore()
	guard.Outputs = NewOutputStore(home)
	defer guard.Tasks.KillAll()

	reg, err := RegisterAll(guard.Cfg, guard, nil, nil)
	if err != nil {
		t.Fatalf("RegisterAll: %v", err)
	}
	exec = synth.NewToolExecutor(reg)

	// 1. TodoStore + todo_write
	var updatedCount int
	guard.Todos.SetOnUpdate(func(items []TodoItem) { updatedCount = len(items) })
	tres := mustExec(t, exec, "todo_write", map[string]any{
		"items": []map[string]any{
			{"content": "Step 1", "status": "done"},
			{"content": "Step 2", "status": "in_progress"},
		},
	})
	if tres.IsError || updatedCount != 2 || !strings.Contains(tres.Content, "[1/2]") {
		t.Fatalf("todo_write unexpected: res=%+v updated=%d", tres, updatedCount)
	}

	// 2. memory_save + memory_read
	mreadEmpty := mustExec(t, exec, "memory_read", map[string]any{})
	if mreadEmpty.IsError || !strings.Contains(mreadEmpty.Content, "尚无持久化") {
		t.Fatalf("expected empty memory notice, got %+v", mreadEmpty)
	}
	msave := mustExec(t, exec, "memory_save", map[string]any{
		"content": "Always run go test -race before release.",
		"scope":   "project",
	})
	if msave.IsError || !strings.Contains(msave.Content, "project") {
		t.Fatalf("memory_save failed: %+v", msave)
	}
	mread := mustExec(t, exec, "memory_read", map[string]any{})
	if mread.IsError || !strings.Contains(mread.Content, "go test -race") {
		t.Fatalf("memory_read missing saved memory: %+v", mread)
	}

	// 3. OutputStore + read_tool_output
	var big strings.Builder
	for i := 1; i <= 120; i++ {
		if i == 77 {
			big.WriteString("line-077 NEEDLE_MARKER\n")
		} else {
			big.WriteString("line-padding-content-for-offload-store-test\n")
		}
	}
	off := guard.Outputs.FormatOffloaded("bash", big.String(), 300)
	if !strings.Contains(off, `id="out-1"`) {
		t.Fatalf("expected offloaded handle out-1, got %s", off)
	}
	rpage := mustExec(t, exec, "read_tool_output", map[string]any{"id": "out-1", "offset": 75, "limit": 5})
	if rpage.IsError || !strings.Contains(rpage.Content, "NEEDLE_MARKER") {
		t.Fatalf("read_tool_output pagination failed: %+v", rpage)
	}
	rgrep := mustExec(t, exec, "read_tool_output", map[string]any{"id": "out-1", "grep": "NEEDLE_.*"})
	if rgrep.IsError || !strings.Contains(rgrep.Content, "NEEDLE_MARKER") {
		t.Fatalf("read_tool_output grep failed: %+v", rgrep)
	}

	// 4. TaskManager Start/List/Output/Kill
	cmdStr := "echo bg-hello && sleep 5"
	if runtime.GOOS == "windows" {
		cmdStr = "echo bg-hello & ping -n 6 127.0.0.1 >nul"
	}
	info, err := guard.Tasks.Start(guard.Cfg, cmdStr, false, nil)
	if err != nil || info.ID == "" {
		t.Fatalf("TaskManager.Start failed: info=%+v err=%v (cwd=%s)", info, err, cwd)
	}
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		_, out, oerr := guard.Tasks.Output(info.ID, 10)
		if oerr == nil && strings.Contains(out, "bg-hello") {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	_, out, oerr := guard.Tasks.Output(info.ID, 10)
	if oerr != nil || !strings.Contains(out, "bg-hello") {
		t.Fatalf("expected bg-hello in background output, got out=%q err=%v", out, oerr)
	}
	if sum := guard.Tasks.RenderSummary(); !strings.Contains(sum, info.ID) {
		t.Fatalf("expected %s in RenderSummary: %s", info.ID, sum)
	}
	if err := guard.Tasks.Kill(info.ID); err != nil {
		t.Fatalf("TaskManager.Kill failed: %v", err)
	}
}

func mustJSON(s string) []byte {
	b, _ := json.Marshal(s)
	return b
}

func TestDuplicateToolCallGuard(t *testing.T) {
	cwd := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: cwd, DataDir: cwd, Mode: config.ModeBuild, Yes: true})
	guard := &Guard{Cfg: &cfg, Policy: security.NewPolicy(cfg.Approval), Locks: synth.NewFileLockManager()}
	guard.ResetLastSnapshot()

	var runs int32
	readTool := &guardedTool{
		readOnly: true,
		guard:    guard,
		inner: &simpleTool{
			name:     "read_file",
			readOnly: true,
			fn: func(_ context.Context, _ map[string]any) (*synth.ToolResult, error) {
				atomic.AddInt32(&runs, 1)
				return synth.NewToolResult("same content"), nil
			},
		},
	}
	args := map[string]any{"path": "a.txt"}
	raw, _ := json.Marshal(args)
	for i := 1; i <= 3; i++ {
		res, err := readTool.Execute(context.Background(), raw)
		if err != nil {
			t.Fatalf("call %d: %v", i, err)
		}
		if i < 3 && res.IsError {
			t.Fatalf("call %d unexpectedly blocked: %+v", i, res)
		}
		if i == 3 {
			if !res.IsError || !strings.Contains(res.Content, "已阻止本次 read_file 调用") {
				t.Fatalf("third identical read should be blocked, got %+v", res)
			}
		}
		if i == 2 && !strings.Contains(res.Content, "重复调用提示") {
			t.Fatalf("second identical call should carry a hint: %+v", res)
		}
	}
	if got := atomic.LoadInt32(&runs); got != 2 {
		t.Fatalf("inner executed %d times, want 2", got)
	}

	// A different argument is a different call and must run.
	other, _ := json.Marshal(map[string]any{"path": "b.txt"})
	if res, _ := readTool.Execute(context.Background(), other); res.IsError {
		t.Fatalf("different args should not be blocked: %+v", res)
	}
}

func TestToolSearchRevealsOptionalTools(t *testing.T) {
	cwd := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: cwd, DataDir: cwd, Mode: config.ModeBuild, Yes: true})
	guard := &Guard{Cfg: &cfg, Policy: security.NewPolicy(cfg.Approval), Locks: synth.NewFileLockManager()}
	reg, err := RegisterAll(&cfg, guard, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	search, ok := reg.Get("tool_search")
	if !ok {
		t.Fatal("tool_search not registered")
	}
	raw, _ := json.Marshal(map[string]any{"query": "lsp"})
	res, err := search.Execute(context.Background(), raw)
	if err != nil || res == nil || res.IsError {
		t.Fatalf("tool_search failed: %v %+v", err, res)
	}
	if !strings.Contains(res.Content, "lsp_symbols") {
		t.Fatalf("unexpected search result: %s", res.Content)
	}
	revealed := guard.RevealedTools()
	found := false
	for _, name := range revealed {
		if name == "lsp_symbols" {
			found = true
		}
	}
	if !found {
		t.Fatalf("lsp_symbols not revealed: %v", revealed)
	}
	if !guard.TakeRevealPending() {
		t.Fatal("revealPending should be true after discovery")
	}
}
