package runtime

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
)

// ConfigureLogging redirects default slog output away from stderr so Synth runtime
// diagnostics never corrupt the full-screen TUI or non-interactive CLI stderr.
// When debugLogPath (or FORGE_DEBUG_LOG) is set, debug-level text logs are appended
// to that file; otherwise slog output is discarded.
func ConfigureLogging(debugLogPath string) (cleanup func(), err error) {
	path := strings.TrimSpace(debugLogPath)
	if path == "" {
		path = strings.TrimSpace(os.Getenv("FORGE_DEBUG_LOG"))
	}
	discard := func() {
		slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, &slog.HandlerOptions{
			Level: slog.LevelError + 1,
		})))
	}
	if path == "" {
		discard()
		return func() {}, nil
	}
	if dir := filepath.Dir(path); dir != "" && dir != "." {
		if mkErr := os.MkdirAll(dir, 0o700); mkErr != nil {
			return nil, mkErr
		}
	}
	f, openErr := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if openErr != nil {
		return nil, openErr
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(f, &slog.HandlerOptions{
		Level: slog.LevelDebug,
	})))
	return func() {
		discard()
		_ = f.Close()
	}, nil
}
