package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/runtime"
)

// runDistill implements `forge distill [--apply] [--dry-run] [--json] [--min-evidence N]`:
// it mines failed trajectories/feedback, validates candidates through the
// frozen regression/safety gate, and prints (or writes) the gate verdict.
// Without --apply it runs as a dry-run and never mutates memory.
func runDistill(args []string, dataDir, cwd string, applyDefault bool, minEvidenceDefault int, asJSON bool) int {
	apply := applyDefault
	minEvidence := minEvidenceDefault
	if minEvidence <= 0 {
		minEvidence = 2
	}
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--apply":
			apply = true
		case a == "--dry-run":
			apply = false
		case a == "--json":
			asJSON = true
		case strings.HasPrefix(a, "--min-evidence="):
			if n, err := strconv.Atoi(strings.TrimPrefix(a, "--min-evidence=")); err == nil && n > 0 {
				minEvidence = n
			}
		case a == "--min-evidence" && i+1 < len(args):
			if n, err := strconv.Atoi(args[i+1]); err == nil && n > 0 {
				minEvidence = n
			}
			i++
		}
	}
	if strings.TrimSpace(cwd) == "" {
		cwd, _ = os.Getwd()
	}
	report, err := runtime.DistillFailedTrajectories(context.Background(), dataDir, cwd, runtime.DistillGateOptions{
		MinEvidence: minEvidence,
		DryRun:      !apply,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "distill 失败：%v\n", err)
		return 1
	}
	if asJSON {
		raw, _ := json.MarshalIndent(map[string]any{
			"dataDir": dataDir,
			"cwd":     cwd,
			"apply":   apply,
			"report":  report,
		}, "", "  ")
		fmt.Println(string(raw))
		return 0
	}
	fmt.Printf("distill 门禁（dataDir=%s cwd=%s apply=%v）：候选 %d，晋升 %d，拒绝 %d，降权 %d\n",
		dataDir, cwd, apply, len(report.Candidates), len(report.Promoted), len(report.Rejected), len(report.Downweighted))
	for _, c := range report.Candidates {
		fmt.Printf("  [%s] (%s, evidence=%d) %s", c.Status, c.Kind, c.Evidence, c.Content)
		if c.Detail != "" {
			fmt.Printf(" — %s", c.Detail)
		}
		fmt.Println()
	}
	if len(report.Candidates) == 0 {
		fmt.Println("  没有达到证据阈值的失败轨迹/反馈候选。")
	}
	if !apply && len(report.Candidates) > 0 {
		fmt.Println("（dry-run：未写入记忆；追加 --apply 才会晋升/降权）")
	}
	if report.ReportPath != "" {
		fmt.Printf("报告：%s（%s）\n", report.ReportPath, filepath.Base(report.ReportPath))
	}
	return 0
}
