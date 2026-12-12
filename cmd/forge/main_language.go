package main

import (
	"fmt"
	"os"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
)

func runLanguage(args []string, dataDir string) int {
	i18n.Init(dataDir)
	switch strings.ToLower(strings.TrimSpace(strings.Join(args, " "))) {
	case "", "status":
		fmt.Printf(i18n.T("当前语言：%s（FORGE_LANG=%s）\n可选：zh / en / auto\n切换：forge language zh|en|auto\n"), i18n.Current(), os.Getenv("FORGE_LANG"))
		return 0
	case "auto":
		i18n.SetLang(i18n.DetectSystem(dataDir))
		if err := i18n.Persist(dataDir, i18n.Current()); err != nil {
			fmt.Fprintf(os.Stderr, i18n.T("保存语言设置失败：%v")+"\n", err)
			return 1
		}
		fmt.Printf(i18n.T("✓ 已根据系统语言切换为 %s")+"\n", i18n.Current())
		return 0
	}
	l := i18n.Normalize(strings.Join(args, " "))
	if l == "" {
		fmt.Fprintln(os.Stderr, i18n.T("用法：forge language [zh|en|auto|status]"))
		return 1
	}
	i18n.SetLang(l)
	if err := i18n.Persist(dataDir, l); err != nil {
		fmt.Fprintf(os.Stderr, i18n.T("保存语言设置失败：%v")+"\n", err)
		return 1
	}
	fmt.Printf(i18n.T("✓ 已切换为 %s，立即生效并已记住")+"\n", l)
	return 0
}
