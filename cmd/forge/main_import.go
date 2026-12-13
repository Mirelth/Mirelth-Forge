package main

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/session"
)

// runImportSessions implements `forge import-sessions`, scanning Claude Code and
// Codex transcript directories and importing matching sessions into Forge.
func runImportSessions(args []string, dataDir string, opts cliOptions) int {
	if len(args) > 0 {
		switch strings.ToLower(strings.TrimSpace(args[0])) {
		case "-h", "--help", "help":
			fmt.Println(importSessionsUsage)
			return 0
		default:
			fmt.Fprintf(os.Stderr, "未知参数：%s\n%s\n", args[0], importSessionsUsage)
			return 1
		}
	}

	since, err := parseSince(opts.importSince)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}

	sources, err := importSources(opts.importSource)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}

	cwd := opts.ov.Cwd
	if cwd == "" {
		cwd, _ = os.Getwd()
	}

	reports := make([]session.ImportReport, 0, len(sources))
	totalImported, totalMessages := 0, 0
	for _, src := range sources {
		report, err := session.ImportSessions(session.ImportOptions{
			Source:  src,
			Roots:   opts.importRoots,
			Since:   since,
			Limit:   opts.modelsLimit,
			DataDir: dataDir,
			Cwd:     cwd,
			DryRun:  opts.importDryRun,
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s 导入失败：%v\n", src.Label(), err)
			return 1
		}
		reports = append(reports, report)
		totalImported += len(report.Imported)
		totalMessages += report.Messages
	}

	if opts.importJSON {
		payload := map[string]any{
			"dataDir":  dataDir,
			"dryRun":   opts.importDryRun,
			"since":    since.Format(time.RFC3339),
			"imported": totalImported,
			"messages": totalMessages,
			"reports":  reports,
		}
		if since.IsZero() {
			payload["since"] = ""
		}
		raw, err := json.MarshalIndent(payload, "", "  ")
		if err != nil {
			fmt.Fprintf(os.Stderr, "生成 JSON 报告失败：%v\n", err)
			return 1
		}
		fmt.Println(string(raw))
		return 0
	}

	for _, report := range reports {
		printImportReport(report)
	}
	if totalImported == 0 {
		fmt.Println("没有可导入的会话（可用 --since 放宽时间窗口或 --root 指定目录）。")
	} else if opts.importDryRun {
		fmt.Printf("预览完成：将导入 %d 个会话 / %d 条消息（--dry-run 未写入）。\n", totalImported, totalMessages)
	} else {
		fmt.Printf("✓ 已导入 %d 个会话 / %d 条消息，来源标记已写入会话元数据。\n", totalImported, totalMessages)
	}
	return 0
}

const importSessionsUsage = `用法：forge import-sessions [选项]

扫描 Claude Code（~/.claude/projects）与 Codex（~/.codex/sessions）会话记录，
归档到数据目录并导入为 Forge 会话（首条消息为结构化摘要，保留来源标记）。

选项：
  --source <auto|claude|codex|all>  选择来源（默认 auto：两者都扫描）
  --since <窗口>                    仅导入该时间之后仍有活动的会话（30d / 720h / 2026-01-01）
  --root <目录>                     覆盖扫描目录，可重复（默认使用各来源的标准目录）
  --limit <数量>                    本次最多导入的会话数（默认 50，上限 500）
  --dry-run                         只预览，不写入任何文件
  --json                            以 JSON 输出导入报告`

func importSources(raw string) ([]session.ImportSource, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", "auto", "all":
		return []session.ImportSource{session.SourceClaudeCode, session.SourceCodex}, nil
	}
	src, ok := session.ParseImportSource(raw)
	if !ok {
		return nil, fmt.Errorf("无效的 --source：%s（支持 claude / codex / all）", raw)
	}
	return []session.ImportSource{src}, nil
}

// parseSince accepts a relative duration (30d, 720h), an absolute date
// (2026-01-01), or an RFC3339 timestamp.
func parseSince(raw string) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, nil
	}
	lower := strings.ToLower(raw)
	if strings.HasSuffix(lower, "d") {
		n, err := strconv.Atoi(strings.TrimSuffix(lower, "d"))
		if err != nil || n <= 0 || n > 36500 {
			return time.Time{}, fmt.Errorf("无效的 --since：%s（示例：30d / 720h / 2026-01-01）", raw)
		}
		return time.Now().Add(-time.Duration(n) * 24 * time.Hour), nil
	}
	if d, err := time.ParseDuration(raw); err == nil {
		if d <= 0 {
			return time.Time{}, fmt.Errorf("无效的 --since：%s（时间窗口必须为正）", raw)
		}
		return time.Now().Add(-d), nil
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05", "2006-01-02"} {
		if ts, err := time.ParseInLocation(layout, raw, time.Local); err == nil {
			return ts, nil
		}
	}
	return time.Time{}, fmt.Errorf("无效的 --since：%s（示例：30d / 720h / 2026-01-01）", raw)
}

func printImportReport(report session.ImportReport) {
	fmt.Printf("\n== %s ==\n", report.Source.Label())
	fmt.Printf("扫描目录：%s\n", strings.Join(report.Roots, ", "))
	fmt.Printf("扫描文件：%d · 窗口内会话：%d · 已导入：%d\n", report.Scanned, report.Matched, len(report.Imported))
	if len(report.Imported) > 0 {
		sort.SliceStable(report.Imported, func(i, j int) bool {
			return report.Imported[i].EndedAt > report.Imported[j].EndedAt
		})
		for _, item := range report.Imported {
			when := "-"
			if item.EndedAt > 0 {
				when = time.UnixMilli(item.EndedAt).Format("2006-01-02 15:04")
			}
			id := item.ForgeID
			if id == "" {
				id = "(dry-run)"
			}
			fmt.Printf("  + %s  %s  %s  消息 %d → %s\n", when, item.Source.Label(), item.Title, item.Messages, id)
		}
	}
	if len(report.Skipped) > 0 {
		counts := map[string]int{}
		for _, skip := range report.Skipped {
			counts[skip.Reason]++
		}
		reasons := make([]string, 0, len(counts))
		for reason := range counts {
			reasons = append(reasons, reason)
		}
		sort.Strings(reasons)
		parts := make([]string, 0, len(reasons))
		for _, reason := range reasons {
			parts = append(parts, fmt.Sprintf("%s %d", reason, counts[reason]))
		}
		fmt.Printf("跳过的记录：%s\n", strings.Join(parts, " · "))
	}
}
