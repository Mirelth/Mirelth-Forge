package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/telemetry"
)

// runTelemetry implements `forge telemetry status|on|off|show|export|clear`.
// All data stays on this machine; nothing is uploaded.

func runTelemetry(args []string, dataDir, outPath string, yes bool) int {
	sub := "status"
	if len(args) > 0 {
		sub = strings.ToLower(strings.TrimSpace(args[0]))
	}
	switch sub {
	case "status":
		on := telemetry.Enabled(dataDir)
		events, bytes, err := telemetry.Summary(dataDir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "读取遥测状态失败：%v\n", err)
			return 1
		}
		state := "关闭"
		if on {
			state = "开启"
		}
		fmt.Printf("本地匿名遥测：%s\n数据目录：%s\n事件数：%d（%d 字节）\n", state, filepath.Join(dataDir, "telemetry"), events, bytes)
		if os.Getenv("FORGE_TELEMETRY") != "" {
			fmt.Printf("注意：环境变量 FORGE_TELEMETRY=%s 正在覆盖配置文件。\n", os.Getenv("FORGE_TELEMETRY"))
		}
		fmt.Println("说明：只记录耗时/工具调用数等计数，不含提示词、文件内容、路径或密钥；不会上传。")
		return 0
	case "on", "enable":
		if err := telemetry.SetEnabled(dataDir, true); err != nil {
			fmt.Fprintf(os.Stderr, "开启失败：%v\n", err)
			return 1
		}
		fmt.Println("✓ 已开启本地匿名遥测（仅保存在本机，可用 `forge telemetry show` 查看）")
		return 0
	case "off", "disable":
		if err := telemetry.SetEnabled(dataDir, false); err != nil {
			fmt.Fprintf(os.Stderr, "关闭失败：%v\n", err)
			return 1
		}
		fmt.Println("✓ 已关闭本地匿名遥测（已有记录保留，可用 clear 删除）")
		return 0
	case "show":
		events, err := telemetry.ReadAll(dataDir)
		if err != nil {
			fmt.Fprintf(os.Stderr, "读取失败：%v\n", err)
			return 1
		}
		if len(events) == 0 {
			fmt.Println("暂无遥测事件。")
			return 0
		}
		for _, ev := range events {
			raw, _ := json.Marshal(ev)
			fmt.Println(string(raw))
		}
		return 0
	case "export":
		target := strings.TrimSpace(outPath)
		if len(args) > 1 {
			target = strings.TrimSpace(args[1])
		}
		if target == "" {
			target = filepath.Join(dataDir, "telemetry", "export.json")
			if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
				fmt.Fprintf(os.Stderr, "创建目录失败：%v\n", err)
				return 1
			}
		}
		if err := telemetry.Export(dataDir, target); err != nil {
			fmt.Fprintf(os.Stderr, "导出失败：%v\n", err)
			return 1
		}
		fmt.Printf("✓ 已导出到 %s\n", target)
		return 0
	case "clear":
		if !yes {
			fmt.Fprintln(os.Stderr, "删除遥测记录需要 --yes 确认")
			return 1
		}
		for _, name := range []string{"events.jsonl", "events.jsonl.1"} {
			_ = os.Remove(filepath.Join(dataDir, "telemetry", name))
		}
		fmt.Println("✓ 已删除本地遥测记录")
		return 0
	default:
		fmt.Fprintln(os.Stderr, "用法：forge telemetry [status|on|off|show|export [路径]|clear --yes]")
		return 1
	}
}
