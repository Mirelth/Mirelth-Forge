package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
)

// runSkills implements `forge skills [list|init|show]`.
func runSkills(ov config.Overrides, args []string, project, force bool) int {
	cwd := ov.Cwd
	if cwd == "" {
		if wd, err := os.Getwd(); err == nil {
			cwd = wd
		}
	}
	if abs, err := filepath.Abs(cwd); err == nil {
		cwd = abs
	}
	home, _ := os.UserHomeDir()
	dataDir := ov.DataDir
	if dataDir == "" {
		dataDir = os.Getenv("FORGE_HOME")
	}
	if dataDir == "" {
		dataDir = filepath.Join(home, ".forge")
	}

	sub := "list"
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub = strings.ToLower(args[0])
		args = args[1:]
	}
	switch sub {
	case "init", "install":
		target := tools.DefaultSkillsDir(cwd, dataDir, project)
		installed, skipped, err := tools.InstallBuiltinSkills(target, force)
		if err != nil {
			fmt.Fprintf(os.Stderr, "安装技能失败：%v\n", err)
			return 1
		}
		fmt.Printf("内置技能目录：%s\n", target)
		fmt.Printf("✓ 新安装 %d 个：%s\n", len(installed), strings.Join(installed, ", "))
		if len(skipped) > 0 {
			fmt.Printf("↷ 已存在跳过 %d 个：%s（用 --force 覆盖）\n", len(skipped), strings.Join(skipped, ", "))
		}
		fmt.Println("提示：模型会在需要时通过 use_skill 加载；输入 /skills 可查看已发现技能。")
		return 0
	case "list", "ls":
		skills := tools.LoadSkills(cwd, dataDir)
		if len(skills) == 0 {
			fmt.Printf("未安装技能。运行 `forge skills init%s` 安装 %d 个内置技能。\n",
				map[bool]string{true: " --project", false: ""}[project], len(tools.BuiltinSkills()))
			return 0
		}
		fmt.Printf("已发现 %d 个技能（来源：%s）：\n", len(skills), targetLabel(project))
		for _, s := range skills {
			fmt.Printf("  %-24s [%s] %s\n", s.Name, s.Source, s.Description)
		}
		return 0
	case "show":
		if len(args) == 0 {
			fmt.Fprintln(os.Stderr, "用法：forge skills show <名称>")
			return 1
		}
		name := strings.ToLower(strings.TrimSpace(args[0]))
		for _, s := range tools.BuiltinSkills() {
			if s.Name == name {
				fmt.Printf("# %s\n\n%s\n", s.Name, s.Body)
				return 0
			}
		}
		for _, s := range tools.LoadSkills(cwd, dataDir) {
			if s.Name == name {
				raw, err := os.ReadFile(s.File)
				if err != nil {
					fmt.Fprintf(os.Stderr, "读取技能失败：%v\n", err)
					return 1
				}
				fmt.Print(string(raw))
				return 0
			}
		}
		fmt.Fprintf(os.Stderr, "未找到技能 %q（运行 `forge skills init` 安装内置技能）\n", name)
		return 1
	default:
		fmt.Fprintln(os.Stderr, "用法：forge skills [list | init [--project] [--force] | show <名称>]")
		return 1
	}
}

func targetLabel(project bool) string {
	if project {
		return "项目 .forge/skills"
	}
	return "全局 ~/.forge/skills"
}
