package tools

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

// shellSpec describes the interpreter used by the bash tool. The tool keeps its
// cross-platform name, but on Windows it prefers Git Bash over cmd.exe so
// POSIX-style commands from the model actually work.
type shellSpec struct {
	Kind string // sh | bash | pwsh | cmd
	Path string
	Args []string
}

var (
	shellMu  sync.Mutex
	shellKey string
	shellCur shellSpec
)

// currentShell caches detection per shell override environment. Keying the
// cache on FORGE_SHELL/FORGE_GIT_BASH means a changed override is picked up
// without a restart, and background tasks always agree with the foreground
// bash tool.
func currentShell() shellSpec {
	key := shellEnvKey()
	shellMu.Lock()
	defer shellMu.Unlock()
	if shellCur.Kind == "" || key != shellKey {
		shellCur = detectShell()
		shellKey = key
	}
	return shellCur
}

func shellEnvKey() string {
	return strings.ToLower(strings.TrimSpace(os.Getenv("FORGE_SHELL"))) + "|" +
		strings.TrimSpace(os.Getenv("FORGE_GIT_BASH"))
}

// shellCommand builds the interpreter invocation shared by the foreground bash
// tool and background tasks, so both honour the same shell selection.
func shellCommand(ctx context.Context, spec shellSpec, command string) *exec.Cmd {
	argv := append(append([]string{}, spec.Args...), command)
	return exec.CommandContext(ctx, spec.Path, argv...)
}

func detectShell() shellSpec {
	if runtime.GOOS != "windows" {
		return shellSpec{Kind: "sh", Path: "/bin/sh", Args: []string{"-c"}}
	}
	switch strings.ToLower(strings.TrimSpace(os.Getenv("FORGE_SHELL"))) {
	case "cmd", "cmd.exe":
		return cmdShell()
	case "pwsh", "powershell":
		if p, err := exec.LookPath("pwsh"); err == nil {
			return shellSpec{Kind: "pwsh", Path: p, Args: []string{"-NoLogo", "-NoProfile", "-Command"}}
		}
		if p, err := exec.LookPath("powershell"); err == nil {
			return shellSpec{Kind: "pwsh", Path: p, Args: []string{"-NoLogo", "-NoProfile", "-Command"}}
		}
		return cmdShell()
	case "bash":
		if p := findGitBash(); p != "" {
			return shellSpec{Kind: "bash", Path: p, Args: []string{"-lc"}}
		}
		return cmdShell()
	}
	if p := findGitBash(); p != "" {
		return shellSpec{Kind: "bash", Path: p, Args: []string{"-lc"}}
	}
	if p, err := exec.LookPath("pwsh"); err == nil {
		return shellSpec{Kind: "pwsh", Path: p, Args: []string{"-NoLogo", "-NoProfile", "-Command"}}
	}
	return cmdShell()
}

func cmdShell() shellSpec {
	return shellSpec{Kind: "cmd", Path: "cmd.exe", Args: []string{"/d", "/v:off", "/c"}}
}

// findGitBash returns a usable Git Bash. The System32 bash.exe is the WSL
// launcher stub, which cannot run Windows paths reliably, so it is skipped.
func findGitBash() string {
	if p := strings.TrimSpace(os.Getenv("FORGE_GIT_BASH")); p != "" {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	var candidates []string
	for _, root := range []string{os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)"), os.Getenv("LOCALAPPDATA")} {
		if root == "" {
			continue
		}
		candidates = append(candidates,
			filepath.Join(root, "Git", "bin", "bash.exe"),
			filepath.Join(root, "Programs", "Git", "bin", "bash.exe"),
		)
	}
	for _, c := range candidates {
		if st, err := os.Stat(c); err == nil && !st.IsDir() {
			return c
		}
	}
	if p, err := exec.LookPath("bash.exe"); err == nil {
		lower := strings.ToLower(p)
		if !strings.Contains(lower, `\windows\system32\`) && !strings.Contains(lower, "/windows/system32/") {
			return p
		}
	}
	return ""
}

// shellHint is embedded in the bash tool description so the model knows which
// dialect it is writing and that every call starts in the workspace root.
func shellHint(spec shellSpec) string {
	persist := shellPersistEnabled() && shellSupportsCwdPersist(spec)
	persistTip := "每个调用都从工作目录重新开始，cd 不会保留；请用 `cd 子目录 && 命令` 或绝对路径，且尽量用 edit_file 而非 cat heredoc 整文件覆写"
	if shellPersistEnabled() && !shellSupportsCwdPersist(spec) {
		persistTip = "当前解释器不支持会话级 cwd 持久化（仅 Bash/POSIX 可用），每个调用都从工作目录重新开始，cd 不会保留"
	}
	switch spec.Kind {
	case "bash":
		if persist {
			return "当前命令解释器：Git Bash（POSIX 语法可用；已开启会话级 cwd 持久化（headless/非交互模式默认开启，也可通过 FORGE_SHELL_PERSIST=1 显式开启，FORGE_SHELL_PERSIST=0 关闭）：cd 会在工作区内保留到后续调用，初始目录为上次命令结束时的目录）。"
		}
		return "当前命令解释器：Git Bash（POSIX 语法可用；" + persistTip + "）。"
	case "pwsh":
		return "当前命令解释器：PowerShell（Windows 语法；" + persistTip + "）。"
	case "cmd":
		return "当前命令解释器：cmd.exe（Windows 语法；POSIX 命令如 ls/grep 不可用；" + persistTip + "）。"
	default:
		if persist {
			return "当前命令解释器：/bin/sh（已开启会话级 cwd 持久化（headless/非交互模式默认开启，也可通过 FORGE_SHELL_PERSIST=1 显式开启，FORGE_SHELL_PERSIST=0 关闭）：cd 会在工作区内保留到后续调用）。"
		}
		return "当前命令解释器：/bin/sh（" + persistTip + "）。"
	}
}
