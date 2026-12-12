package tools

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
)

// requireWindowsGitBash skips tests that need a real Git Bash and pins
// FORGE_GIT_BASH to the detected launcher. On non-Windows platforms the shell
// selection logic under test does not apply.
func requireWindowsGitBash(t *testing.T) string {
	t.Helper()
	if runtime.GOOS != "windows" {
		t.Skip("Windows-only shell selection test")
	}
	t.Setenv("FORGE_GIT_BASH", "")
	bash := findGitBash()
	if bash == "" {
		t.Skip("Git Bash not installed")
	}
	t.Setenv("FORGE_GIT_BASH", bash)
	return bash
}

// runBG starts a command on a fresh TaskManager and waits for it to exit,
// returning the final task info and the captured output. The manager is closed
// by the test cleanup so no task outlives the test.
func runBG(t *testing.T, cfg *config.Config, command string) (BGTaskInfo, string) {
	t.Helper()
	tm := NewTaskManager()
	t.Cleanup(tm.KillAll)
	info, err := tm.Start(cfg, command, false, nil)
	if err != nil {
		t.Fatalf("start background task: %v", err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		got, out, err := tm.Output(info.ID, 0)
		if err != nil {
			t.Fatalf("read background output: %v", err)
		}
		if got.Status != BGStatusRunning {
			return got, out
		}
		if time.Now().After(deadline) {
			_ = tm.Kill(info.ID)
			t.Fatalf("background task %s did not finish within 20s", info.ID)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestBackgroundHonoursForgeShellBash(t *testing.T) {
	requireWindowsGitBash(t)
	t.Setenv("FORGE_SHELL", "bash")
	t.Setenv("FORGE_BG_PROBE", "bash-shell")
	if got := currentShell(); got.Kind != "bash" {
		t.Fatalf("currentShell kind = %q, want bash", got.Kind)
	}

	cfg := &config.Config{Cwd: t.TempDir()}
	info, out := runBG(t, cfg, "echo bg-shell-probe:$FORGE_BG_PROBE")
	if info.ExitCode != 0 {
		t.Fatalf("exit code = %d, output:\n%s", info.ExitCode, out)
	}
	if !strings.Contains(out, "bg-shell-probe:bash-shell") {
		t.Fatalf("background task did not run under Bash (FORGE_SHELL=bash):\n%s", out)
	}
	if strings.Contains(out, "$FORGE_BG_PROBE") {
		t.Fatalf("background task fell back to cmd.exe (variable not expanded):\n%s", out)
	}
}

func TestBackgroundDefaultsToGitBash(t *testing.T) {
	requireWindowsGitBash(t)
	t.Setenv("FORGE_SHELL", "")
	t.Setenv("FORGE_BG_PROBE", "bash-shell")
	if got := currentShell(); got.Kind != "bash" {
		t.Fatalf("currentShell kind = %q, want bash", got.Kind)
	}

	cfg := &config.Config{Cwd: t.TempDir()}
	info, out := runBG(t, cfg, "echo bg-shell-probe:$FORGE_BG_PROBE")
	if info.ExitCode != 0 {
		t.Fatalf("exit code = %d, output:\n%s", info.ExitCode, out)
	}
	if !strings.Contains(out, "bg-shell-probe:bash-shell") {
		t.Fatalf("background task fell back to cmd.exe instead of Git Bash:\n%s", out)
	}
	if strings.Contains(out, "$FORGE_BG_PROBE") {
		t.Fatalf("background task fell back to cmd.exe (variable not expanded):\n%s", out)
	}
}

func TestBackgroundHonoursForgeShellCmd(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows-only shell selection test")
	}
	t.Setenv("FORGE_SHELL", "cmd")
	t.Setenv("FORGE_BG_PROBE", "cmd-shell")
	if got := currentShell(); got.Kind != "cmd" {
		t.Fatalf("currentShell kind = %q, want cmd", got.Kind)
	}

	cfg := &config.Config{Cwd: t.TempDir()}
	info, out := runBG(t, cfg, "echo bg-cmd-probe:%FORGE_BG_PROBE%")
	if info.ExitCode != 0 {
		t.Fatalf("exit code = %d, output:\n%s", info.ExitCode, out)
	}
	if !strings.Contains(out, "bg-cmd-probe:cmd-shell") {
		t.Fatalf("background task did not run under the requested cmd.exe shell:\n%s", out)
	}
}

func TestBackgroundDecodesUTF16Output(t *testing.T) {
	requireWindowsGitBash(t)
	t.Setenv("FORGE_SHELL", "bash")

	cfg := &config.Config{Cwd: t.TempDir()}
	const want = "后台输出中文"
	path := filepath.Join(cfg.Cwd, "utf16-out.txt")
	if err := os.WriteFile(path, utf16LEBytes(want+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	info, out := runBG(t, cfg, "cat '"+filepath.ToSlash(path)+"'")
	if info.ExitCode != 0 {
		t.Fatalf("exit code = %d, output:\n%s", info.ExitCode, out)
	}
	if !strings.Contains(out, want) {
		t.Fatalf("UTF-16 output was not decoded: want %q in:\n%s", want, out)
	}
	if strings.ContainsRune(out, 0xFFFD) {
		t.Fatalf("decoded output contains replacement characters:\n%s", out)
	}
}
