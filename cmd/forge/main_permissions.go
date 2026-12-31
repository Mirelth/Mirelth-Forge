package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/security"
)

// runPermissions implements `forge permissions suggest`: it mines audit.jsonl
// for repeated manual approvals and prints least-privilege Allow rule
// templates. It never persists rules automatically and never suggests
// high-risk tools/commands.
func runPermissions(args []string, dataDir string) int {
	if len(args) == 0 || args[0] != "suggest" {
		fmt.Fprintln(os.Stderr, "用法: forge permissions suggest [--min-count N] [--json]")
		return 2
	}
	minCount := 3
	asJSON := false
	for _, a := range args[1:] {
		switch {
		case a == "--json":
			asJSON = true
		case strings.HasPrefix(a, "--min-count="):
			if n, err := strconv.Atoi(strings.TrimPrefix(a, "--min-count=")); err == nil && n > 0 {
				minCount = n
			}
		case a == "--min-count":
			// handled below with token scan
		}
	}
	for i := 1; i < len(args); i++ {
		if args[i] == "--min-count" && i+1 < len(args) {
			if n, err := strconv.Atoi(args[i+1]); err == nil && n > 0 {
				minCount = n
			}
		}
	}
	auditPath := filepath.Join(dataDir, "audit.jsonl")
	suggestions, summary, malformed, err := security.SuggestAllowRulesFromFile(auditPath, minCount)
	if err != nil {
		fmt.Fprintf(os.Stderr, "读取审计日志失败：%v\n", err)
		return 1
	}
	if asJSON {
		raw, _ := json.MarshalIndent(map[string]any{
			"auditPath":   auditPath,
			"summary":     summary,
			"malformed":   malformed,
			"suggestions": suggestions,
		}, "", "  ")
		fmt.Println(string(raw))
		return 0
	}
	fmt.Printf("审计日志：%s（%d 条记录，损坏 %d 行）\n", auditPath, summary.Total, malformed)
	if len(suggestions) == 0 {
		fmt.Println("未发现达到阈值的高频手动放行记录（不会为高危命令/敏感路径生成 Allow 模板）。")
		return 0
	}
	fmt.Println("候选最小权限 Allow 规则（建议人工确认后再写入配置）：")
	for _, s := range suggestions {
		fmt.Printf("  allow:%s:%s  # %d 次人工放行（占比 %.0f%%）\n", s.Rule.Tool, s.Rule.Pattern, s.Approvals, s.Share*100)
	}
	return 0
}
