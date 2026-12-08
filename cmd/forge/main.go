package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/eval"
	"github.com/Mirelth/Mirelth-Forge/internal/runtime"
	"github.com/Mirelth/Mirelth-Forge/internal/tui"
)

// version can be overridden at link time via -ldflags "-X main.version=X.Y.Z".
var version = "0.4.0"

const synthVersionLabel = "Mirelth-Synth v8.0"

const helpText = `Forge · Powered by Mirelth-Synth v8.0（零 CGO 单二进制终端 AI 编程助手）

用法：
  forge                          启动全屏终端 TUI（支持 @文件 补全、/ 命令、Plan/Build 切换、Diff 弹窗）
  forge "问题"                   带初始问题启动全屏 TUI
  forge --no-tui                 使用轻量行式 REPL 交互模式
  forge run "问题"               单次非交互执行（适合脚本/管道）
  forge -p "问题"                同 run（-p 无文本时从 stdin 读取）
  forge --serve-agui :8090       启动标准 AG-UI SSE HTTP 服务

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
  --base-url <URL>         接口地址
  --context-length <长度>  上下文窗口长度（如 32k / 64k / 128k / 200k / 1M）
  --thinking <强度>        思考强度：off / low / medium（默认）/ high
  --setup                  启动全屏 TUI 并立即打开环境配置向导
  --cwd <目录>             工作目录（文件沙箱根目录）
  --mode <模式>        build（默认）| plan（只读规划）
  --approval <模式>    all | writes（默认）| never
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
  --eval                   运行内置 Coding Eval 基准评测并输出报告
  --eval-suite <套件>      选择评测套件：smoke（默认）| coding | security | all
  --eval-workers <数量>    Eval 并发工作数（默认 4）
  --eval-judge             启用 LLM-as-a-Judge 裁判对评测输出进行 1-5 分 Rubric 打分
  --eval-json <路径>       将 Eval 评测结果导出为 JSON 文件
  --eval-compare <A> <B>   对比两份 Eval JSON 报告并输出回归 Diff（有回归时退出码非 0）
  --debug-log <路径>       将内部调试日志写入指定文件（默认静默，不输出到 stderr）
  --selftest           运行离线自检（零网络、零密钥）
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
	var evalCompare [2]string
	var serveAGUI string
	var aguiToken string
	var debugLogPath string
	var images []string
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
	if evalMode {
		suiteName, cases, serr := eval.SuiteByName(evalSuite)
		if serr != nil {
			fmt.Fprintln(os.Stderr, serr)
			return 1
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
		return runtime.ServeRPC(ctx, cfg)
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
