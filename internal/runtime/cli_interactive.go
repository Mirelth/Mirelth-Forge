package runtime

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	goruntime "runtime"
	"strings"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
	"github.com/Mirelth/Mirelth-Forge/internal/textutil"
)

// idleTurnLimit bounds automatic notification-driven turns at one CLI prompt
// boundary so the user always gets their prompt back.
const idleTurnLimit = 3

// InteractiveStdin reports whether the CLI is attached to a terminal. Piped and
// one-shot runs must not auto-start turns; their notifications stay queued for
// the next turn, which drains them through RunTurn.
func InteractiveStdin() bool {
	fi, err := os.Stdin.Stat()
	if err != nil {
		return false
	}
	return fi.Mode()&os.ModeCharDevice != 0
}

// CanRunIdleTurn reports whether the plain-line CLI may auto-start a turn at a
// prompt boundary. The caller already knows stdin is a terminal; this checks the
// previous turn result, image attachments waiting for the next user message, and
// Plan mode. Plan mode never starts idle turns because a consumed one-shot cron
// task could not act — its notification stays queued for a later Build turn.
func CanRunIdleTurn(eng *Engine, lastTurnOK bool, pendingImages int) bool {
	if eng == nil || !lastTurnOK || pendingImages > 0 {
		return false
	}
	return eng.Cfg.Mode != config.ModePlan
}

// FormatIdleNotifications renders a notification block for plain CLI output:
// the source header stays visible while the internal tags are stripped.
func FormatIdleNotifications(block string) string {
	block = strings.TrimSpace(block)
	if block == "" {
		return ""
	}
	body := strings.NewReplacer(
		"<background-task-completed>", "",
		"</background-task-completed>", "",
		"<scheduled-task>", "",
		"</scheduled-task>", "",
	).Replace(block)
	body = strings.TrimSpace(body)
	if trunc, ok := textutil.TruncateBytes(body, 4000); ok {
		body = trunc + i18n.T("\n…(通知已截断)")
	}
	return i18n.T("⏰ 空闲唤醒：检测到后台任务完成 / 定时任务到期，已自动发起回合。") + "\n" + body
}

// RunIdleTurns drains pending idle notifications (finished background tasks and
// due cron prompts) at a prompt boundary and starts at most idleTurnLimit turns.
// runTurn reports whether the turn completed; a failed or canceled turn stops
// the loop so the remaining notifications wait for the next boundary.
func RunIdleTurns(eng *Engine, runTurn func(string) bool, report func(string)) int {
	return runIdleTurnsAt(time.Now(), eng, runTurn, report)
}

// runIdleTurnsAt is the testable form of RunIdleTurns: notifications are
// evaluated at the supplied instant instead of time.Now.
func runIdleTurnsAt(now time.Time, eng *Engine, runTurn func(string) bool, report func(string)) int {
	if eng == nil || runTurn == nil {
		return 0
	}
	started := 0
	for started < idleTurnLimit {
		block := eng.takeIdleNotifications(now)
		if strings.TrimSpace(block) == "" {
			break
		}
		if report != nil {
			report(FormatIdleNotifications(block))
		}
		if !runTurn(block) {
			break
		}
		started++
	}
	return started
}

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
