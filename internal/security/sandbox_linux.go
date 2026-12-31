//go:build linux

package security

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Landlock syscall numbers are shared by the generic syscall table used on
// linux/amd64 and linux/arm64.
const (
	sysLandlockCreateRuleset     = 444
	sysLandlockAddRule           = 445
	sysLandlockRestrictSelf      = 446
	landlockRulePathBeneath      = 1
	landlockCreateRulesetVersion = 1 << 0
	prSetNoNewPrivs              = 38
)

type landlockRulesetAttr struct {
	HandledAccessFS  uint64
	HandledAccessNet uint64
}

// landlockPathBeneathAttr matches the packed kernel struct (12 bytes).
type landlockPathBeneathAttr struct {
	AllowedAccess uint64
	ParentFD      int32
}

// DetectLandlockABI probes the running Linux kernel for Landlock LSM support
// using a zero-CGO raw syscall. It returns the supported ABI version (>= 1) or
// 0 when the LSM is absent or disabled.
func DetectLandlockABI() int {
	r1, _, errno := syscall.Syscall(sysLandlockCreateRuleset, 0, 0, landlockCreateRulesetVersion)
	if errno != 0 || int(r1) < 1 {
		return 0
	}
	return int(r1)
}

var (
	landlockOnce sync.Once
	landlockABIv int
)

// landlockABI reports the Landlock ABI that can actually be used: the kernel
// advertises a version and accepts both a ruleset with our handled mask and one
// path rule. A hint-only ABI is not enough to claim isolation.
func landlockABI() int {
	landlockOnce.Do(func() {
		landlockABIv = landlockProbe()
	})
	return landlockABIv
}

func landlockProbe() int {
	abi := DetectLandlockABI()
	if abi < 1 {
		return 0
	}
	fd, err := landlockCreateRulesetForABI(abi)
	if err != nil {
		return 0
	}
	defer syscall.Close(fd)
	if err := landlockAddPathRule(fd, "/", landlockReadRights(landlockFSMask(abi))); err != nil {
		return 0
	}
	return abi
}

func landlockCreateRulesetForABI(abi int) (int, error) {
	attr := landlockRulesetAttr{
		HandledAccessFS:  landlockFSMask(abi),
		HandledAccessNet: landlockNetMask(abi),
	}
	return landlockCreateRuleset(&attr, landlockRulesetAttrSize(abi))
}

func landlockCreateRuleset(attr *landlockRulesetAttr, size int) (int, error) {
	fd, _, errno := syscall.Syscall(sysLandlockCreateRuleset, uintptr(unsafe.Pointer(attr)), uintptr(size), 0)
	if errno != 0 {
		return -1, errno
	}
	return int(fd), nil
}

func landlockAddPathRule(rulesetFD int, path string, access uint64) error {
	pathFD, err := unix.Open(path, unix.O_PATH|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer syscall.Close(pathFD)
	attr := landlockPathBeneathAttr{AllowedAccess: access, ParentFD: int32(pathFD)}
	if _, _, errno := syscall.Syscall6(sysLandlockAddRule, uintptr(rulesetFD), landlockRulePathBeneath, uintptr(unsafe.Pointer(&attr)), 0, 0, 0); errno != 0 {
		return errno
	}
	return nil
}

func landlockRestrictSelf(rulesetFD int) error {
	if _, _, errno := syscall.Syscall6(syscall.SYS_PRCTL, prSetNoNewPrivs, 1, 0, 0, 0, 0); errno != 0 {
		return fmt.Errorf("prctl(PR_SET_NO_NEW_PRIVS) 失败：%w", errno)
	}
	if _, _, errno := syscall.Syscall(sysLandlockRestrictSelf, uintptr(rulesetFD), 0, 0); errno != 0 {
		return fmt.Errorf("landlock_restrict_self 失败：%w", errno)
	}
	return nil
}

func planDetectedSandbox(command string, opts SandboxOptions) SandboxPlan {
	return planSandboxForKind(detectSandboxKind(), command, opts)
}

// probeBubblewrap checks whether the bwrap binary is not just installed but
// actually usable in this environment (e.g. unprivileged user namespaces are
// permitted). Containers often ship bwrap while blocking unshare(CLONE_NEWUSER),
// in which case claiming bwrap isolation would be dishonest.
var probeBubblewrap = func() bool {
	path, err := exec.LookPath("bwrap")
	if err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, "--unshare-all", "--ro-bind", "/", "/", "--", "/bin/true")
	if err := cmd.Run(); err != nil {
		// Some minimal images lack /bin/true; retry with /usr/bin/env true.
		if ctx.Err() != nil {
			return false
		}
		cmd2 := exec.CommandContext(ctx, path, "--unshare-all", "--ro-bind", "/", "/", "--", "/usr/bin/env", "true")
		return cmd2.Run() == nil
	}
	return true
}

var (
	bwrapProbeOnce sync.Once
	bwrapUsable    bool
)

func detectSandboxKind() SandboxKind {
	bwrapProbeOnce.Do(func() {
		bwrapUsable = probeBubblewrap()
	})
	if bwrapUsable {
		return SandboxBubblewrap
	}
	if landlockABI() >= 1 {
		return SandboxLandlock
	}
	return SandboxUnsupported
}

func planLandlockSandbox(command string, opts SandboxOptions) SandboxPlan {
	abi := landlockABI()
	if abi < 1 {
		return SandboxPlan{
			Kind: SandboxLandlock,
			Note: "未检测到可用的 Linux Landlock LSM（ABI 探测或规则构造失败）：无文件系统与网络隔离，仅剥离敏感环境变量，命令以当前用户权限执行",
		}
	}
	spec := landlockSpec(command, opts, abi)
	plan, err := sandboxWrapperPlan(SandboxLandlock, spec, landlockPlanNote(opts, abi))
	if err != nil {
		return SandboxPlan{
			Kind: SandboxLandlock,
			Note: "Landlock 规则可用，但无法启用包装层（" + err.Error() + "）：无文件系统与网络隔离，仅剥离敏感环境变量，命令以当前用户权限执行",
		}
	}
	plan.Network = opts.Network
	plan.Seccomp = spec.Seccomp
	plan.EgressProxy = spec.EgressProxy
	return plan
}

func planRestrictedTokenSandbox(string, SandboxOptions) SandboxPlan {
	return SandboxPlan{
		Kind: SandboxRestrictedToken,
		Note: "Windows 写入受限令牌仅在 Windows 上提供：当前平台无文件系统与网络隔离，仅剥离敏感环境变量，命令以当前用户权限执行",
	}
}

// applySandboxAndExec runs inside the re-exec'd wrapper: it starts the egress
// proxy (unrestricted), applies the Landlock rules and the seccomp filter to the
// calling thread, then replaces it with the target command. Any failure is fatal
// so the command never runs with a level weaker than the plan advertised.
func applySandboxAndExec(spec *sandboxExecSpec) error {
	runtime.LockOSThread()
	if len(spec.Argv) == 0 || spec.Argv[0] == "" {
		return fmt.Errorf("缺少目标命令")
	}
	proxyPort := 0
	switch spec.Kind {
	case string(SandboxLandlock):
		abi := landlockABI()
		if abi < 1 {
			return fmt.Errorf("Landlock 不可用（ABI 探测失败）")
		}
		port, err := startEgressProxy(spec)
		if err != nil {
			return err
		}
		proxyPort = port
		if err := landlockApply(spec, abi, proxyPort); err != nil {
			return err
		}
	case sandboxSpecSeccompOnly:
		// Inside bwrap: mount/namespace isolation is already in place; start
		// the optional loopback egress proxy before installing seccomp.
		if spec.EgressProxy {
			port, err := startEgressProxy(spec)
			if err != nil {
				return err
			}
			proxyPort = port
			// Make the proxy mandatory: allow TCP connect only to the proxy
			// port when the kernel supports Landlock network port rules.
			if spec.Seccomp && bwrapEgressEnforceable() && proxyPort > 0 {
				if err := landlockApplyNetOnly(proxyPort); err != nil {
					return err
				}
			}
		}
	default:
		return fmt.Errorf("当前平台不支持沙箱类型 %q", spec.Kind)
	}
	if spec.Seccomp {
		filterSpec, err := seccompFilterSpecForRuntime(spec.SeccompBlockUDP)
		if err != nil {
			return err
		}
		if err := applySeccompFilter(filterSpec); err != nil {
			return fmt.Errorf("seccomp-bpf 过滤应用失败：%w", err)
		}
	}
	env := os.Environ()
	if spec.EgressProxy && proxyPort > 0 {
		env = mergeEnvOverrides(env, egressProxyEnv(net.JoinHostPort("127.0.0.1", strconv.Itoa(proxyPort))))
	}
	return syscall.Exec(spec.Argv[0], spec.Argv, env)
}

// egressProxyKeepAlive holds the write end of the proxy's stdin pipe. The pipe
// must stay open across syscall.Exec so the proxy sees EOF (and exits) only when
// the sandboxed command and its children are gone; keeping the *os.File
// reachable also stops the garbage collector from closing it early.
var egressProxyKeepAlive *os.File

// startEgressProxy spawns the loopback proxy before any restriction is applied,
// so the proxy itself keeps unrestricted network access. It returns the bound
// port, or 0 when the spec asks for no proxy.
func startEgressProxy(spec *sandboxExecSpec) (int, error) {
	if !spec.EgressProxy {
		return 0, nil
	}
	exe, err := os.Executable()
	if err != nil {
		return 0, fmt.Errorf("无法定位出口代理可执行文件：%w", err)
	}
	encoded, err := encodeEgressProxyConfig(egressProxyConfig{Allow: spec.EgressAllow})
	if err != nil {
		return 0, err
	}
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		return 0, fmt.Errorf("创建出口代理生命周期管道失败：%w", err)
	}
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		stdinR.Close()
		stdinW.Close()
		return 0, fmt.Errorf("创建出口代理地址管道失败：%w", err)
	}
	cmd := exec.Command(exe, egressProxyArg, encoded)
	cmd.Stdin = stdinR
	cmd.Stdout = stdoutW
	cmd.Stderr = os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		stdinR.Close()
		stdinW.Close()
		stdoutR.Close()
		stdoutW.Close()
		return 0, fmt.Errorf("无法启动出口代理：%w", err)
	}
	stdinR.Close()
	stdoutW.Close()
	// Clear close-on-exec: the sandboxed command inherits the write end, and the
	// proxy exits on EOF once every holder is gone.
	if _, err := unix.FcntlInt(stdinW.Fd(), unix.F_SETFD, 0); err != nil {
		_ = cmd.Process.Kill()
		stdinW.Close()
		stdoutR.Close()
		return 0, fmt.Errorf("出口代理生命周期句柄设置失败：%w", err)
	}
	addr, err := readEgressProxyAddr(stdoutR)
	stdoutR.Close()
	if err != nil {
		_ = cmd.Process.Kill()
		stdinW.Close()
		return 0, err
	}
	_, portText, err := net.SplitHostPort(addr)
	if err != nil {
		_ = cmd.Process.Kill()
		stdinW.Close()
		return 0, fmt.Errorf("出口代理返回的地址无效（%q）：%w", addr, err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		_ = cmd.Process.Kill()
		stdinW.Close()
		return 0, fmt.Errorf("出口代理返回的端口无效（%q）", addr)
	}
	egressProxyKeepAlive = stdinW
	go func() { _ = cmd.Wait() }()
	return port, nil
}

// readEgressProxyAddr waits for the helper to print its loopback address. The
// deadline keeps a broken helper from stalling the command forever.
func readEgressProxyAddr(f *os.File) (string, error) {
	_ = f.SetReadDeadline(time.Now().Add(5 * time.Second))
	line, err := bufio.NewReader(f).ReadString('\n')
	if err != nil {
		return "", fmt.Errorf("出口代理未就绪：%w", err)
	}
	addr := strings.TrimSpace(line)
	if addr == "" {
		return "", fmt.Errorf("出口代理未返回监听地址")
	}
	return addr, nil
}

// landlockApply builds and enforces the ruleset. When the egress proxy is
// active, TCP connect is handled (even if the caller allowed network) and the
// only permitted destination is the proxy port: that is what makes the proxy
// mandatory instead of advisory.
func landlockApply(spec *sandboxExecSpec, abi int, proxyPort int) error {
	mask := landlockFSMask(abi)
	netMask := landlockNetHandledMask(*spec, abi)
	attr := landlockRulesetAttr{HandledAccessFS: mask, HandledAccessNet: netMask}
	rulesetFD, err := landlockCreateRuleset(&attr, landlockRulesetAttrSize(abi))
	if err != nil {
		return fmt.Errorf("landlock_create_ruleset 失败：%w", err)
	}
	defer syscall.Close(rulesetFD)

	for i, path := range spec.Writable {
		if err := landlockAddPathRule(rulesetFD, path, landlockWritableRights(mask)); err != nil {
			if i == 0 {
				return fmt.Errorf("无法授予工作目录写权限 %s：%w", path, err)
			}
			continue
		}
	}
	dirs, files := landlockAllowlist("/", spec.DenyDirs, spec.DenyFiles, os.ReadDir)
	if len(dirs)+len(files) == 0 {
		return fmt.Errorf("Landlock 允许列表为空，拒绝在无可读路径的状态下运行")
	}
	for _, dir := range dirs {
		_ = landlockAddPathRule(rulesetFD, dir, landlockReadRights(mask))
	}
	for _, file := range files {
		_ = landlockAddPathRule(rulesetFD, file, landlockReadRights(mask))
	}
	if netMask != 0 && spec.EgressProxy {
		if proxyPort <= 0 {
			return fmt.Errorf("出口代理端口缺失，拒绝在未放行代理的状态下运行")
		}
		if err := landlockAddNetPortRule(rulesetFD, landlockAccessNetConnectTCP, proxyPort); err != nil {
			return fmt.Errorf("landlock_add_rule(TCP 代理端口 %d) 失败：%w", proxyPort, err)
		}
	}
	return landlockRestrictSelf(rulesetFD)
}

// landlockApplyNetOnly installs a Landlock ruleset that mediates nothing but
// TCP connect and allows it only to the loopback egress proxy port. It is used
// inside bwrap so an allowlisted egress proxy is enforced rather than advisory.
func landlockApplyNetOnly(proxyPort int) error {
	abi := landlockABI()
	netMask := landlockNetMask(abi)
	if netMask == 0 || proxyPort <= 0 {
		return nil
	}
	attr := landlockRulesetAttr{HandledAccessNet: netMask}
	rulesetFD, err := landlockCreateRuleset(&attr, landlockRulesetAttrSize(abi))
	if err != nil {
		return fmt.Errorf("landlock_create_ruleset(网络端口) 失败：%w", err)
	}
	defer syscall.Close(rulesetFD)
	if err := landlockAddNetPortRule(rulesetFD, landlockAccessNetConnectTCP, proxyPort); err != nil {
		return fmt.Errorf("landlock_add_rule(TCP 代理端口 %d) 失败：%w", proxyPort, err)
	}
	return landlockRestrictSelf(rulesetFD)
}

// bwrapEgressEnforceable reports whether a bwrap plan can force TCP egress
// through the proxy port (Landlock network port rules require ABI v4+).
func bwrapEgressEnforceable() bool {
	return landlockNetMask(landlockABI()) != 0
}

func landlockAddNetPortRule(rulesetFD int, access uint64, port int) error {
	attr := landlockNetPortAttr{AllowedAccess: access, Port: uint64(port)}
	if _, _, errno := syscall.Syscall6(sysLandlockAddRule, uintptr(rulesetFD), landlockRuleNetPort, uintptr(unsafe.Pointer(&attr)), 0, 0, 0); errno != 0 {
		return errno
	}
	return nil
}
