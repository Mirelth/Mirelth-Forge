//go:build windows

package security

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Windows AppContainer isolation. The child runs with an AppContainer token
// (user SID replaced by a per-user container SID) and only the security
// capabilities listed here. Without internetClient the token has no network at
// all; without the user SID it cannot read the user's profile or any ACL that
// only grants the interactive user. That is the read isolation the write-only
// restricted token never had.
//
// Everything is zero-CGO: userenv.dll and kernel32.dll entry points are
// resolved lazily and CreateProcess is driven through x/sys/windows.

const (
	// PROC_THREAD_ATTRIBUTE_SECURITY_CAPABILITIES (winnt.h).
	procThreadAttributeSecurityCapabilities = 0x00020009

	appContainerInternetClientSID    = "S-1-15-3-1"
	appContainerPrivateNetworkSID    = "S-1-15-3-3"
	appContainerAllPackagesSID       = "S-1-15-2-1"
	appContainerProfilePrefix        = "Mirelth.Forge.Sbx."
	appContainerAlreadyExistsHRESULT = 0x800700B7
)

var (
	userenvDLL = windows.NewLazySystemDLL("userenv.dll")

	procCreateAppContainerProfile   = userenvDLL.NewProc("CreateAppContainerProfile")
	procDeriveAppContainerSid       = userenvDLL.NewProc("DeriveAppContainerSidFromAppContainerName")
	procDeleteAppContainerProfileFn = userenvDLL.NewProc("DeleteAppContainerProfile")
)

// windowsSecurityCapabilities mirrors SECURITY_CAPABILITIES. x/sys/windows does
// not define it, and its layout is stable across architectures (pointer,
// pointer, DWORD, DWORD).
type windowsSecurityCapabilities struct {
	AppContainerSid *windows.SID
	Capabilities    *windows.SIDAndAttributes
	CapabilityCount uint32
	Reserved        uint32
}

func windowsHResultFailed(r1 uintptr) bool {
	return int32(uint32(r1)) < 0
}

// windowsAppContainerName derives the default profile name (no workspace key).
// Prefer windowsAppContainerNameFor(cwd) for per-workspace isolation.
func windowsAppContainerName() (string, error) {
	return windowsAppContainerNameFor("")
}

// windowsAppContainerNameFor derives a stable, per-user + per-workspace profile
// name under the 64-character Windows limit (prefix 18 + 16 hex = 34 chars).
func windowsAppContainerNameFor(cwd string) (string, error) {
	userSID, err := windowsCurrentUserSID()
	if err != nil {
		return "", err
	}
	key := "Mirelth.Forge.AppContainer|" + userSID.String() + "|" + windowsNormalizeWorkspaceKey(cwd)
	sum := sha256.Sum256([]byte(key))
	return appContainerProfilePrefix + hex.EncodeToString(sum[:8]), nil
}

// windowsAppContainerSID creates/returns the default profile SID.
func windowsAppContainerSID() (*windows.SID, error) {
	return windowsAppContainerSIDFor("")
}

// windowsAppContainerSIDFor creates the workspace-scoped profile when missing
// (idempotent) and returns a Go-owned copy of its SID.
func windowsAppContainerSIDFor(cwd string) (*windows.SID, error) {
	name, err := windowsAppContainerNameFor(cwd)
	if err != nil {
		return nil, err
	}
	namePtr, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return nil, err
	}
	displayPtr, err := windows.UTF16PtrFromString("Mirelth Forge Sandbox")
	if err != nil {
		return nil, err
	}
	descPtr, err := windows.UTF16PtrFromString("Per-user AppContainer profile used by the Forge command sandbox")
	if err != nil {
		return nil, err
	}
	var created unsafe.Pointer
	hr, _, _ := procCreateAppContainerProfile.Call(
		uintptr(unsafe.Pointer(namePtr)),
		uintptr(unsafe.Pointer(displayPtr)),
		uintptr(unsafe.Pointer(descPtr)),
		0, 0,
		uintptr(unsafe.Pointer(&created)),
	)
	if created != nil {
		defer windows.LocalFree(windows.Handle(created))
	}
	if windowsHResultFailed(hr) && uint32(hr) != appContainerAlreadyExistsHRESULT {
		// The error has to be reported here: deriving the SID below would only
		// fail with a less specific HRESULT.
		return nil, fmt.Errorf("CreateAppContainerProfile 失败（HRESULT 0x%08x）", uint32(hr))
	}
	var derived unsafe.Pointer
	hr, _, _ = procDeriveAppContainerSid.Call(
		uintptr(unsafe.Pointer(namePtr)),
		uintptr(unsafe.Pointer(&derived)),
	)
	if windowsHResultFailed(hr) || derived == nil {
		return nil, fmt.Errorf("DeriveAppContainerSidFromAppContainerName 失败（HRESULT 0x%08x）", uint32(hr))
	}
	defer windows.LocalFree(windows.Handle(derived))
	sid, err := (*windows.SID)(derived).Copy()
	if err != nil {
		return nil, fmt.Errorf("复制 AppContainer SID 失败：%w", err)
	}
	return sid, nil
}

// windowsDeleteAppContainerProfile removes the profile. Tests call it to prove
// the profile is recreated idempotently; production never deletes it because
// ACLs granted on workspaces reference the SID.
func windowsDeleteAppContainerProfile() error {
	name, err := windowsAppContainerName()
	if err != nil {
		return err
	}
	namePtr, err := windows.UTF16PtrFromString(name)
	if err != nil {
		return err
	}
	hr, _, _ := procDeleteAppContainerProfileFn.Call(uintptr(unsafe.Pointer(namePtr)))
	if windowsHResultFailed(hr) {
		return fmt.Errorf("DeleteAppContainerProfile 失败（HRESULT 0x%08x）", uint32(hr))
	}
	return nil
}

var (
	appContainerOnce sync.Once
	appContainerOK   bool
)

// windowsAppContainerAvailable probes the host once per process. Creating the
// profile alone is not enough: the real capability test is launching a child in
// the container, which also fails on hosts where AppContainer is disabled by
// policy or the profile cannot be opened.
func windowsAppContainerAvailable() bool {
	appContainerOnce.Do(func() {
		appContainerOK = windowsProbeAppContainer()
	})
	return appContainerOK
}

func windowsProbeAppContainer() bool {
	sid, err := windowsAppContainerSID()
	if err != nil {
		return false
	}
	cmdExe := filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe")
	if _, statErr := os.Stat(cmdExe); statErr != nil {
		return false
	}
	code, err := windowsLaunchAppContainer(
		[]string{cmdExe, "/d", "/c", "exit 0"},
		os.Getenv("SystemRoot"),
		sid, nil, nil,
	)
	return err == nil && code == 0
}

func windowsAppContainerCapabilities(network, proxy bool) ([]*windows.SID, error) {
	if !network {
		return nil, nil
	}
	names := []string{appContainerInternetClientSID}
	if proxy {
		// The egress proxy listens on loopback; AppContainer loops back only
		// with the private-network capability.
		names = append(names, appContainerPrivateNetworkSID)
	}
	var sids []*windows.SID
	for _, name := range names {
		sid, err := windows.StringToSid(name)
		if err != nil {
			return nil, fmt.Errorf("解析能力 SID %s 失败：%w", name, err)
		}
		sids = append(sids, sid)
	}
	return sids, nil
}

// windowsUTF16EnvBlock builds a NUL-separated, double-NUL-terminated
// environment block. The slice must stay alive across CreateProcess.
func windowsUTF16EnvBlock(env []string) ([]uint16, error) {
	entries := make([]string, 0, len(env))
	for _, kv := range env {
		if kv == "" || strings.ContainsRune(kv, 0) {
			continue
		}
		entries = append(entries, kv)
	}
	sort.Slice(entries, func(i, j int) bool {
		return strings.ToUpper(entries[i]) < strings.ToUpper(entries[j])
	})
	var block []uint16
	for _, kv := range entries {
		utf16, err := windows.UTF16FromString(kv)
		if err != nil {
			return nil, err
		}
		block = append(block, utf16...)
	}
	return append(block, 0), nil
}

// windowsLaunchAppContainer starts argv with an AppContainer token carrying the
// given capabilities. env == nil inherits the parent environment. It waits for
// the child and returns its exit code.
func windowsLaunchAppContainer(argv []string, cwd string, sid *windows.SID, capabilities []*windows.SID, env []string) (int, error) {
	if len(argv) == 0 || argv[0] == "" {
		return 0, fmt.Errorf("缺少目标命令")
	}
	if sid == nil {
		return 0, fmt.Errorf("缺少 AppContainer SID")
	}
	exePtr, err := windows.UTF16PtrFromString(argv[0])
	if err != nil {
		return 0, err
	}
	commandLine, err := windows.UTF16PtrFromString(windows.ComposeCommandLine(argv))
	if err != nil {
		return 0, err
	}
	var cwdPtr *uint16
	if strings.TrimSpace(cwd) != "" {
		cwdPtr, err = windows.UTF16PtrFromString(cwd)
		if err != nil {
			return 0, err
		}
	}

	caps := make([]windows.SIDAndAttributes, 0, len(capabilities))
	for _, capSID := range capabilities {
		caps = append(caps, windows.SIDAndAttributes{Sid: capSID, Attributes: windows.SE_GROUP_ENABLED})
	}
	securityCaps := windowsSecurityCapabilities{AppContainerSid: sid}
	if len(caps) > 0 {
		securityCaps.Capabilities = &caps[0]
		securityCaps.CapabilityCount = uint32(len(caps))
	}

	attrList, err := windows.NewProcThreadAttributeList(1)
	if err != nil {
		return 0, fmt.Errorf("创建进程属性列表失败：%w", err)
	}
	defer attrList.Delete()
	if err := attrList.Update(procThreadAttributeSecurityCapabilities,
		unsafe.Pointer(&securityCaps), unsafe.Sizeof(securityCaps)); err != nil {
		return 0, fmt.Errorf("设置 SECURITY_CAPABILITIES 失败：%w", err)
	}

	si := windows.StartupInfoEx{
		StartupInfo:             windows.StartupInfo{Cb: uint32(unsafe.Sizeof(windows.StartupInfoEx{}))},
		ProcThreadAttributeList: attrList.List(),
	}
	stdin, stdout, stderr := os.Stdin, os.Stdout, os.Stderr
	if stdin != nil && stdout != nil && stderr != nil {
		for _, f := range []*os.File{stdin, stdout, stderr} {
			_ = windows.SetHandleInformation(windows.Handle(f.Fd()), windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT)
		}
		si.Flags |= windows.STARTF_USESTDHANDLES
		si.StdInput = windows.Handle(stdin.Fd())
		si.StdOutput = windows.Handle(stdout.Fd())
		si.StdErr = windows.Handle(stderr.Fd())
	}

	var envBlock []uint16
	var envPtr *uint16
	if env != nil {
		envBlock, err = windowsUTF16EnvBlock(env)
		if err != nil {
			return 0, err
		}
		envPtr = &envBlock[0]
	}

	pi := new(windows.ProcessInformation)
	flags := uint32(windows.CREATE_UNICODE_ENVIRONMENT | windows.EXTENDED_STARTUPINFO_PRESENT | windows.CREATE_DEFAULT_ERROR_MODE)
	createErr := windows.CreateProcess(exePtr, commandLine, nil, nil, true, flags, envPtr, cwdPtr, &si.StartupInfo, pi)
	runtime.KeepAlive(caps)
	runtime.KeepAlive(&securityCaps)
	runtime.KeepAlive(envBlock)
	if createErr != nil {
		return 0, fmt.Errorf("CreateProcess（AppContainer）失败：%w", createErr)
	}
	defer windows.CloseHandle(pi.Thread)
	defer windows.CloseHandle(pi.Process)
	if _, err := windows.WaitForSingleObject(pi.Process, windows.INFINITE); err != nil {
		return 0, fmt.Errorf("等待 AppContainer 子进程失败：%w", err)
	}
	code := uint32(0)
	if err := windows.GetExitCodeProcess(pi.Process, &code); err != nil {
		return 0, fmt.Errorf("读取 AppContainer 子进程退出码失败：%w", err)
	}
	return int(code), nil
}

// windowsAppContainerReadRoots returns interpreter install directories the
// container must be able to read and execute. System and Program Files roots
// already grant ALL APPLICATION PACKAGES read/execute and stay untouched.
func windowsAppContainerReadRoots(argv []string) []string {
	if len(argv) == 0 {
		return nil
	}
	exe, err := filepath.Abs(argv[0])
	if err != nil {
		return nil
	}
	dir := filepath.Dir(exe)
	lower := strings.ToLower(dir)
	for _, env := range []string{"SystemRoot", "ProgramFiles", "ProgramFiles(x86)", "ProgramW6432"} {
		root := strings.ToLower(strings.TrimSpace(os.Getenv(env)))
		if root != "" && (lower == root || strings.HasPrefix(lower, root+string(filepath.Separator))) {
			return nil
		}
	}
	return []string{dir}
}

// windowsAppContainerUnsupported reports executables that cannot initialize in
// an AppContainer. MSYS/Cygwin needs its runtime layout and a writable /tmp
// inside the user profile and fails like it does under the restricted token.
// Node.js resolves a script path through realpath, which lstats the volume
// root; AppContainers are not granted read attributes on C:\ (only Users has
// that ACE and it is not in the container token), so running node with a script
// path fails with EPERM. Both keep the documented jobobject-only degradation.
func windowsAppContainerUnsupported(path string) bool {
	return strings.EqualFold(filepath.Base(path), "node.exe") || windowsIsMSYSExecutable(path)
}

func windowsAppContainerReason(path string) string {
	if strings.EqualFold(filepath.Base(path), "node.exe") {
		return "Node.js 按脚本路径加载时会 realpath 卷根，AppContainer 无 C:\\ 读取属性权限（EPERM），保持 jobobject-only 降级"
	}
	return "MSYS/Git Bash 二进制无法在 AppContainer 内初始化（缺少用户配置目录访问），保持 jobobject-only 降级"
}
