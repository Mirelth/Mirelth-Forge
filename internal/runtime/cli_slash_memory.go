package runtime

import (
	"fmt"
	"os"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
	"github.com/Mirelth/Mirelth-Forge/internal/session"
	"github.com/Mirelth/Mirelth-Forge/internal/team"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
)

func slashMemoryCommands(sc *slashContext) (bool, bool) {
	switch sc.cmd {
	case "memory":
		if len(sc.args) == 0 {
			mem := session.LoadPersistentMemory(sc.eng.Cfg.DataDir, sc.eng.Cfg.Cwd, 8000)
			if mem == "" {
				sc.out.WriteString(i18n.T("暂无跨会话持久记忆（可用 /memory add <内容> 或 /memory global <内容> 添加）。"))
			} else {
				sc.out.WriteString(mem)
			}
			fmt.Fprintf(&sc.out, i18n.T("\n\n自动记忆提取：%s（用 /memory auto on|off 切换）"), memoryAutoState(sc.eng.Cfg.AutoMemory))
			return true, false
		}
		sub := strings.ToLower(sc.args[0])
		switch sub {
		case "auto", "status":
			mode := ""
			if len(sc.args) > 1 {
				mode = strings.ToLower(sc.args[1])
			}
			switch mode {
			case "on", "true", "1", "enable":
				sc.eng.Cfg.AutoMemory = true
			case "off", "false", "0", "disable":
				sc.eng.Cfg.AutoMemory = false
			case "":
				fmt.Fprintf(&sc.out, i18n.T("自动记忆提取：%s（用法 /memory auto on|off）"), memoryAutoState(sc.eng.Cfg.AutoMemory))
				return true, false
			default:
				sc.out.WriteString(i18n.T("用法：/memory auto on|off"))
				return true, false
			}
			if err := config.SaveNonSensitive(sc.eng.Cfg); err != nil {
				fmt.Fprintf(&sc.out, i18n.T("已切换为 %s，但保存配置失败：%v"), memoryAutoState(sc.eng.Cfg.AutoMemory), err)
			} else {
				fmt.Fprintf(&sc.out, i18n.T("✓ 自动记忆提取已%s（仅提取显式偏好/约定，跳过密钥类内容）"), memoryAutoState(sc.eng.Cfg.AutoMemory))
			}
		case "add", "project":
			text := strings.TrimSpace(strings.Join(sc.args[1:], " "))
			p, err := session.AppendPersistentMemory(sc.eng.Cfg.DataDir, sc.eng.Cfg.Cwd, "project", text)
			if err != nil {
				fmt.Fprintf(&sc.out, i18n.T("保存失败：%v"), err)
			} else {
				_ = sc.eng.RebuildAgent()
				fmt.Fprintf(&sc.out, i18n.T("✓ 已写入项目长期记忆（%s）"), p)
			}
		case "global":
			text := strings.TrimSpace(strings.Join(sc.args[1:], " "))
			p, err := session.AppendPersistentMemory(sc.eng.Cfg.DataDir, sc.eng.Cfg.Cwd, "global", text)
			if err != nil {
				fmt.Fprintf(&sc.out, i18n.T("保存失败：%v"), err)
			} else {
				_ = sc.eng.RebuildAgent()
				fmt.Fprintf(&sc.out, i18n.T("✓ 已写入全局长期记忆（%s）"), p)
			}
		case "clear":
			scope := "project"
			if len(sc.args) > 1 {
				scope = sc.args[1]
			}
			if err := session.ClearPersistentMemory(sc.eng.Cfg.DataDir, sc.eng.Cfg.Cwd, scope); err != nil {
				fmt.Fprintf(&sc.out, i18n.T("清理失败：%v"), err)
			} else {
				_ = sc.eng.RebuildAgent()
				fmt.Fprintf(&sc.out, i18n.T("✓ 已清理 %s 持久记忆"), scope)
			}
		default:
			p, err := session.AppendPersistentMemory(sc.eng.Cfg.DataDir, sc.eng.Cfg.Cwd, "project", sc.argStr)
			if err != nil {
				fmt.Fprintf(&sc.out, i18n.T("保存失败：%v"), err)
			} else {
				_ = sc.eng.RebuildAgent()
				fmt.Fprintf(&sc.out, i18n.T("✓ 已写入项目长期记忆（%s）"), p)
			}
		}
	case "skills":
		if len(sc.args) > 0 {
			switch strings.ToLower(sc.args[0]) {
			case "init", "install":
				project, force := false, false
				for _, a := range sc.args[1:] {
					switch a {
					case "--project":
						project = true
					case "--force":
						force = true
					}
				}
				target := tools.DefaultSkillsDir(sc.eng.Cfg.Cwd, sc.eng.Cfg.DataDir, project)
				installed, skipped, err := tools.InstallBuiltinSkills(target, force)
				if err != nil {
					fmt.Fprintf(&sc.out, i18n.T("安装技能失败：%v"), err)
					return true, false
				}
				_ = sc.eng.RebuildAgent()
				fmt.Fprintf(&sc.out, i18n.T("✓ 已安装 %d 个内置技能到 %s"), len(installed), target)
				if len(skipped) > 0 {
					fmt.Fprintf(&sc.out, i18n.T("（跳过 %d 个已存在项，可用 --force 覆盖）"), len(skipped))
				}
				fmt.Fprintf(&sc.out, i18n.T("\n新安装：%s"), strings.Join(installed, ", "))
				return true, false
			case "show":
				if len(sc.args) < 2 {
					sc.out.WriteString(i18n.T("用法：/skills show <名称>"))
					return true, false
				}
				name := strings.ToLower(strings.TrimSpace(sc.args[1]))
				for _, s := range tools.BuiltinSkills() {
					if s.Name == name {
						fmt.Fprintf(&sc.out, "# %s\n\n%s", s.Name, s.Body)
						return true, false
					}
				}
				for _, s := range tools.LoadSkills(sc.eng.Cfg.Cwd, sc.eng.Cfg.DataDir) {
					if s.Name == name {
						raw, err := os.ReadFile(s.File)
						if err != nil {
							fmt.Fprintf(&sc.out, i18n.T("读取技能失败：%v"), err)
						} else {
							sc.out.WriteString(string(raw))
						}
						return true, false
					}
				}
				fmt.Fprintf(&sc.out, i18n.T("未找到技能 %q（可用 /skills init 安装内置技能）"), name)
				return true, false
			}
		}
		skills := tools.LoadSkills(sc.eng.Cfg.Cwd, sc.eng.Cfg.DataDir)
		if len(skills) == 0 {
			fmt.Fprintf(&sc.out, i18n.T("未发现 Agent Skills。运行 /skills init 安装 %d 个内置技能（添加 --project 安装到当前项目）。"), len(tools.BuiltinSkills()))
		} else {
			sc.out.WriteString(i18n.T("已发现 Agent Skills（模型可通过 use_skill 按需加载）："))
			for _, s := range skills {
				fmt.Fprintf(&sc.out, "\n  %-24s [%s] %s", s.Name, s.Source, s.Description)
			}
		}
	case "agents":
		roles := team.ListRoles(sc.eng.Cfg.Cwd, sc.eng.Cfg.DataDir)
		sc.out.WriteString(i18n.T("可用子代理角色（支持在 ~/.forge/agents/*.md 或 .forge/agents/*.md 自定义）："))
		for _, r := range roles {
			perm := i18n.T("只读")
			if !r.ReadOnly {
				if r.Worktree {
					perm = i18n.T("可写·Worktree隔离")
				} else {
					perm = i18n.T("可写")
				}
			}
			extra := ""
			if r.Model != "" {
				extra += " · model=" + r.Model
			}
			if r.Thinking != "" {
				extra += " · thinking=" + string(r.Thinking)
			}
			fmt.Fprintf(&sc.out, "\n  %-14s [%s | %s%s]  %s", r.Name, perm, r.Source, extra, r.Description)
		}
	default:
		return false, false
	}
	return true, false
}

func memoryAutoState(on bool) string {
	if on {
		return i18n.T("已开启")
	}
	return i18n.T("已关闭")
}
