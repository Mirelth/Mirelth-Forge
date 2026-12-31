package main

import "strings"

func looksLikePromptOrSubcmd(s string) bool {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return true
	}
	if strings.ContainsAny(trimmed, " \t\n") {
		return true
	}
	switch strings.ToLower(trimmed) {
	case "run", "mcp", "skills", "models", "tree", "plugin", "media",
		"upgrade", "telemetry", "language", "import-sessions", "replay-diff",
		"permissions", "distill", "digest", "gc", "doctor":
		return true
	}
	return false
}

var knownSubcommandUsages = map[string]string{
	"gc":              "用法：forge gc [--older-than 7d] [--json]\n清理过期叶子 worktree、终态 mission 与已完成 DAG 状态。",
	"permissions":     "用法：forge permissions suggest [--min-count N] [--json]\n从 audit.jsonl 高频手动放行中提炼最小权限 Allow 模板（不会自动写入）。",
	"digest":          "用法：forge digest [list|approve <id>|rollback <id> [--note ...]] [--json]\n查看、批准合并或回滚 Morning Digest 队列项。",
	"distill":         "用法：forge distill [--apply] [--dry-run] [--json] [--min-evidence N]\n失败轨迹蒸馏门禁：默认 dry-run 预览，--apply 执行验证并晋升/降权。",
	"import-sessions": "用法：forge import-sessions [--source auto|claude|codex|all] [--since 30d] [--limit N] [--root <dir>] [--dry-run] [--json]",
	"replay-diff":     "用法：forge replay-diff <runA> <runB> [--json]\n离线对比两条轨迹的首个工具调用分叉与成本变化。",
	"skills":          "用法：forge skills [list|init|show] [--project] [--force]",
	"plugin":          "用法：forge plugin list|search|install|update|remove|install-manifest|remove-manifest [--index <url|file>] [--key <base64>] [--trust]",
	"media":           "用法：forge media image <提示词> [--size 1024x1024] [--out <file>] | forge media transcribe <音频> [--language zh|en] [--out <file>]",
	"telemetry":       "用法：forge telemetry [status|on|off|export] [--out <file>] [--yes]",
	"models":          "用法：forge models [关键词] [--provider <name>] [--limit N]",
	"mcp":             "用法：forge mcp serve [--yes] | forge mcp auth <服务器名称>",
	"upgrade":         "用法：forge upgrade [--check] [--yes]",
	"language":        "用法：forge language [zh|en|auto]",
	"tree":            "用法：forge tree [会话ID]",
	"doctor":          "用法：forge doctor\n检查本地 Provider/Key、沙箱、Git、MCP、LSP 与 Morning Digest 状态。",
}

func findHelpSubcommand(args []string) string {
	for _, a := range args {
		if strings.HasPrefix(a, "-") {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(a))
		if _, ok := knownSubcommandUsages[key]; ok {
			return key
		}
		return ""
	}
	return ""
}

func subcommandUsage(sub string) string {
	if u, ok := knownSubcommandUsages[sub]; ok {
		return u
	}
	return renderHelpText("")
}

var knownGlobalFlags = []string{
	"--provider", "--model", "--base-url", "--context-length", "--max-turns",
	"--turn-time-budget", "--max-cost-usd", "--best-of-n", "--autonomous",
	"--brief", "--autonomous-wall-seconds", "--defer-tools", "--no-defer-tools",
	"--tool-profile", "--tool-search-mode", "--run-code", "--goal-continue",
	"--verify", "--thinking", "--setup", "--cwd", "--worktree", "--worktree-base",
	"--mode", "--agent", "--approval", "--sandbox-egress-allow", "--no-sandbox",
	"--computer-use", "--browser", "--browser-allow-loopback", "--image",
	"--continue", "--resume", "--no-tui", "--no-surface", "--surface", "--yes",
	"--print", "--serve-agui", "--agui-token", "--rpc", "--acp", "--eval",
	"--eval-suite", "--eval-case", "--eval-workers", "--eval-runs", "--eval-scripted",
	"--eval-judge", "--eval-judge-model", "--eval-judge-provider", "--eval-trace-dir",
	"--eval-json", "--eval-compare", "--debug-log", "--selftest", "--check",
	"--project", "--force", "--out", "--size", "--language", "--index", "--key",
	"--trust", "--source", "--since", "--root", "--dry-run", "--json", "--limit",
	"--older-than", "--min-count", "--note", "--apply", "--min-evidence",
	"--help", "--version",
}

func suggestFlag(input string) string {
	low := strings.ToLower(strings.TrimSpace(input))
	if !strings.HasPrefix(low, "-") {
		return ""
	}
	best, bestDist, bestGap := "", 3, 0
	lowLen := len([]rune(low))
	for _, f := range knownGlobalFlags {
		d := cliLevenshtein(low, f)
		if d == 0 || d >= 3 {
			continue
		}
		gap := len([]rune(f)) - lowLen
		if gap < 0 {
			gap = -gap
		}
		if d < bestDist || (d == bestDist && gap < bestGap) {
			best, bestDist, bestGap = f, d, gap
		}
	}
	return best
}

// cliLevenshtein computes the optimal-string-alignment (restricted
// Damerau-Levenshtein) distance, so adjacent transpositions like --modle vs
// --model count as a single edit.
func cliLevenshtein(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	n, m := len(ra), len(rb)
	if n == 0 {
		return m
	}
	if m == 0 {
		return n
	}
	prev2 := make([]int, m+1)
	prev := make([]int, m+1)
	cur := make([]int, m+1)
	for j := 0; j <= m; j++ {
		prev[j] = j
	}
	for i := 1; i <= n; i++ {
		cur[0] = i
		for j := 1; j <= m; j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			d := cur[j-1] + 1
			if v := prev[j] + 1; v < d {
				d = v
			}
			if v := prev[j-1] + cost; v < d {
				d = v
			}
			if i > 1 && j > 1 && ra[i-1] == rb[j-2] && ra[i-2] == rb[j-1] {
				if v := prev2[j-2] + 1; v < d {
					d = v
				}
			}
			cur[j] = d
		}
		prev2, prev, cur = prev, cur, prev2
	}
	return prev[m]
}
