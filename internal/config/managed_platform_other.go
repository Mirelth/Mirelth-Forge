//go:build !windows

package config

import (
	"fmt"
	"os"
	"syscall"
)

func platformProgramDataDir() (string, error) {
	return "", fmt.Errorf("ProgramData Known Folder 仅适用于 Windows")
}

func checkPOSIXManagedOwnerAndPerm(path string, info os.FileInfo) error {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("无法读取 managed policy 属主信息（fail-closed）：%s", path)
	}
	if stat.Uid != 0 {
		return fmt.Errorf("managed policy 路径必须归属 root（uid=0）：%s（实际 uid=%d）", path, stat.Uid)
	}
	if info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("managed policy 路径可被组/其他用户写入：%s（权限 %o）", path, info.Mode().Perm())
	}
	return nil
}

func platformManagedRootSecure(path string, info os.FileInfo) error {
	return checkPOSIXManagedOwnerAndPerm(path, info)
}

func platformManagedFileSecure(path string, info os.FileInfo) error {
	return checkPOSIXManagedOwnerAndPerm(path, info)
}
