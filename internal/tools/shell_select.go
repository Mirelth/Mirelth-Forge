package tools

import (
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
	shellOnce sync.Once
	shellCur  shellSpec
)

func currentShell() shellSpec {
	shellOnce.Do(func() { shellCur = detectShell() })
	return shellCur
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
	switch spec.Kind {
	case "bash":
		return "当前命令解释器：Git Bash（POSIX 语法可用；每个调用都从工作目录重新开始，cd 不会保留）。"
	case "pwsh":
		return "当前命令解释器：PowerShell（Windows 语法；每个调用都从工作目录重新开始，cd 不会保留）。"
	case "cmd":
		return "当前命令解释器：cmd.exe（Windows 语法；POSIX 命令如 ls/grep 不可用；每个调用都从工作目录重新开始）。"
	default:
		return "当前命令解释器：/bin/sh（每个调用都从工作目录重新开始，cd 不会保留）。"
	}
}
