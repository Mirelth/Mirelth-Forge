//go:build windows

package security

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

var procCreateRestrictedToken = windows.NewLazySystemDLL("advapi32.dll").NewProc("CreateRestrictedToken")

const (
	// CreateRestrictedToken flags: drop every privilege and check write access
	// against the restricting SID list.
	writeRestrictedTokenFlag = 0x8
	disableMaxPrivilegeFlag  = 0x1

	// everyoneSID is required for the child to start at all: with
	// WRITE_RESTRICTED the image/DLL access checks also run against the
	// restricting SIDs, and dropping Everyone makes the child fail with
	// 0xC0000142 (DLL initialization failed) before it can run. The consequence
	// is documented in the plan note: an Everyone-writable directory is also
	// writable inside the sandbox.
	everyoneSID = "S-1-1-0"
)

// DetectLandlockABI returns 0 on Windows.
func DetectLandlockABI() int { return 0 }

func landlockABI() int { return 0 }

// windowsCurrentUserSID returns the SID of the user running forge.
func windowsCurrentUserSID() (*windows.SID, error) {
	var token windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_QUERY, &token); err != nil {
		return nil, fmt.Errorf("打开当前进程令牌失败：%w", err)
	}
	defer token.Close()
	user, err := token.GetTokenUser()
	if err != nil {
		return nil, err
	}
	if user.User.Sid == nil {
		return nil, fmt.Errorf("当前进程令牌缺少用户 SID")
	}
	return user.User.Sid.Copy()
}

// windowsSandboxSID derives a stable per-user capability SID. The writable
// roots are granted to this SID; only the restricted token carries it.
func windowsSandboxSID() (*windows.SID, error) {
	userSID, err := windowsCurrentUserSID()
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256([]byte("Mirelth.Forge.Sandbox|" + userSID.String()))
	values := make([]uint32, 4)
	for i := range values {
		values[i] = binary.BigEndian.Uint32(sum[i*4 : i*4+4])
	}
	return windows.StringToSid(fmt.Sprintf("S-1-5-21-%d-%d-%d-%d", values[0], values[1], values[2], values[3]))
}

// windowsSandboxToken builds the write-restricted token used for sandboxed
// native commands: reads and traversal keep working through Everyone, while
// writes must be allowed by the sandbox SID.
func windowsSandboxToken() (windows.Token, error) {
	sid, err := windowsSandboxSID()
	if err != nil {
		return 0, err
	}
	everyone, err := windows.StringToSid(everyoneSID)
	if err != nil {
		return 0, err
	}
	var current windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_DUPLICATE|windows.TOKEN_QUERY|windows.TOKEN_ASSIGN_PRIMARY, &current); err != nil {
		return 0, fmt.Errorf("打开当前进程令牌失败：%w", err)
	}
	defer current.Close()
	restrict := []windows.SIDAndAttributes{{Sid: sid}, {Sid: everyone}}
	var out windows.Handle
	ok, _, callErr := procCreateRestrictedToken.Call(
		uintptr(current),
		uintptr(writeRestrictedTokenFlag|disableMaxPrivilegeFlag),
		0, 0, 0, 0,
		uintptr(len(restrict)),
		uintptr(unsafe.Pointer(&restrict[0])),
		uintptr(unsafe.Pointer(&out)),
	)
	if ok == 0 {
		return 0, fmt.Errorf("CreateRestrictedToken 失败：%v", callErr)
	}
	return windows.Token(out), nil
}

func windowsSandboxAvailable() bool {
	if _, err := os.Executable(); err != nil {
		return false
	}
	token, err := windowsSandboxToken()
	if err != nil {
		return false
	}
	token.Close()
	return true
}

func decodeDACL(sd *windows.SECURITY_DESCRIPTOR) string {
	if sd == nil {
		return ""
	}
	return sd.String()
}

// windowsEnsureWriteACL grants the sandbox SID (write check) and the current
// user (normal check on OWNER RIGHTS-only directories such as Python's
// tempfile output) on path. Grants are idempotent and never rolled back: a
// restore would race with concurrently running sandboxed commands and revoke
// their access. The ACE stays behind, but it only grants the private capability
// SID (plus the user's own SID) on the sandboxed roots.
func windowsEnsureWriteACL(path string, sid *windows.SID) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s 不是目录", path)
	}
	userSID, err := windowsCurrentUserSID()
	if err != nil {
		return err
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil || sd == nil {
		return fmt.Errorf("读取 DACL 失败：%w", err)
	}
	sddl := decodeDACL(sd)
	if strings.Contains(sddl, sid.String()) && strings.Contains(sddl, userSID.String()) {
		return nil
	}
	existing, _, err := sd.DACL()
	if err != nil {
		return err
	}
	rights := windows.ACCESS_MASK(windows.GENERIC_READ | windows.GENERIC_WRITE | windows.GENERIC_EXECUTE | windows.DELETE)
	trustee := func(s *windows.SID) windows.TRUSTEE {
		return windows.TRUSTEE{
			TrusteeForm:  windows.TRUSTEE_IS_SID,
			TrusteeType:  windows.TRUSTEE_IS_UNKNOWN,
			TrusteeValue: windows.TrusteeValueFromSID(s),
		}
	}
	entries := []windows.EXPLICIT_ACCESS{
		{
			AccessPermissions: rights,
			AccessMode:        windows.GRANT_ACCESS,
			Inheritance:       windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT,
			Trustee:           trustee(sid),
		},
		{
			AccessPermissions: rights,
			AccessMode:        windows.GRANT_ACCESS,
			Inheritance:       windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT,
			Trustee:           trustee(userSID),
		},
	}
	merged, err := windows.ACLFromEntries(entries, existing)
	if err != nil {
		return fmt.Errorf("构造 ACL 失败：%w", err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, merged, nil); err != nil {
		return fmt.Errorf("写入 DACL 失败：%w", err)
	}
	return nil
}

// windowsCanEditDACL reports whether the current user can grant the sandbox SID
// on path. It does not change anything.
func windowsCanEditDACL(path string) error {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(name,
		windows.READ_CONTROL|windows.WRITE_DAC,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return err
	}
	return windows.CloseHandle(h)
}

// windowsSandboxEnv builds the child environment: per-drive current-directory
// variables inherited from the parent are dropped (they can point at
// directories the sandbox cannot traverse and break relative path resolution),
// and TMP/TEMP/TMPDIR are redirected to the per-command private temp dir.
func windowsSandboxEnv(tmpDir string) []string {
	var env []string
	for _, kv := range os.Environ() {
		if kv == "" || kv[0] == '=' {
			continue
		}
		key, _, _ := strings.Cut(kv, "=")
		switch strings.ToUpper(key) {
		case "TMP", "TEMP", "TMPDIR":
			continue
		}
		env = append(env, kv)
	}
	return append(env, "TMP="+tmpDir, "TEMP="+tmpDir, "TMPDIR="+tmpDir)
}

// windowsIsMSYSExecutable reports whether path is an MSYS2 / Git for Windows
// binary. Those binaries fail under the restricted token with 0xC0000142 (DLL
// initialization), so they must never be wrapped.
func windowsIsMSYSExecutable(path string) bool {
	base := strings.ToLower(filepath.Base(path))
	switch base {
	case "bash.exe", "sh.exe", "dash.exe", "git.exe", "git-bash.exe", "mintty.exe":
		return true
	}
	p := strings.ToLower(filepath.ToSlash(path))
	return strings.Contains(p, "/git/bin/") ||
		strings.Contains(p, "/git/usr/") ||
		strings.Contains(p, "/git/mingw")
}

// windowsNativeArgv decodes the POSIX-quoted command line run_code produces
// into a direct argv, but only when the first element is an absolute existing
// executable that can survive the restricted token. MSYS/Git Bash binaries are
// rejected here so callers degrade to jobobject-only instead of crashing.
func windowsNativeArgv(command string) ([]string, bool) {
	argv, ok := ParsePosixSingleQuotedArgv(command)
	if !ok || len(argv) == 0 || !filepath.IsAbs(argv[0]) {
		return nil, false
	}
	if windowsIsMSYSExecutable(argv[0]) {
		return nil, false
	}
	info, err := os.Stat(argv[0])
	if err != nil || info.IsDir() {
		return nil, false
	}
	return argv, true
}

func windowsMSYSDegradePlan() SandboxPlan {
	return SandboxPlan{
		Kind: SandboxJobObject,
		Note: "MSYS/Git Bash 二进制在 Windows 写入受限令牌下无法启动（0xC0000142），已降级为仅进程树清理，无文件系统与网络隔离；run_code 仍要求人工审批",
	}
}

// detectSandboxKind reports the level used by shell commands. The Windows
// write-restricted token breaks Git Bash/MSYS binaries (0xC0000142) and the
// default shell is Git Bash, so shell commands honestly degrade to
// jobobject-only; only native direct-argv execution (run_code) uses the token.
func detectSandboxKind() SandboxKind { return SandboxJobObject }

func planDetectedSandbox(command string, opts SandboxOptions) SandboxPlan {
	if argv, ok := ParsePosixSingleQuotedArgv(command); ok && len(argv) > 0 && windowsIsMSYSExecutable(argv[0]) {
		return windowsMSYSDegradePlan()
	}
	if argv, ok := windowsNativeArgv(command); ok {
		return planRestrictedTokenSandboxArgv(argv, opts)
	}
	if windowsSandboxAvailable() {
		return SandboxPlan{
			Kind: SandboxJobObject,
			Note: "Windows shell：无文件系统与网络隔离，仅进程树清理（受限令牌会打崩 Git Bash/MSYS，故不用于 shell）；native 直执行（run_code）仍有写入隔离",
		}
	}
	return planSandboxForKind(SandboxJobObject, command, opts)
}

func planLandlockSandbox(string, SandboxOptions) SandboxPlan {
	return SandboxPlan{
		Kind: SandboxLandlock,
		Note: "Linux Landlock 仅在 Linux 上可用：当前平台无文件系统与网络隔离，仅剥离敏感环境变量，命令以当前用户权限执行",
	}
}

func windowsTokenPlanNote() string {
	return "Windows 写入隔离：写入受限令牌 + 能力 SID ACL（可写=工作目录+ExtraWritable+每次调用的私有临时目录；Everyone 可写目录仍可写，其余位置写入=拒绝）；网络与敏感目录读未隔离，依赖完整隔离的调用方（run_code）仍需人工批准"
}

func degradeWindowsPlan(reason string) SandboxPlan {
	return SandboxPlan{
		Kind: SandboxJobObject,
		Note: "Windows 写入受限令牌不可用（" + reason + "）：降级为仅进程树清理，无文件系统与网络隔离，仅剥离敏感环境变量，命令以当前用户权限执行",
	}
}

func planRestrictedTokenSandbox(command string, opts SandboxOptions) SandboxPlan {
	if argv, ok := ParsePosixSingleQuotedArgv(command); ok && len(argv) > 0 && windowsIsMSYSExecutable(argv[0]) {
		return windowsMSYSDegradePlan()
	}
	argv, ok := windowsNativeArgv(command)
	if !ok {
		return SandboxPlan{
			Kind: SandboxJobObject,
			Note: "Windows 写入隔离只适用于 native 直接执行的 argv；shell 命令已降级为仅进程树清理，无文件系统与网络隔离",
		}
	}
	return planRestrictedTokenSandboxArgv(argv, opts)
}

func planRestrictedTokenSandboxArgv(argv []string, opts SandboxOptions) SandboxPlan {
	if !windowsSandboxAvailable() {
		return degradeWindowsPlan("CreateRestrictedToken 失败或无法定位 forge 可执行文件")
	}
	writable := sandboxWritablePaths(opts, true, false)
	if len(writable) == 0 {
		return degradeWindowsPlan("没有可写目录")
	}
	for _, path := range writable {
		if err := windowsCanEditDACL(path); err != nil {
			return degradeWindowsPlan(fmt.Sprintf("无法授予 %s 写入 ACL：%v", path, err))
		}
	}
	spec := sandboxExecSpec{
		Kind:     string(SandboxRestrictedToken),
		Argv:     argv,
		Writable: writable,
	}
	plan, err := sandboxWrapperPlan(SandboxRestrictedToken, spec, windowsTokenPlanNote())
	if err != nil {
		return degradeWindowsPlan(err.Error())
	}
	// The restricted token leaves network access untouched.
	plan.Network = true
	return plan
}

// applySandboxAndExec runs inside the re-exec'd wrapper: it creates the
// write-restricted token, grants the sandbox SID on the writable roots plus a
// private temp dir, runs the target with that token and propagates its exit
// code. Any setup failure aborts before the command starts.
func applySandboxAndExec(spec *sandboxExecSpec) error {
	if spec.Kind != string(SandboxRestrictedToken) {
		return fmt.Errorf("当前平台不支持沙箱类型 %q", spec.Kind)
	}
	sid, err := windowsSandboxSID()
	if err != nil {
		return err
	}
	token, err := windowsSandboxToken()
	if err != nil {
		return err
	}
	defer token.Close()

	tmpDir, err := os.MkdirTemp("", "forge-sbx-*")
	if err != nil {
		return fmt.Errorf("创建沙箱临时目录失败：%w", err)
	}
	paths := append(append([]string{}, spec.Writable...), tmpDir)
	for _, path := range paths {
		if err := windowsEnsureWriteACL(path, sid); err != nil {
			os.RemoveAll(tmpDir)
			return fmt.Errorf("无法授予写入 ACL %s：%w", path, err)
		}
	}

	code, runErr := runSandboxedChild(spec.Argv, tmpDir, token)
	os.RemoveAll(tmpDir)
	if runErr != nil {
		return runErr
	}
	os.Exit(code)
	return nil
}

func runSandboxedChild(argv []string, tmpDir string, token windows.Token) (int, error) {
	if len(argv) == 0 || argv[0] == "" {
		return 0, fmt.Errorf("缺少目标命令")
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.Env = windowsSandboxEnv(tmpDir)
	if wd, wdErr := os.Getwd(); wdErr == nil {
		cmd.Dir = wd
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Token: syscall.Token(token)}
	err := cmd.Run()
	if ee, ok := err.(*exec.ExitError); ok {
		return ee.ExitCode(), nil
	}
	if err != nil {
		return 0, err
	}
	return 0, nil
}
