package security

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// sandboxWrapperArg is the argv[1] marker that turns the forge binary into a
// sandbox launcher. Callers (bash/bg/run_code) only know how to exec
// SandboxPlan.File with SandboxPlan.Args, so platforms whose isolation needs a
// pre-exec step (Landlock, Windows token) re-exec the current binary with this
// marker and apply the rules before handing control to the real command.
const sandboxWrapperArg = "__forge-sandbox-exec"

// sandboxExecSpec is the self-contained payload passed to the wrapper. It is
// base64url-encoded JSON in argv[2]; no temporary files are involved.
type sandboxExecSpec struct {
	Kind      string   `json:"kind"`
	Argv      []string `json:"argv"`
	Writable  []string `json:"writable,omitempty"`
	ReadRoots []string `json:"readRoots,omitempty"`
	DenyDirs  []string `json:"denyDirs,omitempty"`
	DenyFiles []string `json:"denyFiles,omitempty"`
	Network   bool     `json:"network,omitempty"`
	// Seccomp installs the seccomp-bpf deny list right before exec. It is only
	// set when the plan-time probe proved this host accepts the filter.
	Seccomp bool `json:"seccomp,omitempty"`
	// SeccompBlockUDP additionally denies AF_INET/AF_INET6 datagram sockets so
	// the egress proxy cannot be bypassed over UDP.
	SeccompBlockUDP bool `json:"seccompBlockUDP,omitempty"`
	// EgressProxy starts the loopback HTTP/SOCKS proxy and injects its address
	// through the proxy environment variables.
	EgressProxy bool `json:"egressProxy,omitempty"`
	// EgressAllow is the proxy allowlist (host[:port], "*.domain" wildcards).
	EgressAllow []string `json:"egressAllow,omitempty"`
	// SeatbeltProfile carries the macOS Seatbelt profile when the wrapper
	// starts the egress proxy outside Seatbelt and then execs sandbox-exec.
	SeatbeltProfile string `json:"seatbeltProfile,omitempty"`
}

// sandboxSpecSeccompOnly is the wrapper kind used inside bwrap: namespaces and
// bind mounts already confine the command, only the syscall filter is added.
const sandboxSpecSeccompOnly = "seccomp"

// sandboxSpecSeatbelt launches the loopback egress proxy outside Seatbelt,
// injects proxy environment variables, and execs sandbox-exec with the profile.
const sandboxSpecSeatbelt = "seatbelt"

func encodeSandboxExecSpec(spec sandboxExecSpec) (string, error) {
	raw, err := json.Marshal(spec)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func decodeSandboxExecSpec(encoded string) (*sandboxExecSpec, error) {
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(encoded))
	if err != nil {
		return nil, fmt.Errorf("规格编码无效：%w", err)
	}
	var spec sandboxExecSpec
	if err := json.Unmarshal(raw, &spec); err != nil {
		return nil, fmt.Errorf("规格内容无效：%w", err)
	}
	if len(spec.Argv) == 0 || spec.Argv[0] == "" {
		return nil, fmt.Errorf("规格缺少目标命令")
	}
	return &spec, nil
}

// sandboxWrapperPlan turns a spec into a runnable plan. It fails when the
// current executable cannot be resolved, in which case the caller must degrade
// honestly instead of claiming isolation.
func sandboxWrapperPlan(kind SandboxKind, spec sandboxExecSpec, note string) (SandboxPlan, error) {
	exe, err := os.Executable()
	if err != nil {
		return SandboxPlan{}, fmt.Errorf("无法解析当前可执行文件：%w", err)
	}
	encoded, err := encodeSandboxExecSpec(spec)
	if err != nil {
		return SandboxPlan{}, err
	}
	return SandboxPlan{
		Kind: kind,
		File: exe,
		Args: []string{sandboxWrapperArg, encoded},
		Note: note,
	}, nil
}

// ParsePosixSingleQuotedArgv decodes a command line made exclusively of
// single-quoted POSIX words (the exact shape produced by run_code's
// posixSingleQuote joining). It is used on Windows, where run_code hands the
// sandbox a POSIX-quoted string but the sandboxed child expects a real argv.
// Any unquoted character makes the parse fail so ordinary shell command lines
// keep going through the shell.
func ParsePosixSingleQuotedArgv(command string) ([]string, bool) {
	s := strings.TrimSpace(command)
	if s == "" {
		return nil, false
	}
	var argv []string
	i := 0
	for i < len(s) {
		if s[i] != '\'' {
			return nil, false
		}
		i++
		var b strings.Builder
		closed := false
		for i < len(s) {
			if s[i] == '\'' {
				closed = true
				i++
				break
			}
			b.WriteByte(s[i])
			i++
		}
		if !closed {
			return nil, false
		}
		argv = append(argv, b.String())
		if i == len(s) {
			break
		}
		if s[i] != ' ' {
			return nil, false
		}
		for i < len(s) && s[i] == ' ' {
			i++
		}
		if i == len(s) {
			return nil, false
		}
	}
	if len(argv) == 0 {
		return nil, false
	}
	return argv, true
}

// init installs the wrapper entry points. They fire only when argv[1] is one
// of the markers, so normal forge startup is untouched.
func init() {
	if len(os.Args) >= 2 {
		switch os.Args[1] {
		case sandboxProbeArg:
			if err := probeSandboxSeccomp(); err != nil {
				fmt.Fprintf(os.Stderr, "[sandbox] seccomp 探测失败：%v\n", err)
				os.Exit(1)
			}
			os.Exit(0)
		case egressProxyArg:
			if len(os.Args) < 3 {
				fmt.Fprintln(os.Stderr, "[egress] 缺少代理配置")
				os.Exit(125)
			}
			os.Exit(runEgressProxyHelper(os.Args[2]))
		}
	}
	if len(os.Args) >= 3 && os.Args[1] == sandboxWrapperArg {
		spec, err := decodeSandboxExecSpec(os.Args[2])
		if err != nil {
			fmt.Fprintf(os.Stderr, "[sandbox] 无法解析沙箱规格（已拒绝执行）：%v\n", err)
			os.Exit(125)
		}
		if err := applySandboxAndExec(spec); err != nil {
			fmt.Fprintf(os.Stderr, "[sandbox] 沙箱规则应用失败（已拒绝执行，命令未运行）：%v\n", err)
			os.Exit(126)
		}
		os.Exit(126)
	}
}

// sandboxWritablePaths returns the absolute, de-duplicated writable roots:
// working directory, then caller extras, then the system temp directory when
// includeTemp is set. The working directory is first so platform code can treat
// index 0 as required. Windows excludes the shared temp directory because
// granting inheritable ACEs there is slow and too broad; each command gets its
// own private temp directory instead.
func sandboxWritablePaths(opts SandboxOptions, foldCase, includeTemp bool) []string {
	seen := map[string]bool{}
	var out []string
	add := func(p string) {
		if strings.TrimSpace(p) == "" {
			return
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			return
		}
		abs = filepath.Clean(abs)
		key := abs
		if foldCase {
			key = strings.ToLower(abs)
		}
		if seen[key] {
			return
		}
		seen[key] = true
		out = append(out, abs)
	}
	add(opts.Cwd)
	for _, p := range opts.ExtraWritable {
		add(p)
	}
	if includeTemp {
		add(os.TempDir())
	}
	return out
}
