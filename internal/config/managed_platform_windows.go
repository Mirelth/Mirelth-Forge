//go:build windows

package config

import (
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
)

// platformProgramDataDir resolves the machine-wide ProgramData directory
// through the Windows Known Folder API. It never consults the process
// environment, so a caller cannot redirect or hide enterprise policy.
func platformProgramDataDir() (string, error) {
	return windows.KnownFolderPath(windows.FOLDERID_ProgramData, 0)
}

// Trusted policy writers: LocalSystem, Builtin Administrators and the
// TrustedInstaller service SID.
const (
	managedSIDSystem           = "S-1-5-18"
	managedSIDAdministrators   = "S-1-5-32-544"
	managedSIDTrustedInstaller = "S-1-5-80-956008885-3418522649-1831038044-1853292631-2271478464"
)

const managedACLWriteMask = windows.GENERIC_ALL |
	windows.GENERIC_WRITE |
	windows.DELETE |
	windows.WRITE_DAC |
	windows.WRITE_OWNER |
	windows.FILE_WRITE_DATA |
	windows.FILE_APPEND_DATA |
	windows.FILE_WRITE_EA |
	windows.FILE_WRITE_ATTRIBUTES

func trustedManagedPrincipal(sid string) bool {
	switch sid {
	case managedSIDSystem, managedSIDAdministrators, managedSIDTrustedInstaller:
		return true
	}
	return false
}

func trustedManagedWriter(sid, owner string) bool {
	if trustedManagedPrincipal(sid) {
		return true
	}
	// CREATOR OWNER / CREATOR GROUP / OWNER RIGHTS resolve to the object
	// owner, so they inherit the owner's trust.
	switch sid {
	case "S-1-3-0", "S-1-3-1", "S-1-3-4":
		return trustedManagedPrincipal(owner)
	}
	return false
}

func platformManagedRootSecure(path string, _ os.FileInfo) error {
	return checkManagedWriteACL(path)
}

func platformManagedFileSecure(path string, _ os.FileInfo) error {
	return checkManagedWriteACL(path)
}

// checkManagedWriteACL fails closed unless every allow ACE that grants a write
// right belongs to SYSTEM, Administrators or TrustedInstaller. Query errors,
// a NULL DACL, malformed ACEs and unknown ACE types are all rejected.
func checkManagedWriteACL(path string) error {
	sd, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("无法读取 managed policy ACL（fail-closed）：%s：%w", path, err)
	}
	if sd == nil {
		return fmt.Errorf("managed policy 路径没有安全描述符（fail-closed）：%s", path)
	}
	owner := ""
	if ownerSID, _, oerr := sd.Owner(); oerr != nil {
		return fmt.Errorf("无法读取 managed policy owner（fail-closed）：%s：%w", path, oerr)
	} else if ownerSID == nil {
		return fmt.Errorf("managed policy 路径缺少 owner（fail-closed）：%s", path)
	} else {
		owner = ownerSID.String()
	}
	// The owner has implicit READ_CONTROL and WRITE_DAC regardless of the
	// DACL, so an untrusted owner can always re-open a hardened policy path.
	if !trustedManagedPrincipal(owner) {
		return fmt.Errorf("managed policy 路径 owner 不是 SYSTEM/Administrators/TrustedInstaller：%s（SID %s）", path, owner)
	}
	dacl, _, err := sd.DACL()
	if err != nil {
		return fmt.Errorf("无法读取 managed policy DACL（fail-closed）：%s：%w", path, err)
	}
	if dacl == nil {
		return fmt.Errorf("managed policy 路径使用 NULL DACL（任何用户可写，fail-closed）：%s", path)
	}
	if dacl.AceCount == 0 {
		return nil
	}

	base := unsafe.Pointer(dacl)
	offset := unsafe.Sizeof(*dacl)
	for i := uint16(0); i < dacl.AceCount; i++ {
		hdr := (*windows.ACE_HEADER)(unsafe.Add(base, offset))
		if hdr.AceSize < uint16(unsafe.Sizeof(windows.ACE_HEADER{})) {
			return fmt.Errorf("managed policy ACL 含损坏的 ACE（fail-closed）：%s", path)
		}
		switch hdr.AceType {
		case windows.ACCESS_DENIED_ACE_TYPE:
			// Deny entries only make the path stricter.
		case windows.ACCESS_ALLOWED_ACE_TYPE:
			ace := (*windows.ACCESS_ALLOWED_ACE)(unsafe.Pointer(hdr))
			if ace.Mask&managedACLWriteMask != 0 {
				sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
				if !sid.IsValid() {
					return fmt.Errorf("managed policy ACL 含无效 SID（fail-closed）：%s", path)
				}
				who := sid.String()
				if !trustedManagedWriter(who, owner) {
					return fmt.Errorf("managed policy 路径可被非 SYSTEM/Administrators 写入：%s（SID %s）", path, who)
				}
			}
		default:
			return fmt.Errorf("managed policy ACL 含不支持的 ACE 类型 %d（fail-closed）：%s", hdr.AceType, path)
		}
		offset += uintptr(hdr.AceSize)
	}
	return nil
}
