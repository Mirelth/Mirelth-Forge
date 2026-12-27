package runtime

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"

	fctx "github.com/Mirelth/Mirelth-Forge/internal/context"
	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
	"github.com/Mirelth/Mirelth-Forge/internal/lsp"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/team"
)

func slashMiscCommands(sc *slashContext) (bool, bool) {
	switch sc.cmd {
	case "at":
		hits := fctx.Complete(sc.eng.Cfg.Cwd, sc.argStr, 15)
		if len(hits) == 0 {
			sc.out.WriteString(i18n.T("没有匹配文件。"))
		} else {
			for i, h := range hits {
				if i > 0 {
					sc.out.WriteByte('\n')
				}
				sc.out.WriteString("  @" + h)
			}
		}
	case "image":
		if sc.argStr == "" {
			fmt.Fprintf(&sc.out, i18n.T("当前待发送图片：%v"), *sc.pendingImages)
			return true, false
		}
		if _, abs, err := fctx.LoadImagePart(sc.eng.Cfg.Cwd, sc.argStr, true); err != nil {
			fmt.Fprintf(&sc.out, i18n.T("加载图片失败：%v"), err)
		} else {
			*sc.pendingImages = append(*sc.pendingImages, abs)
			fmt.Fprintf(&sc.out, i18n.T("已挂载图片：%s"), abs)
		}
	case "trace":
		if sc.eng.Trace == nil || sc.eng.Trace.Path() == "" {
			sc.out.WriteString(i18n.T("当前未启用 trace 记录。"))
			return true, false
		}
		raw, err := os.ReadFile(sc.eng.Trace.Path())
		if err != nil {
			sc.out.WriteString(i18n.T("暂无 trace 记录（尚未执行对话或工具调用）。"))
			return true, false
		}
		lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
		limit := 20
		if len(sc.args) > 0 {
			if n, err := strconv.Atoi(sc.args[0]); err == nil && n > 0 && n <= 200 {
				limit = n
			}
		}
		start := 0
		if len(lines) > limit {
			start = len(lines) - limit
		}
		fmt.Fprintf(&sc.out, i18n.T("最近 %d 条 trace（%s）："), len(lines)-start, sc.eng.Trace.Path())
		for _, line := range lines[start:] {
			var sp TraceSpan
			if json.Unmarshal([]byte(line), &sp) != nil {
				continue
			}
			if sp.Error != "" {
				sp.Error, _ = security.RedactSecrets(sp.Error)
			}
			attrs := ""
			if len(sp.Attributes) > 0 {
				if rawAttrs, err := json.Marshal(sp.Attributes); err == nil {
					redacted, _ := security.RedactSecrets(string(rawAttrs))
					attrs = " " + redacted
				}
			}
			fmt.Fprintf(&sc.out, "\n  %-5s %-22s %5dms %s%s", sp.Status, sp.Name, sp.DurationMs, sp.Error, attrs)
		}
	case "lsp":
		sc.out.WriteString(i18n.T("支持常驻 LSP 扩展名：") + strings.Join(lsp.SupportedExtensions(), ", "))
	default:
		return false, false
	}
	return true, false
}

// handleColonyRetry implements `/colony retry <成员>`: it resumes a failed or
// timed-out writable subagent in place using the ResumeID checkpoint and
// preserved worktree saved on its MissionRecord.
func handleColonyRetry(sc *slashContext) (bool, bool) {
	member := ""
	if len(sc.args) >= 2 {
		member = strings.TrimSpace(sc.args[1])
	}
	if member == "" {
		sc.out.WriteString(i18n.T("用法：/colony retry <成员名>（可先用 /colony board 查看失败成员）"))
		return true, false
	}
	res, err := sc.eng.TeamCoordinator().RetryWorker(sc.ctx, member)
	if err != nil {
		fmt.Fprintf(&sc.out, i18n.T("续跑失败：%v"), err)
		return true, false
	}
	if res.Err != nil {
		fmt.Fprintf(&sc.out, i18n.T("续跑再次失败：%v"), res.Err)
		if res.ResumeID != "" || res.WorktreePath != "" {
			fmt.Fprintf(&sc.out, "\n[断点: %s · 分支: %s · worktree: %s]", res.ResumeID, res.Branch, res.WorktreePath)
		}
		return true, false
	}
	if out := strings.TrimSpace(res.Output); out != "" {
		sc.out.WriteString(out)
	}
	if len(res.ChangedFiles) > 0 {
		fmt.Fprintf(&sc.out, "\n[改动文件: %s]", strings.Join(res.ChangedFiles, ", "))
	}
	if res.Branch != "" || res.WorktreePath != "" {
		fmt.Fprintf(&sc.out, "\n[分支: %s · worktree: %s]", res.Branch, res.WorktreePath)
	}
	if res.ReviewStatus != "" || res.MergeStatus != "" {
		fmt.Fprintf(&sc.out, "\n[审查: %s · 合并: %s]", res.ReviewStatus, res.MergeStatus)
	}
	if len(res.ChangedFiles) > 0 && res.MergeStatus != team.MissionMerged {
		fmt.Fprintf(&sc.out, "\n可执行 /colony apply %s 将改动经快照保护合回主工作区。", res.Name)
	}
	return true, false
}
