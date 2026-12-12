package runtime

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	goruntime "runtime"
	"strings"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
	"github.com/Mirelth/Mirelth-Forge/internal/textutil"
)

// RunQuickShell executes a local `!cmd` directly in eng.Cfg.Cwd and injects its
// output into the active session tree + Synth memory so the model sees it on the next turn.
func RunQuickShell(ctx context.Context, eng *Engine, command string) string {
	command = strings.TrimSpace(command)
	if command == "" {
		return ""
	}
	runCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	var c *exec.Cmd
	if goruntime.GOOS == "windows" {
		c = exec.CommandContext(runCtx, "cmd.exe", "/d", "/v:off", "/c", command)
	} else {
		c = exec.CommandContext(runCtx, "/bin/sh", "-c", command)
	}
	c.Dir = eng.Cfg.Cwd
	var buf bytes.Buffer
	c.Stdout = &buf
	c.Stderr = &buf
	err := c.Run()
	exitCode := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			exitCode = ee.ExitCode()
		} else {
			exitCode = -1
		}
	}
	body := strings.TrimSpace(buf.String())
	if body == "" {
		body = i18n.T("(无输出)")
	}
	if trunc, ok := textutil.TruncateBytes(body, 8000); ok {
		body = trunc + i18n.T("\n…(输出已截断)")
	}
	note := fmt.Sprintf("$ %s  [exit %d]\n%s", command, exitCode, body)
	if eng.Tree != nil {
		eng.Tree.Append("user", "<local-shell-output>\n"+note+"\n</local-shell-output>", "", 0)
		_ = eng.SyncMemoryFromTree(ctx)
		_ = eng.Tree.Save(eng.Cfg.DataDir)
	}
	return note
}

// ExecuteSlash executes a slash command against eng and returns printable output
// along with whether the session should exit. Shared by both the full-screen TUI
// and the plain-line fallback REPL.
func ExecuteSlash(ctx context.Context, eng *Engine, raw string, pendingImages *[]string) (string, bool) {
	fields := strings.Fields(strings.TrimPrefix(strings.TrimSpace(raw), "/"))
	if len(fields) == 0 {
		return "", false
	}
	sc := &slashContext{
		ctx:           ctx,
		eng:           eng,
		cmd:           strings.ToLower(fields[0]),
		args:          fields[1:],
		pendingImages: pendingImages,
	}
	sc.argStr = strings.TrimSpace(strings.Join(sc.args, " "))

	switch sc.cmd {
	case "quit", "exit", "q":
		_ = eng.Tree.Save(eng.Cfg.DataDir)
		return "", true
	case "help", "?":
		sc.out.WriteString(i18n.Block(InteractiveHelp))
		return sc.out.String(), false
	}

	for _, handle := range []slashHandler{
		slashSessionCommands,
		slashMemoryCommands,
		slashSecurityCommands,
		slashConfigCommands,
		slashMiscCommands,
	} {
		if handled, quit := handle(sc); handled {
			return sc.out.String(), quit
		}
	}
	return slashUnknown(sc)
}
