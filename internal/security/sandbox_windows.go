//go:build windows

package security

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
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

	// everyoneSID grants read access to almost everything, which keeps system
	// binaries and interpreters loadable; writes are only granted through the
	// per-user sandbox SID.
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

// windowsSandboxSID derives a stable per-user capability SID. A
// write-restricted token checks writes against this SID only, so granting it on
// cwd/temp is what makes those directories writable. It is a plain S-1-5-21 SID:
// CreateRestrictedToken rejects AppContainer (S-1-15-2) SIDs as restricting SIDs.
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

// windowsSandboxToken builds the write-restricted token used for every sandboxed
// child: normal reads keep working through Everyone, while any write must be
// allowed by the sandbox SID.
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

// windowsACLBackup keeps the original DACL so it can be restored once the child
// exits. Grants are transient: the sandbox SID never stays on the user's paths.
type windowsACLBackup struct {
	path string
	sd   *windows.SECURITY_DESCRIPTOR
}

// windowsGrantWriteACL grants write access to the sandbox SID (needed for the
// restricted-token write check) and to the current user (needed for the normal
// access check on directories whose DACL only carries OWNER RIGHTS, as created
// by Python's tempfile/mkdtemp). Both ACEs are removed again by restore.
func windowsGrantWriteACL(path string, sid *windows.SID) (*windowsACLBackup, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s 不是目录", path)
	}
	userSID, err := windowsCurrentUserSID()
	if err != nil {
		return nil, err
	}
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil || sd == nil {
		return nil, fmt.Errorf("读取 DACL 失败：%w", err)
	}
	existing, _, err := sd.DACL()
	if err != nil {
		return nil, err
	}
	rights := windows.ACCESS_MASK(windows.GENERIC_READ | windows.GENERIC_WRITE | windows.GENERIC_EXECUTE | windows.DELETE)
	entries := []windows.EXPLICIT_ACCESS{
		{
			AccessPermissions: rights,
			AccessMode:        windows.GRANT_ACCESS,
			Inheritance:       windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT,
			Trustee: windows.TRUSTEE{
				TrusteeForm:  windows.TRUSTEE_IS_SID,
				TrusteeType:  windows.TRUSTEE_IS_UNKNOWN,
				TrusteeValue: windows.TrusteeValueFromSID(sid),
			},
		},
		{
			AccessPermissions: rights,
			AccessMode:        windows.GRANT_ACCESS,
			Inheritance:       windows.SUB_CONTAINERS_AND_OBJECTS_INHERIT,
			Trustee: windows.TRUSTEE{
				TrusteeForm:  windows.TRUSTEE_IS_SID,
				TrusteeType:  windows.TRUSTEE_IS_UNKNOWN,
				TrusteeValue: windows.TrusteeValueFromSID(userSID),
			},
		},
	}
	merged, err := windows.ACLFromEntries(entries, existing)
	if err != nil {
		return nil, fmt.Errorf("构造 ACL 失败：%w", err)
	}
	if err := windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, merged, nil); err != nil {
		return nil, fmt.Errorf("写入 DACL 失败：%w", err)
	}
	return &windowsACLBackup{path: path, sd: sd}, nil
}

func (b *windowsACLBackup) restore() {
	if b == nil || b.sd == nil {
		return
	}
	if dacl, _, err := b.sd.DACL(); err == nil {
		_ = windows.SetNamedSecurityInfo(b.path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
	}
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

func detectSandboxKind() SandboxKind {
	if _, err := os.Executable(); err != nil {
		return SandboxJobObject
	}
	token, err := windowsSandboxToken()
	if err != nil {
		return SandboxJobObject
	}
	token.Close()
	return SandboxRestrictedToken
}

func planLandlockSandbox(string, SandboxOptions) SandboxPlan {
	return SandboxPlan{
		Kind: SandboxLandlock,
		Note: "Linux Landlock 仅在 Linux 上可用：当前平台无文件系统与网络隔离，仅剥离敏感环境变量，命令以当前用户权限执行",
	}
}

func windowsTokenPlanNote() string {
	return "Windows 写入隔离：写入受限令牌 + 能力 SID ACL（可写=工作目录+临时目录+ExtraWritable，写入其他位置=拒绝）；网络与敏感目录读未隔离，依赖完整隔离的调用方（run_code）仍需人工批准"
}

func planRestrictedTokenSandbox(command string, opts SandboxOptions) SandboxPlan {
	degrade := func(reason string) SandboxPlan {
		return SandboxPlan{
			Kind: SandboxJobObject,
			Note: "Windows 写入受限令牌不可用（" + reason + "）：降级为仅进程树清理，无文件系统与网络隔离，仅剥离敏感环境变量，命令以当前用户权限执行",
		}
	}
	if _, err := os.Executable(); err != nil {
		return degrade("无法定位 forge 可执行文件")
	}
	token, err := windowsSandboxToken()
	if err != nil {
		return degrade(err.Error())
	}
	token.Close()
	writable := sandboxWritablePaths(opts, true)
	if len(writable) == 0 {
		return degrade("没有可写目录")
	}
	for _, path := range writable {
		if err := windowsCanEditDACL(path); err != nil {
			return degrade(fmt.Sprintf("无法授予 %s 写入 ACL：%v", path, err))
		}
	}
	spec := sandboxExecSpec{
		Kind:     string(SandboxRestrictedToken),
		Argv:     windowsTargetArgv(command),
		Writable: writable,
	}
	plan, err := sandboxWrapperPlan(SandboxRestrictedToken, spec, windowsTokenPlanNote())
	if err != nil {
		return degrade(err.Error())
	}
	// The restricted token leaves network access untouched.
	plan.Network = true
	return plan
}

// applySandboxAndExec runs inside the re-exec'd wrapper: it creates the
// write-restricted token, grants the sandbox SID on the writable roots, runs the
// target with that token and propagates its exit code. Any setup failure aborts
// before the command starts.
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

	var backups []*windowsACLBackup
	restore := func() {
		for _, b := range backups {
			b.restore()
		}
	}
	for _, path := range spec.Writable {
		backup, err := windowsGrantWriteACL(path, sid)
		if err != nil {
			restore()
			return fmt.Errorf("无法授予写入 ACL %s：%w", path, err)
		}
		backups = append(backups, backup)
	}

	argv := spec.Argv
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.Env = os.Environ()
	if wd, wdErr := os.Getwd(); wdErr == nil {
		cmd.Dir = wd
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Token: syscall.Token(token)}
	runErr := cmd.Run()
	restore()
	if ee, ok := runErr.(*exec.ExitError); ok {
		os.Exit(ee.ExitCode())
	}
	if runErr != nil {
		return runErr
	}
	os.Exit(0)
	return nil
}
