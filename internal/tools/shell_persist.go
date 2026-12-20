package tools

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"golang.org/x/term"
)

// shellPersistEnv overrides session-level shell working-directory persistence.
// Headless/non-interactive runs (Harbor/eval harnesses, piped prompts, print
// one-shots, RPC/ACP/AGUI servers) enable it by default to avoid `cd ... &&`
// fragmented calls; an interactive terminal keeps the stateless default.
// 1/true/yes/on and 0/false/no/off always win over the mode default.
const shellPersistEnv = "FORGE_SHELL_PERSIST"

// shellPersistHeadlessMarkerEnv is exported into Harbor's container
// environment (eval/harbor/forge_agent.py), so its presence identifies an
// evaluation run even when stdin happens to look interactive.
const shellPersistHeadlessMarkerEnv = "FORGE_USAGE_JSON"

// HeadlessModeEnv marks a process launched for a non-interactive CLI mode
// (print/run, eval, MCP stdio, RPC/ACP/AGUI servers). cmd/forge sets it via
// MarkHeadlessMode so headless defaults apply even when stdin is a terminal.
// An explicit FORGE_HEADLESS=0 is preserved.
const HeadlessModeEnv = "FORGE_HEADLESS"

// MarkHeadlessMode flags the current process as a headless/non-interactive run
// mode. It leaves an explicit FORGE_HEADLESS value untouched.
func MarkHeadlessMode() {
	if strings.TrimSpace(os.Getenv(HeadlessModeEnv)) == "" {
		_ = os.Setenv(HeadlessModeEnv, "1")
	}
}

// shellPersistStdinIsTerminal is a test seam around real TTY detection.
var shellPersistStdinIsTerminal = func() bool {
	return term.IsTerminal(int(os.Stdin.Fd()))
}

func shellPersistToggle(raw string) (enabled, ok bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true, true
	case "0", "false", "no", "off":
		return false, true
	}
	return false, false
}

func shellPersistEnabled() bool {
	return shellPersistEnabledFor(shellPersistHeadlessProcess())
}

func shellPersistEnabledFor(headless bool) bool {
	if enabled, ok := shellPersistToggle(os.Getenv(shellPersistEnv)); ok {
		return enabled
	}
	return headless
}

func shellPersistHeadlessProcess() bool {
	if strings.TrimSpace(os.Getenv(shellPersistHeadlessMarkerEnv)) != "" {
		return true
	}
	if enabled, ok := shellPersistToggle(os.Getenv(HeadlessModeEnv)); ok {
		return enabled
	}
	return !shellPersistStdinIsTerminal()
}

func shellSupportsCwdPersist(spec shellSpec) bool {
	return spec.Kind == "bash" || spec.Kind == "sh"
}

// persistentShellCwd returns the directory the next bash call should start in:
// the persisted session cwd when persistence is enabled and still valid inside
// the workspace, otherwise baseCwd. Persisted state is confined to baseCwd so
// enabling persistence never widens the sandbox workspace boundary.
func (g *Guard) persistentShellCwd(baseCwd string) string {
	if g == nil || !shellPersistEnabled() {
		return baseCwd
	}
	g.mu.Lock()
	saved := g.shellCwdPath
	g.mu.Unlock()
	if saved == "" {
		return baseCwd
	}
	resolved, err := security.ResolveWithin(baseCwd, saved)
	if err != nil {
		return baseCwd
	}
	if st, err := os.Stat(resolved); err != nil || !st.IsDir() {
		return baseCwd
	}
	return resolved
}

func (g *Guard) setPersistentShellCwd(baseCwd, dir string) {
	if g == nil || strings.TrimSpace(dir) == "" {
		return
	}
	dir = normalizeShellReportedPath(baseCwd, dir)
	resolved, err := security.ResolveWithin(baseCwd, dir)
	if err != nil {
		return
	}
	if st, err := os.Stat(resolved); err != nil || !st.IsDir() {
		return
	}
	g.mu.Lock()
	g.shellCwdPath = resolved
	g.mu.Unlock()
}

// normalizeShellReportedPath turns a path printed by the shell into a host
// path. Windows Git Bash may print MSYS-style /c/... paths when `pwd -W` is not
// available; map those back to c:/... before validation.
func normalizeShellReportedPath(baseCwd, dir string) string {
	dir = strings.TrimSpace(strings.TrimRight(dir, "\r\n"))
	if dir == "" {
		return ""
	}
	if runtime.GOOS == "windows" && len(dir) >= 3 && dir[0] == '/' && dir[2] == '/' {
		drive := dir[1]
		if (drive >= 'a' && drive <= 'z') || (drive >= 'A' && drive <= 'Z') {
			dir = string(drive) + ":" + dir[2:]
		}
	}
	dir = filepath.FromSlash(dir)
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(baseCwd, dir)
	}
	return filepath.Clean(dir)
}

// shellQuotePOSIX single-quotes s for POSIX shells.
func shellQuotePOSIX(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// preparePersistentShellCommand wraps command with two POSIX-shell steps:
// enter the session cwd first, and after the user command record the resulting
// directory into a temporary marker while preserving the user's exit code.
// Returns the original command and an empty marker when persistence is off or
// the active interpreter is cmd/PowerShell (those remain stateless).
func preparePersistentShellCommand(spec shellSpec, cwd, command string) (string, string) {
	if !shellPersistEnabled() || !shellSupportsCwdPersist(spec) {
		return command, ""
	}
	dir, err := os.MkdirTemp("", "forge-cwd-*")
	if err != nil {
		return command, ""
	}
	marker := filepath.Join(dir, "cwd")

	posixMarker := filepath.ToSlash(marker)
	pwdExpr := "pwd"
	if spec.Kind == "bash" {
		pwdExpr = "(pwd -W 2>/dev/null || pwd)"
	}
	var sb strings.Builder
	sb.WriteString("cd -- ")
	sb.WriteString(shellQuotePOSIX(filepath.ToSlash(cwd)))
	sb.WriteString(" 2>/dev/null || true\n")
	sb.WriteString(command)
	sb.WriteString("\n__forge_ec=$?\n")
	sb.WriteString(pwdExpr)
	sb.WriteString(" > ")
	sb.WriteString(shellQuotePOSIX(posixMarker))
	sb.WriteString(" 2>/dev/null\n")
	sb.WriteString("exit $__forge_ec")
	return sb.String(), marker
}

// persistentShellMarkerDir returns the isolated temporary directory holding
// marker so sandboxes such as bwrap can bind it writable across --tmpfs /tmp.
func persistentShellMarkerDir(marker string) string {
	if marker == "" {
		return ""
	}
	return filepath.Dir(marker)
}

// collectPersistentShellCwd reads the marker written by the wrapper and stores
// the validated directory in the session Guard. Missing markers (timeout,
// cancellation, `exit` inside the user command) keep the previous cwd.
func collectPersistentShellCwd(marker, baseCwd string, guard *Guard) {
	if marker == "" {
		return
	}
	defer func() {
		_ = os.Remove(marker)
		dir := filepath.Dir(marker)
		if filepath.Base(marker) == "cwd" && strings.HasPrefix(filepath.Base(dir), "forge-cwd-") {
			_ = os.RemoveAll(dir)
		}
	}()
	if guard == nil || !shellPersistEnabled() {
		return
	}
	raw, err := os.ReadFile(marker)
	if err != nil {
		return
	}
	guard.setPersistentShellCwd(baseCwd, string(raw))
}
