package runtime

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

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
		bins := []struct {
			lang string
			bin  string
			hint string
		}{
			{"Go", "gopls", "go install golang.org/x/tools/gopls@latest"},
			{"TS/JS", "typescript-language-server", "npm i -g typescript-language-server typescript"},
			{"Python", "pyright-langserver", "npm i -g pyright"},
			{"Rust", "rust-analyzer", "rustup component add rust-analyzer"},
			{"C/C++", "clangd", "apt/brew install clangd"},
		}
		for _, item := range bins {
			if _, err := exec.LookPath(item.bin); err == nil {
				fmt.Fprintf(&sc.out, "\n  [✓] %s (%s)", item.lang, item.bin)
			} else {
				fmt.Fprintf(&sc.out, "\n  [✗] %s (%s) — %s", item.lang, item.bin, item.hint)
			}
		}
	case "doctor":
		sc.out.WriteString(FormatDoctorReport(sc.ctx, sc.eng.Cfg, sc.eng))
	case "digest":
		handleSlashDigest(sc)
	case "permissions":
		handleSlashPermissions(sc)
	case "distill":
		handleSlashDistill(sc)
	case "gc":
		handleSlashGC(sc)
	default:
		return false, false
	}
	return true, false
}

func handleSlashDigest(sc *slashContext) {
	store := team.NewDigestStore(sc.eng.Cfg.DataDir)
	sub := "list"
	if len(sc.args) > 0 {
		sub = strings.ToLower(strings.TrimSpace(sc.args[0]))
	}
	switch sub {
	case "list":
		entries, err := store.List()
		if err != nil {
			fmt.Fprintf(&sc.out, "digest list 失败：%v", err)
			return
		}
		if len(entries) == 0 {
			sc.out.WriteString(i18n.T("Morning Digest 队列为空。"))
			return
		}
		for i, e := range entries {
			if i > 0 {
				sc.out.WriteByte('\n')
			}
			fmt.Fprintf(&sc.out, "[%s] %s tier=%s worker=%s branch=%s %s", e.Status, e.ID, e.Tier, e.WorkerID, e.Branch, e.Reason)
		}
	case "approve":
		if len(sc.args) < 2 {
			sc.out.WriteString(i18n.T("用法：/digest approve <id>"))
			return
		}
		updated, err := team.ApproveDigestEntry(sc.ctx, store, sc.args[1], team.GateOptions{})
		if err != nil {
			fmt.Fprintf(&sc.out, "digest approve 失败：%v", err)
			return
		}
		fmt.Fprintf(&sc.out, "已批准并合并：%s (status=%s commit=%s)", updated.ID, updated.Status, updated.MergeCommit)
	case "rollback", "reject":
		if len(sc.args) < 2 {
			sc.out.WriteString(i18n.T("用法：/digest rollback <id> [备注]"))
			return
		}
		note := strings.TrimSpace(strings.Join(sc.args[2:], " "))
		updated, err := team.RollbackDigestEntry(sc.ctx, store, sc.args[1], note)
		if err != nil {
			fmt.Fprintf(&sc.out, "digest rollback 失败：%v", err)
			return
		}
		fmt.Fprintf(&sc.out, "已回滚/拒绝：%s (status=%s)", updated.ID, updated.Status)
	default:
		sc.out.WriteString(i18n.T("用法：/digest [list|approve <id>|rollback <id> [备注]]"))
	}
}

func handleSlashPermissions(sc *slashContext) {
	minCount := 3
	for i := 0; i < len(sc.args); i++ {
		if sc.args[i] == "--min-count" && i+1 < len(sc.args) {
			if n, err := strconv.Atoi(sc.args[i+1]); err == nil && n > 0 {
				minCount = n
			}
		} else if strings.HasPrefix(sc.args[i], "--min-count=") {
			if n, err := strconv.Atoi(strings.TrimPrefix(sc.args[i], "--min-count=")); err == nil && n > 0 {
				minCount = n
			}
		}
	}
	auditPath := filepath.Join(sc.eng.Cfg.DataDir, "audit.jsonl")
	sugs, summary, malformed, err := security.SuggestAllowRulesFromFile(auditPath, minCount)
	if err != nil {
		fmt.Fprintf(&sc.out, "读取审计日志失败：%v", err)
		return
	}
	fmt.Fprintf(&sc.out, "审计日志：%d 条记录（损坏 %d 行）", summary.Total, malformed)
	if len(sugs) == 0 {
		sc.out.WriteString("\n" + i18n.T("未发现达到阈值的高频手动放行记录。"))
		return
	}
	sc.out.WriteString("\n候选最小权限 Allow 规则（人工确认后可用 /allow <规则> --save 持久化）：")
	for _, s := range sugs {
		fmt.Fprintf(&sc.out, "\n  allow:%s:%s  (%d 次, %.0f%%)", s.Rule.Tool, s.Rule.Pattern, s.Approvals, s.Share*100)
	}
}

func handleSlashDistill(sc *slashContext) {
	apply := false
	for _, a := range sc.args {
		if a == "--apply" {
			apply = true
		}
	}
	rep, err := DistillFailedTrajectories(sc.ctx, sc.eng.Cfg.DataDir, sc.eng.Cfg.Cwd, DistillGateOptions{DryRun: !apply})
	if err != nil {
		fmt.Fprintf(&sc.out, "distill 失败：%v", err)
		return
	}
	mode := "dry-run"
	if apply {
		mode = "apply"
	}
	fmt.Fprintf(&sc.out, "distill (%s): candidates=%d promoted=%d rejected=%d downweighted=%d",
		mode, len(rep.Candidates), len(rep.Promoted), len(rep.Rejected), len(rep.Downweighted))
}

func handleSlashGC(sc *slashContext) {
	olderThan := 7 * 24 * time.Hour
	for i := 0; i < len(sc.args); i++ {
		raw := ""
		if sc.args[i] == "--older-than" && i+1 < len(sc.args) {
			raw = sc.args[i+1]
		} else if strings.HasPrefix(sc.args[i], "--older-than=") {
			raw = strings.TrimPrefix(sc.args[i], "--older-than=")
		}
		if raw != "" {
			if strings.HasSuffix(raw, "d") {
				if days, err := strconv.Atoi(strings.TrimSuffix(raw, "d")); err == nil && days > 0 {
					olderThan = time.Duration(days) * 24 * time.Hour
				}
			} else if d, err := time.ParseDuration(raw); err == nil && d > 0 {
				olderThan = d
			}
		}
	}
	wt, _ := team.GarbageCollectWorktrees(sc.eng.Cfg.DataDir, olderThan)
	ms, _ := team.NewMissionStore(sc.eng.Cfg.DataDir).GC(olderThan)
	ds, _ := team.NewDAGStore(sc.eng.Cfg.DataDir).GC(olderThan)
	fmt.Fprintf(&sc.out, "gc 完成（olderThan=%s）：清理 worktree %d 个，mission %d 条，DAG %d 条", olderThan, len(wt), len(ms), len(ds))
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
