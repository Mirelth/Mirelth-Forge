package tools

import (
	"strings"
	"testing"
)

func TestLargeRepoExplorationGuidanceMentionsBatchRead(t *testing.T) {
	for _, want := range []string{
		"建议触发", "不要触发", `role="explorer"`, "只读工具",
		"batch_read", "read_file/batch_read", "≤15 行", "不得粘贴整文件",
	} {
		if !strings.Contains(LargeRepoExplorationGuidance, want) {
			t.Fatalf("LargeRepoExplorationGuidance missing %q:\n%s", want, LargeRepoExplorationGuidance)
		}
	}
}

func TestExplorerSummaryContractMentionsBatchRead(t *testing.T) {
	for _, want := range []string{
		"只读探索子代理精简摘要规范", "batch_read", "不修改文件", "≤15 行", "不得编造文件或行号",
	} {
		if !strings.Contains(ExplorerSummaryContract, want) {
			t.Fatalf("ExplorerSummaryContract missing %q:\n%s", want, ExplorerSummaryContract)
		}
	}
}
