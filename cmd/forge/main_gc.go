package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/team"
)

func parseGCDuration(raw string) (time.Duration, error) {
	s := strings.TrimSpace(strings.ToLower(raw))
	if s == "" {
		return 7 * 24 * time.Hour, nil
	}
	if strings.HasSuffix(s, "d") {
		days, err := strconv.Atoi(strings.TrimSuffix(s, "d"))
		if err != nil || days <= 0 {
			return 0, fmt.Errorf("无效时长：%s", raw)
		}
		return time.Duration(days) * 24 * time.Hour, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d <= 0 {
		return 0, fmt.Errorf("无效时长：%s", raw)
	}
	return d, nil
}

// runGC implements `forge gc [--older-than 7d] [--json]`, pruning expired
// leaf worktrees, terminal mission records, and finished DAG state files.
func runGC(args []string, dataDir string, asJSON bool) int {
	olderRaw := "7d"
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--json":
			asJSON = true
		case a == "--older-than" && i+1 < len(args):
			olderRaw = args[i+1]
			i++
		case strings.HasPrefix(a, "--older-than="):
			olderRaw = strings.TrimPrefix(a, "--older-than=")
		}
	}
	olderThan, err := parseGCDuration(olderRaw)
	if err != nil {
		fmt.Fprintf(os.Stderr, "gc 参数错误：%v\n", err)
		return 1
	}
	wtRemoved, wtErr := team.GarbageCollectWorktrees(dataDir, olderThan)
	missionsRemoved, mErr := team.NewMissionStore(dataDir).GC(olderThan)
	dagsRemoved, dErr := team.NewDAGStore(dataDir).GC(olderThan)
	if wtErr != nil || mErr != nil || dErr != nil {
		fmt.Fprintf(os.Stderr, "gc 部分失败：worktrees=%v missions=%v dags=%v\n", wtErr, mErr, dErr)
		return 1
	}
	if asJSON {
		raw, _ := json.MarshalIndent(map[string]any{
			"olderThan":       olderThan.String(),
			"worktrees":       wtRemoved,
			"missions":        missionsRemoved,
			"dags":            dagsRemoved,
			"worktreeRemoved": len(wtRemoved),
			"missionRemoved":  len(missionsRemoved),
			"dagRemoved":      len(dagsRemoved),
		}, "", "  ")
		fmt.Println(string(raw))
		return 0
	}
	fmt.Printf("gc 完成（olderThan=%s）：清理 worktree %d 个，mission %d 条，DAG %d 条\n",
		olderThan, len(wtRemoved), len(missionsRemoved), len(dagsRemoved))
	return 0
}
