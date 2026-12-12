package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	goruntime "runtime"
	"strconv"
	"strings"
	"time"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/eval"
	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
	"github.com/Mirelth/Mirelth-Forge/internal/mcpext"
	"github.com/Mirelth/Mirelth-Forge/internal/media"
	"github.com/Mirelth/Mirelth-Forge/internal/plugins"
	"github.com/Mirelth/Mirelth-Forge/internal/runtime"
	"github.com/Mirelth/Mirelth-Forge/internal/security"
	"github.com/Mirelth/Mirelth-Forge/internal/telemetry"
	"github.com/Mirelth/Mirelth-Forge/internal/tools"
	"github.com/Mirelth/Mirelth-Forge/internal/tui"
	"github.com/Mirelth/Mirelth-Forge/internal/upgrade"
	forgeversion "github.com/Mirelth/Mirelth-Forge/internal/version"
)

// version can be overridden at link time via -ldflags "-X main.version=X.Y.Z".
var version = "0.7.0"

func init() {
	// Propagate the link-time version into runtime packages (ACP, MCP, HTTP
	// user agents) so metadata never disagrees with --version.
	forgeversion.Set(version)
}

const synthVersionLabel = "Mirelth-Synth v8.0"

const helpText = `Forge · Powered by Mirelth-Synth v8.0（零 CGO 单二进制终端 AI 编程助手）

用法：
  forge                          启动全屏终端 TUI（支持 @文件 补全、/ 命令、Plan/Build 切换、Diff 弹窗）
  forge "问题"                   带初始问题启动全屏 TUI
  forge --no-tui                 使用轻量行式 REPL 交互模式
  forge run "问题"               单次非交互执行（适合脚本/管道）
  forge -p "问题"                同 run（-p 无文本时从 stdin 读取）
  forge --serve-agui :8090       启动标准 AG-UI SSE HTTP 服务
  forge models [关键词]          查询 models.dev 模型目录（--provider 过滤，--limit 控制条数）
  forge skills [list|init|show]  查看或安装内置技能库（init 支持 --project / --force）
  forge mcp serve                以 MCP stdio server 暴露 Forge 工具（配合 --yes 允许写操作）
  forge mcp auth <服务器>        对 HTTP MCP 服务器执行 OAuth 2.1 + PKCE 授权并保存 token
  forge media image <提示词>     调用 OpenAI 兼容图片接口生成图片（--size / --out）
  forge media transcribe <音频>  调用 Whisper 兼容接口转写音频（--language / --out）
  forge upgrade [--check]        检查并安装最新版本（--check 仅检查；安装需 --yes）
  forge plugin list|search|install|update|remove  签名 WASM 插件（search/update 需 --index）
  forge telemetry [status|on|off|export]  本地匿名遥测（默认关闭，绝不上传）
  forge language [zh|en|auto]     切换界面语言（立即生效并记住选择）

全屏 TUI 快捷键：
  Ctrl+G / /setup  打开环境配置向导（服务商 / API Key / 接口地址 / 上下文长度 / 思考强度）
  Tab / ↑ / ↓      自动补全 @文件、@目录、@图片 与 /斜杠命令
  Ctrl+P           快速切换 Plan（只读规划） / Build（可读写）模式（无弹窗时 Shift+Tab 同效）
  Ctrl+T           展开 / 收起模型思考过程
  PgUp / PgDn      滚动历史对话（支持鼠标滚轮，End 回到最新）
  Ctrl+C / Esc     中止当前推理或关闭引导卡片；空闲时双击 Ctrl+C 或 Ctrl+D 退出

参数：
  --provider <名称>        openai / anthropic / gemini / deepseek / qwen / glm / ollama / mistral / cohere / demo
  --model <名称>           模型名
  --limit <数量>           forge models 显示的条数（默认 50；0 表示全部）
  --base-url <URL>         接口地址
  --context-length <长度>  上下文窗口长度（如 32k / 64k / 128k / 200k / 1M）
  --max-turns <数量>        单回合最大 LLM 轮数（默认 32，1..500；亦可 FORGE_MAX_TURNS / config.json maxTurns）
  --defer-tools            只注入核心工具，其余用 tool_search 按需启用（省 schema token；FORGE_DEFER_TOOLS=1 亦可）
  --run-code               启用 run_code 工具（python/node/bash 脚本一次完成多步；FORGE_RUN_CODE=1 亦可）
  --goal-continue <N>      目标未达成时自动续轮上限 0..5（默认 0；配合 /goal 或 goal 工具）
  --thinking <强度>        思考强度：off / low / medium（默认）/ high
  --setup                  启动全屏 TUI 并立即打开环境配置向导
  --cwd <目录>             工作目录（文件沙箱根目录）
  --mode <模式>        build（默认）| plan（只读规划）
  --agent <预设>       default（默认）| explore（只读）| worker | verifier
  --approval <模式>    all | writes（默认）| never
  --computer-use       启用桌面控制工具（截屏 / 鼠标 / 键盘；首次使用需本会话授权）
  --browser            启用无头浏览器工具（公网 http/https，内网地址自动拦截）
  --computer-use-scope <范围>      capture（仅截屏/枚举）| control（+鼠标）| full（默认，+键盘）
  --computer-use-confirm <模式>    session（默认，一次授权）| always（每次动作都确认）
  --image <路径>       附加图片（可多次传入，支持 png/jpg/webp/gif）
  -c, --continue       恢复当前目录最近一次历史会话
  --resume [会话ID]    恢复指定历史会话（不传 ID 则恢复最近会话）
  --no-tui             禁用全屏 TUI，使用传统行式 REPL
  -y, --yes            自动批准所有工具调用
  -p, --print          强制非交互输出
  --serve-agui <地址>  启动 AG-UI SSE 服务（例如 127.0.0.1:8090）
  --agui-token <令牌>  为 AG-UI 服务设置 Bearer 鉴权令牌（亦可读 FORGE_AGUI_TOKEN）
  --rpc                    启动无头 JSON-RPC 2.0 Stdio 服务（供编辑器/脚本嵌入）
  --acp                    启动标准 ACP（Agent Client Protocol）Stdio 服务（适配 Zed/JetBrains）
  --eval                   运行内置 Coding Eval 基准评测并输出报告（含 Pass@1/token/费用/轨迹指标）
  --eval-suite <套件>      选择评测套件：smoke（默认）| coding | security | realworld | all
  --eval-case <用例ID>     只运行指定评测用例（可多次使用最后一个生效）
  --eval-workers <数量>    Eval 并发工作数（默认 4）
  --eval-judge             启用 LLM-as-a-Judge 裁判对评测输出进行 1-5 分 Rubric 打分
  --eval-json <路径>       将 Eval 评测结果导出为 JSON 文件
  --eval-compare <A> <B>   对比两份 Eval JSON 报告并输出回归 Diff（有回归时退出码非 0）
  --debug-log <路径>       将内部调试日志写入指定文件（默认静默，不输出到 stderr）
  --selftest           运行离线自检（零网络、零密钥）
  --check              配合 forge upgrade：仅检查是否有新版本
  --project            配合 forge skills init：安装到当前项目 .forge/skills
  --force              配合 forge skills init：覆盖已存在的同名技能
  --out <路径>         配合 forge media / telemetry export：输出文件路径
  --size <尺寸>        配合 forge media image：例如 1024x1024
  --language <语言>    配合 forge media transcribe：例如 zh / en
  --index <地址|文件>  配合 forge plugin：签名插件索引
  --key <base64>       配合 forge plugin：索引 Ed25519 公钥（32 字节 base64）
  --trust              配合 forge plugin install：钉扎索引公钥并允许加载
  -h, --help           显示帮助
  -v, --version        显示版本`

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	var ov config.Overrides
	var printMode bool
	var noTUI bool
	var openSetup bool
	var selftest bool
	var rpcMode bool
	var acpMode bool
	var evalMode bool
	var evalSuite string
	var evalWorkers = 4
	var evalJudge bool
	var evalJSON string
	var evalCase string
	var evalCompare [2]string
	var serveAGUI string
	var aguiToken string
	var debugLogPath string
	var images []string
	var modelsLimit = 50
	var upgradeCheck bool
	var skillsProject bool
	var skillsForce bool
	var mediaOut string
	var mediaSize string
	var mediaLanguage string
	var pluginIndex string
	var pluginKey string
	var pluginTrust bool
	var positional []string

	take := func(i int, flag string) (string, int, error) {
		if idx := strings.IndexByte(flag, '='); idx >= 0 {
			return flag[idx+1:], i, nil
		}
		if i+1 >= len(args) || strings.HasPrefix(args[i+1], "-") {
			return "", i, fmt.Errorf("参数 %s 缺少值", flag)
		}
		return args[i+1], i + 1, nil
	}

	for i := 0; i < len(args); i++ {
		arg := args[i]
		flag := strings.SplitN(arg, "=", 2)[0]
		switch flag {
		case "-h", "--help":
			fmt.Println(helpText)
			return 0
		case "-v", "--version":
			fmt.Printf("forge %s (Powered by %s)\n", version, synthVersionLabel)
			return 0
		case "--selftest":
			selftest = true
		case "--check":
			upgradeCheck = true
		case "--project":
			skillsProject = true
		case "--force":
			skillsForce = true
		case "--index":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			pluginIndex, i = v, ni
		case "--key":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			pluginKey, i = v, ni
		case "--trust":
			pluginTrust = true
		case "--out":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			mediaOut, i = v, ni
		case "--size":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			mediaSize, i = v, ni
		case "--language":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			mediaLanguage, i = v, ni
		case "--rpc":
			rpcMode = true
		case "--acp":
			acpMode = true
		case "--eval":
			evalMode = true
		case "--eval-judge":
			evalJudge = true
		case "--eval-workers":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			var n int
			if _, serr := fmt.Sscanf(v, "%d", &n); serr != nil || n < 1 || n > 16 {
				fmt.Fprintf(os.Stderr, "无效的 --eval-workers: %s（支持 1..16）\n", v)
				return 1
			}
			evalWorkers, i = n, ni
		case "--eval-suite":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			evalSuite, i = v, ni
		case "--eval-case":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			evalCase, i = v, ni
		case "--eval-json":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			evalJSON, i = v, ni
		case "--eval-compare":
			if i+2 >= len(args) {
				fmt.Fprintln(os.Stderr, "参数 --eval-compare 需要两个 JSON 文件路径：<baseline.json> <current.json>")
				return 1
			}
			evalCompare[0] = args[i+1]
			evalCompare[1] = args[i+2]
			i += 2
		case "--no-tui":
			noTUI = true
		case "-c", "--continue":
			ov.ResumeSession = "latest"
		case "--resume":
			if idx := strings.IndexByte(arg, '='); idx >= 0 {
				ov.ResumeSession = strings.TrimSpace(arg[idx+1:])
				if ov.ResumeSession == "" {
					ov.ResumeSession = "latest"
				}
			} else if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				ov.ResumeSession = strings.TrimSpace(args[i+1])
				i++
			} else {
				ov.ResumeSession = "latest"
			}
		case "--setup":
			openSetup = true
		case "-y", "--yes":
			ov.Yes = true
		case "--print":
			printMode = true
		case "-p", "--prompt":
			printMode = true
			if idx := strings.IndexByte(arg, '='); idx >= 0 {
				positional = append(positional, arg[idx+1:])
			} else if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				positional = append(positional, args[i+1])
				i++
			}
		case "--provider":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			ov.Provider, i = v, ni
		case "--model":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			ov.Model, i = v, ni
		case "--base-url":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			ov.BaseURL, i = v, ni
		case "--context-length":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			n, ok := config.ParseContextLength(v)
			if !ok {
				fmt.Fprintf(os.Stderr, "无效的 --context-length: %s（示例：32k / 128k / 200k / 1M）\n", v)
				return 1
			}
			ov.ContextLength, i = n, ni
		case "--defer-tools":
			ov.DeferTools = true
		case "--run-code":
			ov.RunCode = true
		case "--goal-continue":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 || n > 5 {
				fmt.Fprintf(os.Stderr, "无效的 --goal-continue: %s（支持 0..5）\n", v)
				return 1
			}
			ov.GoalContinuations, i = n, ni
		case "--max-turns":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 || n > 500 {
				fmt.Fprintf(os.Stderr, "无效的 --max-turns: %s（支持 1..500）\n", v)
				return 1
			}
			ov.MaxTurns, i = n, ni
		case "--thinking":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			lvl, ok := config.ParseThinkingEffort(v)
			if !ok {
				fmt.Fprintf(os.Stderr, "无效的 --thinking: %s（支持 off / low / medium / high）\n", v)
				return 1
			}
			ov.ThinkingEffort, i = lvl, ni
		case "--cwd":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			ov.Cwd, i = v, ni
		case "--mode":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			if v != string(config.ModePlan) && v != string(config.ModeBuild) {
				fmt.Fprintf(os.Stderr, "无效的 --mode: %s（支持 plan / build）\n", v)
				return 1
			}
			ov.Mode, i = config.Mode(v), ni
		case "--agent":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			preset := config.NormalizeAgentPreset(v)
			if preset == "" {
				fmt.Fprintf(os.Stderr, "无效的 --agent: %s（支持 default / explore / worker / verifier）\n", v)
				return 1
			}
			ov.PromptAgent, i = preset, ni
		case "--approval":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			if v != "all" && v != "writes" && v != "never" {
				fmt.Fprintf(os.Stderr, "无效的 --approval: %s\n", v)
				return 1
			}
			ov.Approval, i = config.ApprovalMode(v), ni
		case "--computer-use":
			ov.ComputerUse = true
		case "--browser":
			ov.BrowserUse = true
		case "--computer-use-scope":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			scope := config.NormalizeComputerScope(v)
			if scope == "" {
				fmt.Fprintf(os.Stderr, "无效的 --computer-use-scope: %s（支持 capture / control / full）\n", v)
				return 1
			}
			ov.ComputerUseScope, i = scope, ni
		case "--computer-use-confirm":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			mode := config.NormalizeComputerConfirm(v)
			if mode == "" {
				fmt.Fprintf(os.Stderr, "无效的 --computer-use-confirm: %s（支持 session / always）\n", v)
				return 1
			}
			ov.ComputerUseConfirm, i = mode, ni
		case "--image":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			images = append(images, v)
			i = ni
		case "--serve-agui":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			serveAGUI, i = v, ni
		case "--agui-token":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			aguiToken, i = v, ni
		case "--limit":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			var n int
			if _, serr := fmt.Sscanf(v, "%d", &n); serr != nil || n < 0 {
				fmt.Fprintf(os.Stderr, "无效的 --limit: %s（需要 >= 0 的整数）\n", v)
				return 1
			}
			modelsLimit, i = n, ni
		case "--debug-log":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return 1
			}
			debugLogPath, i = v, ni
		default:
			if strings.HasPrefix(arg, "-") {
				fmt.Fprintf(os.Stderr, "未知参数: %s（输入 forge --help 查看用法）\n", arg)
				return 1
			}
			positional = append(positional, arg)
		}
	}

	logCleanup, logErr := runtime.ConfigureLogging(debugLogPath)
	if logErr != nil {
		fmt.Fprintf(os.Stderr, "初始化调试日志失败：%v\n", logErr)
		return 1
	}
	defer logCleanup()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	if selftest {
		return runtime.RunSelftest(ctx)
	}

	if len(positional) > 0 && positional[0] == "upgrade" {
		return runUpgrade(ctx, ov.Yes, upgradeCheck)
	}

	if len(positional) > 0 && positional[0] == "skills" {
		return runSkills(ov, positional[1:], skillsProject, skillsForce)
	}

	if len(positional) > 0 && positional[0] == "media" {
		return runMedia(ctx, positional[1:], mediaOut, mediaSize, mediaLanguage)
	}

	if len(positional) > 0 && positional[0] == "telemetry" {
		return runTelemetry(positional[1:], cliDataDir(ov), mediaOut, ov.Yes)
	}

	if len(positional) > 0 && positional[0] == "language" {
		return runLanguage(positional[1:], cliDataDir(ov))
	}

	if len(positional) > 0 && positional[0] == "plugin" {
		cwd := ov.Cwd
		if cwd == "" {
			cwd, _ = os.Getwd()
		}
		return runPlugin(ctx, positional[1:], cliDataDir(ov), cwd, pluginIndex, pluginKey, pluginTrust, skillsProject, skillsForce)
	}

	if len(positional) > 0 && positional[0] == "models" {
		args := positional[1:]
		// `forge models list` is accepted as the explicit list form.
		if len(args) > 0 && args[0] == "list" {
			args = args[1:]
		}
		query := strings.Join(args, " ")
		fmt.Println(config.FormatCatalog(query, ov.Provider, modelsLimit))
		return 0
	}

	if ov.Cwd != "" {
		if err := os.Chdir(ov.Cwd); err != nil {
			fmt.Fprintf(os.Stderr, "无法进入工作目录 %s：%v\n", ov.Cwd, err)
			return 1
		}
	}

	if evalCompare[0] != "" && evalCompare[1] != "" {
		baseRep, berr := eval.LoadSuiteReport(evalCompare[0])
		if berr != nil {
			fmt.Fprintf(os.Stderr, "读取 Baseline 报告失败：%v\n", berr)
			return 1
		}
		curRep, cerr := eval.LoadSuiteReport(evalCompare[1])
		if cerr != nil {
			fmt.Fprintf(os.Stderr, "读取 Current 报告失败：%v\n", cerr)
			return 1
		}
		cmp := eval.CompareReports(baseRep, curRep)
		fmt.Println(cmp.RenderMarkdown())
		if len(cmp.Regressions) > 0 {
			return 1
		}
		return 0
	}

	cfg := config.Load(ov)
	i18n.Init(cfg.DataDir)

	if len(positional) >= 2 && positional[0] == "mcp" {
		switch positional[1] {
		case "auth":
			if len(positional) < 3 {
				fmt.Fprintln(os.Stderr, "用法：forge mcp auth <服务器名称>（在 mcp.json 中配置 url 与 oauth）")
				return 1
			}
			if err := mcpext.RunOAuthFlow(ctx, cfg, positional[2], os.Stdout); err != nil {
				fmt.Fprintf(os.Stderr, "OAuth 授权失败：%v\n", err)
				return 1
			}
			return 0
		case "serve":
			return runtime.ServeMCP(ctx, cfg, ov.Yes)
		default:
			fmt.Fprintln(os.Stderr, "用法：forge mcp serve | forge mcp auth <服务器名称>")
			return 1
		}
	}

	if evalMode {
		suiteName, cases, serr := eval.SuiteByName(evalSuite)
		if serr != nil {
			fmt.Fprintln(os.Stderr, serr)
			return 1
		}
		if evalCase != "" {
			var filtered []eval.EvalCase
			for _, c := range cases {
				if c.ID == evalCase {
					filtered = append(filtered, c)
				}
			}
			if len(filtered) == 0 {
				fmt.Fprintf(os.Stderr, "未找到评测用例 %q\n", evalCase)
				return 1
			}
			cases = filtered
		}
		opts := eval.RunOptions{
			Concurrency: evalWorkers,
			Progress:    os.Stderr,
		}
		if evalJudge {
			if jp, jerr := config.BuildProvider(cfg); jerr == nil && jp != nil {
				opts.Judge = eval.NewLLMJudge(jp, cfg.Model)
			}
		}
		rep := eval.RunSuiteWithOptions(ctx, suiteName, cfg, cases, opts)
		fmt.Println(rep.RenderMarkdown())
		if evalJSON != "" {
			if raw, jerr := rep.MarshalJSONBytes(); jerr != nil {
				fmt.Fprintf(os.Stderr, "序列化 Eval JSON 失败：%v\n", jerr)
				return 1
			} else if werr := os.WriteFile(evalJSON, append(raw, '\n'), 0o600); werr != nil {
				fmt.Fprintf(os.Stderr, "写入 Eval JSON 失败：%v\n", werr)
				return 1
			}
		}
		if rep.Passed < rep.Total {
			return 1
		}
		return 0
	}
	if rpcMode {
		return runtime.ServeRPCWithAskUser(ctx, cfg)
	}
	if acpMode {
		return runtime.ServeACP(ctx, cfg)
	}
	if serveAGUI != "" {
		return runtime.ServeAGUI(ctx, cfg, serveAGUI, aguiToken)
	}

	if len(positional) > 0 && positional[0] == "run" {
		positional = positional[1:]
		printMode = true
	}
	prompt := strings.TrimSpace(strings.Join(positional, " "))

	stat, _ := os.Stdin.Stat()
	isTTY := stat != nil && (stat.Mode()&os.ModeCharDevice) != 0

	// First-run opt-in question for the local-only telemetry counters. It is
	// only shown on an interactive terminal with no initial prompt, and the
	// answer is persisted either way so it is never asked twice.
	if isTTY && !printMode && prompt == "" && cfg.DataDir != "" {
		telemetry.AskFirstRun(os.Stdin, os.Stdout, cfg.DataDir)
	}

	if printMode || !isTTY {
		if prompt == "" && !isTTY {
			raw, _ := io.ReadAll(os.Stdin)
			prompt = strings.TrimSpace(string(raw))
		}
		if prompt == "" {
			fmt.Fprintln(os.Stderr, "非交互模式需要问题文本。用法见 forge --help")
			return 1
		}
		return runtime.RunOnce(ctx, cfg, prompt, images)
	}

	if noTUI {
		return runtime.RunInteractive(ctx, cfg, prompt, images)
	}
	return tui.Run(ctx, cfg, prompt, images, version, openSetup)
}

// runUpgrade implements `forge upgrade [--check] [--yes]`.
func runUpgrade(ctx context.Context, apply, checkOnly bool) int {
	current := forgeversion.Get()
	client := &http.Client{
		Timeout: 45 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if !upgrade.HostAllowed(req.URL.Hostname()) {
				return fmt.Errorf("拒绝重定向到非 GitHub 主机：%s", req.URL.Hostname())
			}
			if len(via) >= 5 {
				return errors.New("重定向次数过多")
			}
			return nil
		},
	}
	fmt.Printf("当前版本：%s\n", current)
	rel, newer, err := upgrade.Check(ctx, client, upgrade.DefaultAPIURL, current)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}
	fmt.Printf("最新版本：%s\n", rel.Version)
	if !newer {
		fmt.Println("已是最新版本。")
		return 0
	}
	if checkOnly {
		fmt.Println("发现新版本。运行 `forge upgrade --yes` 安装。")
		return 0
	}
	if !apply {
		fmt.Println("发现新版本。为避免意外替换，安装需要显式传入 --yes。")
		return 0
	}

	asset := upgrade.AssetName(rel.Version, goruntime.GOOS, goruntime.GOARCH)
	assetURL, ok := rel.Assets[asset]
	if !ok {
		fmt.Fprintf(os.Stderr, "该版本没有提供 %s 的构建产物（%s）。\n", goruntime.GOOS+"/"+goruntime.GOARCH, asset)
		return 1
	}
	sumsURL, ok := rel.Assets[upgrade.ChecksumAssetName()]
	if !ok {
		fmt.Fprintln(os.Stderr, "该版本缺少 SHA256SUMS.txt，已拒绝自动更新。")
		return 1
	}
	fmt.Printf("下载校验和与 %s …\n", asset)
	sumsRaw, err := upgrade.Download(ctx, client, sumsURL)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}
	sums, err := upgrade.ParseChecksums(sumsRaw)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}
	want, ok := sums[asset]
	if !ok {
		fmt.Fprintf(os.Stderr, "校验和文件中没有 %s，已拒绝更新。\n", asset)
		return 1
	}

	archive, err := upgrade.Download(ctx, client, assetURL)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}
	if err := upgrade.VerifyChecksum(archive, want); err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}
	bin, err := upgrade.ExtractBinary(asset, archive)
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}

	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintf(os.Stderr, "定位当前可执行文件失败：%v\n", err)
		return 1
	}
	if resolved, rerr := filepath.EvalSymlinks(exe); rerr == nil {
		exe = resolved
	}
	if err := upgrade.Install(exe, bin); err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}
	fmt.Printf("✓ 已更新到 %s：%s\n", rel.Version, exe)
	if goruntime.GOOS == "windows" {
		fmt.Println("请重新打开终端后再运行 forge；旧的 forge.exe.old 会在下次更新时清理。")
	}
	return 0
}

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

// runMedia implements `forge media image|transcribe`.
func runMedia(ctx context.Context, args []string, outPath, size, language string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "用法：forge media image <提示词> | forge media transcribe <音频文件>")
		return 1
	}
	sub := strings.ToLower(args[0])
	baseURL := firstEnv("FORGE_MEDIA_BASE_URL", media.DefaultBaseURL)
	apiKey := firstEnv("FORGE_MEDIA_API_KEY", os.Getenv("OPENAI_API_KEY"))
	client, err := media.New(media.Config{
		BaseURL:    baseURL,
		APIKey:     apiKey,
		Model:      os.Getenv("FORGE_MEDIA_MODEL"),
		AudioModel: os.Getenv("FORGE_MEDIA_AUDIO_MODEL"),
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "%v\n", err)
		return 1
	}

	switch sub {
	case "image", "img":
		prompt := strings.TrimSpace(strings.Join(args[1:], " "))
		if prompt == "" {
			fmt.Fprintln(os.Stderr, "用法：forge media image <提示词> [--size 1024x1024] [--out 文件]")
			return 1
		}
		results, err := client.GenerateImage(ctx, prompt, size, 1)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%v\n", err)
			return 1
		}
		for i, res := range results {
			data := res.Data
			if len(data) == 0 && res.URL != "" {
				data, err = downloadMedia(ctx, res.URL)
				if err != nil {
					fmt.Fprintf(os.Stderr, "下载图片失败：%v\n", err)
					return 1
				}
			}
			if outPath == "" {
				path, sum, serr := media.StoreImage(mediaDataDir(), data)
				if serr != nil {
					fmt.Fprintf(os.Stderr, "保存图片失败：%v\n", serr)
					return 1
				}
				fmt.Printf("✓ 已生成图片：%s（%d 字节；sha256=%s）\n", path, len(data), sum)
				continue
			}
			target := outPath
			if len(results) > 1 {
				ext := filepath.Ext(target)
				target = strings.TrimSuffix(target, ext) + fmt.Sprintf("-%d", i+1) + ext
			}
			if err := writeMediaFile(target, data); err != nil {
				fmt.Fprintf(os.Stderr, "%v\n", err)
				return 1
			}
			fmt.Printf("✓ 已生成图片：%s（%d 字节）\n", target, len(data))
		}
		if est := media.EstimateImageCostUSD(client.ImageModel(), size, len(results)); est > 0 {
			fmt.Printf("估算费用：$%.3f（按 %s %s × %d 估算，以服务商账单为准）\n", est, client.ImageModel(), size, len(results))
		}
		return 0
	case "transcribe", "asr":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "用法：forge media transcribe <音频文件> [--language zh] [--out 文件]")
			return 1
		}
		text, err := client.Transcribe(ctx, args[1], language)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%v\n", err)
			return 1
		}
		if outPath != "" {
			if err := writeMediaFile(outPath, []byte(text+"\n")); err != nil {
				fmt.Fprintf(os.Stderr, "%v\n", err)
				return 1
			}
			fmt.Printf("✓ 转写结果已写入 %s\n", outPath)
			return 0
		}
		fmt.Println(text)
		return 0
	default:
		fmt.Fprintln(os.Stderr, "用法：forge media image <提示词> | forge media transcribe <音频文件>")
		return 1
	}
}

func cliDataDir(ov config.Overrides) string {
	if v := strings.TrimSpace(ov.DataDir); v != "" {
		return v
	}
	if v := strings.TrimSpace(os.Getenv("FORGE_HOME")); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".forge"
	}
	return filepath.Join(home, ".forge")
}

// runPlugin implements `forge plugin list|search|install|update|remove|index`.
func runPlugin(ctx context.Context, args []string, dataDir, cwd, indexRef, keyB64 string, trust, project, force bool) int {
	sub := "list"
	if len(args) > 0 {
		sub = strings.ToLower(strings.TrimSpace(args[0]))
	}
	globalDir := filepath.Join(dataDir, "wasm")
	projectDir := filepath.Join(cwd, ".forge", "wasm")
	dest := globalDir
	if project {
		dest = projectDir
	}

	trusted, _ := security.LoadTrustedWASMKeys(dataDir)
	if strings.TrimSpace(keyB64) != "" {
		keys, err := plugins.TrustedKeysFromB64([]string{keyB64})
		if err != nil {
			fmt.Fprintf(os.Stderr, "%v\n", err)
			return 1
		}
		trusted = keys
	}

	switch sub {
	case "list":
		installed := plugins.ListInstalled(map[string]string{"global": globalDir, "project": projectDir})
		if len(installed) == 0 {
			fmt.Println("尚未安装插件。使用 `forge plugin install <名称> --index <索引地址> --key <公钥>` 安装。")
			return 0
		}
		for _, p := range installed {
			fmt.Printf("%-8s %-24s %-10s %s\n  %s\n", p.Scope, p.Name, p.Version, p.Fingerprint, p.Path)
		}
		return 0
	case "install":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "用法：forge plugin install <名称>[@版本] --index <索引地址|文件> [--key <公钥>] [--project] [--trust] [--force]")
			return 1
		}
		if strings.TrimSpace(indexRef) == "" {
			fmt.Fprintln(os.Stderr, "缺少 --index <插件索引地址|文件>")
			return 1
		}
		name, version := args[1], ""
		if i := strings.IndexByte(name, '@'); i > 0 {
			name, version = name[:i], name[i+1:]
		}
		res, err := plugins.Install(ctx, plugins.InstallOptions{
			IndexRef:    indexRef,
			Name:        name,
			Version:     version,
			PublicKey:   keyB64,
			TrustedKeys: trusted,
			DestDir:     dest,
			Force:       force,
		})
		if err != nil {
			fmt.Fprintf(os.Stderr, "安装失败：%v\n", err)
			return 1
		}
		fmt.Printf("✓ 已安装插件 %s@%s\n  文件：%s\n  公钥指纹：%s\n", res.Plugin, res.Version, res.WasmPath, res.Fingerprint)
		if trust {
			keys, kerr := plugins.TrustedKeysFromB64([]string{res.PublicKeyB64})
			if kerr != nil || len(keys) == 0 {
				fmt.Fprintf(os.Stderr, "钉扎公钥失败：%v\n", kerr)
				return 1
			}
			if _, serr := security.SaveTrustedWASMKey(dataDir, res.Plugin, keys[0]); serr != nil {
				fmt.Fprintf(os.Stderr, "钉扎公钥失败：%v\n", serr)
				return 1
			}
			fmt.Println("✓ 已将索引公钥钉扎到受信列表，重启 Forge 后生效")
		} else if project {
			fmt.Println("下一步：在会话中执行 /wasm-trust 钉扎并加载；未钉扎的插件不会被加载。")
		} else {
			fmt.Println("提示：插件尚未被信任。确认来源后重新安装并加 --trust 钉扎公钥，或使用项目目录 + /wasm-trust。")
		}
		return 0
	case "remove", "uninstall":
		if len(args) < 2 {
			fmt.Fprintln(os.Stderr, "用法：forge plugin remove <名称> [--project]")
			return 1
		}
		if err := plugins.Remove(dest, args[1]); err != nil {
			other := projectDir
			if project {
				other = globalDir
			}
			if err2 := plugins.Remove(other, args[1]); err2 != nil {
				fmt.Fprintf(os.Stderr, "%v\n", err)
				return 1
			}
			fmt.Printf("✓ 已从 %s 移除插件 %s\n", other, args[1])
			return 0
		}
		fmt.Printf("✓ 已从 %s 移除插件 %s\n", dest, args[1])
		return 0
	case "search":
		if strings.TrimSpace(indexRef) == "" {
			fmt.Fprintln(os.Stderr, "用法：forge plugin search [关键词] --index <索引地址|文件> [--key <公钥>]")
			return 1
		}
		if len(trusted) == 0 {
			fmt.Fprintln(os.Stderr, "没有受信的索引公钥：请用 --key 指定索引公钥")
			return 1
		}
		idx, err := plugins.LoadIndex(ctx, indexRef)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%v\n", err)
			return 1
		}
		verified := false
		for _, pub := range trusted {
			if plugins.VerifyIndex(idx, pub) == nil {
				verified = true
				break
			}
		}
		if !verified {
			fmt.Fprintln(os.Stderr, "插件索引验签失败：签名与所有受信公钥都不匹配")
			return 1
		}
		query := ""
		if len(args) > 1 {
			query = strings.ToLower(strings.TrimSpace(args[1]))
		}
		matches := 0
		for _, p := range idx.Plugins {
			if query != "" && !strings.Contains(strings.ToLower(p.Name), query) &&
				!strings.Contains(strings.ToLower(p.Description), query) {
				continue
			}
			ver := "-"
			if v, verr := plugins.LatestVersion(p); verr == nil {
				ver = v.Version
			}
			fmt.Printf("%-24s %-10s %s\n", p.Name, ver, p.Description)
			matches++
		}
		if matches == 0 {
			fmt.Println("没有匹配的插件。")
		}
		return 0
	case "update", "upgrade":
		if strings.TrimSpace(indexRef) == "" {
			fmt.Fprintln(os.Stderr, "用法：forge plugin update [名称] --index <索引地址|文件> [--key <公钥>] [--project]")
			return 1
		}
		if len(trusted) == 0 {
			fmt.Fprintln(os.Stderr, "没有受信的索引公钥：请用 --key 指定索引公钥")
			return 1
		}
		idx, err := plugins.LoadIndex(ctx, indexRef)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%v\n", err)
			return 1
		}
		verified := false
		for _, pub := range trusted {
			if plugins.VerifyIndex(idx, pub) == nil {
				verified = true
				break
			}
		}
		if !verified {
			fmt.Fprintln(os.Stderr, "插件索引验签失败：签名与所有受信公钥都不匹配")
			return 1
		}
		want := ""
		if len(args) > 1 {
			want = strings.TrimSpace(args[1])
		}
		dirs := map[string]string{"global": globalDir, "project": projectDir}
		if project {
			dirs = map[string]string{"project": projectDir}
		}
		installed := plugins.ListInstalled(dirs)
		if len(installed) == 0 {
			fmt.Println("尚未安装插件。")
			return 0
		}
		updated, failed := 0, 0
		for _, inst := range installed {
			if want != "" && !strings.EqualFold(inst.Name, want) {
				continue
			}
			entry, ok := plugins.FindPlugin(idx, inst.Name)
			if !ok {
				fmt.Printf("- %s：索引中没有该插件，跳过\n", inst.Name)
				continue
			}
			latest, verr := plugins.LatestVersion(*entry)
			if verr != nil {
				fmt.Printf("- %s：%v\n", inst.Name, verr)
				continue
			}
			if upgrade.CompareVersions(latest.Version, inst.Version) <= 0 {
				fmt.Printf("- %s@%s 已是最新\n", inst.Name, inst.Version)
				continue
			}
			target := dirs["global"]
			if inst.Scope == "project" {
				target = projectDir
			}
			res, ierr := plugins.Install(ctx, plugins.InstallOptions{
				IndexRef:    indexRef,
				Name:        inst.Name,
				Version:     latest.Version,
				TrustedKeys: trusted,
				DestDir:     target,
				Force:       true,
			})
			if ierr != nil {
				fmt.Fprintf(os.Stderr, "✗ %s 更新失败：%v\n", inst.Name, ierr)
				failed++
				continue
			}
			fmt.Printf("✓ %s %s → %s\n", res.Plugin, inst.Version, res.Version)
			updated++
		}
		if updated == 0 && failed == 0 {
			fmt.Println("所有已安装插件均为最新。")
		}
		if failed > 0 {
			return 1
		}
		return 0
	case "index":
		if strings.TrimSpace(indexRef) == "" {
			fmt.Fprintln(os.Stderr, "用法：forge plugin index --index <索引地址|文件> [--key <公钥>]")
			return 1
		}
		idx, err := plugins.LoadIndex(ctx, indexRef)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%v\n", err)
			return 1
		}
		verified := false
		for _, pub := range trusted {
			if plugins.VerifyIndex(idx, pub) == nil {
				verified = true
				break
			}
		}
		status := "未验证（没有匹配的受信公钥）"
		if verified {
			status = "签名有效"
		}
		fmt.Printf("插件索引：%s\n状态：%s\n公钥：%s\n", indexRef, status, idx.PublicKey)
		for _, p := range idx.Plugins {
			fmt.Printf("\n  %s  %s\n", p.Name, p.Description)
			for _, v := range p.Versions {
				fmt.Printf("    - %s  %s\n", v.Version, v.URL)
			}
		}
		if !verified {
			return 1
		}
		return 0
	default:
		fmt.Fprintln(os.Stderr, "用法：forge plugin [list|search|install|update|remove|index] ...")
		return 1
	}
}

// runTelemetry implements `forge telemetry status|on|off|show|export|clear`.
// All data stays on this machine; nothing is uploaded.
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

func mediaDataDir() string {
	if v := strings.TrimSpace(os.Getenv("FORGE_HOME")); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".forge")
}

func firstEnv(names ...string) string {
	for i, name := range names {
		if i == 0 {
			if v := strings.TrimSpace(os.Getenv(name)); v != "" {
				return v
			}
			continue
		}
		if v := strings.TrimSpace(os.Getenv(name)); v != "" {
			return v
		}
	}
	return ""
}

func writeMediaFile(path string, data []byte) error {
	if dir := filepath.Dir(path); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("创建输出目录失败：%w", err)
		}
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return fmt.Errorf("写入文件失败：%w", err)
	}
	return nil
}

func downloadMedia(ctx context.Context, rawURL string) ([]byte, error) {
	if !strings.HasPrefix(rawURL, "https://") {
		return nil, fmt.Errorf("拒绝非 HTTPS 图片地址：%s", rawURL)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := (&http.Client{Timeout: 120 * time.Second}).Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("下载失败：%s", resp.Status)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 64<<20))
}
