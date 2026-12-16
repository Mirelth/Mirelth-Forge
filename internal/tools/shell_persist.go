package tools

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/security"
)

// shellPersistEnv opts into session-level shell working-directory persistence.
// It is off by default so every bash call stays stateless unless the user (or
// an evaluation harness) explicitly enables it.
const shellPersistEnv = "FORGE_SHELL_PERSIST"

func shellPersistEnabled() bool {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(shellPersistEnv))) {
	case "1", "true", "yes", "on":
		return true
	}
	return false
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
	f, err := os.CreateTemp("", "forge-cwd-*")
	if err != nil {
		return command, ""
	}
	marker := f.Name()
	_ = f.Close()
	_ = os.Remove(marker)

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

// collectPersistentShellCwd reads the marker written by the wrapper and stores
// the validated directory in the session Guard. Missing markers (timeout,
// cancellation, `exit` inside the user command) keep the previous cwd.
func collectPersistentShellCwd(marker, baseCwd string, guard *Guard) {
	if marker == "" {
		return
	}
	defer func() { _ = os.Remove(marker) }()
	if guard == nil || !shellPersistEnabled() {
		return
	}
	raw, err := os.ReadFile(marker)
	if err != nil {
		return
	}
	guard.setPersistentShellCwd(baseCwd, string(raw))
}
