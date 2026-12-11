//go:build !windows

package tui

import (
	"fmt"
	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"
)

// PasteClipboardImage reads an image from macOS/Linux clipboard tools (pngpaste/osascript/wl-paste/xclip).
func PasteClipboardImage(dataDir string) (string, error) {
	if dataDir == "" {
		dataDir = os.TempDir()
	}
	dir := filepath.Join(dataDir, "clipboard")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	dst := filepath.Join(dir, fmt.Sprintf("paste-%d.png", time.Now().UnixMilli()))

	switch runtime.GOOS {
	case "darwin":
		if bin, err := exec.LookPath("pngpaste"); err == nil {
			if exec.Command(bin, dst).Run() == nil {
				return dst, nil
			}
		}
		script := fmt.Sprintf(`set f to open for access POSIX file "%s" with write permission
try
  write (the clipboard as «class PNGf») to f
end try
close access f`, dst)
		if exec.Command("osascript", "-e", script).Run() == nil {
			if info, err := os.Stat(dst); err == nil && info.Size() > 0 {
				return dst, nil
			}
		}
	default:
		if bin, err := exec.LookPath("wl-paste"); err == nil {
			if data, err := exec.Command(bin, "--type", "image/png").Output(); err == nil && len(data) > 0 {
				if os.WriteFile(dst, data, 0o600) == nil {
					return dst, nil
				}
			}
		}
		if bin, err := exec.LookPath("xclip"); err == nil {
			if data, err := exec.Command(bin, "-selection", "clipboard", "-t", "image/png", "-o").Output(); err == nil && len(data) > 0 {
				if os.WriteFile(dst, data, 0o600) == nil {
					return dst, nil
				}
			}
		}
	}
	_ = os.Remove(dst)
	return "", fmt.Errorf(i18n.T("未检测到剪贴板图片（macOS 可装 pngpaste，Linux 可装 wl-paste/xclip）"))
}
