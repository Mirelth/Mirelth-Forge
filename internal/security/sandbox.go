package security

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	synth "github.com/Mirelth/Mirelth-Forge/internal/synthcompat"
)

// ---- OS-level Command Sandbox ----

type SandboxKind string

const (
	SandboxSeatbelt   SandboxKind = "seatbelt"
	SandboxBubblewrap SandboxKind = "bwrap"
	// SandboxLandlock applies filesystem (and, from ABI 4, TCP) rules through
	// the forge sandbox wrapper when bwrap is missing.
	SandboxLandlock SandboxKind = "landlock"
	// SandboxRestrictedToken is the Windows write isolation level: a
	// write-restricted token plus a per-user capability SID granted on the
	// writable roots. Writes outside cwd/temp are denied by the ACL check.
	SandboxRestrictedToken SandboxKind = "restricted-token"
	// SandboxAppContainer is the Windows read/write/network isolation level: a
	// per-user AppContainer token (no user SID, so the user's sensitive
	// directories are unreadable) with ACL grants for the workspace and, unless
	// internetClient is granted, no network at all.
	SandboxAppContainer SandboxKind = "appcontainer"
	// SandboxJobObject only cleans up the process tree; it isolates nothing.
	SandboxJobObject   SandboxKind = "jobobject-only"
	SandboxUnsupported SandboxKind = "unsupported"
)

type SandboxPlan struct {
	Kind SandboxKind
	File string
	Args []string
	// Network records whether the plan permits network access.
	Network bool
	// Seccomp records that a seccomp-bpf filter is installed before the target
	// command starts. It is only set when the host probe proved the filter can
	// be installed, so the plan never advertises a level that will not exist.
	Seccomp bool
	// EgressProxy records that the loopback HTTP/SOCKS egress proxy filters the
	// command's traffic and its address is injected through proxy variables.
	EgressProxy bool
	Note        string
}

type SandboxOptions struct {
	Cwd           string
	DataDir       string
	Network       bool
	ExtraWritable []string
	// EgressAllow overrides the process-wide egress allowlist for this command.
	// Entries are host[:port] values; empty falls back to
	// FORGE_SANDBOX_EGRESS_ALLOW / SetEgressAllowlist.
	EgressAllow []string
}

// HasRealIsolation reports whether the plan can stand in for "no approval
// needed": the command runs wrapped, filesystem access is confined, and when
// Network=false the network is confined too. The Windows write-restricted token
// isolates writes only (reads and network stay open), so it is deliberately not
// a real isolation for this gate; callers that want write confinement regardless
// of approvals still run plan.File whenever it is set.
func (p SandboxPlan) HasRealIsolation() bool {
	switch p.Kind {
	case SandboxSeatbelt, SandboxBubblewrap:
		return p.File != ""
	case SandboxLandlock:
		return p.File != "" && landlockApprovalFree(landlockABI(), p.Network)
	case SandboxAppContainer:
		// Reads, writes and (without internetClient) the network are enforced by
		// the token. A caller that explicitly allowed the network removed the
		// network part on purpose, exactly like the Landlock network=true path.
		return p.File != ""
	}
	return false
}

// WriteIsolated reports whether writes outside the writable roots are denied by
// a real OS mechanism (seatbelt/bwrap/landlock rules, or the Windows token ACL).
func (p SandboxPlan) WriteIsolated() bool {
	switch p.Kind {
	case SandboxSeatbelt, SandboxBubblewrap, SandboxLandlock, SandboxRestrictedToken, SandboxAppContainer:
		return p.File != ""
	}
	return false
}

// Label renders the effective isolation level for status displays: the
// mechanism plus every extra layer the plan really applies (seccomp filter,
// egress proxy), so a downgrade is visible instead of implied.
func (p SandboxPlan) Label() string {
	switch p.Kind {
	case SandboxBubblewrap:
		parts := []string{"bwrap"}
		if !p.Network {
			parts = append(parts, "net-off")
		}
		if p.Seccomp {
			parts = append(parts, "seccomp")
		}
		return strings.Join(parts, "+")
	case SandboxLandlock:
		parts := []string{"landlock"}
		if p.Seccomp {
			parts = append(parts, "seccomp")
		}
		if p.EgressProxy {
			parts = append(parts, "egress")
		}
		return strings.Join(parts, "+")
	case SandboxSeatbelt:
		parts := []string{"seatbelt"}
		if !p.Network {
			parts = append(parts, "net-off")
		} else if p.EgressProxy {
			parts = append(parts, "egress")
		}
		return strings.Join(parts, "+")
	case SandboxAppContainer:
		parts := []string{"appcontainer"}
		if !p.Network {
			parts = append(parts, "net-off")
		}
		if p.EgressProxy {
			parts = append(parts, "proxy")
		}
		return strings.Join(parts, "+")
	}
	return string(p.Kind)
}

func isInsideDir(base, target string) bool {
	if base == "" || target == "" {
		return false
	}
	absBase, err1 := filepath.Abs(base)
	absTarget, err2 := filepath.Abs(target)
	if err1 != nil || err2 != nil {
		return false
	}
	return withinReal(absBase, absTarget)
}

// SensitiveReadDenyPaths returns credential/key directories and files that
// should be blocked from reads inside OS command sandboxes. Protection is
// independent of cwd so running from the home directory does not exempt them.
func SensitiveReadDenyPaths(cwd, dataDir string) (dirs []string, files []string) {
	_ = cwd
	home, _ := os.UserHomeDir()
	seenDir := map[string]bool{}
	seenFile := map[string]bool{}
	addDir := func(p string) {
		if p == "" {
			return
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			return
		}
		// Sensitive credential locations stay denied even when cwd is $HOME (or
		// an ancestor of them); exempting anything inside cwd would make the
		// sandbox leak ~/.ssh and ~/.aws whenever forge runs from the home dir.
		if !seenDir[abs] {
			seenDir[abs] = true
			dirs = append(dirs, abs)
		}
		if realP, rerr := filepath.EvalSymlinks(abs); rerr == nil && !seenDir[realP] {
			seenDir[realP] = true
			dirs = append(dirs, realP)
		}
	}
	addFile := func(p string) {
		if p == "" {
			return
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			return
		}
		if !seenFile[abs] {
			seenFile[abs] = true
			files = append(files, abs)
		}
		if realP, rerr := filepath.EvalSymlinks(abs); rerr == nil && !seenFile[realP] {
			seenFile[realP] = true
			files = append(files, realP)
		}
	}
	if home != "" {
		for _, d := range []string{".ssh", ".aws", ".gnupg", ".kube", ".docker"} {
			addDir(filepath.Join(home, d))
		}
		for _, f := range []string{
			filepath.Join(home, ".forge", "credentials.json"),
			filepath.Join(home, ".netrc"),
			filepath.Join(home, ".git-credentials"),
			filepath.Join(home, ".npmrc"),
			filepath.Join(home, ".pypirc"),
		} {
			addFile(f)
		}
	}
	if dataDir != "" {
		addFile(filepath.Join(dataDir, "credentials.json"))
	}
	return dirs, files
}

// DetectSandbox reports the isolation level actually available on this host.
// The result is cached: detection is stable for the lifetime of the process and
// the TUI renders it on every frame.
func DetectSandbox() SandboxKind {
	detectOnce.Do(func() {
		detectedSandbox = detectSandboxKind()
	})
	return detectedSandbox
}

var (
	detectOnce      sync.Once
	detectedSandbox SandboxKind
)

// SandboxStatusLabel renders the level shown in the TUI. It names both the
// strongest level the host can apply and the level shell commands actually get:
// on Windows the bash/bg tools pass raw command strings, so they always degrade
// to jobobject-only while native direct-argv execution (run_code) gets the host
// maximum. Claiming only "appcontainer" would overstate the badge.
func SandboxStatusLabel() string {
	return sandboxStatusLabelFor(DetectSandbox(), seccompFilterAvailable())
}

// windowsShellDegradedSuffix is the per-shell truth on Windows: raw shell
// commands (bash/bg) are not wrapped in either container because the security
// layer receives only the command string, not the interpreter path.
const windowsShellDegradedSuffix = " (shell: jobobject-only)"

// sandboxStatusLabelFor builds the badge for one detected kind. seccomp is a
// parameter so the label logic stays testable without a probe.
func sandboxStatusLabelFor(kind SandboxKind, seccomp bool) string {
	switch kind {
	case SandboxBubblewrap:
		parts := []string{"bwrap", "net-off"}
		if seccomp {
			parts = append(parts, "seccomp")
		}
		return strings.Join(parts, "+")
	case SandboxLandlock:
		// Landlock mediates TCP only; UDP stays open on every ABI, so the status
		// must not claim a network-off level. seccomp and the egress proxy are
		// the layers that close the remaining gaps, and both are listed so the
		// badge reflects what actually runs.
		parts := []string{"landlock"}
		if seccomp {
			parts = append(parts, "seccomp")
		}
		parts = append(parts, "egress")
		return strings.Join(parts, "+")
	case SandboxAppContainer, SandboxRestrictedToken:
		return string(kind) + windowsShellDegradedSuffix
	default:
		return string(kind)
	}
}

func SeatbeltQuote(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return `"` + s + `"`
}

func SeatbeltProfile(opts SandboxOptions) string {
	writable := []string{
		opts.Cwd, os.TempDir(), "/private/tmp", "/dev/null", "/dev/zero", "/dev/random", "/dev/urandom",
	}
	writable = append(writable, opts.ExtraWritable...)
	lines := []string{
		"(version 1)",
		"(deny default)",
		"(allow process-exec*)",
		"(allow process-fork)",
		"(allow signal (target self))",
		"(allow sysctl-read)",
		// Narrowed from a blanket (allow mach-lookup): only the system
		// services a shell/toolchain needs to start and log.
		`(allow mach-lookup (global-name "com.apple.system.logger"))`,
		`(allow mach-lookup (global-name "com.apple.system.notification_center"))`,
		`(allow mach-lookup (global-name "com.apple.system.opendirectoryd.libinfo"))`,
		`(allow mach-lookup (global-name "com.apple.SecurityServer"))`,
		`(allow mach-lookup (global-name "com.apple.lsd.mapdb"))`,
		`(allow mach-lookup (global-name "com.apple.lsd.modifydb"))`,
		`(allow mach-lookup (global-name "com.apple.coreservices.launchservicesd"))`,
	}
	// Narrowed from a blanket (allow file-read*): system toolchain/runtime
	// roots plus the workspace and temp roots. Credential dirs are denied below
	// and stay unreadable even when cwd is the home directory.
	readRoots := []string{
		"/usr", "/bin", "/sbin", "/lib", "/System", "/Library", "/private/etc",
		"/private/var", "/opt", "/dev", "/private/tmp", os.TempDir(),
	}
	readRoots = append(readRoots, writable...)
	seenRead := map[string]bool{}
	addRead := func(p string) {
		if p == "" {
			return
		}
		clean := filepath.ToSlash(filepath.Clean(p))
		if seenRead[clean] {
			return
		}
		seenRead[clean] = true
		lines = append(lines, fmt.Sprintf("(allow file-read* (subpath %s))", SeatbeltQuote(clean)))
		if realP, rerr := filepath.EvalSymlinks(p); rerr == nil {
			realP = filepath.ToSlash(filepath.Clean(realP))
			if !seenRead[realP] {
				seenRead[realP] = true
				lines = append(lines, fmt.Sprintf("(allow file-read* (subpath %s))", SeatbeltQuote(realP)))
			}
		}
	}
	for _, p := range readRoots {
		addRead(p)
	}
	denyDirs, denyFiles := SensitiveReadDenyPaths(opts.Cwd, opts.DataDir)
	for _, d := range denyDirs {
		lines = append(lines, fmt.Sprintf("(deny file-read* (subpath %s))", SeatbeltQuote(d)))
	}
	for _, f := range denyFiles {
		lines = append(lines, fmt.Sprintf("(deny file-read* (literal %s))", SeatbeltQuote(f)))
	}
	seenWrite := map[string]bool{}
	addWrite := func(p string) {
		if p == "" {
			return
		}
		clean := filepath.Clean(p)
		if !seenWrite[clean] {
			seenWrite[clean] = true
			lines = append(lines, fmt.Sprintf("(allow file-write* (subpath %s))", SeatbeltQuote(clean)))
		}
		if realP, rerr := filepath.EvalSymlinks(clean); rerr == nil {
			realP = filepath.Clean(realP)
			if !seenWrite[realP] {
				seenWrite[realP] = true
				lines = append(lines, fmt.Sprintf("(allow file-write* (subpath %s))", SeatbeltQuote(realP)))
			}
		}
	}
	for _, p := range writable {
		addWrite(p)
	}
	lines = append(lines,
		`(allow file-write-data (literal "/dev/null"))`,
		`(allow file-ioctl (literal "/dev/null"))`,
	)
	if opts.Network {
		if len(egressEntriesFor(opts)) > 0 {
			// Restrict outbound access to the local loopback egress proxy when an allowlist is set.
			lines = append(lines,
				`(allow network-outbound (remote ip "localhost:*"))`,
				`(allow network-inbound (local ip "localhost:*"))`,
				`(allow network-bind (local ip "localhost:*"))`,
			)
		} else {
			lines = append(lines, "(allow network*)")
		}
	}
	return strings.Join(lines, "\n")
}

func PlanSandbox(command string, opts SandboxOptions) SandboxPlan {
	return planDetectedSandbox(command, opts)
}

// planSandboxForKind builds the plan for an already-detected kind. It is split
// out so tests can assert each isolation level deterministically.
func planSandboxForKind(kind SandboxKind, command string, opts SandboxOptions) SandboxPlan {
	switch kind {
	case SandboxSeatbelt:
		egressAllow := egressEntriesFor(opts)
		useEgressProxy := opts.Network && len(egressAllow) > 0
		profile := SeatbeltProfile(opts)
		if useEgressProxy {
			spec := sandboxExecSpec{
				Kind:            sandboxSpecSeatbelt,
				Argv:            []string{"/bin/sh", "-c", command},
				Network:         opts.Network,
				EgressProxy:     true,
				EgressAllow:     egressAllow,
				SeatbeltProfile: profile,
			}
			note := fmt.Sprintf("OS 沙箱：macOS Seatbelt（可写=工作目录+临时目录，网络=仅允许经出口代理访问白名单：%s）", strings.Join(egressAllow, ", "))
			if plan, err := sandboxWrapperPlan(SandboxSeatbelt, spec, note); err == nil {
				plan.Network = opts.Network
				plan.EgressProxy = true
				return plan
			} else {
				return SandboxPlan{
					Kind:        kind,
					File:        "sandbox-exec",
					Args:        []string{"-p", profile, "/bin/sh", "-c", command},
					Network:     opts.Network,
					EgressProxy: false,
					Note:        fmt.Sprintf("OS 沙箱：macOS Seatbelt（出口代理包装启动失败：%v，已回退为仅允许 localhost 出站，外部网络已阻断）", err),
				}
			}
		}
		netLabel := "禁止"
		if opts.Network {
			netLabel = "允许"
		}
		return SandboxPlan{
			Kind:        kind,
			File:        "sandbox-exec",
			Args:        []string{"-p", profile, "/bin/sh", "-c", command},
			Network:     opts.Network,
			EgressProxy: false,
			Note:        fmt.Sprintf("OS 沙箱：macOS Seatbelt（可写=工作目录+临时目录，网络=%s）", netLabel),
		}
	case SandboxBubblewrap:
		args := []string{
			"--ro-bind", "/", "/",
			"--dev", "/dev",
			"--proc", "/proc",
			"--tmpfs", "/tmp",
			"--bind", opts.Cwd, opts.Cwd,
			"--chdir", opts.Cwd,
			"--die-with-parent",
			"--new-session",
		}
		for _, dir := range opts.ExtraWritable {
			args = append(args, "--bind", dir, dir)
		}
		denyDirs, denyFiles := SensitiveReadDenyPaths(opts.Cwd, opts.DataDir)
		for _, d := range denyDirs {
			if info, err := os.Stat(d); err == nil && info.IsDir() {
				args = append(args, "--tmpfs", d)
			}
		}
		for _, f := range denyFiles {
			if info, err := os.Stat(f); err == nil && !info.IsDir() {
				args = append(args, "--ro-bind", "/dev/null", f)
			}
		}
		if !opts.Network {
			args = append(args, "--unshare-net")
		}
		// bwrap confines the filesystem and namespaces; the syscall deny list
		// and optional loopback egress proxy are added by wrapping the inner
		// command with the forge sandbox wrapper.
		innerArgv := []string{"/bin/sh", "-c", command}
		seccomp := seccompFilterAvailable()
		egressAllow := egressEntriesFor(opts)
		useEgressProxy := opts.Network && len(egressAllow) > 0
		// The egress allowlist is only enforceable when we can both start the
		// proxy and add a Landlock TCP connect-port rule inside the wrapper.
		// Otherwise the plan must say "advisory" instead of claiming the proxy
		// is the only way out.
		egressEnforced := useEgressProxy && seccomp && bwrapEgressEnforceable()
		blockUDP := seccomp && useEgressProxy
		if seccomp || useEgressProxy {
			spec := sandboxExecSpec{
				Kind:            sandboxSpecSeccompOnly,
				Argv:            innerArgv,
				Seccomp:         seccomp,
				SeccompBlockUDP: blockUDP,
				EgressProxy:     useEgressProxy,
				EgressAllow:     egressAllow,
			}
			if exe, exeErr := os.Executable(); exeErr == nil {
				if realExe, rerr := filepath.EvalSymlinks(exe); rerr == nil {
					exe = realExe
				}
				if encoded, encErr := encodeSandboxExecSpec(spec); encErr == nil {
					args = append(args, "--ro-bind", exe, exe)
					innerArgv = []string{exe, sandboxWrapperArg, encoded}
				} else {
					seccomp = false
					useEgressProxy = false
				}
			} else {
				seccomp = false
				useEgressProxy = false
			}
		}
		args = append(args, "--")
		args = append(args, innerArgv...)
		netLabel := "禁止"
		if opts.Network {
			switch {
			case egressEnforced:
				netLabel = "仅允许连接出口代理（强制，白名单：" + strings.Join(egressAllow, ", ") + "）"
			case useEgressProxy:
				netLabel = "允许（出口白名单仅经代理引导，未强制：" + strings.Join(egressAllow, ", ") + "）"
			default:
				netLabel = "允许"
			}
		}
		note := fmt.Sprintf("OS 沙箱：bubblewrap（可写=工作目录+私有/tmp，网络=%s）", netLabel)
		if seccomp {
			note += "；" + seccompNoteText(blockUDP)
		} else {
			note += "；seccomp-bpf 不可用（探测失败）：高危系统调用未过滤"
		}
		if useEgressProxy {
			if egressEnforced {
				note += "；出口代理（强制）：TCP 仅允许连接代理端口（Landlock 端口规则），UDP 由 seccomp 拒绝，已注入 http_proxy/https_proxy/all_proxy"
			} else {
				note += "；出口代理（advisory，未强制）：仅通过环境变量引导并经回环代理按域名白名单放行，进程可绕过代理直连；当前内核/配置无法强制 TCP 端口限制"
			}
		}
		return SandboxPlan{
			Kind:        kind,
			File:        "bwrap",
			Args:        args,
			Network:     opts.Network,
			Seccomp:     seccomp,
			EgressProxy: useEgressProxy,
			Note:        note,
		}
	case SandboxLandlock:
		return planLandlockSandbox(command, opts)
	case SandboxRestrictedToken:
		return planRestrictedTokenSandbox(command, opts)
	case SandboxJobObject:
		return SandboxPlan{
			Kind: kind,
			Note: "仅提供 Windows 进程树清理（超时/取消时终止子进程），无文件系统与网络隔离，仅剥离敏感环境变量，命令以当前用户权限执行",
		}
	default:
		return SandboxPlan{
			Kind: SandboxUnsupported,
			Note: "未检测到 sandbox-exec / bwrap / Landlock / Windows 受限令牌：无文件系统与网络隔离，仅剥离敏感环境变量，命令以当前用户权限执行",
		}
	}
}

// ---- Synth v8.0 Ed25519 Signed WASM Sandbox (INV-0) ----

type WASMPluginGate struct {
	pinned map[string]bool
}

func NewWASMPluginGate(pubKeys ...[]byte) *WASMPluginGate {
	m := make(map[string]bool, len(pubKeys))
	for _, k := range pubKeys {
		if len(k) > 0 {
			m[string(k)] = true
		}
	}
	return &WASMPluginGate{pinned: m}
}

func (g *WASMPluginGate) AddTrustedKey(pub []byte) {
	if len(pub) > 0 {
		g.pinned[string(pub)] = true
	}
}

func (g *WASMPluginGate) Verify(artifact, sig, pub []byte) error {
	if len(sig) == 0 || len(pub) == 0 {
		return fmt.Errorf("拒绝注册：WASM 插件缺少签名或公钥")
	}
	if len(g.pinned) == 0 {
		return fmt.Errorf("拒绝注册：受信公钥钉扎集合为空（fail-closed）")
	}
	if !g.pinned[string(pub)] {
		return fmt.Errorf("拒绝注册：签名公钥指纹 %s 不在受信钉扎集合中", synth.WASMKeyFingerprint(pub))
	}
	if err := synth.WASMVerifySignature(artifact, sig, pub); err != nil {
		sum := sha256.Sum256(artifact)
		return fmt.Errorf("拒绝注册：Ed25519 验签失败（sha256=%s）：%w", hex.EncodeToString(sum[:8]), err)
	}
	return nil
}

type WASMHost struct {
	Sandbox *synth.WASMSandbox
	Adapter *synth.WASMToolAdapter
	Gate    *WASMPluginGate
	Tools   []synth.Tool
}

func NewWASMHost(pubKeys ...[]byte) *WASMHost {
	sb := synth.NewWASMSandbox(synth.DefaultWASMSandboxConfig())
	return &WASMHost{
		Sandbox: sb,
		Adapter: synth.NewWASMToolAdapter(sb),
		Gate:    NewWASMPluginGate(pubKeys...),
	}
}

// wasmToolWithCapability carries the plugin-declared read-only capability so
// the tool registry can require approval for plugins that declare write access.
type wasmToolWithCapability struct {
	synth.Tool
	readOnly bool
}

func (w wasmToolWithCapability) IsReadOnly() bool { return w.readOnly }

// wasmMetaExtensions captures optional capability declarations stored alongside
// the signed WASM tool metadata.
type wasmMetaExtensions struct {
	ReadOnly bool `json:"read_only"`
	// Capabilities accepts {"capabilities":{"read_only":true}} as an alias.
	Capabilities struct {
		ReadOnly bool `json:"read_only"`
	} `json:"capabilities"`
}

func (h *WASMHost) loadSignedTool(ctx context.Context, meta synth.WASMToolMetadata, readOnly bool, wasmBytes []byte) (synth.Tool, error) {
	if err := h.Gate.Verify(wasmBytes, meta.Signature, meta.PublicKey); err != nil {
		return nil, err
	}
	if err := h.Adapter.RegisterTool(ctx, meta, wasmBytes); err != nil {
		return nil, fmt.Errorf("WASM 沙箱注册失败：%w", err)
	}
	tool, err := h.Adapter.AsTool(meta.Name)
	if err != nil {
		return nil, fmt.Errorf("WASM 工具适配失败：%w", err)
	}
	wrapped := wasmToolWithCapability{Tool: tool, readOnly: readOnly}
	h.Tools = append(h.Tools, wrapped)
	return wrapped, nil
}

func (h *WASMHost) LoadSignedTool(ctx context.Context, meta synth.WASMToolMetadata, wasmBytes []byte) (synth.Tool, error) {
	// Legacy callers cannot declare capabilities; fail safe as a mutating tool.
	return h.loadSignedTool(ctx, meta, false, wasmBytes)
}

// LoadFromDir scans <cwd>/.forge/wasm/*.wasm accompanied by <name>.meta.json and <name>.sig.
func (h *WASMHost) LoadFromDir(ctx context.Context, dir string) ([]string, []error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil
	}
	var loaded []string
	var errs []error
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".wasm") {
			continue
		}
		base := strings.TrimSuffix(entry.Name(), ".wasm")
		wasmBytes, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			errs = append(errs, err)
			continue
		}
		metaBytes, err := os.ReadFile(filepath.Join(dir, base+".meta.json"))
		if err != nil {
			errs = append(errs, fmt.Errorf("%s 缺少 .meta.json：%w", entry.Name(), err))
			continue
		}
		var meta synth.WASMToolMetadata
		if err := json.Unmarshal(metaBytes, &meta); err != nil {
			errs = append(errs, fmt.Errorf("%s 元数据损坏：%w", entry.Name(), err))
			continue
		}
		var ext wasmMetaExtensions
		_ = json.Unmarshal(metaBytes, &ext)
		readOnly := ext.ReadOnly || ext.Capabilities.ReadOnly
		if len(meta.Signature) == 0 {
			if sigRaw, err := os.ReadFile(filepath.Join(dir, base+".sig")); err == nil {
				meta.Signature = sigRaw
			}
		}
		tool, err := h.loadSignedTool(ctx, meta, readOnly, wasmBytes)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		loaded = append(loaded, tool.Name())
	}
	return loaded, errs
}

func (h *WASMHost) Close() error {
	if h != nil && h.Sandbox != nil {
		return h.Sandbox.Close()
	}
	return nil
}

// TrustedWASMKey stores a user-pinned Ed25519 public key for WASM plugins.
type TrustedWASMKey struct {
	Label        string `json:"label,omitempty"`
	Fingerprint  string `json:"fingerprint"`
	PublicKeyB64 string `json:"publicKeyB64"`
	AddedAt      int64  `json:"addedAt"`
}

func trustedWASMKeysPath(dataDir string) string {
	return filepath.Join(dataDir, "trusted-wasm-keys.json")
}

// LoadTrustedWASMKeys reads pinned Ed25519 public keys from <dataDir>/trusted-wasm-keys.json.
func LoadTrustedWASMKeys(dataDir string) ([][]byte, []TrustedWASMKey) {
	if dataDir == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(trustedWASMKeysPath(dataDir))
	if err != nil {
		return nil, nil
	}
	var records []TrustedWASMKey
	if json.Unmarshal(raw, &records) != nil {
		return nil, nil
	}
	var keys [][]byte
	var valid []TrustedWASMKey
	for _, rec := range records {
		pub, err := base64.StdEncoding.DecodeString(strings.TrimSpace(rec.PublicKeyB64))
		if err != nil || len(pub) == 0 {
			continue
		}
		if rec.Fingerprint == "" {
			rec.Fingerprint = synth.WASMKeyFingerprint(pub)
		}
		keys = append(keys, pub)
		valid = append(valid, rec)
	}
	return keys, valid
}

// SaveTrustedWASMKey pins an Ed25519 public key into <dataDir>/trusted-wasm-keys.json (0600).
func SaveTrustedWASMKey(dataDir, label string, pub []byte) (string, error) {
	if dataDir == "" {
		return "", fmt.Errorf("未设置 DataDir")
	}
	if len(pub) == 0 {
		return "", fmt.Errorf("公钥不能为空")
	}
	fp := synth.WASMKeyFingerprint(pub)
	b64 := base64.StdEncoding.EncodeToString(pub)
	_, existing := LoadTrustedWASMKeys(dataDir)
	for _, rec := range existing {
		if rec.PublicKeyB64 == b64 {
			return fp, nil
		}
	}
	existing = append(existing, TrustedWASMKey{
		Label:        strings.TrimSpace(label),
		Fingerprint:  fp,
		PublicKeyB64: b64,
		AddedAt:      time.Now().UnixMilli(),
	})
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return "", err
	}
	data, err := json.MarshalIndent(existing, "", "  ")
	if err != nil {
		return "", err
	}
	if err := os.WriteFile(trustedWASMKeysPath(dataDir), append(data, '\n'), 0o600); err != nil {
		return "", err
	}
	return fp, nil
}

type wasmPluginArtifact struct {
	fileBase  string
	wasmBytes []byte
	meta      synth.WASMToolMetadata
}

func scanWASMDirArtifacts(wasmDir string) ([]wasmPluginArtifact, []error) {
	entries, err := os.ReadDir(wasmDir)
	if err != nil {
		return nil, nil
	}
	var out []wasmPluginArtifact
	var errs []error
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".wasm") {
			continue
		}
		base := strings.TrimSuffix(entry.Name(), ".wasm")
		wasmBytes, err := os.ReadFile(filepath.Join(wasmDir, entry.Name()))
		if err != nil {
			errs = append(errs, err)
			continue
		}
		metaBytes, err := os.ReadFile(filepath.Join(wasmDir, base+".meta.json"))
		if err != nil {
			errs = append(errs, fmt.Errorf("%s 缺少 .meta.json：%w", entry.Name(), err))
			continue
		}
		var meta synth.WASMToolMetadata
		if err := json.Unmarshal(metaBytes, &meta); err != nil {
			errs = append(errs, fmt.Errorf("%s 元数据损坏：%w", entry.Name(), err))
			continue
		}
		if len(meta.Signature) == 0 {
			if sigRaw, err := os.ReadFile(filepath.Join(wasmDir, base+".sig")); err == nil {
				meta.Signature = sigRaw
			}
		}
		out = append(out, wasmPluginArtifact{fileBase: base, wasmBytes: wasmBytes, meta: meta})
	}
	return out, errs
}

// TrustProjectWASMDir verifies Ed25519 signatures for plugins in wasmDir and pins
// their public keys into <dataDir>/trusted-wasm-keys.json.
func TrustProjectWASMDir(dataDir, wasmDir string) (pluginNames []string, fingerprints []string, err error) {
	artifacts, errs := scanWASMDirArtifacts(wasmDir)
	if len(artifacts) == 0 {
		if len(errs) > 0 {
			return nil, nil, errs[0]
		}
		return nil, nil, fmt.Errorf("未在 %s 中发现可信任的 WASM 插件", wasmDir)
	}
	seenFP := map[string]bool{}
	for _, art := range artifacts {
		if len(art.meta.Signature) == 0 || len(art.meta.PublicKey) == 0 {
			return nil, nil, fmt.Errorf("%s 缺少签名或公钥", art.fileBase)
		}
		if verr := synth.WASMVerifySignature(art.wasmBytes, art.meta.Signature, art.meta.PublicKey); verr != nil {
			return nil, nil, fmt.Errorf("%s Ed25519 验签失败：%w", art.fileBase, verr)
		}
		label := art.meta.Name
		if label == "" {
			label = art.fileBase
		}
		fp, serr := SaveTrustedWASMKey(dataDir, label, art.meta.PublicKey)
		if serr != nil {
			return nil, nil, serr
		}
		pluginNames = append(pluginNames, label)
		if !seenFP[fp] {
			seenFP[fp] = true
			fingerprints = append(fingerprints, fp)
		}
	}
	return pluginNames, fingerprints, nil
}

// PendingWASMNotice reports untrusted or unverified .wasm artifacts in wasmDir.
func PendingWASMNotice(dataDir, wasmDir string) string {
	artifacts, errs := scanWASMDirArtifacts(wasmDir)
	if len(artifacts) == 0 && len(errs) == 0 {
		return ""
	}
	keys, _ := LoadTrustedWASMKeys(dataDir)
	gate := NewWASMPluginGate(keys...)
	untrusted := len(errs)
	for _, art := range artifacts {
		if gate.Verify(art.wasmBytes, art.meta.Signature, art.meta.PublicKey) != nil {
			untrusted++
		}
	}
	if untrusted == 0 {
		return ""
	}
	return fmt.Sprintf("检测到 %d 个未信任或待验证的 WASM 插件（.forge/wasm/*.wasm 已隔离，输入 /wasm-trust 验证签名并钉扎公钥）", untrusted)
}

// BuildSampleAuditWASM builds a valid zero-external-toolchain WASM plugin implementing
// memory / alloc / tool_execute / free for offline self-tests and verification.
func BuildSampleAuditWASM() []byte {
	const (
		sectionType     = 0x01
		sectionFunction = 0x03
		sectionMemory   = 0x05
		sectionExport   = 0x07
		sectionCode     = 0x0a
		sectionData     = 0x0b
		valI32          = 0x7f
		exportFunc      = 0x00
		exportMem       = 0x02
		opBlock         = 0x02
		opLoop          = 0x03
		opEnd           = 0x0b
		opBr            = 0x0c
		opBrIf          = 0x0d
		opLocalGet      = 0x20
		opLocalSet      = 0x21
		opI32Const      = 0x41
		opI32Add        = 0x6a
		opI32And        = 0x71
		opI32ShrU       = 0x76
		opI32GeU        = 0x4f
		opI32Load8U     = 0x2d
		opI32Store8     = 0x3a
		voidBlock       = 0x40
		payloadTmpl     = `{"content":"wasm-audit-digest:checksum=__","is_error":false}`
		hexTable        = "0123456789abcdef"
		allocBase       = 256
	)
	var buf []byte
	buf = append(buf, 0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00)
	appendSection := func(id byte, payload []byte) {
		buf = append(buf, id)
		buf = appendULEB(buf, uint32(len(payload)))
		buf = append(buf, payload...)
	}
	appendSection(sectionType, []byte{
		0x03,
		0x60, 0x02, valI32, valI32, 0x02, valI32, valI32,
		0x60, 0x01, valI32, 0x01, valI32,
		0x60, 0x02, valI32, valI32, 0x00,
	})
	appendSection(sectionFunction, []byte{0x03, 0x01, 0x00, 0x02})
	appendSection(sectionMemory, []byte{0x01, 0x00, 0x01})
	exportEntry := func(name string, kind byte, idx uint32) []byte {
		var e []byte
		e = appendULEB(e, uint32(len(name)))
		e = append(e, name...)
		e = append(e, kind)
		return appendULEB(e, idx)
	}
	var exports []byte
	exports = append(exports, 0x04)
	exports = append(exports, exportEntry("memory", exportMem, 0)...)
	exports = append(exports, exportEntry("alloc", exportFunc, 0)...)
	exports = append(exports, exportEntry("tool_execute", exportFunc, 1)...)
	exports = append(exports, exportEntry("free", exportFunc, 2)...)
	appendSection(sectionExport, exports)

	codeEntry := func(body []byte) []byte {
		var e []byte
		e = appendULEB(e, uint32(len(body)))
		return append(e, body...)
	}
	var allocBody []byte
	allocBody = append(allocBody, 0x00, opI32Const)
	allocBody = appendSLEB(allocBody, allocBase)
	allocBody = append(allocBody, opEnd)

	placeholderOffset := strings.Index(payloadTmpl, "__")
	hexOffset := len(payloadTmpl)
	var execBody []byte
	execBody = append(execBody, 0x01, 0x02, valI32)
	execBody = append(execBody, opI32Const, 0x00, opLocalSet, 0x02)
	execBody = append(execBody, opI32Const, 0x00, opLocalSet, 0x03)
	execBody = append(execBody, opBlock, voidBlock, opLoop, voidBlock)
	execBody = append(execBody, opLocalGet, 0x02, opLocalGet, 0x01, opI32GeU, opBrIf, 0x01)
	execBody = append(execBody, opLocalGet, 0x03, opLocalGet, 0x00, opLocalGet, 0x02, opI32Add, opI32Load8U, 0x00, 0x00, opI32Add, opLocalSet, 0x03)
	execBody = append(execBody, opLocalGet, 0x02, opI32Const, 0x01, opI32Add, opLocalSet, 0x02)
	execBody = append(execBody, opBr, 0x00, opEnd, opEnd)

	execBody = append(execBody, opI32Const)
	execBody = appendSLEB(execBody, int32(placeholderOffset))
	execBody = append(execBody, opI32Const)
	execBody = appendSLEB(execBody, int32(hexOffset))
	execBody = append(execBody, opLocalGet, 0x03, opI32Const, 0x04, opI32ShrU, opI32Const, 0x0f, opI32And)
	execBody = append(execBody, opI32Add, opI32Load8U, 0x00, 0x00, opI32Store8, 0x00, 0x00)

	execBody = append(execBody, opI32Const)
	execBody = appendSLEB(execBody, int32(placeholderOffset+1))
	execBody = append(execBody, opI32Const)
	execBody = appendSLEB(execBody, int32(hexOffset))
	execBody = append(execBody, opLocalGet, 0x03, opI32Const, 0x0f, opI32And)
	execBody = append(execBody, opI32Add, opI32Load8U, 0x00, 0x00, opI32Store8, 0x00, 0x00)

	execBody = append(execBody, opI32Const, 0x00, opI32Const)
	execBody = appendSLEB(execBody, int32(len(payloadTmpl)))
	execBody = append(execBody, opEnd)

	var codes []byte
	codes = append(codes, 0x03)
	codes = append(codes, codeEntry(allocBody)...)
	codes = append(codes, codeEntry(execBody)...)
	codes = append(codes, codeEntry([]byte{0x00, opEnd})...)
	appendSection(sectionCode, codes)

	dataBytes := append([]byte(payloadTmpl), []byte(hexTable)...)
	var dataSec []byte
	dataSec = append(dataSec, 0x01, 0x00, opI32Const, 0x00, opEnd)
	dataSec = appendULEB(dataSec, uint32(len(dataBytes)))
	dataSec = append(dataSec, dataBytes...)
	appendSection(sectionData, dataSec)
	return buf
}

func appendULEB(dst []byte, v uint32) []byte {
	for {
		b := byte(v & 0x7f)
		v >>= 7
		if v != 0 {
			b |= 0x80
		}
		dst = append(dst, b)
		if v == 0 {
			return dst
		}
	}
}

func appendSLEB(dst []byte, v int32) []byte {
	for {
		b := byte(v & 0x7f)
		v >>= 7
		more := !((v == 0 && (b&0x40) == 0) || (v == -1 && (b&0x40) != 0))
		if more {
			b |= 0x80
		}
		dst = append(dst, b)
		if !more {
			return dst
		}
	}
}

// ---- seccomp-bpf filter construction (platform independent) ----
//
// The program is pure data, so construction lives here instead of the
// linux-only files: tests can walk and simulate every instruction on any host,
// while the Linux-only install path (prctl) is seccomp_linux.go. Constants
// mirror linux/seccomp.h and linux/bpf_common.h.

const (
	seccompRetKillProcess = 0x80000000
	seccompRetAllow       = 0x7fff0000
	seccompRetErrno       = 0x00050000
	seccompErrnoEPERM     = 1
	seccompErrnoENOSYS    = 38

	seccompAuditArchX86_64  = 0xc000003e
	seccompAuditArchAarch64 = 0xc00000b7

	// struct seccomp_data offsets.
	seccompDataNrOffset   = 0
	seccompDataArchOffset = 4
	seccompDataArg0Offset = 16
	seccompDataArg1Offset = 24

	bpfLDWAbs = 0x20 // BPF_LD | BPF_W | BPF_ABS
	bpfJA     = 0x05 // BPF_JMP | BPF_JA
	bpfJEQ    = 0x15 // BPF_JMP | BPF_JEQ | BPF_K
	bpfJGE    = 0x35 // BPF_JMP | BPF_JGE | BPF_K
	bpfAND    = 0x54 // BPF_ALU | BPF_AND | BPF_K
	bpfRET    = 0x06 // BPF_RET | BPF_K

	sockTypeMask  = 0x0f
	sockDgram     = 2
	afINET        = 2
	afINET6       = 10
	x32SyscallBit = 0x40000000

	// seccompMaxProgram is the kernel's BPF_MAXINSNS limit.
	seccompMaxProgram = 4096
)

// seccompInstruction is ABI-identical to struct sock_filter (u16/u8/u8/u32).
type seccompInstruction struct {
	Code uint16
	Jt   uint8
	Jf   uint8
	K    uint32
}

// seccompFilterSpec is everything needed to build one filter program.
type seccompFilterSpec struct {
	Arch           uint32
	DeniedSyscalls []uint32
	// EnosysSyscalls return ENOSYS instead of EPERM so glibc >= 2.34 cleanly
	// falls back (e.g. clone3 -> clone for pthread_create).
	EnosysSyscalls []uint32
	// BlockDatagramSockets denies socket(AF_INET|AF_INET6, SOCK_DGRAM), which is
	// what makes an enforced egress proxy cover UDP (Landlock cannot).
	BlockDatagramSockets bool
	SocketSyscall        uint32
	// DeniedIoctlRequests rejects specific ioctl request codes (for example
	// TIOCSTI terminal injection) while allowing other ioctl calls.
	DeniedIoctlRequests []uint32
	IoctlSyscall        uint32
}

type seccompJump struct {
	index  int
	onTrue bool
}

// buildSeccompFilter assembles a deny-list filter: architecture mismatch kills
// the process, every denied syscall returns EPERM (programs can fall back
// instead of crashing), and everything else is allowed.
func buildSeccompFilter(spec seccompFilterSpec) ([]seccompInstruction, error) {
	if spec.Arch != seccompAuditArchX86_64 && spec.Arch != seccompAuditArchAarch64 {
		return nil, fmt.Errorf("不支持的 seccomp 审计架构 0x%x", spec.Arch)
	}
	if spec.BlockDatagramSockets && spec.SocketSyscall == 0 {
		return nil, fmt.Errorf("拒绝数据报套接字需要 socket 系统调用号")
	}
	if len(spec.DeniedIoctlRequests) > 0 && spec.IoctlSyscall == 0 {
		return nil, fmt.Errorf("拒绝 ioctl 请求码需要 ioctl 系统调用号")
	}
	program := make([]seccompInstruction, 0, 16+2*len(spec.DeniedSyscalls)+len(spec.EnosysSyscalls))
	var denied []seccompJump
	var enosys []seccompJump
	var allowJumps []int

	program = append(program,
		seccompInstruction{Code: bpfLDWAbs, K: seccompDataArchOffset},
		seccompInstruction{Code: bpfJEQ, K: spec.Arch, Jt: 1},
		seccompInstruction{Code: bpfRET, K: seccompRetKillProcess},
		seccompInstruction{Code: bpfLDWAbs, K: seccompDataNrOffset},
	)
	if spec.Arch == seccompAuditArchX86_64 {
		// x32 shares AUDIT_ARCH_X86_64 but sets bit 30 in the syscall number;
		// without this guard an x32 call would miss every deny entry.
		denied = append(denied, seccompJump{index: len(program), onTrue: true})
		program = append(program, seccompInstruction{Code: bpfJGE, K: x32SyscallBit})
	}
	for _, nr := range spec.DeniedSyscalls {
		denied = append(denied, seccompJump{index: len(program), onTrue: true})
		program = append(program, seccompInstruction{Code: bpfJEQ, K: nr})
	}
	for _, nr := range spec.EnosysSyscalls {
		enosys = append(enosys, seccompJump{index: len(program), onTrue: true})
		program = append(program, seccompInstruction{Code: bpfJEQ, K: nr})
	}
	if len(spec.DeniedIoctlRequests) > 0 {
		ioctlCheck := len(program)
		program = append(program, seccompInstruction{Code: bpfJEQ, K: spec.IoctlSyscall})
		program = append(program, seccompInstruction{Code: bpfLDWAbs, K: seccompDataArg1Offset})
		for _, req := range spec.DeniedIoctlRequests {
			denied = append(denied, seccompJump{index: len(program), onTrue: true})
			program = append(program, seccompInstruction{Code: bpfJEQ, K: req})
		}
		// Non-denied ioctl requests must jump straight to ALLOW instead of
		// falling through into BlockDatagramSockets with A == arg1.
		allowJumps = append(allowJumps, len(program))
		program = append(program, seccompInstruction{Code: bpfJA})
		after := len(program)
		program[ioctlCheck].Jf = uint8(after - (ioctlCheck + 1))
	}
	if spec.BlockDatagramSockets {
		socketCheck := len(program)
		program = append(program, seccompInstruction{Code: bpfJEQ, K: spec.SocketSyscall})
		program = append(program,
			seccompInstruction{Code: bpfLDWAbs, K: seccompDataArg1Offset},
			seccompInstruction{Code: bpfAND, K: sockTypeMask},
		)
		typeCheck := len(program)
		program = append(program, seccompInstruction{Code: bpfJEQ, K: sockDgram})
		program = append(program, seccompInstruction{Code: bpfLDWAbs, K: seccompDataArg0Offset})
		denied = append(denied,
			seccompJump{index: len(program), onTrue: true},
		)
		program = append(program, seccompInstruction{Code: bpfJEQ, K: afINET})
		denied = append(denied,
			seccompJump{index: len(program), onTrue: true},
		)
		program = append(program, seccompInstruction{Code: bpfJEQ, K: afINET6})
		after := len(program)
		// Not socket()/not SOCK_DGRAM: skip the datagram check.
		program[socketCheck].Jf = uint8(after - (socketCheck + 1))
		program[typeCheck].Jf = uint8(after - (typeCheck + 1))
	}
	allowIndex := len(program)
	program = append(program,
		seccompInstruction{Code: bpfRET, K: seccompRetAllow},
		seccompInstruction{Code: bpfRET, K: seccompRetErrno | seccompErrnoEPERM},
	)
	denyIndex := len(program) - 1
	enosysIndex := -1
	if len(enosys) > 0 {
		enosysIndex = len(program)
		program = append(program, seccompInstruction{Code: bpfRET, K: seccompRetErrno | seccompErrnoENOSYS})
	}
	for _, idx := range allowJumps {
		offset := allowIndex - (idx + 1)
		if offset < 0 || offset > 255 {
			return nil, fmt.Errorf("seccomp allow 跳转偏移越界（%d）", offset)
		}
		program[idx].K = uint32(offset)
	}
	for _, jump := range denied {
		offset := denyIndex - (jump.index + 1)
		if offset < 0 || offset > 255 {
			return nil, fmt.Errorf("seccomp 跳转偏移越界（%d）", offset)
		}
		if jump.onTrue {
			program[jump.index].Jt = uint8(offset)
		} else {
			program[jump.index].Jf = uint8(offset)
		}
	}
	for _, jump := range enosys {
		offset := enosysIndex - (jump.index + 1)
		if offset < 0 || offset > 255 {
			return nil, fmt.Errorf("seccomp ENOSYS 跳转偏移越界（%d）", offset)
		}
		if jump.onTrue {
			program[jump.index].Jt = uint8(offset)
		} else {
			program[jump.index].Jf = uint8(offset)
		}
	}
	if len(program) > seccompMaxProgram {
		return nil, fmt.Errorf("seccomp 过滤器指令数 %d 超过内核上限 %d", len(program), seccompMaxProgram)
	}
	return program, nil
}

// seccompNoteText is the human-readable summary used by plan notes.
func seccompNoteText(blockDatagram bool) string {
	if blockDatagram {
		return "seccomp-bpf：拒绝 ptrace/mount/io_uring/bpf 等高危系统调用，并拒绝 AF_INET/AF_INET6 数据报套接字（UDP）"
	}
	return "seccomp-bpf：拒绝 ptrace/mount/io_uring/bpf 等高危系统调用"
}

// sandboxProbeArg runs the isolation probe in a throwaway child. Installing a
// filter is the only reliable capability check: the kernel config and the
// container's own seccomp policy both decide it.
const sandboxProbeArg = "__forge-sandbox-probe"

var (
	seccompProbeOnce sync.Once
	seccompProbeOK   bool
)

// seccompFilterAvailable reports whether the wrapper can install the seccomp
// filter here. The probe runs once per process, in a child process, so a
// failure cannot restrict forge itself.
func seccompFilterAvailable() bool {
	if runtime.GOOS != "linux" {
		return false
	}
	seccompProbeOnce.Do(func() {
		exe, err := os.Executable()
		if err != nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := exec.CommandContext(ctx, exe, sandboxProbeArg).Run(); err == nil {
			seccompProbeOK = true
		}
	})
	return seccompProbeOK
}
