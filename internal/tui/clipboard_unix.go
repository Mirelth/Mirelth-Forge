//go:build !windows

package tui

import (
	"context"
	"fmt"
	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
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
	return "", fmt.Errorf("%s", i18n.T("未检测到剪贴板图片（macOS 可装 pngpaste，Linux 可装 wl-paste/xclip）"))
}

// ReadClipboardText returns the clipboard as UTF-8 text using the platform
// clipboard tool, keeping Ctrl+V usable in terminals that do not deliver
// bracketed paste.
func ReadClipboardText() (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	switch runtime.GOOS {
	case "darwin":
		if out, err := exec.CommandContext(ctx, "pbpaste").Output(); err == nil {
			return NormalizePasteText(string(out)), nil
		}
	default:
		if bin, err := exec.LookPath("wl-paste"); err == nil {
			if out, err := exec.CommandContext(ctx, bin, "--no-newline", "--type", "text/plain").Output(); err == nil {
				return NormalizePasteText(string(out)), nil
			}
			if out, err := exec.CommandContext(ctx, bin, "--no-newline").Output(); err == nil {
				return NormalizePasteText(string(out)), nil
			}
		}
		if bin, err := exec.LookPath("xclip"); err == nil {
			if out, err := exec.CommandContext(ctx, bin, "-selection", "clipboard", "-o").Output(); err == nil {
				return NormalizePasteText(string(out)), nil
			}
		}
	}
	return "", fmt.Errorf("%s", i18n.T("未检测到剪贴板文本（macOS 使用 pbpaste，Linux 可装 wl-paste/xclip）"))
}

// WriteClipboardText copies UTF-8 text to the system clipboard using the
// platform clipboard utility (pbcopy / wl-copy / xclip / xsel).
func WriteClipboardText(text string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	switch runtime.GOOS {
	case "darwin":
		cmd := exec.CommandContext(ctx, "pbcopy")
		cmd.Stdin = strings.NewReader(text)
		if err := cmd.Run(); err == nil {
			return nil
		}
	default:
		if bin, err := exec.LookPath("wl-copy"); err == nil {
			cmd := exec.CommandContext(ctx, bin)
			cmd.Stdin = strings.NewReader(text)
			if err := cmd.Run(); err == nil {
				return nil
			}
		}
		if bin, err := exec.LookPath("xclip"); err == nil {
			cmd := exec.CommandContext(ctx, bin, "-selection", "clipboard", "-i")
			cmd.Stdin = strings.NewReader(text)
			if err := cmd.Run(); err == nil {
				return nil
			}
		}
		if bin, err := exec.LookPath("xsel"); err == nil {
			cmd := exec.CommandContext(ctx, bin, "--clipboard", "--input")
			cmd.Stdin = strings.NewReader(text)
			if err := cmd.Run(); err == nil {
				return nil
			}
		}
	}
	return fmt.Errorf("%s", i18n.T("未找到剪贴板写入工具（macOS 使用 pbcopy，Linux 可装 wl-copy/xclip/xsel）"))
}
