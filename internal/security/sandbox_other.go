//go:build !linux && !windows

package security

import (
	"bufio"
	"fmt"
	"net"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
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

var egressProxyKeepAliveOther *os.File

func startSeatbeltEgressProxy(spec *sandboxExecSpec) (int, error) {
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
	if _, err := unix.FcntlInt(stdinW.Fd(), unix.F_SETFD, 0); err != nil {
		_ = cmd.Process.Kill()
		stdinW.Close()
		stdoutR.Close()
		return 0, fmt.Errorf("出口代理生命周期句柄设置失败：%w", err)
	}
	_ = stdoutR.SetReadDeadline(time.Now().Add(5 * time.Second))
	line, err := bufio.NewReader(stdoutR).ReadString('\n')
	stdoutR.Close()
	if err != nil {
		_ = cmd.Process.Kill()
		stdinW.Close()
		return 0, fmt.Errorf("出口代理未就绪：%w", err)
	}
	_, portText, err := net.SplitHostPort(strings.TrimSpace(line))
	if err != nil {
		_ = cmd.Process.Kill()
		stdinW.Close()
		return 0, fmt.Errorf("出口代理返回的地址无效：%w", err)
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		_ = cmd.Process.Kill()
		stdinW.Close()
		return 0, fmt.Errorf("出口代理返回的端口无效：%q", portText)
	}
	egressProxyKeepAliveOther = stdinW
	go func() { _ = cmd.Wait() }()
	return port, nil
}

func applySandboxAndExec(spec *sandboxExecSpec) error {
	if runtime.GOOS == "darwin" && spec.Kind == sandboxSpecSeatbelt {
		if spec.SeatbeltProfile == "" {
			return fmt.Errorf("缺少 Seatbelt profile")
		}
		sandboxExecPath, err := exec.LookPath("sandbox-exec")
		if err != nil {
			return fmt.Errorf("未找到 sandbox-exec：%w", err)
		}
		env := SanitizeChildEnv(os.Environ())
		if spec.EgressProxy {
			port, err := startSeatbeltEgressProxy(spec)
			if err != nil {
				return err
			}
			if port > 0 {
				env = mergeEnvOverrides(env, egressProxyEnv(net.JoinHostPort("127.0.0.1", strconv.Itoa(port))))
			}
		}
		argv := append([]string{"sandbox-exec", "-p", spec.SeatbeltProfile}, spec.Argv...)
		return syscall.Exec(sandboxExecPath, argv, env)
	}
	return fmt.Errorf("当前平台不支持沙箱类型 %q", spec.Kind)
}
