//go:build windows

package tui

import (
	"fmt"
	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

// PasteClipboardImage reads a PNG image from the Windows clipboard via PowerShell
// System.Windows.Forms.Clipboard (zero CGO) and saves it into <dataDir>/clipboard/.
func PasteClipboardImage(dataDir string) (string, error) {
	if dataDir == "" {
		dataDir = os.TempDir()
	}
	dir := filepath.Join(dataDir, "clipboard")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	dst := filepath.Join(dir, fmt.Sprintf("paste-%d.png", time.Now().UnixMilli()))
	script := fmt.Sprintf(`Add-Type -AssemblyName System.Windows.Forms; Add-Type -AssemblyName System.Drawing; $img = [System.Windows.Forms.Clipboard]::GetImage(); if ($null -eq $img) { exit 2 }; $img.Save('%s', [System.Drawing.Imaging.ImageFormat]::Png)`, dst)
	cmd := exec.Command("powershell", "-NoProfile", "-NonInteractive", "-Sta", "-Command", script)
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf(i18n.T("剪贴板中未检测到图片 (%v: %s)"), err, string(out))
	}
	if info, err := os.Stat(dst); err != nil || info.Size() == 0 {
		return "", fmt.Errorf("%s", i18n.T("剪贴板图片保存失败"))
	}
	return dst, nil
}
