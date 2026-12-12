//go:build linux

package security

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"sync"
	"syscall"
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

func detectSandboxKind() SandboxKind {
	if _, err := exec.LookPath("bwrap"); err == nil {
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
	return plan
}

func planRestrictedTokenSandbox(string, SandboxOptions) SandboxPlan {
	return SandboxPlan{
		Kind: SandboxRestrictedToken,
		Note: "Windows 写入受限令牌仅在 Windows 上提供：当前平台无文件系统与网络隔离，仅剥离敏感环境变量，命令以当前用户权限执行",
	}
}

// applySandboxAndExec runs inside the re-exec'd wrapper: it applies the
// Landlock rules to the calling thread and replaces it with the target command.
// Any failure is fatal so the command never runs unrestricted.
func applySandboxAndExec(spec *sandboxExecSpec) error {
	runtime.LockOSThread()
	if spec.Kind != string(SandboxLandlock) {
		return fmt.Errorf("当前平台不支持沙箱类型 %q", spec.Kind)
	}
	abi := landlockABI()
	if abi < 1 {
		return fmt.Errorf("Landlock 不可用（ABI 探测失败）")
	}
	if err := landlockApply(spec, abi); err != nil {
		return err
	}
	if len(spec.Argv) == 0 || spec.Argv[0] == "" {
		return fmt.Errorf("缺少目标命令")
	}
	return syscall.Exec(spec.Argv[0], spec.Argv, os.Environ())
}

func landlockApply(spec *sandboxExecSpec, abi int) error {
	mask := landlockFSMask(abi)
	attr := landlockRulesetAttr{HandledAccessFS: mask}
	if !spec.Network {
		attr.HandledAccessNet = landlockNetMask(abi)
	}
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
	return landlockRestrictSelf(rulesetFD)
}
