package tui

import (
	"strings"

	fctx "github.com/Mirelth/Mirelth-Forge/internal/context"
	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
)

type CompletionItem struct {
	Insert string
	Label  string
	Detail string
}

var SlashCatalog = []CompletionItem{
	{Insert: "/colony", Label: "/colony <目标|board|apply|steer|retry>", Detail: "启动蚁群多子代理协作、查看看板、合回改动、注入纠偏或断点重试（别名 /ants、/team）"},
	{Insert: "/ants", Label: "/ants <目标|board|apply>", Detail: "Colony 蚁群命令别名（同 /colony）"},
	{Insert: "/team", Label: "/team <目标|board|apply|steer|retry>", Detail: "启动蚁群多子代理协作、查看看板、合回改动、注入纠偏或断点重试（别名 /colony、/ants）"},
	{Insert: "/worktree", Label: "/worktree [list|create|switch|cleanup]", Detail: "Worktree 管理面板：列表、创建、切换、清理（退出时询问保留或删除）"},
	{Insert: "/agents", Label: "/agents", Detail: "列出内置与 .forge/agents/*.md 自定义子代理角色"},
	{Insert: "/agent", Label: "/agent [预设]", Detail: "切换顶层 Agent 预设（default / explore / worker / verifier）"},
	{Insert: "/tools", Label: "/tools [defer|full]", Detail: "查看或切换延迟加载工具（Ctrl+F 快捷切换）"},
	{Insert: "/debate", Label: "/debate <议题>", Detail: "启动 Synth v8.0 多代理正反辩论架构方案"},
	{Insert: "/setup", Label: "/setup", Detail: "打开环境引导向导（API Key / 地址 / 上下文长度 / 思考强度）"},
	{Insert: "/thinking", Label: "/thinking <级别>", Detail: "切换思考强度（off / low / medium / high）"},
	{Insert: "/context", Label: "/context <长度>", Detail: "设置上下文长度（32k / 64k / 128k / 200k / 1M）"},
	{Insert: "/compact", Label: "/compact [重点]", Detail: "语义压缩早期对话，释放上下文窗口（保留原分支）"},
	{Insert: "/cost", Label: "/cost", Detail: "查看本会话 Token 用量、上下文占比与估算费用"},
	{Insert: "/resume", Label: "/resume [id|latest]", Detail: "列出或恢复历史会话（亦支持 forge -c / --resume）"},
	{Insert: "/tasks", Label: "/tasks [output|kill]", Detail: "查看、读取日志或终止后台 shell 任务"},
	{Insert: "/todo", Label: "/todo", Detail: "打开交互式任务步骤清单面板（快捷键 Alt+T）"},
	{Insert: "/progress", Label: "/progress [show|edit|done|archive]", Detail: "查看、编辑或完成归档跨会话工作区进度账本"},
	{Insert: "/copy", Label: "/copy", Detail: "复制最新一条助手回复到剪贴板（快捷键 Ctrl+Y）"},
	{Insert: "/commands", Label: "/commands", Detail: "查看 .forge/commands/*.md 自定义模板命令"},
	{Insert: "/plan", Label: "/plan", Detail: "切换到 Plan（只读规划，拦截写操作）"},
	{Insert: "/ask", Label: "/ask", Detail: "切换到 Ask（纯问答只读，拦截写操作）"},
	{Insert: "/build", Label: "/build", Detail: "切换到 Build（可读写执行并自动建快照）"},
	{Insert: "/auto", Label: "/auto", Detail: "切换到 Auto（全自动免审批，首次需确认）"},
	{Insert: "/tree", Label: "/tree", Detail: "查看非线性会话分支树"},
	{Insert: "/fork", Label: "/fork <分支> [节点]", Detail: "从当前或指定节点分叉新分支"},
	{Insert: "/checkout", Label: "/checkout <分支|节点>", Detail: "切换活跃对话分支或节点"},
	{Insert: "/undo", Label: "/undo [编号]", Detail: "回滚工作区快照并同步回退对话树"},
	{Insert: "/checkpoints", Label: "/checkpoints", Detail: "列出本会话全部快照检查点"},
	{Insert: "/diff", Label: "/diff", Detail: "查看工作区未提交的彩色 Git Diff"},
	{Insert: "/allow", Label: "/allow [规则] [--save]", Detail: "查看或新增工具授权规则（支持 allow:/ask:/deny:）"},
	{Insert: "/deny", Label: "/deny <规则> [--block]", Detail: "撤销授权规则或加入拒绝黑名单"},
	{Insert: "/goal", Label: "/goal [目标|clear]", Detail: "设置会话目标并用独立评估器判定完成"},
	{Insert: "/queue", Label: "/queue [文本|pop|clear]", Detail: "排队追问、拉回编辑或清空队列"},
	{Insert: "/find", Label: "/find [关键词]", Detail: "在当前对话中搜索并跳转高亮（快捷键 Ctrl+S）"},
	{Insert: "/retry", Label: "/retry", Detail: "重试最近失败的请求（保留原图片附件）"},
	{Insert: "/statusline", Label: "/statusline [compact|full]", Detail: "切换状态栏密度"},
	{Insert: "/theme", Label: "/theme [mono|color]", Detail: "切换颜色/单色主题"},
	{Insert: "/hotkeys", Label: "/hotkeys", Detail: "查看快捷键"},
	{Insert: "/keybindings", Label: "/keybindings [init]", Detail: "查看或生成自定义快捷键配置（keybindings.json）"},
	{Insert: "/reload", Label: "/reload", Detail: "热重载 keybindings.json 与代理配置"},
	{Insert: "/memory", Label: "/memory [add|global|clear]", Detail: "查看或管理跨会话持久记忆 (MEMORY.md)"},
	{Insert: "/at", Label: "/at <关键词>", Detail: "模糊检索工作区文件路径"},
	{Insert: "/image", Label: "/image <图片路径>", Detail: "挂载 png/jpg/webp/gif 到下条消息"},
	{Insert: "/paste", Label: "/paste", Detail: "从系统剪贴板直接粘贴截图到待发送队列"},
	{Insert: "/editor", Label: "/editor", Detail: "唤起外部 $EDITOR 编写长提示词并载入"},
	{Insert: "/mouse", Label: "/mouse", Detail: "切换鼠标滚轮捕获 / 终端原生划选复制"},
	{Insert: "/mcp", Label: "/mcp", Detail: "查看 MCP 服务器与 tools/resources/prompts"},
	{Insert: "/mcp-trust", Label: "/mcp-trust", Detail: "信任项目 .forge/mcp.json 并重连"},
	{Insert: "/hooks", Label: "/hooks", Detail: "查看 PreToolUse / PostToolUse 工具钩子"},
	{Insert: "/hooks-trust", Label: "/hooks-trust", Detail: "按 SHA-256 信任项目 .forge/hooks.json"},
	{Insert: "/instructions-trust", Label: "/instructions-trust", Detail: "按 SHA-256 信任项目 AGENTS.md/CLAUDE.md 指令文件"},
	{Insert: "/audit", Label: "/audit [条数]", Detail: "查看最近工具调用安全审计日志（audit.jsonl）"},
	{Insert: "/permissions", Label: "/permissions [suggest]", Detail: "查看高频手动放行并一键生成最小权限 Allow 规则建议"},
	{Insert: "/digest", Label: "/digest [list|approve|rollback]", Detail: "查看、批准合并或回滚 Morning Digest 待审队列"},
	{Insert: "/distill", Label: "/distill [--apply]", Detail: "运行失败轨迹蒸馏门禁（默认 dry-run）"},
	{Insert: "/gc", Label: "/gc [--older-than 7d]", Detail: "清理过期 worktree、终态 mission 与已完成 DAG"},
	{Insert: "/doctor", Label: "/doctor", Detail: "本地环境体检（模型配置/沙箱/Git/MCP/LSP/Digest 队列）"},
	{Insert: "/export", Label: "/export [md|json] [路径]", Detail: "导出当前分支对话（默认 Markdown，自动脱敏）"},
	{Insert: "/plugins", Label: "/plugins [install <目录>]", Detail: "查看或安装统一清单插件并显示信任等级"},
	{Insert: "/trace", Label: "/trace [条数]", Detail: "查看最近本地 trace（延迟/状态/错误，自动脱敏）"},
	{Insert: "/telemetry", Label: "/telemetry [on|off]", Detail: "本地匿名计数遥测（默认关闭，绝不上传）"},
	{Insert: "/usage", Label: "/usage", Detail: "查看本会话 Token 与费用用量快照"},
	{Insert: "/feedback", Label: "/feedback <good|bad> [备注]", Detail: "记录人工评估反馈并脱敏导出为评测用例草稿"},
	{Insert: "/skills", Label: "/skills", Detail: "查看已发现的 Agent Skills（use_skill）"},
	{Insert: "/lsp", Label: "/lsp", Detail: "查看常驻多语言 LSP 支持矩阵"},
	{Insert: "/wasm", Label: "/wasm", Detail: "查看 Ed25519 签名 WASM 沙箱插件"},
	{Insert: "/wasm-trust", Label: "/wasm-trust", Detail: "验签并钉扎项目 .forge/wasm/ 插件公钥"},
	{Insert: "/model", Label: "/model [名称]", Detail: "查看或切换模型名"},
	{Insert: "/models", Label: "/models [服务商]", Detail: "查看内置模型目录、上下文与价格"},
	{Insert: "/provider", Label: "/provider <名称>", Detail: "切换 Synth LLM 服务商"},
	{Insert: "/clear", Label: "/clear", Detail: "清空屏幕对话视图（保留会话树）"},
	{Insert: "/language", Label: "/language [zh|en]", Detail: "切换界面语言（zh / en），立即生效并记住选择"},
	{Insert: "/help", Label: "/help", Detail: "显示全部斜杠命令与快捷键"},
	{Insert: "/quit", Label: "/quit", Detail: "退出 Forge"},
}

// ComputeCompletions computes `/` slash or `@path` candidates for the current cursor.
func ComputeCompletions(cwd string, ed *InputEditor) (kind string, items []CompletionItem) {
	return ComputeCompletionsWithExtras(cwd, ed, nil)
}

// ComputeCompletionsWithExtras computes `/` slash (merging built-in catalog with
// dynamic custom commands and MCP prompts) or `@path` candidates for the current cursor.
func ComputeCompletionsWithExtras(cwd string, ed *InputEditor, extraSlash []CompletionItem) (kind string, items []CompletionItem) {
	if ed == nil {
		return "", nil
	}
	if prefix, ok := ed.ActiveSlashPrefix(); ok {
		low := strings.ToLower(prefix)
		query := strings.TrimPrefix(low, "/")
		seen := map[string]bool{}
		all := make([]CompletionItem, 0, len(SlashCatalog)+len(extraSlash))
		for _, item := range SlashCatalog {
			key := strings.ToLower(item.Insert)
			if seen[key] {
				continue
			}
			seen[key] = true
			item.Label = i18n.T(item.Label)
			item.Detail = i18n.T(item.Detail)
			all = append(all, item)
		}
		for _, item := range extraSlash {
			key := strings.ToLower(item.Insert)
			if !seen[key] {
				seen[key] = true
				all = append(all, item)
			}
		}
		if query == "" {
			return "slash", all
		}
		var tier1, tier2, tier3 []CompletionItem
		for _, item := range all {
			insLow := strings.ToLower(item.Insert)
			labelLow := strings.ToLower(item.Label)
			detailLow := strings.ToLower(item.Detail)
			switch {
			case strings.HasPrefix(insLow, low):
				tier1 = append(tier1, item)
			case strings.Contains(insLow, query) || strings.Contains(labelLow, query):
				tier2 = append(tier2, item)
			case strings.Contains(detailLow, query):
				tier3 = append(tier3, item)
			}
		}
		items = make([]CompletionItem, 0, len(tier1)+len(tier2)+len(tier3))
		items = append(items, tier1...)
		items = append(items, tier2...)
		items = append(items, tier3...)
		return "slash", items
	}
	if query, _, _, ok := ed.ActiveAtToken(); ok && cwd != "" {
		hits := fctx.Complete(cwd, query, 8)
		for _, h := range hits {
			tag := "[file]"
			if strings.HasSuffix(h, "/") {
				tag = "[dir]"
			} else if fctx.IsImageExt(h) {
				tag = "[img]"
			}
			items = append(items, CompletionItem{
				Insert: h,
				Label:  "@" + h,
				Detail: tag,
			})
		}
		return "at", items
	}
	return "", nil
}
