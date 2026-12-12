package runtime

import (
	"fmt"
	"strings"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/tools"
)

// TakeIdleNotifications drains finished background tasks and due cron prompts
// and returns them as model-facing <background-task-completed> /
// <scheduled-task> blocks. RunTurn consumes this at every turn boundary; a
// surface with an idle loop may call it directly to wake the model.
func (e *Engine) TakeIdleNotifications() string {
	return e.takeIdleNotifications(time.Now())
}

func (e *Engine) takeIdleNotifications(now time.Time) string {
	if e == nil {
		return ""
	}
	var blocks []string
	if block := e.backgroundCompletionBlock(); block != "" {
		blocks = append(blocks, block)
	}
	if block := e.cronDueBlock(now); block != "" {
		blocks = append(blocks, block)
	}
	return strings.Join(blocks, "\n\n")
}

// backgroundCompletionBlock formats every queued task exit since the last drain.
func (e *Engine) backgroundCompletionBlock() string {
	if e == nil || e.Tasks == nil {
		return ""
	}
	finished := e.Tasks.DrainCompletions()
	if len(finished) == 0 {
		return ""
	}
	var sb strings.Builder
	for i, c := range finished {
		if i > 0 {
			sb.WriteString("\n---\n")
		}
		dur := c.FinishedAt.Sub(c.StartedAt)
		if dur < 0 {
			dur = 0
		}
		fmt.Fprintf(&sb, "id: %s\nstatus: %s\nexitCode: %d\nduration: %.1fs\ncommand: %s\nlog: %s\noutput tail:\n%s",
			c.ID, c.Status, c.ExitCode, dur.Seconds(), c.Command, c.LogPath, c.Tail)
	}
	return "<background-task-completed>\n" + sb.String() + "\n</background-task-completed>"
}

// cronDueBlock consumes scheduled prompts whose trigger time has arrived.
func (e *Engine) cronDueBlock(now time.Time) string {
	if e == nil || e.Guard == nil {
		return ""
	}
	mgr := e.Guard.EnsureCron()
	if mgr == nil || mgr.Count() == 0 {
		return ""
	}
	due := mgr.TakeDue(now)
	if len(due) == 0 {
		return ""
	}
	var sb strings.Builder
	for i, t := range due {
		if i > 0 {
			sb.WriteString("\n---\n")
		}
		fmt.Fprintf(&sb, "id: %s\nschedule: %s\nrecurring: %t\nrun: %d\nprompt:\n%s",
			t.ID, t.Schedule, t.Recurring, t.Runs, t.Prompt)
	}
	return "<scheduled-task>\n" + sb.String() + "\n</scheduled-task>\n以上定时任务已到期，请按提示词执行；不再需要的任务用 cron_delete 删除。"
}

// cronTaskCount reports how many scheduled tasks are live (used by status
// surfaces and tests).
func (e *Engine) cronTaskCount() int {
	if e == nil || e.Guard == nil {
		return 0
	}
	mgr := e.Guard.EnsureCron()
	if mgr == nil {
		return 0
	}
	return mgr.Count()
}

// ensureCronManager exposes the scheduler for slash commands and tests.
func (e *Engine) ensureCronManager() *tools.CronManager {
	if e == nil || e.Guard == nil {
		return nil
	}
	return e.Guard.EnsureCron()
}
