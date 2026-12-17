package tools

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"golang.org/x/term"
)

func requirePersistShell(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		requireWindowsGitBash(t)
		t.Setenv("FORGE_SHELL", "bash")
	}
	if spec := currentShell(); !shellSupportsCwdPersist(spec) {
		t.Skipf("persistent cwd test requires bash/sh, got %s", spec.Kind)
	}
}

func newPersistTestBash(t *testing.T) (*simpleTool, *config.Config, *Guard, string, string) {
	t.Helper()
	dir := t.TempDir()
	home := t.TempDir()
	cfg := config.Load(config.Overrides{Provider: "demo", Cwd: dir, DataDir: home, Mode: config.ModeBuild, Yes: true})
	store := NewOutputStore(t.TempDir())
	tm := newTestTaskManager(t)
	guard := &Guard{Cfg: &cfg, Tasks: tm, Outputs: store}
	tool := newBashTool(&cfg, guard)
	if err := os.MkdirAll(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	return tool, &cfg, guard, dir, home
}

func TestShellPersistOptOutStaysStateless(t *testing.T) {
	requirePersistShell(t)
	t.Setenv(shellPersistEnv, "0")
	tool, _, _, dir, _ := newPersistTestBash(t)

	if res := runSimpleTool(t, tool, map[string]any{"command": "cd sub"}); res.IsError {
		t.Fatalf("cd failed: %s", res.Content)
	}
	if res := runSimpleTool(t, tool, map[string]any{"command": "touch root-default.txt"}); res.IsError {
		t.Fatalf("touch failed: %s", res.Content)
	}
	if _, err := os.Stat(filepath.Join(dir, "root-default.txt")); err != nil {
		t.Fatalf("opt-out mode must stay stateless in workspace root: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "sub", "root-default.txt")); err == nil {
		t.Fatal("FORGE_SHELL_PERSIST=0 unexpectedly persisted cd into sub")
	}
}

func TestShellPersistDefaultByMode(t *testing.T) {
	cases := []struct {
		env      string
		headless bool
		want     bool
	}{
		{"", false, false},
		{"", true, true},
		{"0", true, false},
		{"false", true, false},
		{"off", true, false},
		{"no", true, false},
		{"1", false, true},
		{"true", false, true},
		{"yes", false, true},
		{"on", false, true},
		{"unexpected", true, true},
	}
	for _, tc := range cases {
		t.Setenv(shellPersistEnv, tc.env)
		if got := shellPersistEnabledFor(tc.headless); got != tc.want {
			t.Fatalf("shellPersistEnabledFor(headless=%v) with env=%q = %v, want %v", tc.headless, tc.env, got, tc.want)
		}
	}
}

func TestShellPersistHeadlessMarkerDefaultAndOptOut(t *testing.T) {
	t.Setenv(shellPersistEnv, "")
	t.Setenv(HeadlessModeEnv, "")
	t.Setenv(shellPersistHeadlessMarkerEnv, "/workspace/agent/forge-usage.json")
	if !shellPersistEnabled() {
		t.Fatal("headless Harbor marker should enable persistence by default")
	}
	t.Setenv(shellPersistEnv, "0")
	if shellPersistEnabled() {
		t.Fatal("FORGE_SHELL_PERSIST=0 must opt out of headless default")
	}
	t.Setenv(shellPersistEnv, "1")
	if !shellPersistEnabled() {
		t.Fatal("FORGE_SHELL_PERSIST=1 must enable persistence")
	}
}

func withStdinTerminal(t *testing.T, terminal bool) {
	t.Helper()
	prev := shellPersistStdinIsTerminal
	shellPersistStdinIsTerminal = func() bool { return terminal }
	t.Cleanup(func() { shellPersistStdinIsTerminal = prev })
}

func TestShellPersistHeadlessModeEnvAndInteractiveDefault(t *testing.T) {
	cases := []struct {
		name       string
		terminal   bool
		persistEnv string
		headless   string
		marker     string
		want       bool
	}{
		{name: "interactive TTY stays stateless", terminal: true, want: false},
		{name: "piped stdin defaults on", terminal: false, want: true},
		{name: "print/serve marker overrides TTY", terminal: true, headless: "1", want: true},
		{name: "explicit headless off overrides TTY", terminal: true, headless: "0", want: false},
		{name: "explicit headless off disables piped default", terminal: false, headless: "0", want: false},
		{name: "persist opt-out beats headless marker", terminal: true, persistEnv: "0", headless: "1", want: false},
		{name: "persist opt-in beats interactive default", terminal: true, persistEnv: "1", headless: "0", want: true},
		{name: "Harbor marker overrides TTY", terminal: true, marker: "/tmp/forge-usage.json", want: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			withStdinTerminal(t, tc.terminal)
			t.Setenv(shellPersistEnv, tc.persistEnv)
			t.Setenv(HeadlessModeEnv, tc.headless)
			t.Setenv(shellPersistHeadlessMarkerEnv, tc.marker)
			if got := shellPersistEnabled(); got != tc.want {
				t.Fatalf("shellPersistEnabled() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestShellPersistDevNullStdinIsNonInteractive(t *testing.T) {
	prevIsTerminal := shellPersistStdinIsTerminal
	shellPersistStdinIsTerminal = func() bool {
		return term.IsTerminal(int(os.Stdin.Fd()))
	}
	t.Cleanup(func() { shellPersistStdinIsTerminal = prevIsTerminal })

	oldStdin := os.Stdin
	t.Cleanup(func() { os.Stdin = oldStdin })
	devNull, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatalf("open %s: %v", os.DevNull, err)
	}
	t.Cleanup(func() { _ = devNull.Close() })
	os.Stdin = devNull

	t.Setenv(shellPersistEnv, "")
	t.Setenv(HeadlessModeEnv, "")
	t.Setenv(shellPersistHeadlessMarkerEnv, "")
	if shellPersistStdinIsTerminal() {
		t.Skip("term.IsTerminal reports os.DevNull as a terminal on this platform")
	}
	if !shellPersistEnabled() {
		t.Fatal("stdin connected to os.DevNull must count as non-interactive and enable persistence by default")
	}
	t.Setenv(shellPersistEnv, "0")
	if shellPersistEnabled() {
		t.Fatal("FORGE_SHELL_PERSIST=0 must still opt out with DevNull stdin")
	}
}

func TestMarkHeadlessModePreservesExplicitValue(t *testing.T) {
	t.Run("sets when unset", func(t *testing.T) {
		t.Setenv(HeadlessModeEnv, "")
		MarkHeadlessMode()
		if got := os.Getenv(HeadlessModeEnv); got != "1" {
			t.Fatalf("%s = %q, want 1", HeadlessModeEnv, got)
		}
	})
	t.Run("preserves explicit off", func(t *testing.T) {
		t.Setenv(HeadlessModeEnv, "0")
		MarkHeadlessMode()
		if got := os.Getenv(HeadlessModeEnv); got != "0" {
			t.Fatalf("%s = %q, want 0", HeadlessModeEnv, got)
		}
	})
}

func TestShellPersistHeadlessDefaultPersistsCwd(t *testing.T) {
	requirePersistShell(t)
	t.Setenv(shellPersistEnv, "")
	t.Setenv(shellPersistHeadlessMarkerEnv, "/workspace/agent/forge-usage.json")
	tool, _, _, dir, _ := newPersistTestBash(t)

	if res := runSimpleTool(t, tool, map[string]any{"command": "cd sub"}); res.IsError {
		t.Fatalf("cd sub failed: %s", res.Content)
	}
	if res := runSimpleTool(t, tool, map[string]any{"command": "touch headless-default.txt"}); res.IsError {
		t.Fatalf("touch failed: %s", res.Content)
	}
	if _, err := os.Stat(filepath.Join(dir, "sub", "headless-default.txt")); err != nil {
		t.Fatalf("headless default did not persist cwd: %v", err)
	}
}

func TestPersistentShellCwdPersistsWithinWorkspace(t *testing.T) {
	requirePersistShell(t)
	t.Setenv(shellPersistEnv, "1")
	tool, _, _, dir, _ := newPersistTestBash(t)

	if res := runSimpleTool(t, tool, map[string]any{"command": "cd sub"}); res.IsError {
		t.Fatalf("cd sub failed: %s", res.Content)
	}
	res := runSimpleTool(t, tool, map[string]any{"command": "pwd && touch persisted.txt"})
	if res.IsError {
		t.Fatalf("follow-up command failed: %s", res.Content)
	}
	if !strings.Contains(strings.ToLower(res.Content), "sub") {
		t.Fatalf("pwd did not start in persisted subdir:\n%s", res.Content)
	}
	if _, err := os.Stat(filepath.Join(dir, "sub", "persisted.txt")); err != nil {
		t.Fatalf("command did not run in persisted cwd: %v", err)
	}

	// Moving back up persists too.
	if res := runSimpleTool(t, tool, map[string]any{"command": "cd .."}); res.IsError {
		t.Fatalf("cd .. failed: %s", res.Content)
	}
	if res := runSimpleTool(t, tool, map[string]any{"command": "touch back-root.txt"}); res.IsError {
		t.Fatalf("touch back-root failed: %s", res.Content)
	}
	if _, err := os.Stat(filepath.Join(dir, "back-root.txt")); err != nil {
		t.Fatalf("cd .. was not persisted back to workspace root: %v", err)
	}
}

func TestPersistentShellCwdRejectsEscapeAndPreservesExitCode(t *testing.T) {
	requirePersistShell(t)
	t.Setenv(shellPersistEnv, "1")
	tool, _, _, dir, _ := newPersistTestBash(t)

	if res := runSimpleTool(t, tool, map[string]any{"command": "cd sub"}); res.IsError {
		t.Fatalf("cd sub failed: %s", res.Content)
	}
	// Escaping above the workspace root must not update session cwd.
	if res := runSimpleTool(t, tool, map[string]any{"command": "cd ../.."}); res.IsError {
		t.Fatalf("cd ../.. failed: %s", res.Content)
	}
	if res := runSimpleTool(t, tool, map[string]any{"command": "touch stay.txt"}); res.IsError {
		t.Fatalf("touch failed: %s", res.Content)
	}
	if _, err := os.Stat(filepath.Join(dir, "sub", "stay.txt")); err != nil {
		t.Fatalf("session cwd escaped the workspace root: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "stay.txt")); err == nil {
		t.Fatal("session cwd was updated outside the workspace root")
	}

	// `exit N` keeps the exit code and does not rewrite the persisted cwd.
	res := runSimpleTool(t, tool, map[string]any{"command": "cd .. && exit 7"})
	if !res.IsError || !strings.Contains(res.Content, "exit 7") {
		t.Fatalf("expected exit code 7 to be preserved, got %+v", res)
	}
	if res := runSimpleTool(t, tool, map[string]any{"command": "touch after-exit.txt"}); res.IsError {
		t.Fatalf("touch failed: %s", res.Content)
	}
	if _, err := os.Stat(filepath.Join(dir, "sub", "after-exit.txt")); err != nil {
		t.Fatalf("exit should not have persisted cwd: %v", err)
	}
}

func TestPersistentShellCwdNonPOSIXStaysStateless(t *testing.T) {
	t.Setenv(shellPersistEnv, "1")
	cmdSpec := shellSpec{Kind: "cmd", Path: "cmd.exe", Args: []string{"/c"}}
	if wrapped, marker := preparePersistentShellCommand(cmdSpec, "/tmp", "cd sub"); wrapped != "cd sub" || marker != "" {
		t.Fatalf("cmd must stay unwrapped, got wrapped=%q marker=%q", wrapped, marker)
	}
	pwshSpec := shellSpec{Kind: "pwsh", Path: "pwsh", Args: []string{"-Command"}}
	if wrapped, marker := preparePersistentShellCommand(pwshSpec, "/tmp", "cd sub"); wrapped != "cd sub" || marker != "" {
		t.Fatalf("pwsh must stay unwrapped, got wrapped=%q marker=%q", wrapped, marker)
	}
	hint := shellHint(cmdSpec)
	if !strings.Contains(hint, "不支持会话级 cwd 持久化") {
		t.Fatalf("cmd hint should explain persistence is unsupported:\n%s", hint)
	}
}

func TestShellHintMentionsPersistState(t *testing.T) {
	bashSpec := shellSpec{Kind: "bash", Path: "bash", Args: []string{"-lc"}}

	t.Setenv(shellPersistEnv, "0")
	offHint := shellHint(bashSpec)
	if !strings.Contains(offHint, "cd 不会保留") || !strings.Contains(offHint, "edit_file") {
		t.Fatalf("disabled bash hint should explain stateless cwd and edit_file tip:\n%s", offHint)
	}

	t.Setenv(shellPersistEnv, "1")
	onHint := shellHint(bashSpec)
	if !strings.Contains(onHint, shellPersistEnv) || !strings.Contains(onHint, "cwd 持久化") {
		t.Fatalf("enabled bash hint should mention persistent cwd:\n%s", onHint)
	}
}
