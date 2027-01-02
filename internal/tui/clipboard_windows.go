//go:build windows

package tui

import (
	"context"
	"fmt"
	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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
	quotedDst := strings.ReplaceAll(dst, "'", "''")
	script := fmt.Sprintf(`Add-Type -AssemblyName System.Windows.Forms; Add-Type -AssemblyName System.Drawing; $img = [System.Windows.Forms.Clipboard]::GetImage(); if ($null -eq $img) { exit 2 }; $img.Save('%s', [System.Drawing.Imaging.ImageFormat]::Png)`, quotedDst)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "powershell", "-NoProfile", "-NonInteractive", "-Sta", "-Command", script)
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf(i18n.T("剪贴板中未检测到图片 (%v: %s)"), err, string(out))
	}
	if info, err := os.Stat(dst); err != nil || info.Size() == 0 {
		return "", fmt.Errorf("%s", i18n.T("剪贴板图片保存失败"))
	}
	return dst, nil
}

// ReadClipboardText returns the clipboard as UTF-8 text via PowerShell
// Get-Clipboard, keeping Ctrl+V usable on Windows consoles that do not deliver
// bracketed paste. Output encoding is forced to UTF-8 so CJK text survives.
func ReadClipboardText() (string, error) {
	script := `[Console]::OutputEncoding=[System.Text.Encoding]::UTF8; Get-Clipboard -Raw`
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "powershell", "-NoProfile", "-NonInteractive", "-Sta", "-Command", script).Output()
	if err != nil {
		return "", err
	}
	return NormalizePasteText(string(out)), nil
}

// WriteClipboardText copies UTF-8 text to the Windows clipboard via PowerShell
// Set-Clipboard (zero CGO). Input encoding is forced to UTF-8 so CJK survives.
func WriteClipboardText(text string) error {
	script := `[Console]::InputEncoding=[System.Text.Encoding]::UTF8; Set-Clipboard -Value ([Console]::In.ReadToEnd())`
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "powershell", "-NoProfile", "-NonInteractive", "-Sta", "-Command", script)
	cmd.Stdin = strings.NewReader(text)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf(i18n.T("写入剪贴板失败：%v: %s"), err, strings.TrimSpace(string(out)))
	}
	return nil
}
