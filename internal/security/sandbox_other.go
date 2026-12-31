//go:build !linux && !windows

package security

import (
	"fmt"
	"os/exec"
	"runtime"
)

// DetectLandlockABI returns 0 on platforms without Landlock.
func DetectLandlockABI() int { return 0 }

func landlockABI() int { return 0 }

// bwrapEgressEnforceable is false off Linux: there is no Landlock port rule.
func bwrapEgressEnforceable() bool { return false }

func planDetectedSandbox(command string, opts SandboxOptions) SandboxPlan {
	return planSandboxForKind(detectSandboxKind(), command, opts)
}

func detectSandboxKind() SandboxKind {
	if runtime.GOOS == "darwin" {
		if _, err := exec.LookPath("sandbox-exec"); err == nil {
			return SandboxSeatbelt
		}
	}
	return SandboxUnsupported
}

func planLandlockSandbox(string, SandboxOptions) SandboxPlan {
	return SandboxPlan{
		Kind: SandboxLandlock,
		Note: "Linux Landlock 仅在 Linux 上可用：当前平台无文件系统与网络隔离，仅剥离敏感环境变量，命令以当前用户权限执行",
	}
}

func planRestrictedTokenSandbox(string, SandboxOptions) SandboxPlan {
	return SandboxPlan{
		Kind: SandboxRestrictedToken,
		Note: "Windows 写入受限令牌仅在 Windows 上提供：当前平台无文件系统与网络隔离，仅剥离敏感环境变量，命令以当前用户权限执行",
	}
}

func applySandboxAndExec(spec *sandboxExecSpec) error {
	return fmt.Errorf("当前平台不支持沙箱类型 %q", spec.Kind)
}
