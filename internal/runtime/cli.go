package runtime

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
	"github.com/Mirelth/Mirelth-Forge/internal/mcpext"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
	synth "github.com/Mirelth/Mirelth-Synth/v8/synth/pkg"
)

const InteractiveHelp = `Forge · Powered by Mirelth-Synth v8.0 交互命令：
  /plan                       切换到 Plan（只读规划）模式
  /ask                        切换到 Ask（纯问答只读）模式
  /agent <预设>               切换顶层 Agent 预设（default / explore / worker / verifier）
  /build                      切换到 Build（可读写执行）模式
  /auto                       切换到 Auto（全自动免审批）模式
  /tree                       查看非线性会话分支树
  /fork <分支> [节点id]        从当前或指定节点分叉新分支
  /checkout <分支|节点>        切换活跃对话分支/节点
  /export [md|json] [路径]    导出当前分支对话（默认 Markdown，自动脱敏密钥）
  /resume [id|latest|all|search <词>] 列出/恢复历史会话；all 跨工作区，search 全文检索
  /undo [编号] [--keep-chat]   回滚快照（默认同步回退对话树，并保留原分支）
  /checkpoints                列出本会话快照
  /diff                       显示工作区彩色 git diff
  /allow [规则] [--save]       查看/新增授权规则（支持 allow:/ask:/deny: 与 web_fetch:<域名>）
  /deny <规则> [--block] [--save] 撤销授权规则，或新增拒绝黑名单规则
  /goal <目标> / /goal clear   设置会话目标；goal(check) 用独立评估器判定是否真正完成
  /progress [show|edit|done|archive] 查看/编辑/完成归档跨会话工作区进度账本（edit 在行模式调用 $VISUAL/$EDITOR）
  /queue <文本>              排队一条追问，本轮结束后自动发送
  /statusline compact|full   切换状态栏密度（compact 隐藏费用/思考强度）
  /theme mono|color          切换单色/彩色主题
  /hotkeys                   查看快捷键
  /memory [add|global|clear|auto] 查看或管理跨会话持久记忆；auto on|off 切换自动提取
  /at <关键词>                 模糊补全工作区文件（对话中可直接输入 @路径 自动展开）
  /image <图片路径>            挂载多模态图片到下一条消息（也支持 @shot.png）
  /mcp [login <服务器> | reload] / /mcp-trust [confirm] 查看/登录/重载 MCP；预览并信任项目配置
  /plugins [install <目录>]    查看/安装统一清单插件并显示 official/custom/local 信任等级
  /hooks / /hooks-trust       查看或信任项目级 .forge/hooks.json（PreToolUse / PostToolUse）
  /skills [init|show]         查看/安装内置 Agent Skills（init 支持 --project / --force）
  /lsp                        查看支持的多语言常驻 LSP（TS/JS/Py/Go/Rust）
  /wasm / /wasm-trust         查看或信任钉扎 .forge/wasm/ 下的 Ed25519 签名 WASM 插件
  /agents                     列出内置与自定义子代理角色（.forge/agents/*.md）
  /tools [defer|full]         查看或切换延迟加载工具（Ctrl+F 快捷切换）
  /colony <目标>              启动蚁群多子代理协作（规划→并行执行→交叉审查→交付；别名 /ants、/team）
  /colony board               查看蚁群实时状态与共享消息板（别名 /ants board、/team board）
  /colony apply <成员>        将隔离 Worktree 子代理的改动经快照保护后合回主工作区
  /debate <议题>              启动 Synth v8.0 多代理正反辩论论证架构决策
  /setup                      打开环境配置向导（服务商 / API Key / 地址 / 上下文长度 / 思考强度）
  /thinking [off|low|medium|high] 查看或切换思考强度
  /context [32k|64k|128k|200k|1M] 查看或设置上下文长度
  /model [名称]                查看或切换模型
  /models [服务商]             查看内置模型目录与 Token/Cache 定价
  /provider <名称>             切换模型商（12+ Synth Provider）
  /trace [条数]               查看最近的本地 trace（延迟/状态/错误，自动脱敏）
  /telemetry [on|off]         本地匿名计数遥测（默认关闭，绝不上传）
  /language [zh|en|auto]      切换界面语言（立即生效并记住选择）
  /clear                      清空屏幕对话视图（保留后台会话树）
  /quit                       退出`

func RunInteractive(ctx context.Context, cfg config.Config, initialPrompt string, initialImages []string) int {
	eng, err := NewEngine(ctx, cfg, EngineOptions{
		Confirm: PromptInteractiveConfirm(os.Stdin, os.Stderr),
		AskUser: tools.PromptAskUser(os.Stdin, os.Stderr),
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, i18n.T("启动失败：%v\n"), err)
		return 1
	}
	defer eng.Close()
	eng.SetProgressEditLauncher(launchProgressEditor)

	fmt.Printf(i18n.T("\x1b[1mForge · Powered by Mirelth-Synth %s\x1b[0m · %s / %s · 模式: \x1b[36m%s\x1b[0m · 会话: %s\n"),
		synth.Version, eng.Cfg.Provider, eng.Cfg.Model, eng.Cfg.Mode, eng.Tree.ID)
	fmt.Printf(i18n.T("工作目录: %s（输入 /help 查看全部命令，支持 @文件 模糊引用）\n"), eng.Cfg.Cwd)
	if w := config.Warning(eng.Cfg); w != "" {
		fmt.Fprintf(os.Stderr, "\x1b[33m[warn] %s\x1b[0m\n", w)
	}
	if notice := mcpext.PendingProjectNotice(eng.Cfg); notice != "" {
		fmt.Fprintf(os.Stderr, i18n.T("\x1b[33m[mcp] %s（可用 /mcp-trust 信任）\x1b[0m\n"), notice)
	}
	if wnotice := security.PendingWASMNotice(eng.Cfg.DataDir, filepath.Join(eng.Cfg.Cwd, ".forge", "wasm")); wnotice != "" {
		fmt.Fprintf(os.Stderr, "\x1b[33m[wasm] %s\x1b[0m\n", wnotice)
	}

	pendingImages := append([]string(nil), initialImages...)
	runInput := func(text string) bool {
		out, err := eng.RunTurn(config.WithLiveStream(ctx, true), text, pendingImages,
			func(tok string) { fmt.Print(tok) },
			func(th string) { fmt.Fprintf(os.Stderr, "\x1b[90m[thought] %s\x1b[0m", th) },
			func(kind, info string) {
				if kind == "call" {
					fmt.Fprintf(os.Stderr, "\n\x1b[36m[tool] %s\x1b[0m\n", info)
				}
			},
		)
		pendingImages = nil
		fmt.Println()
		if out != nil {
			for _, w := range out.Warnings {
				fmt.Fprintf(os.Stderr, "\x1b[33m[ref] %s\x1b[0m\n", w)
			}
			if out.SnapshotID > 0 {
				fmt.Fprintf(os.Stderr, i18n.T("\x1b[90m✓ 已建快照 #%d（/undo %d 可回滚文件与对话）\x1b[0m\n"), out.SnapshotID, out.SnapshotID)
			}
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "\x1b[31m[error] %v\x1b[0m\n", err)
			return false
		}
		return true
	}

	lastTurnOK := true
	// runIdle consumes finished background tasks and due cron prompts at a
	// prompt boundary. It only runs on a terminal: piped runs keep the
	// notifications queued and RunTurn injects them into the next turn.
	runIdle := func() {
		if !InteractiveStdin() || !CanRunIdleTurn(eng, lastTurnOK, len(pendingImages)) {
			return
		}
		RunIdleTurns(eng, func(prompt string) bool {
			lastTurnOK = runInput(prompt)
			return lastTurnOK
		}, func(text string) {
			if text != "" {
				fmt.Fprintf(os.Stderr, "\x1b[90m%s\x1b[0m\n", text)
			}
		})
	}

	if strings.TrimSpace(initialPrompt) != "" {
		lastTurnOK = runInput(initialPrompt)
	}

	sc := bufio.NewScanner(os.Stdin)
	sc.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for {
		// The REPL is synchronous here, so the idle check never preempts a
		// user who is still typing.
		runIdle()
		fmt.Printf("\n\x1b[36mforge[%s|%s]>\x1b[0m ", eng.Cfg.Mode, eng.Tree.CurrentBranch)
		if !sc.Scan() {
			break
		}
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "!") {
			cmdText := strings.TrimSpace(strings.TrimPrefix(line, "!"))
			if cmdText != "" {
				fmt.Println(RunQuickShell(ctx, eng, cmdText))
			}
			continue
		}
		if strings.HasPrefix(line, "/") {
			if cmdSpec, expanded, ok := ExpandCustomCommand(eng.Cfg.Cwd, eng.Cfg.DataDir, line); ok {
				fmt.Printf("\x1b[90m[command /%s (%s)]\x1b[0m\n", cmdSpec.Name, cmdSpec.Source)
				lastTurnOK = runInput(expanded)
				continue
			}
			out, quit := ExecuteSlash(ctx, eng, line, &pendingImages)
			if out != "" {
				fmt.Println(out)
			}
			if quit {
				break
			}
			continue
		}
		lastTurnOK = runInput(line)
	}
	return 0
}
