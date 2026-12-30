package main

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/Mirelth/Mirelth-Forge/internal/runtime"
)

// runReplayDiff implements `forge replay-diff <runA> <runB>`: an offline,
// side-effect-free comparison of two persisted runs (events.jsonl, snapshot or
// ATIF). It never invokes tools or model providers.
func runReplayDiff(args []string, asJSON bool) int {
	var paths []string
	for _, a := range args {
		if a == "--json" {
			asJSON = true
			continue
		}
		paths = append(paths, a)
	}
	if len(paths) != 2 {
		fmt.Fprintln(os.Stderr, "用法: forge replay-diff <runA> <runB> [--json]")
		return 2
	}
	diff, err := runtime.ReplayDiffRuns(paths[0], paths[1])
	if err != nil {
		fmt.Fprintf(os.Stderr, "replay-diff 失败：%v\n", err)
		return 1
	}
	if asJSON {
		raw, merr := json.MarshalIndent(diff, "", "  ")
		if merr != nil {
			fmt.Fprintf(os.Stderr, "序列化失败：%v\n", merr)
			return 1
		}
		fmt.Println(string(raw))
		return 0
	}
	fmt.Print(diff.RenderText())
	return 0
}
