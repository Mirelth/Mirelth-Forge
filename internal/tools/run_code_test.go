package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

func requirePython(t *testing.T) string {
	t.Helper()
	py, err := exec.LookPath("python")
	if err != nil {
		py3, e2 := exec.LookPath("python3")
		if e2 != nil {
			t.Skip("no python interpreter")
		}
		py = py3
	}
	return py
}

func runCodeTestConfig(t *testing.T, approval config.ApprovalMode) config.Config {
	t.Helper()
	dir := t.TempDir()
	return config.Load(config.Overrides{Provider: "demo", Cwd: dir, DataDir: dir, Mode: config.ModeBuild, Approval: approval, RunCode: true})
}

func runCodeTestGuard(cfg *config.Config, confirm ConfirmFunc) *Guard {
	return &Guard{Cfg: cfg, Policy: security.NewPolicy(cfg.Approval), Locks: synth.NewFileLockManager(), Confirm: confirm}
}

func executeRunCode(t *testing.T, tool *simpleTool, code string) *synth.ToolResult {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"language": "python", "code": code})
	res, err := tool.Execute(context.Background(), raw)
	if err != nil || res == nil {
		t.Fatalf("err=%v res=%v", err, res)
	}
	return res
}

func TestRunCodePython(t *testing.T) {
	requirePython(t)
	cfg := runCodeTestConfig(t, config.ApprovalWrites)
	var prompts int
	guard := runCodeTestGuard(&cfg, func(ApprovalPrompt) ApprovalChoice {
		prompts++
		return ChoiceYes
	})
	// Force the unsandboxed path so this test exercises the host interpreter
	// deterministically on every OS.
	tool := newRunCodeToolWithPlanner(&cfg, guard, func(string, security.SandboxOptions) security.SandboxPlan {
		return security.SandboxPlan{Kind: security.SandboxJobObject, Note: "test: no isolation"}
	})

	res := executeRunCode(t, tool, "print(6*7)")
	if res.IsError || !strings.Contains(res.Content, "42") {
		t.Fatalf("unexpected result: %+v", res)
	}
	if !strings.Contains(res.Content, "[exit 0]") {
		t.Fatalf("missing exit marker: %s", res.Content)
	}
	if prompts != 1 {
		t.Fatalf("unsandboxed execution must ask once, got %d prompt(s)", prompts)
	}

	res = executeRunCode(t, tool, "import sys; sys.exit(3)")
	if !res.IsError || !strings.Contains(res.Content, "[exit 3]") {
		t.Fatalf("non-zero exit not surfaced: %+v", res)
	}
}

func TestRunCodeWrapsRealSandboxPlan(t *testing.T) {
	py := requirePython(t)
	cfg := runCodeTestConfig(t, config.ApprovalNever)
	cfg.SandboxNetwork = true // run_code never grants network access
	guard := runCodeTestGuard(&cfg, func(ApprovalPrompt) ApprovalChoice {
		t.Error("sandboxed execution must not require manual approval")
		return ChoiceNo
	})
	var gotCommand string
	var gotOpts security.SandboxOptions
	tool := newRunCodeToolWithPlanner(&cfg, guard, func(command string, opts security.SandboxOptions) security.SandboxPlan {
		gotCommand, gotOpts = command, opts
		return security.SandboxPlan{
			Kind: security.SandboxSeatbelt,
			File: py,
			Args: []string{"-c", "print('wrapped-ok')"},
			Note: "test: real isolation",
		}
	})

	res := executeRunCode(t, tool, "print(6*7)")
	if res.IsError {
		t.Fatalf("sandboxed run failed: %+v", res)
	}
	if !strings.Contains(res.Content, "wrapped-ok") {
		t.Fatalf("plan.File/plan.Args were not used: %s", res.Content)
	}
	if strings.Contains(res.Content, "42") {
		t.Fatalf("raw interpreter ran instead of the sandbox plan: %s", res.Content)
	}
	if !strings.Contains(res.Content, "test: real isolation") {
		t.Fatalf("sandbox note missing from output: %s", res.Content)
	}
	if gotOpts.Network {
		t.Fatal("run_code must plan with Network=false")
	}
	if gotOpts.Cwd != cfg.Cwd || gotOpts.DataDir != cfg.DataDir {
		t.Fatalf("unexpected sandbox options: %+v", gotOpts)
	}
	if len(gotOpts.ExtraWritable) != 1 {
		t.Fatalf("script temp dir must be exposed to the sandbox, got %+v", gotOpts.ExtraWritable)
	}
	if !strings.Contains(gotCommand, gotOpts.ExtraWritable[0]) {
		t.Fatalf("sandbox command does not reference the writable temp dir: %q", gotCommand)
	}
	if !strings.Contains(gotCommand, "script.py") {
		t.Fatalf("sandbox command does not reference the script: %q", gotCommand)
	}
}

func TestRunCodeUnisolatedDeniedByApproval(t *testing.T) {
	requirePython(t)
	cfg := runCodeTestConfig(t, config.ApprovalWrites)
	var prompts []ApprovalPrompt
	guard := runCodeTestGuard(&cfg, func(req ApprovalPrompt) ApprovalChoice {
		prompts = append(prompts, req)
		return ChoiceNo
	})
	tool := newRunCodeToolWithPlanner(&cfg, guard, func(string, security.SandboxOptions) security.SandboxPlan {
		return security.SandboxPlan{Kind: security.SandboxJobObject, Note: "test: no FS/network isolation"}
	})

	res := executeRunCode(t, tool, "print(6*7)")
	if !res.IsError {
		t.Fatalf("denied run must be an error result: %+v", res)
	}
	if !strings.Contains(res.Content, "已拒绝执行 run_code") {
		t.Fatalf("missing refusal message: %s", res.Content)
	}
	if strings.Contains(res.Content, "42") {
		t.Fatalf("denied script executed anyway: %s", res.Content)
	}
	if len(prompts) != 1 {
		t.Fatalf("expected exactly one approval prompt, got %d", len(prompts))
	}
	if prompts[0].ToolName != "run_code" || !strings.Contains(prompts[0].Detail, "无真实沙箱隔离") {
		t.Fatalf("unexpected approval prompt: %+v", prompts[0])
	}
	if !strings.Contains(prompts[0].Preview, "test: no FS/network isolation") {
		t.Fatalf("prompt must state the actual isolation level: %q", prompts[0].Preview)
	}
}

func TestRunCodeApprovalNeverRejectedWithoutPrompt(t *testing.T) {
	requirePython(t)
	cfg := runCodeTestConfig(t, config.ApprovalNever)
	var prompts int
	guard := runCodeTestGuard(&cfg, func(ApprovalPrompt) ApprovalChoice {
		prompts++
		return ChoiceYes
	})
	tool := newRunCodeToolWithPlanner(&cfg, guard, func(string, security.SandboxOptions) security.SandboxPlan {
		return security.SandboxPlan{Kind: security.SandboxJobObject, Note: "test: no FS/network isolation"}
	})

	res := executeRunCode(t, tool, "print(6*7)")
	if !res.IsError {
		t.Fatalf("approval=never must refuse unsandboxed run_code: %+v", res)
	}
	if !strings.Contains(res.Content, "没有人工确认通道") {
		t.Fatalf("missing no-human-channel refusal: %s", res.Content)
	}
	if strings.Contains(res.Content, "42") {
		t.Fatalf("script executed without a human channel: %s", res.Content)
	}
	if prompts != 0 {
		t.Fatalf("approval=never must not rely on a Confirmer, got %d prompt(s)", prompts)
	}
}

func TestRunCodeInteractiveModesStillRequireConfirmation(t *testing.T) {
	requirePython(t)
	for _, mode := range []config.ApprovalMode{config.ApprovalWrites, config.ApprovalAll} {
		t.Run(string(mode), func(t *testing.T) {
			cfg := runCodeTestConfig(t, mode)
			var prompts int
			guard := runCodeTestGuard(&cfg, func(ApprovalPrompt) ApprovalChoice {
				prompts++
				return ChoiceYes
			})
			tool := newRunCodeToolWithPlanner(&cfg, guard, func(string, security.SandboxOptions) security.SandboxPlan {
				return security.SandboxPlan{Kind: security.SandboxJobObject, Note: "test: no FS/network isolation"}
			})

			res := executeRunCode(t, tool, "print(6*7)")
			if res.IsError || !strings.Contains(res.Content, "42") {
				t.Fatalf("%s: approved interactive run failed: %+v", mode, res)
			}
			if prompts != 1 {
				t.Fatalf("%s: expected one mandatory prompt, got %d", mode, prompts)
			}
		})
	}
}

func TestRunCodeUnisolatedFailsClosedWithoutConfirmer(t *testing.T) {
	requirePython(t)
	for _, tc := range []struct {
		name  string
		guard func(*config.Config) *Guard
	}{
		{"nil guard", func(*config.Config) *Guard { return nil }},
		{"nil confirm", func(cfg *config.Config) *Guard { return runCodeTestGuard(cfg, nil) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := runCodeTestConfig(t, config.ApprovalWrites)
			tool := newRunCodeToolWithPlanner(&cfg, tc.guard(&cfg), func(string, security.SandboxOptions) security.SandboxPlan {
				return security.SandboxPlan{Kind: security.SandboxUnsupported, Note: "test: unsupported"}
			})
			res := executeRunCode(t, tool, "print(6*7)")
			if !res.IsError || !strings.Contains(res.Content, "已拒绝执行 run_code") {
				t.Fatalf("must fail closed without a human confirmer: %+v", res)
			}
			if strings.Contains(res.Content, "42") {
				t.Fatalf("script executed without approval: %s", res.Content)
			}
		})
	}
}

func TestRunCodeTimeoutStillTerminates(t *testing.T) {
	requirePython(t)
	cfg := runCodeTestConfig(t, config.ApprovalWrites)
	guard := runCodeTestGuard(&cfg, func(ApprovalPrompt) ApprovalChoice { return ChoiceYes })
	tool := newRunCodeToolWithPlanner(&cfg, guard, func(string, security.SandboxOptions) security.SandboxPlan {
		return security.SandboxPlan{Kind: security.SandboxUnsupported, Note: "test: unsupported"}
	})

	raw, _ := json.Marshal(map[string]any{
		"language": "python",
		"code":     "import time; time.sleep(30)",
		"timeout":  1,
	})
	start := time.Now()
	res, err := tool.Execute(context.Background(), raw)
	if err != nil || res == nil {
		t.Fatalf("err=%v res=%v", err, res)
	}
	if time.Since(start) > 8*time.Second {
		t.Fatalf("timeout did not terminate the script promptly: %s", time.Since(start))
	}
	if !strings.Contains(res.Content, "[超时 1s，已终止]") {
		t.Fatalf("timeout marker missing: %+v", res)
	}
}

func TestRunCodeDescriptionStatesActualIsolation(t *testing.T) {
	realDesc := runCodeDescription(security.SandboxPlan{
		Kind: security.SandboxSeatbelt,
		File: "sandbox-exec",
		Note: "macOS Seatbelt（可写=工作目录+临时目录，网络=禁止）",
	})
	if !strings.Contains(realDesc, "脚本在 OS 沙箱内执行") {
		t.Fatalf("real isolation not advertised: %s", realDesc)
	}
	if strings.Contains(realDesc, "没有真实的文件系统/网络 OS 隔离") {
		t.Fatalf("real isolation described as unsandboxed: %s", realDesc)
	}

	for _, plan := range []security.SandboxPlan{
		{Kind: security.SandboxJobObject, Note: "仅 Windows Job Object 进程树清理，无文件系统与网络隔离"},
		{Kind: security.SandboxLandlock, Note: "仅检测到 Linux Landlock LSM ABI v1"},
		{Kind: security.SandboxUnsupported},
	} {
		desc := runCodeDescription(plan)
		if !strings.Contains(desc, "没有真实的文件系统/网络 OS 隔离") {
			t.Fatalf("%s: actual isolation missing from description: %s", plan.Kind, desc)
		}
		if !strings.Contains(desc, "交互式会话中每次调用都会强制人工审批") {
			t.Fatalf("%s: interactive mandatory approval missing from description: %s", plan.Kind, desc)
		}
		if !strings.Contains(desc, "无人工确认通道的运行模式") || !strings.Contains(desc, "approval=never / --yes") {
			t.Fatalf("%s: no-human-channel refusal missing from description: %s", plan.Kind, desc)
		}
		if strings.Contains(desc, "即使 approval 为自动模式也不会静默放行") {
			t.Fatalf("%s: description overclaims automatic-mode guarantees: %s", plan.Kind, desc)
		}
		if strings.Contains(desc, "只能访问工作目录") || strings.Contains(desc, "禁止联网") {
			t.Fatalf("%s: retained false isolation promise: %s", plan.Kind, desc)
		}
	}
}

func TestRunCodeRegistrationIsOptIn(t *testing.T) {
	dir := t.TempDir()
	base := config.Load(config.Overrides{Provider: "demo", Cwd: dir, DataDir: dir, Mode: config.ModeBuild, Yes: true})
	guard := &Guard{Cfg: &base, Policy: security.NewPolicy(base.Approval), Locks: synth.NewFileLockManager()}
	reg, err := RegisterAll(&base, guard, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reg.Get("run_code"); ok {
		t.Fatal("run_code must be opt-in")
	}
	on := base
	on.RunCode = true
	guard2 := &Guard{Cfg: &on, Policy: security.NewPolicy(on.Approval), Locks: synth.NewFileLockManager()}
	reg2, err := RegisterAll(&on, guard2, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := reg2.Get("run_code"); !ok {
		t.Fatal("run_code should be registered when enabled")
	}
}

// ---- JS PTC path ----

func executeRunCodeLang(t *testing.T, tool *simpleTool, lang, code string, timeout int) *synth.ToolResult {
	t.Helper()
	payload := map[string]any{"code": code}
	if lang != "" {
		payload["language"] = lang
	}
	if timeout > 0 {
		payload["timeout"] = timeout
	}
	raw, _ := json.Marshal(payload)
	res, err := tool.Execute(context.Background(), raw)
	if err != nil || res == nil {
		t.Fatalf("err=%v res=%v", err, res)
	}
	return res
}

func jsPTCTestTool(cfg *config.Config, guard *Guard) *simpleTool {
	return newRunCodeToolWithPlanner(cfg, guard, func(string, security.SandboxOptions) security.SandboxPlan {
		return security.SandboxPlan{Kind: security.SandboxUnsupported, Note: "test: unsupported"}
	})
}

func TestRunCodeJavaScriptBridgesToolsWithoutHostInterpreter(t *testing.T) {
	cfg := runCodeTestConfig(t, config.ApprovalWrites)
	if err := os.WriteFile(filepath.Join(cfg.Cwd, "a.txt"), []byte("alpha"), 0o600); err != nil {
		t.Fatal(err)
	}
	var prompts int
	guard := runCodeTestGuard(&cfg, func(ApprovalPrompt) ApprovalChoice {
		prompts++
		return ChoiceYes
	})
	tool := jsPTCTestTool(&cfg, guard)

	res := executeRunCodeLang(t, tool, "javascript", `tools.read_file({path: "a.txt"})`, 0)
	if res.IsError {
		t.Fatalf("js read failed: %+v", res)
	}
	if !strings.Contains(res.Content, "alpha") {
		t.Fatalf("tool result missing: %s", res.Content)
	}
	if !strings.Contains(res.Content, "[language=javascript ptc]") {
		t.Fatalf("missing PTC marker: %s", res.Content)
	}
	if !strings.Contains(res.Content, "内部桥接调用 1 次") {
		t.Fatalf("bridge call count missing: %s", res.Content)
	}
	if !strings.Contains(res.Content, "run_code 第 1 次") {
		t.Fatalf("model run_code sequence missing: %s", res.Content)
	}
	if prompts != 0 {
		t.Fatalf("read-only tools inside PTC must not require approval, got %d prompt(s)", prompts)
	}

	// language defaults to javascript (no python/node on the host needed).
	res = executeRunCodeLang(t, tool, "", `1 + 1`, 0)
	if res.IsError || !strings.Contains(res.Content, "[language=javascript ptc]") || !strings.Contains(res.Content, "2") {
		t.Fatalf("default language must be javascript PTC: %+v", res)
	}

	// js is an alias.
	res = executeRunCodeLang(t, tool, "js", `"alias-ok"`, 0)
	if res.IsError || !strings.Contains(res.Content, "alias-ok") {
		t.Fatalf("js alias failed: %+v", res)
	}
}

func TestRunCodeJavaScriptWriteGoesThroughApproval(t *testing.T) {
	cfg := runCodeTestConfig(t, config.ApprovalWrites)
	target := filepath.Join(cfg.Cwd, "a.txt")
	if err := os.WriteFile(target, []byte("alpha"), 0o600); err != nil {
		t.Fatal(err)
	}
	code := `tools.edit_file({path: "a.txt", old_str: "alpha", new_str: "beta"})`

	denied := runCodeTestGuard(&cfg, func(ApprovalPrompt) ApprovalChoice { return ChoiceNo })
	res := executeRunCodeLang(t, jsPTCTestTool(&cfg, denied), "javascript", code, 0)
	if !res.IsError || !strings.Contains(res.Content, "用户拒绝") {
		t.Fatalf("denied edit must surface the refusal: %+v", res)
	}
	if got, _ := os.ReadFile(target); string(got) != "alpha" {
		t.Fatalf("denied edit changed the file: %q", got)
	}

	allowed := runCodeTestGuard(&cfg, func(ApprovalPrompt) ApprovalChoice { return ChoiceYes })
	res = executeRunCodeLang(t, jsPTCTestTool(&cfg, allowed), "javascript", code, 0)
	if res.IsError {
		t.Fatalf("approved edit failed: %+v", res)
	}
	if got, _ := os.ReadFile(target); string(got) != "beta" {
		t.Fatalf("approved edit did not apply: %q", got)
	}
}

func TestRunCodeJavaScriptPromiseAll(t *testing.T) {
	cfg := runCodeTestConfig(t, config.ApprovalWrites)
	for name, content := range map[string]string{"a.txt": "AAA", "b.txt": "BBBB"} {
		if err := os.WriteFile(filepath.Join(cfg.Cwd, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	guard := runCodeTestGuard(&cfg, func(ApprovalPrompt) ApprovalChoice { return ChoiceYes })
	tool := jsPTCTestTool(&cfg, guard)

	res := executeRunCodeLang(t, tool, "javascript", `
Promise.all([
  tools.read_file({path: "a.txt"}),
  tools.read_file({path: "b.txt"}),
]).then(v => v.map(s => s.replace(/[^A-Z]/g, "")).join(","))
`, 0)
	if res.IsError || !strings.Contains(res.Content, "AAA,BBBB") {
		t.Fatalf("Promise.all over read_file failed: %+v", res)
	}
}

func TestRunCodeJavaScriptSyntaxErrorSuggestsFallback(t *testing.T) {
	cfg := runCodeTestConfig(t, config.ApprovalWrites)
	guard := runCodeTestGuard(&cfg, func(ApprovalPrompt) ApprovalChoice { return ChoiceYes })
	tool := jsPTCTestTool(&cfg, guard)

	res := executeRunCodeLang(t, tool, "javascript", `tools.read_file({path: "a.txt"`, 0)
	if !res.IsError || !strings.Contains(res.Content, "SyntaxError") {
		t.Fatalf("syntax error not surfaced: %+v", res)
	}
	if !strings.Contains(res.Content, "单次读/写/编辑/搜索请直接使用原生工具") ||
		!strings.Contains(res.Content, "不要反复试错") {
		t.Fatalf("syntax error hint missing: %s", res.Content)
	}
	if !strings.Contains(res.Content, "run_code 第 1 次") {
		t.Fatalf("failed program must still be counted as a model run_code call: %s", res.Content)
	}
}

func TestRunCodeJavaScriptTimeout(t *testing.T) {
	cfg := runCodeTestConfig(t, config.ApprovalWrites)
	guard := runCodeTestGuard(&cfg, func(ApprovalPrompt) ApprovalChoice { return ChoiceYes })
	tool := jsPTCTestTool(&cfg, guard)

	start := time.Now()
	res := executeRunCodeLang(t, tool, "javascript", `while (true) {}`, 1)
	if !res.IsError || !strings.Contains(res.Content, "超时") {
		t.Fatalf("infinite loop not interrupted: %+v", res)
	}
	if elapsed := time.Since(start); elapsed > 8*time.Second {
		t.Fatalf("timeout took too long: %s", elapsed)
	}
}

func TestRunCodeJavaScriptDescriptionStatesPTCBoundary(t *testing.T) {
	cfg := runCodeTestConfig(t, config.ApprovalWrites)
	guard := runCodeTestGuard(&cfg, func(ApprovalPrompt) ApprovalChoice { return ChoiceYes })
	desc := jsPTCTestTool(&cfg, guard).desc
	for _, want := range []string{
		"默认 language=javascript",
		"JS PTC 隔离边界",
		"tools.read_file",
		"tools.batch_read",
		"tools.progress_note",
		"tools.write_file",
		"tools.parallel",
		"同步批量编排",
		"CPU 时间片配额",
		"采样式",
		"store(key,value)",
		"审批策略",
		"写前快照",
		"16KB",
		"多文件聚合",
		"大日志分析",
		"批量变换",
		"默认关闭",
		"不适用（直接调用原生工具）",
		"不要为了“统一入口”用 run_code 包一层",
		"遇到语法错误时修正一次或改回原生工具",
	} {
		if !strings.Contains(desc, want) {
			t.Fatalf("description missing %q: %s", want, desc)
		}
	}
	// The prompt is narrowed to high-ROI batch scenarios instead of advertising
	// generic multi-step scripting.
	for _, bad := range []string{"执行一段脚本完成多步操作", "数据处理、批量文件变换、计算"} {
		if strings.Contains(desc, bad) {
			t.Fatalf("description still advertises generic scripting %q: %s", bad, desc)
		}
	}
	// The JS path must not inherit host-mode isolation claims.
	for _, bad := range []string{"禁止联网", "只能访问工作目录"} {
		if strings.Contains(desc, bad) {
			t.Fatalf("description overclaims isolation with %q", bad)
		}
	}
}

func TestRunCodeJavaScriptParallelRequiresAutoAllowedReads(t *testing.T) {
	cfg := runCodeTestConfig(t, config.ApprovalAll)
	if err := os.WriteFile(filepath.Join(cfg.Cwd, "a.txt"), []byte("alpha"), 0o600); err != nil {
		t.Fatal(err)
	}
	var prompts int
	guard := runCodeTestGuard(&cfg, func(ApprovalPrompt) ApprovalChoice {
		prompts++
		return ChoiceYes
	})
	tool := jsPTCTestTool(&cfg, guard)

	// approval=all needs a prompt per call; concurrent prompts from worker
	// goroutines would race the interactive UI, so the batch is refused.
	res := executeRunCodeLang(t, tool, "javascript", `tools.parallel([{tool: "read_file", args: {path: "a.txt"}}])`, 0)
	if !res.IsError || !strings.Contains(res.Content, "只读") {
		t.Fatalf("approval=all must refuse parallel reads: %+v", res)
	}
	res = executeRunCodeLang(t, tool, "javascript", `tools.read_file({path: "a.txt"})`, 0)
	if res.IsError || prompts != 1 {
		t.Fatalf("sequential read must still work with one prompt: %+v prompts=%d", res, prompts)
	}
}

func TestRunCodeJavaScriptErrorIsTruncated(t *testing.T) {
	cfg := runCodeTestConfig(t, config.ApprovalWrites)
	guard := runCodeTestGuard(&cfg, func(ApprovalPrompt) ApprovalChoice { return ChoiceYes })
	tool := jsPTCTestTool(&cfg, guard)

	res := executeRunCodeLang(t, tool, "javascript", `throw "x".repeat(30000)`, 0)
	if !res.IsError {
		t.Fatalf("thrown script must be an error result: %+v", res)
	}
	if len(res.Content) > 17000 {
		t.Fatalf("error path bypassed the 16KB truncation: %d bytes", len(res.Content))
	}
	if !strings.Contains(res.Content, "错误信息已截断") {
		t.Fatalf("missing truncation marker: %q", res.Content[:80])
	}
}

func TestRunCodeJavaScriptStoreKeepsErrorSemantics(t *testing.T) {
	cfg := runCodeTestConfig(t, config.ApprovalWrites)
	if err := os.WriteFile(filepath.Join(cfg.Cwd, "a.txt"), []byte("alpha"), 0o600); err != nil {
		t.Fatal(err)
	}
	guard := runCodeTestGuard(&cfg, func(ApprovalPrompt) ApprovalChoice { return ChoiceNo })
	tool := jsPTCTestTool(&cfg, guard)

	res := executeRunCodeLang(t, tool, "javascript", `
try {
  tools.edit_file({path: "a.txt", old_str: "alpha", new_str: "beta"}, {store: "err"});
  "no-error";
} catch (e) {
  [
    e.isError,
    e.message.indexOf("用户拒绝") >= 0,
    e.message.indexOf("已缓存") >= 0,
    (load("err") || "").indexOf("用户拒绝") >= 0,
  ].join("|");
}
`, 0)
	if res.IsError || !strings.Contains(res.Content, "true|true|true|true") {
		t.Fatalf("store option swallowed the approval refusal: %+v", res)
	}
	if got, _ := os.ReadFile(filepath.Join(cfg.Cwd, "a.txt")); string(got) != "alpha" {
		t.Fatalf("denied edit changed the file: %q", got)
	}
}

func TestRunCodeJavaScriptBashApproval(t *testing.T) {
	cfg := runCodeTestConfig(t, config.ApprovalWrites)
	marker := "should-not-exist.txt"

	denied := runCodeTestGuard(&cfg, func(ApprovalPrompt) ApprovalChoice { return ChoiceNo })
	res := executeRunCodeLang(t, jsPTCTestTool(&cfg, denied), "javascript",
		fmt.Sprintf(`tools.bash({command: %q})`, "echo ran > "+marker), 0)
	if !res.IsError || !strings.Contains(res.Content, "用户拒绝") {
		t.Fatalf("denied bash must surface the refusal: %+v", res)
	}
	if _, err := os.Stat(filepath.Join(cfg.Cwd, marker)); !os.IsNotExist(err) {
		t.Fatal("denied bash command still ran")
	}

	allowed := runCodeTestGuard(&cfg, func(ApprovalPrompt) ApprovalChoice { return ChoiceYes })
	res = executeRunCodeLang(t, jsPTCTestTool(&cfg, allowed), "javascript", `tools.bash({command: "echo bridge-ok"})`, 0)
	if res.IsError || !strings.Contains(res.Content, "bridge-ok") {
		t.Fatalf("approved bash failed: %+v", res)
	}
}

// guardedRunCode is exactly how RegisterAll exposes run_code to the model: a
// guardedTool that holds Guard.rwBarrier for the whole call. PTC re-enters
// guardedTool from inside that call, so the regression only reproduces through
// this wrapper with a real Guard (Locks non-nil).
func guardedRunCode(t *testing.T, cfg *config.Config, guard *Guard) synth.Tool {
	t.Helper()
	if guard.Locks == nil {
		t.Fatal("regression requires a Guard with a non-nil Locks manager")
	}
	return &guardedTool{inner: jsPTCTestTool(cfg, guard), guard: guard}
}

// executeToolWithin fails instead of hanging when a nested call self-deadlocks.
func executeToolWithin(t *testing.T, tool synth.Tool, raw []byte, limit time.Duration) *synth.ToolResult {
	t.Helper()
	type outcome struct {
		res *synth.ToolResult
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		res, err := tool.Execute(context.Background(), raw)
		done <- outcome{res: res, err: err}
	}()
	select {
	case o := <-done:
		if o.err != nil || o.res == nil {
			t.Fatalf("err=%v res=%v", o.err, o.res)
		}
		return o.res
	case <-time.After(limit):
		t.Fatalf("run_code did not return within %s: nested PTC tool call self-deadlocked on Guard.rwBarrier", limit)
		return nil
	}
}

func TestRunCodeJavaScriptNestedBashDoesNotRelockGlobalBarrier(t *testing.T) {
	cfg := runCodeTestConfig(t, config.ApprovalWrites)
	guard := runCodeTestGuard(&cfg, func(ApprovalPrompt) ApprovalChoice { return ChoiceYes })
	// A redirect makes the command non-read-only, so the nested bash call
	// takes the global write barrier (the path that used to self-deadlock).
	raw, _ := json.Marshal(map[string]any{
		"language": "javascript",
		"code":     `tools.bash({command: "echo nested-lock-ok > nested-lock.txt"})`,
	})

	res := executeToolWithin(t, guardedRunCode(t, &cfg, guard), raw, 10*time.Second)
	if res.IsError {
		t.Fatalf("nested bash through a locked run_code failed: %+v", res)
	}
	if got, _ := os.ReadFile(filepath.Join(cfg.Cwd, "nested-lock.txt")); strings.TrimSpace(string(got)) != "nested-lock-ok" {
		t.Fatalf("nested bash did not run: %q", got)
	}
}

func TestRunCodeJavaScriptNestedWriteTakesPathLockOnly(t *testing.T) {
	cfg := runCodeTestConfig(t, config.ApprovalWrites)
	target := filepath.Join(cfg.Cwd, "nested.txt")
	if err := os.WriteFile(target, []byte("before"), 0o600); err != nil {
		t.Fatal(err)
	}
	var nestedPrompts int
	guard := runCodeTestGuard(&cfg, func(req ApprovalPrompt) ApprovalChoice {
		if req.ToolName != "run_code" {
			nestedPrompts++
		}
		return ChoiceYes
	})
	raw, _ := json.Marshal(map[string]any{
		"language": "javascript",
		"code": `[
  tools.write_file({path: "nested.txt", content: "written-by-ptc"}),
  tools.edit_file({path: "nested.txt", old_str: "written-by-ptc", new_str: "edited-by-ptc"}),
].join("|")`,
	})

	res := executeToolWithin(t, guardedRunCode(t, &cfg, guard), raw, 10*time.Second)
	if res.IsError {
		t.Fatalf("nested write/edit through a locked run_code failed: %+v", res)
	}
	if got, _ := os.ReadFile(target); string(got) != "edited-by-ptc" {
		t.Fatalf("nested writes did not apply: %q", got)
	}
	// Skipping the barrier must not skip approvals.
	if nestedPrompts != 2 {
		t.Fatalf("nested writes must still ask once per call, got %d prompt(s)", nestedPrompts)
	}

	denied := runCodeTestGuard(&cfg, func(req ApprovalPrompt) ApprovalChoice {
		if req.ToolName == "run_code" {
			return ChoiceYes // let the script start; deny only the nested write
		}
		return ChoiceNo
	})
	rawDenied, _ := json.Marshal(map[string]any{
		"language": "javascript",
		"code":     `tools.write_file({path: "denied.txt", content: "nope"})`,
	})
	res = executeToolWithin(t, guardedRunCode(t, &cfg, denied), rawDenied, 10*time.Second)
	if !res.IsError || !strings.Contains(res.Content, "用户拒绝") {
		t.Fatalf("denied nested write must surface the refusal: %+v", res)
	}
	if _, err := os.Stat(filepath.Join(cfg.Cwd, "denied.txt")); !os.IsNotExist(err) {
		t.Fatal("denied nested write still created the file")
	}
}

func TestRunCodeJavaScriptNestedParallelReadsDoNotRelockBarrier(t *testing.T) {
	cfg := runCodeTestConfig(t, config.ApprovalNever)
	if err := os.WriteFile(filepath.Join(cfg.Cwd, "a.txt"), []byte("AAA"), 0o600); err != nil {
		t.Fatal(err)
	}
	guard := runCodeTestGuard(&cfg, func(ApprovalPrompt) ApprovalChoice {
		t.Error("read-only parallel batch inside PTC must not prompt in approval=never")
		return ChoiceNo
	})
	raw, _ := json.Marshal(map[string]any{
		"language": "javascript",
		"code":     `tools.parallel([{tool: "read_file", args: {path: "a.txt"}}]).join("")`,
	})

	res := executeToolWithin(t, guardedRunCode(t, &cfg, guard), raw, 10*time.Second)
	if res.IsError || !strings.Contains(res.Content, "AAA") {
		t.Fatalf("nested parallel read through a locked run_code failed: %+v", res)
	}
}

func TestNestedGuardLockMarkerIsScopedToGuard(t *testing.T) {
	guard := &Guard{}
	other := &Guard{}
	ctx := withNestedGuardLock(context.Background(), guard)
	if !nestedGuardLockHeld(ctx, guard) {
		t.Fatal("marker must be visible for the guard that set it")
	}
	if nestedGuardLockHeld(ctx, other) {
		t.Fatal("marker must not unlock a different Guard")
	}
	if nestedGuardLockHeld(context.Background(), guard) {
		t.Fatal("marker must not apply without being set")
	}
	if nestedGuardLockHeld(withNestedGuardLock(context.Background(), nil), guard) {
		t.Fatal("nil guard must not produce a marker")
	}
}

func TestRunCodeJavaScriptWebSearchBridgeIsWired(t *testing.T) {
	cfg := runCodeTestConfig(t, config.ApprovalWrites)
	guard := runCodeTestGuard(&cfg, func(ApprovalPrompt) ApprovalChoice { return ChoiceYes })
	tool := jsPTCTestTool(&cfg, guard)

	// Missing query fails before any network call: this only proves the tool is
	// mounted and routed through the guarded registry.
	res := executeRunCodeLang(t, tool, "javascript", `tools.web_search({})`, 0)
	if !res.IsError || !strings.Contains(res.Content, "web_search 调用失败") || !strings.Contains(res.Content, "缺少 query") {
		t.Fatalf("web_search bridge not wired: %+v", res)
	}

	// Network tools never enter the concurrent read-only batch.
	res = executeRunCodeLang(t, tool, "javascript", `tools.parallel([{tool: "web_search", args: {query: "x"}}])`, 0)
	if !res.IsError || !strings.Contains(res.Content, "只读") {
		t.Fatalf("web_search must not run inside tools.parallel: %+v", res)
	}
}

func TestRunCodeJavaScriptCanceled(t *testing.T) {
	cfg := runCodeTestConfig(t, config.ApprovalWrites)
	guard := runCodeTestGuard(&cfg, func(ApprovalPrompt) ApprovalChoice { return ChoiceYes })
	tool := jsPTCTestTool(&cfg, guard)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	raw, _ := json.Marshal(map[string]any{"language": "javascript", "code": `1 + 1`})
	res, err := tool.Execute(ctx, raw)
	if err != nil || res == nil {
		t.Fatalf("err=%v res=%v", err, res)
	}
	if !res.IsError || !strings.Contains(res.Content, "已取消") {
		t.Fatalf("canceled context must not report success: %+v", res)
	}
}

func TestRunCodeWriteIsolatedPlanKeepsApproval(t *testing.T) {
	py := requirePython(t)
	cfg := runCodeTestConfig(t, config.ApprovalWrites)
	var prompts int
	var detail string
	guard := runCodeTestGuard(&cfg, func(req ApprovalPrompt) ApprovalChoice {
		prompts++
		detail = req.Detail
		return ChoiceYes
	})
	tool := newRunCodeToolWithPlanner(&cfg, guard, func(string, security.SandboxOptions) security.SandboxPlan {
		return security.SandboxPlan{
			Kind:    security.SandboxRestrictedToken,
			File:    py,
			Args:    []string{"-c", "print('write-isolated-ok')"},
			Network: true,
			Note:    "test: partial isolation only",
		}
	})
	res := executeRunCode(t, tool, "print(6*7)")
	if res.IsError || !strings.Contains(res.Content, "write-isolated-ok") {
		t.Fatalf("write-isolated plan was not executed: %+v", res)
	}
	if strings.Contains(res.Content, "42") {
		t.Fatalf("raw interpreter ran instead of the write-isolated plan: %s", res.Content)
	}
	if prompts != 1 {
		t.Fatalf("write-only isolation must keep the approval gate, got %d prompt(s)", prompts)
	}
	if !strings.Contains(detail, "部分隔离") {
		t.Fatalf("approval detail must describe partial isolation: %q", detail)
	}
	if strings.Contains(detail, "文件读取未隔离") || strings.Contains(detail, "工作目录外的文件") {
		t.Fatalf("approval detail must not hardcode a boundary: %q", detail)
	}
}

func TestRunCodeWriteIsolatedPlanDeniedWithoutHuman(t *testing.T) {
	requirePython(t)
	cfg := runCodeTestConfig(t, config.ApprovalNever)
	guard := runCodeTestGuard(&cfg, func(ApprovalPrompt) ApprovalChoice {
		t.Error("approval=never must not prompt")
		return ChoiceNo
	})
	tool := newRunCodeToolWithPlanner(&cfg, guard, func(string, security.SandboxOptions) security.SandboxPlan {
		return security.SandboxPlan{
			Kind:    security.SandboxRestrictedToken,
			File:    "forge-sandbox-wrapper",
			Args:    []string{"never-runs"},
			Network: true,
			Note:    "test: write isolation only",
		}
	})
	res := executeRunCode(t, tool, "print('must-not-run')")
	if !res.IsError || !strings.Contains(res.Content, "已拒绝执行 run_code") {
		t.Fatalf("write-isolated plan without a human channel must be refused: %+v", res)
	}
}

func TestRunCodeDescriptionDistinguishesWriteIsolation(t *testing.T) {
	const note = "Windows 写入隔离：可写=工作目录+ExtraWritable；Everyone 可写目录仍可写，其余位置写入=拒绝"
	desc := runCodeDescription(security.SandboxPlan{
		Kind:    security.SandboxRestrictedToken,
		File:    "forge.exe",
		Network: true,
		Note:    note,
	})
	if !strings.Contains(desc, "部分隔离的沙箱内执行") {
		t.Fatalf("partial isolation missing from description: %s", desc)
	}
	if !strings.Contains(desc, note) {
		t.Fatalf("description must carry the plan note verbatim: %s", desc)
	}
	if strings.Contains(desc, "脚本在 OS 沙箱内执行") {
		t.Fatalf("write-only level must not be described as full isolation: %s", desc)
	}
	for _, forbidden := range []string{
		"文件写入受限于工作目录/临时目录",
		"文件读取未隔离",
		"可读写工作目录外的文件",
		"可读取工作目录外的文件",
	} {
		if strings.Contains(desc, forbidden) {
			t.Fatalf("description contains hardcoded boundary %q: %s", forbidden, desc)
		}
	}
	if !strings.Contains(desc, "仍会强制人工审批") {
		t.Fatalf("write-only level must keep mandatory approval: %s", desc)
	}
}

func TestRunCodeDescriptionMatchesRealPlanNote(t *testing.T) {
	dir := t.TempDir()
	plan := security.PlanSandbox(runCodeNativeProbe(), security.SandboxOptions{Cwd: dir, Network: false})
	if !plan.WriteIsolated() {
		t.Skipf("no write-isolated plan on this host: %s", plan.Kind)
	}
	desc := runCodeDescription(plan)
	if plan.Note != "" && !strings.Contains(desc, plan.Note) {
		t.Fatalf("description does not match the real plan note: %s (note: %s)", desc, plan.Note)
	}
	for _, forbidden := range []string{"文件写入受限于工作目录/临时目录", "文件读取未隔离"} {
		if strings.Contains(desc, forbidden) {
			t.Fatalf("description contradicts the real plan note (%q): %s", forbidden, desc)
		}
	}
}

func TestRunCodeRealPlanBashWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows-specific bash regression")
	}
	shell := currentShell()
	if shell.Kind != "bash" {
		t.Skipf("no Git Bash available: %s", shell.Kind)
	}
	cfg := runCodeTestConfig(t, config.ApprovalWrites)
	var prompts int
	guard := runCodeTestGuard(&cfg, func(ApprovalPrompt) ApprovalChoice {
		prompts++
		return ChoiceYes
	})
	tool := newRunCodeTool(&cfg, guard)
	res := executeRunCodeLang(t, tool, "bash", "echo bash-real-plan-ok", 0)
	if res.IsError || !strings.Contains(res.Content, "bash-real-plan-ok") {
		t.Fatalf("real-plan bash script did not run: %+v", res)
	}
	if strings.Contains(res.Content, "[exit 3221225794]") || strings.Contains(res.Content, "[exit -1073741502]") {
		t.Fatalf("bash crashed under the Windows token sandbox: %s", res.Content)
	}
	if prompts != 1 {
		t.Fatalf("bash must keep the approval gate, got %d prompt(s)", prompts)
	}
	plan := security.PlanSandbox(runCodeShellCommand([]string{shell.Path, "script.sh"}), security.SandboxOptions{Cwd: cfg.Cwd})
	if plan.Kind != security.SandboxJobObject || plan.File != "" || plan.WriteIsolated() {
		t.Fatalf("MSYS bash must degrade to jobobject-only: %+v", plan)
	}
}

func TestRunCodeRealPlanPythonWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows-specific sandbox check")
	}
	py := requirePython(t)
	cfg := runCodeTestConfig(t, config.ApprovalWrites)
	var prompts int
	guard := runCodeTestGuard(&cfg, func(ApprovalPrompt) ApprovalChoice {
		prompts++
		return ChoiceYes
	})
	tool := newRunCodeTool(&cfg, guard)
	res := executeRunCodeLang(t, tool, "python", "print('real-plan-ok')", 0)
	if res.IsError || !strings.Contains(res.Content, "real-plan-ok") {
		t.Fatalf("real-plan python script did not run: %+v", res)
	}
	plan := security.PlanSandbox(runCodeShellCommand([]string{py, "script.py"}), security.SandboxOptions{Cwd: cfg.Cwd})
	switch plan.Kind {
	case security.SandboxAppContainer:
		// Full read/write/network isolation replaces the approval gate.
		if prompts != 0 {
			t.Fatalf("AppContainer isolation must not ask for approval, got %d prompt(s)", prompts)
		}
		if !plan.WriteIsolated() || !plan.HasRealIsolation() {
			t.Fatalf("AppContainer must report real isolation: %+v", plan)
		}
		if !strings.Contains(res.Content, "网络默认关闭") {
			t.Fatalf("result must state the effective network level: %s", res.Content)
		}
	case security.SandboxRestrictedToken:
		if prompts != 1 {
			t.Fatalf("write-only isolation must keep the approval gate, got %d prompt(s)", prompts)
		}
		if !plan.WriteIsolated() || plan.HasRealIsolation() {
			t.Fatalf("python should use the write-isolated token plan: %+v", plan)
		}
	default:
		t.Fatalf("python plan fell back to %s: %+v", plan.Kind, plan)
	}
}

func TestRunCodeLanguageCaveats(t *testing.T) {
	if currentShell().Kind == "cmd" {
		t.Skip("no POSIX shell available")
	}
	opts := security.SandboxOptions{Cwd: t.TempDir()}
	native := security.SandboxPlan{Kind: security.SandboxRestrictedToken, File: "forge.exe"}
	degraded := func(string, security.SandboxOptions) security.SandboxPlan {
		return security.SandboxPlan{Kind: security.SandboxJobObject, Note: "test: 降级"}
	}
	caveats := runCodeLanguageCaveats(degraded, opts, native)
	if !strings.Contains(caveats, "language=bash") || !strings.Contains(caveats, "无隔离执行") {
		t.Fatalf("bash caveat missing or incomplete: %q", caveats)
	}
	if strings.Contains(caveats, "language=python") && !strings.Contains(caveats, "language=python 在当前平台无法套用沙箱隔离") {
		t.Fatalf("malformed python caveat: %q", caveats)
	}
	isolated := func(string, security.SandboxOptions) security.SandboxPlan {
		return security.SandboxPlan{Kind: security.SandboxRestrictedToken, File: "forge.exe"}
	}
	if got := runCodeLanguageCaveats(isolated, opts, native); got != "" {
		t.Fatalf("no caveat expected when every interpreter is isolated: %q", got)
	}
	unisolatedNative := security.SandboxPlan{Kind: security.SandboxJobObject, Note: "test: none"}
	if got := runCodeLanguageCaveats(degraded, opts, unisolatedNative); got != "" {
		t.Fatalf("no language caveat needed when nothing is isolated: %q", got)
	}
}

func TestRunCodeDescriptionCaveatsOnWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows runtime caveats")
	}
	cfg := runCodeTestConfig(t, config.ApprovalWrites)
	guard := runCodeTestGuard(&cfg, func(ApprovalPrompt) ApprovalChoice { return ChoiceYes })
	tool := newRunCodeTool(&cfg, guard)
	if currentShell().Kind == "bash" {
		if !strings.Contains(tool.desc, "language=bash") || !strings.Contains(tool.desc, "无隔离执行") {
			t.Fatalf("bash caveat missing from the static description: %s", tool.desc)
		}
	}
	if _, err := exec.LookPath("node"); err == nil {
		if !strings.Contains(tool.desc, "language=node") || !strings.Contains(tool.desc, "无隔离执行") {
			t.Fatalf("node caveat missing from the static description: %s", tool.desc)
		}
	}
	if _, err := exec.LookPath("python"); err == nil && strings.Contains(tool.desc, "language=python 在当前平台无法套用") {
		t.Fatalf("python is isolated and must not get a no-isolation caveat: %s", tool.desc)
	}
	py := requirePython(t)
	plan := security.PlanSandbox(runCodeShellCommand([]string{py, "script.py"}), security.SandboxOptions{Cwd: cfg.Cwd})
	if plan.HasRealIsolation() {
		if !strings.Contains(tool.desc, "脚本在 OS 沙箱内执行") {
			t.Fatalf("full isolation must be described as OS-sandboxed: %s", tool.desc)
		}
	} else if !strings.Contains(tool.desc, "部分隔离") {
		t.Fatalf("write-only isolation must be described as partial: %s", tool.desc)
	}
	if plan.Note != "" && !strings.Contains(tool.desc, plan.Note) {
		t.Fatalf("description must carry the real plan note: %s", tool.desc)
	}
}

func TestRunCodeRealPlanNodeWindows(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows restricted-token check")
	}
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("no node interpreter")
	}
	cfg := runCodeTestConfig(t, config.ApprovalWrites)
	var prompts int
	guard := runCodeTestGuard(&cfg, func(ApprovalPrompt) ApprovalChoice {
		prompts++
		return ChoiceYes
	})
	tool := newRunCodeTool(&cfg, guard)
	res := executeRunCodeLang(t, tool, "node", "console.log('node-real-plan-ok')", 0)
	if res.IsError || !strings.Contains(res.Content, "node-real-plan-ok") {
		t.Fatalf("real-plan node script did not run: %+v", res)
	}
	if prompts != 1 {
		t.Fatalf("node must keep the approval gate, got %d prompt(s)", prompts)
	}
	plan := security.PlanSandbox(runCodeShellCommand([]string{node, "script.mjs"}), security.SandboxOptions{Cwd: cfg.Cwd})
	if plan.Kind != security.SandboxJobObject || plan.File != "" || plan.WriteIsolated() {
		t.Fatalf("node cannot initialize under the token and must degrade to jobobject-only: %+v", plan)
	}
}

func TestRunCodeRealPlanNoHumanChannelDeniesBashAndNode(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows runtime degradation denial")
	}
	cfg := runCodeTestConfig(t, config.ApprovalNever)
	guard := runCodeTestGuard(&cfg, func(ApprovalPrompt) ApprovalChoice {
		t.Error("approval=never must not prompt")
		return ChoiceNo
	})
	tool := newRunCodeTool(&cfg, guard)
	languages := []string{}
	if currentShell().Kind == "bash" {
		languages = append(languages, "bash")
	}
	if _, err := exec.LookPath("node"); err == nil {
		languages = append(languages, "node")
	}
	if len(languages) == 0 {
		t.Skip("no unsandboxed interpreter available")
	}
	for _, lang := range languages {
		res := executeRunCodeLang(t, tool, lang, "echo must-not-run", 0)
		if !res.IsError || !strings.Contains(res.Content, "已拒绝执行 run_code") {
			t.Fatalf("%s without a human channel must be refused: %+v", lang, res)
		}
	}
}
