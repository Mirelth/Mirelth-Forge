package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/team"
)

// runDigest implements `forge digest [list|approve <id>|rollback <id> [--note ...]] [--json]`.
func runDigest(args []string, dataDir string, asJSON bool) int {
	sub := "list"
	var rest []string
	note := ""
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--json":
			asJSON = true
		case a == "--note" && i+1 < len(args):
			note = args[i+1]
			i++
		case strings.HasPrefix(a, "--note="):
			note = strings.TrimPrefix(a, "--note=")
		case len(rest) == 0 && (a == "list" || a == "approve" || a == "rollback" || a == "reject"):
			sub = a
		default:
			rest = append(rest, a)
		}
	}
	store := team.NewDigestStore(dataDir)
	switch sub {
	case "list":
		entries, err := store.List()
		if err != nil {
			fmt.Fprintf(os.Stderr, "digest list 失败：%v\n", err)
			return 1
		}
		if asJSON {
			raw, _ := json.MarshalIndent(entries, "", "  ")
			fmt.Println(string(raw))
			return 0
		}
		if len(entries) == 0 {
			fmt.Println("Morning Digest 队列为空。")
			return 0
		}
		for _, e := range entries {
			fmt.Printf("[%s] id=%s tier=%s branch=%s worker=%s reason=%s\n",
				e.Status, e.ID, e.Tier, e.Branch, e.WorkerID, e.Reason)
		}
		return 0
	case "approve":
		if len(rest) == 0 {
			fmt.Fprintln(os.Stderr, "用法：forge digest approve <id>")
			return 1
		}
		updated, err := team.ApproveDigestEntry(context.Background(), store, rest[0], team.GateOptions{})
		if err != nil {
			fmt.Fprintf(os.Stderr, "digest approve 失败：%v\n", err)
			return 1
		}
		if asJSON {
			raw, _ := json.MarshalIndent(updated, "", "  ")
			fmt.Println(string(raw))
			return 0
		}
		fmt.Printf("已批准并合并：%s (status=%s commit=%s)\n", updated.ID, updated.Status, updated.MergeCommit)
		return 0
	case "rollback", "reject":
		if len(rest) == 0 {
			fmt.Fprintln(os.Stderr, "用法：forge digest rollback <id> [--note ...]")
			return 1
		}
		updated, err := team.RollbackDigestEntry(context.Background(), store, rest[0], note)
		if err != nil {
			fmt.Fprintf(os.Stderr, "digest rollback 失败：%v\n", err)
			return 1
		}
		if asJSON {
			raw, _ := json.MarshalIndent(updated, "", "  ")
			fmt.Println(string(raw))
			return 0
		}
		fmt.Printf("已回滚/拒绝：%s (status=%s)\n", updated.ID, updated.Status)
		return 0
	default:
		fmt.Fprintf(os.Stderr, "未知 digest 子命令：%s（可选：list | approve | rollback）\n", sub)
		return 1
	}
}
