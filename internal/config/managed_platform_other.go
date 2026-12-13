//go:build !windows

package config

import (
	"fmt"
	"os"
)

func platformProgramDataDir() (string, error) {
	return "", fmt.Errorf("ProgramData Known Folder 仅适用于 Windows")
}

func platformManagedRootSecure(path string, info os.FileInfo) error {
	if info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("managed policy 目录可被组/其他用户写入：%s（权限 %o）", path, info.Mode().Perm())
	}
	return nil
}

func platformManagedFileSecure(path string, info os.FileInfo) error {
	if info.Mode().Perm()&0o022 != 0 {
		return fmt.Errorf("managed policy 文件可被组/其他用户写入：%s（权限 %o）", path, info.Mode().Perm())
	}
	return nil
}
