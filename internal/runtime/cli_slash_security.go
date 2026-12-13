package runtime

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
	"github.com/Mirelth/Mirelth-Forge/internal/mcpext"
	"github.com/Mirelth/Mirelth-Forge/internal/plugins"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/telemetry"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
)

func slashSecurityCommands(sc *slashContext) (bool, bool) {
	switch sc.cmd {
	case "allow":
		if len(sc.args) == 0 {
			rules := sc.eng.Policy.List()
			if len(rules) == 0 {
				sc.out.WriteString(i18n.T("(当前无自定义授权规则)"))
				return true, false
			}
			for i, r := range rules {
				if i > 0 {
					sc.out.WriteByte('\n')
				}
				eff := r.Effect
				if eff == "" {
					eff = security.EffectAllow
				}
				fmt.Fprintf(&sc.out, "  [%s] %s (%s)", eff, r.Label, r.Scope)
			}
			return true, false
		}
		persist := false
		var parts []string
		for _, a := range sc.args {
			if a == "--save" {
				persist = true
			} else {
				parts = append(parts, a)
			}
		}
		rule, err := security.ParseRule(strings.Join(parts, " "))
		if err != nil {
			fmt.Fprintf(&sc.out, i18n.T("无效规则：%v"), err)
			return true, false
		}
		rule.Scope = security.ScopeSession
		if persist {
			if err := security.SavePersistentRule(sc.eng.Cfg, security.ScopeProject, *rule); err != nil {
				fmt.Fprintf(&sc.out, i18n.T("持久化失败：%v"), err)
				return true, false
			}
			rule.Scope = security.ScopeProject
		}
		sc.eng.Policy.Remember(*rule)
		fmt.Fprintf(&sc.out, i18n.T("已添加规则：[%s] %s（%s）"), rule.Effect, rule.Label, rule.Scope)
	case "deny":
		if sc.argStr == "" {
			sc.out.WriteString(i18n.T("用法：/deny <规则> [--block] [--save]（例如 /deny web_fetch:*.evil.com --block --save）"))
			return true, false
		}
		persist := false
		block := false
		var parts []string
		for _, a := range sc.args {
			switch a {
			case "--save":
				persist = true
				block = true
			case "--block":
				block = true
			default:
				parts = append(parts, a)
			}
		}
		rawRule := strings.Join(parts, " ")
		rule, err := security.ParseRule(rawRule)
		if err != nil {
			fmt.Fprintf(&sc.out, i18n.T("无效规则：%v"), err)
			return true, false
		}
		if !block && sc.eng.Policy.Forget(rule.Label) {
			fmt.Fprintf(&sc.out, i18n.T("已撤销授权规则：%s"), rule.Label)
			return true, false
		}
		rule.Effect = security.EffectDeny
		rule.Scope = security.ScopeSession
		if persist {
			if err := security.SavePersistentRule(sc.eng.Cfg, security.ScopeProject, *rule); err != nil {
				fmt.Fprintf(&sc.out, i18n.T("持久化失败：%v"), err)
				return true, false
			}
			rule.Scope = security.ScopeProject
		}
		sc.eng.Policy.Remember(*rule)
		fmt.Fprintf(&sc.out, i18n.T("已加入拒绝黑名单：%s（%s）"), rule.Label, rule.Scope)
	case "telemetry":
		sub := "status"
		if len(sc.args) > 0 {
			sub = strings.ToLower(sc.args[0])
		}
		switch sub {
		case "status":
			state := i18n.T("已关闭")
			if telemetry.Enabled(sc.eng.Cfg.DataDir) {
				state = i18n.T("已开启")
			}
			events, bytes, _ := telemetry.Summary(sc.eng.Cfg.DataDir)
			fmt.Fprintf(&sc.out, i18n.T("本地匿名遥测：%s；事件 %d 条（%d 字节）\n仅记录耗时/工具调用数等计数，不含提示词、路径或密钥，且不会上传。\n切换：/telemetry on|off；导出：forge telemetry export"), state, events, bytes)
			if os.Getenv("FORGE_TELEMETRY") != "" {
				fmt.Fprintf(&sc.out, i18n.T("\n注意：环境变量 FORGE_TELEMETRY=%s 正在覆盖设置。"), os.Getenv("FORGE_TELEMETRY"))
			}
		case "on", "enable":
			if err := telemetry.SetEnabled(sc.eng.Cfg.DataDir, true); err != nil {
				fmt.Fprintf(&sc.out, i18n.T("开启失败：%v"), err)
			} else {
				sc.out.WriteString(i18n.T("✓ 已开启本地匿名遥测（仅保存在本机，可用 forge telemetry show 查看）"))
			}
		case "off", "disable":
			if err := telemetry.SetEnabled(sc.eng.Cfg.DataDir, false); err != nil {
				fmt.Fprintf(&sc.out, i18n.T("关闭失败：%v"), err)
			} else {
				sc.out.WriteString(i18n.T("✓ 已关闭本地匿名遥测（已有记录保留）"))
			}
		default:
			sc.out.WriteString(i18n.T("用法：/telemetry [on|off]"))
		}
	case "mcp":
		sub := ""
		if len(sc.args) > 0 {
			sub = strings.ToLower(sc.args[0])
		}
		switch sub {
		case "login", "auth":
			if len(sc.args) < 2 {
				sc.out.WriteString(i18n.T("用法：/mcp login <服务器>（先在 mcp.json 配置 url 与 oauth）"))
				return true, false
			}
			server := sc.args[1]
			fmt.Fprintf(&sc.out, i18n.T("正在为 %s 启动 OAuth 2.1 + PKCE 授权（浏览器回调等待最多 5 分钟）…\n"), server)
			if err := mcpext.RunOAuthFlow(sc.ctx, sc.eng.Cfg, server, &sc.out); err != nil {
				fmt.Fprintf(&sc.out, i18n.T("登录失败：%v"), err)
				return true, false
			}
			sc.eng.ReloadMCP(sc.ctx)
			sc.out.WriteString(i18n.T("\n✓ 已重新连接 MCP 服务器。"))
		case "", "status", "list":
			if len(sc.eng.MCP.Status) == 0 {
				sc.out.WriteString(i18n.T("未配置 MCP 服务器（~/.forge/mcp.json、.forge/mcp.json 或插件清单）。"))
			} else {
				for i, s := range sc.eng.MCP.Status {
					if i > 0 {
						sc.out.WriteByte('\n')
					}
					sc.out.WriteString("  " + s)
				}
			}
		case "reload", "reconnect":
			sc.eng.ReloadMCP(sc.ctx)
			sc.out.WriteString(i18n.T("已重新加载 MCP 配置与插件清单。"))
		default:
			sc.out.WriteString(i18n.T("用法：/mcp [login <服务器> | reload]（无参数查看状态）"))
		}
	case "mcp-trust":
		action := ""
		if len(sc.args) > 0 {
			action = strings.ToLower(sc.args[0])
		}
		projectPlugins := plugins.PluginDirs(sc.eng.Cfg.DataDir, sc.eng.Cfg.Cwd)["project"]
		switch action {
		case "confirm", "yes", "apply":
			trustedMCP := mcpext.TrustProject(sc.eng.Cfg)
			trustedPlugins, err := plugins.TrustProjectPlugins(sc.eng.Cfg.DataDir, projectPlugins)
			if err != nil {
				fmt.Fprintf(&sc.out, i18n.T("信任项目插件失败：%v"), err)
				return true, false
			}
			if trustedMCP || trustedPlugins {
				sc.eng.ReloadMCP(sc.ctx)
				if trustedMCP {
					sc.out.WriteString(i18n.T("已信任项目 .forge/mcp.json。"))
				}
				if trustedPlugins {
					if trustedMCP {
						sc.out.WriteByte('\n')
					}
					sc.out.WriteString(i18n.T("已按 SHA-256 信任项目 .forge/plugins（记录/清单/技能/命令/脚本全部纳入，内容变更后信任自动失效）。"))
				}
				sc.out.WriteString(i18n.T("已重新连接 MCP。"))
			} else {
				sc.out.WriteString(i18n.T("没有待信任的项目 MCP 配置或插件清单。"))
			}
		default:
			var lines []string
			if notice := mcpext.PendingProjectNotice(sc.eng.Cfg); notice != "" {
				lines = append(lines, strings.Split(notice, "\n")...)
			}
			lines = append(lines, plugins.ProjectPluginPreview(sc.eng.Cfg.DataDir, projectPlugins)...)
			if len(lines) == 0 {
				sc.out.WriteString(i18n.T("没有待信任的项目 MCP 配置或插件清单。"))
				return true, false
			}
			sc.out.WriteString(i18n.T("即将信任以下项目配置（确认前不会加载/执行）："))
			for _, line := range lines {
				sc.out.WriteString("\n  " + line)
			}
			if !mcpext.ProjectTrusted(sc.eng.Cfg) {
				sc.out.WriteString(i18n.T("\n  项目 .forge/mcp.json 尚未信任"))
			}
			sc.out.WriteString(i18n.T("\n\n确认请运行：/mcp-trust confirm（查看用 /mcp-trust show）"))
		}
	case "hooks":
		pre, post := tools.LoadActiveHooks(sc.eng.Cfg)
		if notice := tools.PendingHooksNotice(sc.eng.Cfg); notice != "" {
			sc.out.WriteString(notice + "\n")
		}
		if len(pre) == 0 && len(post) == 0 {
			sc.out.WriteString(i18n.T("未启用任何工具钩子（配置路径：~/.forge/hooks.json 或 .forge/hooks.json）。"))
		} else {
			fmt.Fprintf(&sc.out, i18n.T("已启用钩子：PreToolUse=%d · PostToolUse=%d"), len(pre), len(post))
			for _, h := range pre {
				fmt.Fprintf(&sc.out, "\n  [Pre]  matcher=%q  cmd=%s", h.Matcher, h.Command)
			}
			for _, h := range post {
				fmt.Fprintf(&sc.out, "\n  [Post] matcher=%q  cmd=%s", h.Matcher, h.Command)
			}
		}
	case "hooks-trust":
		if tools.TrustProjectHooks(sc.eng.Cfg) {
			sc.out.WriteString(i18n.T("已按 SHA-256 信任项目 .forge/hooks.json（文件内容变更后信任将自动失效）。"))
		} else {
			sc.out.WriteString(i18n.T("没有待信任的项目 .forge/hooks.json 配置。"))
		}
	case "instructions-trust":
		if security.TrustProjectInstructions(sc.eng.Cfg) {
			_ = sc.eng.RebuildAgent()
			sc.out.WriteString(i18n.T("已按 SHA-256 信任项目指令文件（AGENTS.md / FORGE.md / CLAUDE.md）并刷新系统提示词。"))
		} else {
			sc.out.WriteString(i18n.T("没有待信任的项目指令文件。"))
		}
	case "audit":
		limit := 15
		if len(sc.args) > 0 {
			if n, err := strconv.Atoi(sc.args[0]); err == nil && n > 0 && n <= 100 {
				limit = n
			}
		}
		if sc.eng.Audit == nil || sc.eng.Audit.Path() == "" {
			sc.out.WriteString(i18n.T("当前未启用安全审计日志。"))
		} else if raw, err := os.ReadFile(sc.eng.Audit.Path()); err != nil {
			sc.out.WriteString(i18n.T("暂无审计记录（尚未执行工具调用）。"))
		} else {
			lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
			start := 0
			if len(lines) > limit {
				start = len(lines) - limit
			}
			fmt.Fprintf(&sc.out, i18n.T("最近 %d 条安全审计日志（%s）："), len(lines)-start, sc.eng.Audit.Path())
			for _, l := range lines[start:] {
				sc.out.WriteString("\n  " + l)
			}
		}
	case "wasm":
		_, pinned := security.LoadTrustedWASMKeys(sc.eng.Cfg.DataDir)
		if notice := security.PendingWASMNotice(sc.eng.Cfg.DataDir, filepath.Join(sc.eng.Cfg.Cwd, ".forge", "wasm")); notice != "" {
			sc.out.WriteString(notice + "\n")
		}
		if len(sc.eng.WASM.Tools) == 0 {
			fmt.Fprintf(&sc.out, i18n.T("未加载签名 WASM 工具（已钉扎公钥 %d 个；存放目录：.forge/wasm/*.wasm + .meta.json）。"), len(pinned))
		} else {
			fmt.Fprintf(&sc.out, i18n.T("已加载 WASM 工具（%d 个，已钉扎公钥 %d 个）："), len(sc.eng.WASM.Tools), len(pinned))
			for _, t := range sc.eng.WASM.Tools {
				fmt.Fprintf(&sc.out, "\n  %s - %s", t.Name(), t.Description())
			}
		}
	case "wasm-trust":
		wasmDir := filepath.Join(sc.eng.Cfg.Cwd, ".forge", "wasm")
		names, fps, err := security.TrustProjectWASMDir(sc.eng.Cfg.DataDir, wasmDir)
		if err != nil {
			fmt.Fprintf(&sc.out, i18n.T("信任 WASM 插件失败：%v"), err)
			return true, false
		}
		loaded, errs := sc.eng.ReloadWASM(sc.ctx)
		fmt.Fprintf(&sc.out, i18n.T("✓ 已验证签名并钉扎 %d 个公钥（%s），已加载 %d 个 WASM 工具：%s"),
			len(fps), strings.Join(fps, ", "), len(loaded), strings.Join(names, ", "))
		if len(errs) > 0 {
			fmt.Fprintf(&sc.out, i18n.T("\n[warn] 部分插件加载异常：%v"), errs)
		}
	default:
		return false, false
	}
	return true, false
}
