package runtime

import (
	"fmt"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
)

func slashConfigCommands(sc *slashContext) (bool, bool) {
	switch sc.cmd {
	case "language", "lang":
		sub := strings.ToLower(strings.TrimSpace(sc.argStr))
		switch sub {
		case "", "status":
			fmt.Fprintf(&sc.out, i18n.T("当前语言：%s（可选：zh / en / auto）\n切换：/language zh|en|auto"), i18n.Current())
		case "auto":
			i18n.SetLang(i18n.DetectSystem(sc.eng.Cfg.DataDir))
			_ = i18n.Persist(sc.eng.Cfg.DataDir, i18n.Current())
			fmt.Fprintf(&sc.out, i18n.T("✓ 已根据系统语言切换为 %s"), i18n.Current())
		default:
			l := i18n.Normalize(sub)
			if l == "" {
				sc.out.WriteString(i18n.T("用法：/language [zh|en|auto]"))
				break
			}
			i18n.SetLang(l)
			if err := i18n.Persist(sc.eng.Cfg.DataDir, l); err != nil {
				fmt.Fprintf(&sc.out, i18n.T("✓ 已切换为 %s（本次会话生效；保存失败：%v）"), l, err)
			} else {
				fmt.Fprintf(&sc.out, i18n.T("✓ 已切换为 %s，立即生效并已记住"), l)
			}
		}
	case "agent":
		if sc.argStr == "" {
			fmt.Fprintf(&sc.out, i18n.T("当前 Agent 预设：%s（可选：%s）\n用法：/agent <预设>"), sc.eng.Cfg.PromptAgent, strings.Join(config.AgentPresets, " / "))
			return true, false
		}
		preset := config.NormalizeAgentPreset(sc.argStr)
		if preset == "" {
			fmt.Fprintf(&sc.out, i18n.T("无效的 Agent 预设：%s（支持 %s）"), sc.argStr, strings.Join(config.AgentPresets, " / "))
			return true, false
		}
		sc.eng.Cfg.PromptAgent = preset
		switch preset {
		case config.AgentExplore:
			sc.eng.Cfg.Mode = config.ModePlan
		default:
			sc.eng.Cfg.Mode = config.ModeBuild
		}
		_ = sc.eng.RebuildAgent()
		if err := config.SaveNonSensitive(sc.eng.Cfg); err != nil {
			fmt.Fprintf(&sc.out, i18n.T("✓ 已切换 Agent 预设为 %s（模式 %s）；保存配置失败：%v"), preset, sc.eng.Cfg.Mode, err)
		} else {
			fmt.Fprintf(&sc.out, i18n.T("✓ 已切换 Agent 预设为 %s（模式 %s，已保存）"), preset, sc.eng.Cfg.Mode)
		}
	case "setup", "config":
		fmt.Fprintf(&sc.out, i18n.T("当前环境配置：\n  服务商: %s\n  接口地址: %s\n  模型: %s\n  上下文长度: %s (%d tokens)\n  思考强度: %s\n  API Key: %s\n提示：在全屏 TUI 中输入 /setup 或按 Ctrl+G 可打开可视化引导向导。"),
			sc.eng.Cfg.Provider, sc.eng.Cfg.BaseURL, sc.eng.Cfg.Model,
			config.FormatContextLength(sc.eng.Cfg.ContextLength), sc.eng.Cfg.ContextLength,
			sc.eng.Cfg.ThinkingEffort,
			func() string {
				if sc.eng.Cfg.APIKey == "" {
					return i18n.T("(未配置)")
				}
				return i18n.T("已配置")
			}())
	case "thinking", "effort":
		if sc.argStr == "" {
			fmt.Fprintf(&sc.out, i18n.T("当前思考强度：%s（可选：off / low / medium / high）"), sc.eng.Cfg.ThinkingEffort)
			return true, false
		}
		level, ok := config.ParseThinkingEffort(sc.argStr)
		if !ok {
			fmt.Fprintf(&sc.out, i18n.T("无效的思考强度：%s（支持 off / low / medium / high）"), sc.argStr)
			return true, false
		}
		next := sc.eng.Cfg
		next.ThinkingEffort = level
		if err := sc.eng.ApplyConfig(next, true, false); err != nil {
			fmt.Fprintf(&sc.out, i18n.T("切换思考强度失败：%v"), err)
		} else {
			fmt.Fprintf(&sc.out, i18n.T("已切换思考强度为 %s（已保存到配置）"), level)
		}
	case "context", "ctx":
		if sc.argStr == "" {
			fmt.Fprintf(&sc.out, i18n.T("当前上下文长度：%s（%d tokens，例如 /context 128k）"), config.FormatContextLength(sc.eng.Cfg.ContextLength), sc.eng.Cfg.ContextLength)
			return true, false
		}
		n, ok := config.ParseContextLength(sc.argStr)
		if !ok {
			fmt.Fprintf(&sc.out, i18n.T("无效的上下文长度：%s（示例：32k / 64k / 128k / 200k / 1M）"), sc.argStr)
			return true, false
		}
		next := sc.eng.Cfg
		next.ContextLength = n
		if err := sc.eng.ApplyConfig(next, true, false); err != nil {
			fmt.Fprintf(&sc.out, i18n.T("设置上下文长度失败：%v"), err)
		} else {
			fmt.Fprintf(&sc.out, i18n.T("已设置上下文长度为 %s（%d tokens，已保存到配置）"), config.FormatContextLength(n), n)
		}
	case "model":
		if sc.argStr == "" {
			fmt.Fprintf(&sc.out, i18n.T("当前模型：%s（provider %s）"), sc.eng.Cfg.Model, sc.eng.Cfg.Provider)
			if spec, ok := config.LookupModel(sc.eng.Cfg.Model); ok {
				caps := spec.Capabilities()
				capStr := i18n.T("无目录能力信息")
				if len(caps) > 0 {
					capStr = strings.Join(caps, ", ")
				}
				fmt.Fprintf(&sc.out, i18n.T("\n上下文窗口：%s · 能力：%s"), config.FormatContextLength(spec.ContextWindow), capStr)
				fmt.Fprintf(&sc.out, i18n.T("\n价格（每 1M tokens）：输入 $%.2f · 输出 $%.2f · 缓存读 $%.2f"),
					spec.PromptPricePer1M, spec.CompletionPricePer1M, spec.CacheReadPer1M)
			}
			return true, false
		}
		if err := sc.eng.SetProviderAndModel("", sc.argStr); err != nil {
			fmt.Fprintf(&sc.out, i18n.T("切换失败：%v"), err)
		} else {
			fmt.Fprintf(&sc.out, i18n.T("已切换模型：%s"), sc.argStr)
		}
	case "models":
		sc.out.WriteString(config.FormatModelCatalog(sc.argStr))
	case "provider":
		if sc.argStr == "" {
			fmt.Fprintf(&sc.out, i18n.T("当前服务商：%s"), sc.eng.Cfg.Provider)
			return true, false
		}
		if err := sc.eng.SetProviderAndModel(sc.argStr, ""); err != nil {
			fmt.Fprintf(&sc.out, i18n.T("切换失败：%v"), err)
		} else {
			fmt.Fprintf(&sc.out, i18n.T("已切换到 %s / %s"), sc.eng.Cfg.Provider, sc.eng.Cfg.Model)
		}
	default:
		return false, false
	}
	return true, false
}
