package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/Mirelth/Mirelth-Forge/internal/config"
	"github.com/Mirelth/Mirelth-Forge/internal/i18n"
)

const helpText = `Forge · Powered by Mirelth-Synth v8.0（零 CGO 单二进制终端 AI 编程助手）

用法：
  forge                          启动全屏终端 TUI（支持 @文件 补全、/ 命令、Plan/Build 切换、Diff 弹窗）
  forge "问题"                   带初始问题启动全屏 TUI
  forge --no-tui                 使用轻量行式 REPL 交互模式
  forge run "问题"               单次非交互执行（适合脚本/管道）
  forge -p "问题"                同 run（-p 无文本时从 stdin 读取）
  forge -w [名称]                在命名 worktree（分支 forge/<名称>）中启动；名称缺省为 default
  forge -w=名称 "问题"           显式指定 worktree 名称并附带初始问题
  forge --serve-agui :8090       启动标准 AG-UI SSE HTTP 服务
  forge models [关键词]          查询 models.dev 模型目录（--provider 过滤，--limit 控制条数）
  forge tree [会话ID]            查看会话分支树（Tern 内原生交互视图：enter/c 切换节点、f 从选中节点分叉；其他终端文本输出）
  forge skills [list|init|show]  查看或安装内置技能库（init 支持 --project / --force）
  forge mcp serve                以 MCP stdio server 暴露 Forge 工具（配合 --yes 允许写操作）
  forge mcp auth <服务器>        对 HTTP MCP 服务器执行 OAuth 2.1 + PKCE 授权并保存 token
  forge media image <提示词>     调用 OpenAI 兼容图片接口生成图片（--size / --out）
  forge media transcribe <音频>  调用 Whisper 兼容接口转写音频（--language / --out）
  forge upgrade [--check]        检查并安装最新版本（--check 仅检查；安装需 --yes）
  forge plugin list|search|install|update|remove|install-manifest|remove-manifest  WASM 与 forge.plugin.json 清单插件
  forge telemetry [status|on|off|export]  本地匿名遥测（默认关闭，绝不上传）
  forge language [zh|en|auto]     切换界面语言（立即生效并记住选择）
  forge import-sessions          导入 Claude Code / Codex 历史会话（--source/--since/--limit/--root/--dry-run）

全屏 TUI 快捷键：
  Ctrl+G / /setup  打开环境配置向导（服务商 / API Key / 接口地址 / 上下文长度 / 思考强度）
  Tab / ↑ / ↓      自动补全 @文件、@目录、@图片 与 /斜杠命令
  Ctrl+F           展开 / 收起全部工具（默认延迟加载仅暴露核心工具，按需 tool_search）
  Ctrl+P           快速切换 Plan（只读规划） / Build（可读写）模式（无弹窗时 Shift+Tab 同效）
  Ctrl+T           展开 / 收起模型思考过程
  PgUp / PgDn      滚动历史对话（支持鼠标滚轮，End 回到最新）
  Ctrl+C / Esc     中止当前推理或关闭引导卡片；空闲时双击 Ctrl+C 或 Ctrl+D 退出

参数：
  --provider <名称>        openai / anthropic / azure / vertex / bedrock / gemini / deepseek / qwen / glm / openrouter / ollama / mistral / cohere / groq / demo
  --model <名称>           模型名
  --limit <数量>           forge models 显示的条数（默认 50；0 表示全部）
  --base-url <URL>         接口地址
  --context-length <长度>  上下文窗口长度（如 32k / 64k / 128k / 200k / 1M）
  --max-turns <数量>        单回合最大 LLM 轮数（默认 128，1..500；亦可 FORGE_MAX_TURNS / config.json maxTurns）
  --turn-time-budget <秒>  单回合墙钟时间预算秒数（默认 0 关闭；75%/90% 时注入 <time-budget-reminder>；亦可 FORGE_TURN_TIME_BUDGET_SEC）
  --max-cost-usd <美元>    单进程美元预算硬熔断（默认 0 关闭；亦可 FORGE_MAX_COST_USD / config.json maxCostUSD）
  --best-of-n <N>          headless 多候选隔离 worktree 并行（2..8；确定性测试筛选 + 最小变更重排后合入，默认 1 关闭）
  --autonomous             过夜托管五开关：隔离 worktree、免打扰授权（不可逆仍停机）、Brief 完成线、Decision Log、硬停止 + 次日交付包
  --brief <文件>            --autonomous 的可执行 Brief 契约（目标/完成线/证据/线索/非目标/验证命令）
  --autonomous-wall-seconds <秒>  --autonomous 墙钟硬上限（默认 8 小时）

子命令：
  forge doctor                   本地环境体检（模型配置/沙箱/Git/MCP/LSP/Digest 队列）
  forge replay-diff <runA> <runB> [--json]  离线对比两条轨迹的首个工具调用分叉与成本变化（无副作用）
  forge permissions suggest [--min-count N] [--json]  从 audit.jsonl 高频手动放行中提炼最小权限 Allow 模板
  forge distill [--apply] [--dry-run] [--json] [--min-evidence N]  失败轨迹蒸馏门禁：候选→冻结回归验证→晋升/降权（默认 dry-run）
  forge digest [list|approve <id>|rollback <id> [--note ...]] [--json]  管理 Tier 2/低置信度 Morning Digest 审查队列
  forge gc [--older-than 7d] [--json]  清理过期叶子 worktree、终态 mission 与已完成 DAG 状态
  --defer-tools            只注入核心工具，其余用 tool_search 按需启用（默认开启；FORGE_DEFER_TOOLS=1 亦可）
  --no-defer-tools         关闭延迟加载并一次性注入全部工具 schema（FORGE_DEFER_TOOLS=0 亦可）
  --tool-profile <档位>    full（默认）| coding | headless | desktop | minimal；minimal 仅保留 6 个核心原语，headless 隐藏非编码工具并默认延迟加载，-p/run 默认 headless（亦可 FORGE_TOOL_PROFILE）
  --tool-search-mode <模式> native（默认，tool_search 原生 RevealTool 揭示）| proxy（顶层工具静态锁定 12 核心 + invoke_tool，专治 30+ MCP 工具；亦可 FORGE_TOOL_SEARCH_MODE）
  --run-code               启用 run_code 工具（python/node/bash 脚本一次完成多步；FORGE_RUN_CODE=1 亦可）
  --goal-continue <N>      目标未达成时自动续轮上限 0..5（默认 0；配合 /goal 或 goal 工具）
  --verify <模式>          交卷前独立验收：off | auto（默认，仅文件修改且工具调用≥5）| always（亦可 FORGE_AUTO_VERIFY）
  --thinking <强度>        思考强度：off / low / medium（默认）/ high
  --setup                  启动全屏 TUI 并立即打开环境配置向导
  --cwd <目录>             工作目录（文件沙箱根目录；数据目录可通过 FORGE_HOME 覆盖，默认 ~/.forge）
  -w, --worktree [名称]    在命名 git worktree（分支 forge/<名称>）中启动，自动安全复用
  --worktree-base <目录>   worktree 根目录（默认 <数据目录>/worktrees）
  --mode <模式>        build（默认）| plan（只读规划）| ask（纯问答只读）| auto（全自动免审批）
  --agent <预设>       default（默认）| explore（只读）| worker | verifier
  --approval <模式>    all | writes（默认）| never
  --sandbox-egress-allow <主机>  沙箱出口白名单（逗号分隔的 host[:port]，支持 *.example.com；空=全部拒绝；亦可 FORGE_SANDBOX_EGRESS_ALLOW）
  --no-sandbox             关闭文件系统沙箱（亦可 FORGE_SANDBOX=0 或 config.json sandbox:false；managed policy 强制沙箱时仍开启）
  --computer-use       启用桌面控制工具（截屏 / 鼠标 / 键盘；首次使用需本会话授权）
  --browser            启用无头浏览器工具（公网 http/https，内网地址自动拦截）
  --browser-allow-loopback  显式允许无头浏览器访问回环地址（localhost/127.0.0.1/::1）用于本地 Web 自验；云元数据 169.254.169.254 与私有网段仍永久拦截（亦可 FORGE_BROWSER_ALLOW_LOOPBACK=1）
  --computer-use-scope <范围>      capture（仅截屏/枚举）| control（+鼠标）| full（默认，+键盘）
  --computer-use-confirm <模式>    session（默认，一次授权）| always（每次动作都确认）
  --image <路径>       附加图片（可多次传入，支持 png/jpg/webp/gif）
  -c, --continue       恢复当前目录最近一次历史会话
  --resume [会话ID]    恢复指定历史会话（不传 ID 则恢复最近会话）
  --no-tui             禁用全屏 TUI，使用传统行式 REPL
  --no-surface         禁用 Tern 原生 TSP 表面，强制使用经典 ANSI TUI
  --surface             显式启用 Tern 原生 TSP 表面（交互模式默认启用；与 --no-surface 同时给出时优先生效；亦可 FORGE_TERN_SURFACE=1）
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
  --eval-runs <数量>       同一套件重复采样 N 次（1..16，建议 N≥3）并输出 Pass@1 均值/方差与 Pass^k
  --eval-scripted          用内置确定性脚本 provider 离线运行（无需 API key，仅验证评测管线与用例结构）
  --eval-judge             启用 LLM-as-a-Judge 裁判对评测输出进行 1-5 分 Rubric 打分
  --eval-judge-model <模型>  裁判模型（默认同被测模型；可指定更强/独立模型消除自判偏误）
  --eval-judge-provider <名> 裁判 Provider（默认同被测 Provider，例如 anthropic）
  --eval-trace-dir <目录>  将每题轨迹（答案/指标/workspace diff）持久化到指定目录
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
  --source <来源>      配合 import-sessions：auto（默认）/ claude / codex / all
  --since <窗口>       配合 import-sessions：仅导入该时间后仍有活动的会话（30d / 720h / 2026-01-01）
  --root <目录>        配合 import-sessions：覆盖扫描目录（可重复）
  --dry-run            配合 import-sessions：只预览不写入
  --json               配合 import-sessions：输出 JSON 报告
  -h, --help           显示帮助
  -v, --version        显示版本`

const helpTextEN = `Forge · Powered by Mirelth-Synth v8.0 (zero-CGO single-binary terminal AI coding assistant)

Usage:
  forge                          Launch full-screen TUI (@file completion, / commands, Plan/Build toggle, diff modal)
  forge "prompt"                 Launch full-screen TUI with an initial prompt
  forge --no-tui                 Use lightweight line-based REPL mode
  forge run "prompt"             Run a single non-interactive turn (scripts/pipes)
  forge -p "prompt"              Same as run (reads stdin when no prompt is given)
  forge -w [name]                Start in a named git worktree (branch forge/<name>, default: default)
  forge -w=name "prompt"         Start in a named worktree with an initial prompt
  forge --serve-agui :8090       Start the AG-UI SSE HTTP server
  forge models [keyword]         Query models.dev catalog (--provider, --limit)
  forge tree [sessionID]         Inspect session branch tree (native TSP in Tern with checkout/fork keys, text elsewhere)
  forge skills [list|init|show]  Inspect or install built-in skills (--project / --force)
  forge mcp serve                Expose Forge tools as an MCP stdio server (use --yes for writes)
  forge mcp auth <server>        Run OAuth 2.1 + PKCE auth for an HTTP MCP server
  forge media image <prompt>     Generate an image via OpenAI-compatible API (--size / --out)
  forge media transcribe <audio> Transcribe audio via Whisper-compatible API (--language / --out)
  forge upgrade [--check]        Check or install the latest release (--yes required to install)
  forge plugin list|search|install|update|remove|install-manifest|remove-manifest  Manage signed WASM and forge.plugin.json manifest plugins
  forge telemetry [status|on|off|export]  Local anonymous telemetry (off by default, never uploaded)
  forge language [zh|en|auto]    Switch CLI/TUI display language and persist it
  forge import-sessions          Import Claude Code / Codex sessions (--source/--since/--limit/--root/--dry-run)
  forge doctor                   Diagnose local provider, sandbox, git, MCP, LSP, and digest status
  forge replay-diff <runA> <runB> [--json]  Compare two trace runs for first tool-call divergence and cost delta
  forge permissions suggest [--min-count N] [--json]  Mine audit.jsonl for least-privilege Allow rule templates
  forge distill [--apply] [--dry-run] [--json] [--min-evidence N]  Run failed-trajectory distillation gate (dry-run by default)
  forge digest [list|approve <id>|rollback <id> [--note ...]] [--json]  Inspect/approve/rollback Morning Digest entries
  forge gc [--older-than 7d] [--json]  Prune expired leaf worktrees, terminal missions, and finished DAGs

TUI Shortcuts:
  Ctrl+G / /setup  Open setup wizard (provider / API key / base URL / context length / thinking effort)
  Tab / Up / Down  Autocomplete @files, @dirs, @images, and /slash commands
  Ctrl+F           Toggle full vs deferred tool loading (deferred by default; discover via tool_search)
  Ctrl+P           Toggle Plan (read-only) / Build (read-write) mode (Shift+Tab when no modal is open)
  Ctrl+T           Expand / collapse model reasoning
  PgUp / PgDn      Scroll conversation history (End jumps to latest)
  Ctrl+C / Esc     Abort current turn or dismiss banner; double Ctrl+C or Ctrl+D exits when idle

Flags:
  --provider <name>        openai / anthropic / azure / vertex / bedrock / gemini / deepseek / qwen / glm / openrouter / ollama / mistral / cohere / groq / demo
  --model <name>           Model ID
  --limit <N>              Max entries shown by forge models (default 50; 0 = all)
  --base-url <URL>         Provider base URL
  --context-length <len>   Context window length (e.g. 32k / 64k / 128k / 200k / 1M)
  --max-turns <N>          Max LLM turns per prompt (default 128, 1..500; or FORGE_MAX_TURNS)
  --turn-time-budget <sec> Wall-clock turn budget in seconds (default 0 = off; injects <time-budget-reminder> at 75%/90%; or FORGE_TURN_TIME_BUDGET_SEC)
  --max-cost-usd <USD>     Hard USD budget fuse per process (default 0 = off; or FORGE_MAX_COST_USD / config.json maxCostUSD)
  --best-of-n <N>          Headless best-of-N over isolated worktrees (2..8; verify filter + minimal-change rerank, default 1 = off)
  --autonomous             Overnight autonomous workflow: isolated worktree, unattended approval (irreversible still stops), Brief completion line, Decision Log, hard stops, delivery package
  --brief <file>           Executable Brief contract for --autonomous (goal/criteria/evidence/clues/non-goals/verify commands)
  --autonomous-wall-seconds <sec>  Hard wall-clock cap for --autonomous (default 8h)
  --defer-tools            Advertise core tools only and discover optional ones via tool_search (on by default; or FORGE_DEFER_TOOLS=1)
  --no-defer-tools         Disable deferred loading and advertise all tool schemas upfront (or FORGE_DEFER_TOOLS=0)
  --tool-profile <name>    full (default) | coding | headless | desktop | minimal; minimal keeps 6 core primitives, headless hides non-coding tools with deferred loading (-p/run default headless; or FORGE_TOOL_PROFILE)
  --tool-search-mode <mode>  native (default, tool_search reveals via RevealTool) | proxy (static 12 core tools + invoke_tool for 30+ MCP tool setups; or FORGE_TOOL_SEARCH_MODE)
  --run-code               Enable run_code tool for multi-step scripts (or FORGE_RUN_CODE=1)
  --goal-continue <N>      Auto-continue rounds for unmet /goal checks, 0..5 (default 0)
  --verify <mode>          Pre-finish independent verifier: off | auto (default) | always (or FORGE_AUTO_VERIFY)
  --thinking <effort>      Thinking effort: off / low / medium (default) / high
  --setup                  Launch TUI and open the setup wizard immediately
  --cwd <dir>              Working directory (file sandbox root; override data dir via FORGE_HOME, default ~/.forge)
  -w, --worktree [name]    Start in a named git worktree (branch forge/<name>)
  --worktree-base <dir>    Root directory for worktrees (default <dataDir>/worktrees)
  --mode <mode>            build (default) | plan (read-only) | ask (Q&A read-only) | auto (auto-approve)
  --agent <preset>         default (default) | explore (read-only) | worker | verifier
  --approval <mode>        all | writes (default) | never
  --sandbox-egress-allow <hosts>  Comma-separated egress allowlist (host[:port], supports *.example.com; empty = deny all; or FORGE_SANDBOX_EGRESS_ALLOW)
  --no-sandbox             Disable filesystem sandbox (or FORGE_SANDBOX=0 or config.json sandbox:false)
  --computer-use           Enable desktop control tools (session consent required)
  --browser                Enable headless browser tools (public http/https only)
  --browser-allow-loopback Allow headless browser access to localhost/127.0.0.1/::1 (or FORGE_BROWSER_ALLOW_LOOPBACK=1)
  --computer-use-scope <scope>     capture | control | full (default)
  --computer-use-confirm <mode>    session (default) | always
  --image <path>           Attach an image (repeatable: png/jpg/webp/gif)
  -c, --continue           Resume most recent session for current directory
  --resume [sessionID]     Resume a specific session (latest when omitted)
  --no-tui                 Disable full-screen TUI and use line REPL
  --no-surface             Disable Tern native TSP surface and force classic ANSI TUI
  --surface                 Explicitly enable the Tern native TSP surface (on by default for interactive runs; wins over --no-surface; also FORGE_TERN_SURFACE=1)
  -y, --yes                Auto-approve all tool calls
  -p, --print              Force non-interactive output
  --serve-agui <addr>      Start AG-UI SSE server (e.g. 127.0.0.1:8090)
  --agui-token <token>     Bearer token for AG-UI server (or FORGE_AGUI_TOKEN)
  --rpc                    Start headless JSON-RPC 2.0 stdio server
  --acp                    Start ACP (Agent Client Protocol) stdio server
  --eval                   Run built-in coding eval benchmark
  --eval-suite <suite>     smoke (default) | coding | security | realworld | all
  --eval-case <id>         Run a single eval case
  --eval-workers <N>       Eval worker concurrency (default 4)
  --eval-runs <N>          Repeat suite N times (1..16) for Pass@1/Pass^k stats
  --eval-scripted          Run offline with deterministic scripted provider
  --eval-judge             Enable LLM-as-a-Judge 1-5 rubric scoring
  --eval-judge-model <m>   Judge model (defaults to the tested model; use an independent model)
  --eval-judge-provider <p> Judge provider (defaults to the tested provider)
  --eval-trace-dir <dir>   Persist per-case trace JSON + workspace diff
  --eval-json <path>       Export eval results to JSON
  --eval-compare <A> <B>   Diff two eval JSON reports (non-zero exit on regression)
  --debug-log <path>       Write internal debug log to file
  --selftest               Run offline self-test (no network, no API key)
  --check                  With forge upgrade: check only
  --project                With forge skills init: install under .forge/skills
  --force                  With forge skills init: overwrite existing skill
  --out <path>             Output path for forge media / telemetry export
  --size <size>            Image size for forge media image (e.g. 1024x1024)
  --language <lang>        Audio language for forge media transcribe (e.g. zh / en)
  --index <url|file>       Signed plugin index for forge plugin
  --key <base64>           Ed25519 public key (32-byte base64) for plugin index
  --trust                  With forge plugin install: pin index public key
  --source <src>           For import-sessions: auto (default) / claude / codex / all
  --since <window>         For import-sessions: e.g. 30d / 720h / 2026-01-01
  --root <dir>             For import-sessions: override scan directory (repeatable)
  --dry-run                For import-sessions: preview only
  --json                   For import-sessions: emit JSON report
  -h, --help               Show help
  -v, --version            Show version`

func renderHelpText(dataDir string) string {
	if i18n.Detect(dataDir) == i18n.EN {
		return helpTextEN
	}
	return helpText
}

// cliOptions carries the parsed command line so dispatch stays separate from
// flag plumbing.
type cliOptions struct {
	ov                config.Overrides
	printMode         bool
	noTUI             bool
	noSurface         bool
	surface           bool
	openSetup         bool
	selftest          bool
	rpcMode           bool
	acpMode           bool
	evalMode          bool
	evalSuite         string
	evalWorkers       int
	evalRuns          int
	evalScripted      bool
	evalJudge         bool
	evalJudgeModel    string
	evalJudgeProvider string
	evalTraceDir      string
	evalJSON          string
	evalCase          string
	evalCompare       [2]string
	serveAGUI         string
	aguiToken         string
	bestOfN           int
	autonomous        bool
	briefPath         string
	autonomousWallSec int
	distillApply       bool
	distillMinEvidence int
	gcOlderThan        string
	minCount           int
	digestNote         string
	debugLogPath       string
	images            []string
	modelsLimit       int
	upgradeCheck      bool
	skillsProject     bool
	skillsForce       bool
	mediaOut          string
	mediaSize         string
	mediaLanguage     string
	pluginIndex       string
	pluginKey         string
	pluginTrust       bool
	worktree          bool
	worktreeName      string
	worktreeBase      string
	worktreeBranch    string
	sandboxEgress     string
	importSource      string
	importSince       string
	importRoots       []string
	importDryRun      bool
	importJSON        bool
	positional        []string
}

// parseFlags parses args into opts. done reports that run should return code
// immediately (help, version, or a usage error).
func parseFlags(args []string) (opts cliOptions, code int, done bool) {
	opts.evalWorkers = 4
	opts.evalRuns = 1
	opts.modelsLimit = 50
	opts.bestOfN = 1
	opts.autonomousWallSec = 0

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
		if arg == "--" {
			opts.positional = append(opts.positional, args[i+1:]...)
			break
		}
		flag := strings.SplitN(arg, "=", 2)[0]
		switch flag {
		case "-h", "--help":
			if sub := findHelpSubcommand(args); sub != "" {
				fmt.Println(subcommandUsage(sub))
				return opts, 0, true
			}
			fmt.Println(renderHelpText(config.DefaultDataDir()))
			return opts, 0, true
		case "-v", "--version":
			fmt.Printf("forge %s (Powered by %s)\n", version, synthVersionLabel)
			return opts, 0, true
		case "--selftest":
			opts.selftest = true
		case "--check":
			opts.upgradeCheck = true
		case "--project":
			opts.skillsProject = true
		case "--force":
			opts.skillsForce = true
		case "--index":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			opts.pluginIndex, i = v, ni
		case "--key":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			opts.pluginKey, i = v, ni
		case "--trust":
			opts.pluginTrust = true
		case "--source":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			if _, serr := importSources(v); serr != nil {
				fmt.Fprintln(os.Stderr, serr)
				return opts, 1, true
			}
			opts.importSource, i = v, ni
		case "--since":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			if _, serr := parseSince(v); serr != nil {
				fmt.Fprintln(os.Stderr, serr)
				return opts, 1, true
			}
			opts.importSince, i = v, ni
		case "--root":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			opts.importRoots, i = append(opts.importRoots, v), ni
		case "--dry-run":
			opts.importDryRun = true
		case "--json":
			opts.importJSON = true
		case "--older-than":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			opts.gcOlderThan, i = v, ni
		case "--min-count":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			n, convErr := strconv.Atoi(v)
			if convErr != nil || n <= 0 {
				fmt.Fprintf(os.Stderr, "无效的 --min-count: %s（需要正整数）\n", v)
				return opts, 1, true
			}
			opts.minCount, i = n, ni
		case "--note":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			opts.digestNote, i = v, ni
		case "--out":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			opts.mediaOut, i = v, ni
		case "--size":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			opts.mediaSize, i = v, ni
		case "--language":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			opts.mediaLanguage, i = v, ni
		case "--rpc":
			opts.rpcMode = true
		case "--acp":
			opts.acpMode = true
		case "--eval":
			opts.evalMode = true
		case "--eval-judge":
			opts.evalJudge = true
		case "--eval-workers":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			var n int
			if _, serr := fmt.Sscanf(v, "%d", &n); serr != nil || n < 1 || n > 16 {
				fmt.Fprintf(os.Stderr, "无效的 --eval-workers: %s（支持 1..16）\n", v)
				return opts, 1, true
			}
			opts.evalWorkers, i = n, ni
		case "--eval-runs":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			var n int
			if _, serr := fmt.Sscanf(v, "%d", &n); serr != nil || n < 1 || n > 16 {
				fmt.Fprintf(os.Stderr, "无效的 --eval-runs: %s（支持 1..16；方差与 Pass^k 建议 N≥3）\n", v)
				return opts, 1, true
			}
			if n > 1 && n < 3 {
				fmt.Fprintln(os.Stderr, "提示：--eval-runs <3 时方差与 Pass^k 的统计意义有限")
			}
			opts.evalRuns, i = n, ni
		case "--eval-scripted":
			opts.evalScripted = true
		case "--eval-suite":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			opts.evalSuite, i = v, ni
		case "--eval-case":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			opts.evalCase, i = v, ni
		case "--eval-judge-model":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			opts.evalJudgeModel, i = v, ni
		case "--eval-judge-provider":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			opts.evalJudgeProvider, i = v, ni
		case "--eval-trace-dir":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			opts.evalTraceDir, i = v, ni
		case "--eval-json":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			opts.evalJSON, i = v, ni
		case "--eval-compare":
			if i+2 >= len(args) {
				fmt.Fprintln(os.Stderr, "参数 --eval-compare 需要两个 JSON 文件路径：<baseline.json> <current.json>")
				return opts, 1, true
			}
			opts.evalCompare[0] = args[i+1]
			opts.evalCompare[1] = args[i+2]
			i += 2
		case "--no-tui":
			opts.noTUI = true
		case "--no-surface":
			opts.noSurface = true
		case "--surface":
			opts.surface = true
		case "-c", "--continue":
			opts.ov.ResumeSession = "latest"
		case "--resume":
			if idx := strings.IndexByte(arg, '='); idx >= 0 {
				opts.ov.ResumeSession = strings.TrimSpace(arg[idx+1:])
				if opts.ov.ResumeSession == "" {
					opts.ov.ResumeSession = "latest"
				}
			} else if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") && !looksLikePromptOrSubcmd(args[i+1]) {
				opts.ov.ResumeSession = strings.TrimSpace(args[i+1])
				i++
			} else {
				opts.ov.ResumeSession = "latest"
			}
		case "--setup":
			opts.openSetup = true
		case "-y", "--yes":
			opts.ov.Yes = true
		case "--print":
			opts.printMode = true
			opts.ov.PrintMode = true
		case "-p", "--prompt":
			opts.printMode = true
			opts.ov.PrintMode = true
			if idx := strings.IndexByte(arg, '='); idx >= 0 {
				opts.positional = append(opts.positional, arg[idx+1:])
			} else if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				opts.positional = append(opts.positional, args[i+1])
				i++
			}
		case "--provider":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			opts.ov.Provider, i = v, ni
		case "--model":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			opts.ov.Model, i = v, ni
		case "--base-url":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			opts.ov.BaseURL, i = v, ni
		case "--context-length":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			n, ok := config.ParseContextLength(v)
			if !ok {
				fmt.Fprintf(os.Stderr, "无效的 --context-length: %s（示例：32k / 128k / 200k / 1M）\n", v)
				return opts, 1, true
			}
			opts.ov.ContextLength, i = n, ni
		case "--defer-tools":
			opts.ov.DeferTools = true
		case "--no-defer-tools":
			opts.ov.NoDeferTools = true
		case "--tool-profile":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			profile := config.NormalizeToolProfile(v)
			if profile == "" {
				fmt.Fprintf(os.Stderr, "无效的 --tool-profile: %s（支持 full / coding / headless / desktop / minimal）\n", v)
				return opts, 1, true
			}
			opts.ov.ToolProfile, i = profile, ni
		case "--tool-search-mode":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			mode := config.NormalizeToolSearchMode(v)
			if mode == "" {
				fmt.Fprintf(os.Stderr, "无效的 --tool-search-mode: %s（支持 native / proxy）\n", v)
				return opts, 1, true
			}
			opts.ov.ToolSearchMode, i = mode, ni
		case "--run-code":
			opts.ov.RunCode = true
		case "--goal-continue":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 || n > 5 {
				fmt.Fprintf(os.Stderr, "无效的 --goal-continue: %s（支持 0..5）\n", v)
				return opts, 1, true
			}
			opts.ov.GoalContinuations, i = n, ni
		case "--verify":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			mode := config.NormalizeVerifyMode(v)
			if mode == "" {
				fmt.Fprintf(os.Stderr, "无效的 --verify: %s（支持 off / auto / always）\n", v)
				return opts, 1, true
			}
			opts.ov.AutoVerify, i = mode, ni
		case "--max-turns":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 || n > 500 {
				fmt.Fprintf(os.Stderr, "无效的 --max-turns: %s（支持 1..500）\n", v)
				return opts, 1, true
			}
			opts.ov.MaxTurns, i = n, ni
		case "--turn-time-budget":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			n, err := strconv.Atoi(v)
			if err != nil || n < 0 {
				fmt.Fprintf(os.Stderr, "无效的 --turn-time-budget: %s（需要 >= 0 的整数秒，0 表示关闭）\n", v)
				return opts, 1, true
			}
			opts.ov.TurnTimeBudgetSec, opts.ov.TurnTimeBudgetSet, i = n, true, ni
		case "--apply":
			opts.distillApply = true
		case "--min-evidence":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			n, perr := strconv.Atoi(strings.TrimSpace(v))
			if perr != nil || n < 1 {
				fmt.Fprintf(os.Stderr, "无效的 --min-evidence: %s（需要 >= 1 的整数）\n", v)
				return opts, 1, true
			}
			opts.distillMinEvidence, i = n, ni
		case "--autonomous":
			opts.autonomous = true
		case "--brief":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			opts.briefPath, i = v, ni
		case "--autonomous-wall-seconds":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			n, perr := strconv.Atoi(strings.TrimSpace(v))
			if perr != nil || n < 1 {
				fmt.Fprintf(os.Stderr, "无效的 --autonomous-wall-seconds: %s（需要 >= 1 秒）\n", v)
				return opts, 1, true
			}
			opts.autonomousWallSec, i = n, ni
		case "--best-of-n":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			n, perr := strconv.Atoi(strings.TrimSpace(v))
			if perr != nil || n < 1 || n > 8 {
				fmt.Fprintf(os.Stderr, "无效的 --best-of-n: %s（支持 1..8）\n", v)
				return opts, 1, true
			}
			opts.bestOfN, i = n, ni
		case "--max-cost-usd":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			budget, perr := strconv.ParseFloat(strings.TrimSpace(v), 64)
			if perr != nil || budget < 0 {
				fmt.Fprintf(os.Stderr, "无效的 --max-cost-usd: %s（需要 >= 0 的美元金额，0 表示关闭）\n", v)
				return opts, 1, true
			}
			opts.ov.MaxCostUSD, i = budget, ni
		case "--thinking":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			lvl, ok := config.ParseThinkingEffort(v)
			if !ok {
				fmt.Fprintf(os.Stderr, "无效的 --thinking: %s（支持 off / low / medium / high）\n", v)
				return opts, 1, true
			}
			opts.ov.ThinkingEffort, i = lvl, ni
		case "--cwd":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			opts.ov.Cwd, i = v, ni
		case "-w", "--worktree":
			opts.worktree = true
			if idx := strings.IndexByte(arg, '='); idx >= 0 {
				opts.worktreeName = strings.TrimSpace(arg[idx+1:])
			} else if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") && !looksLikePromptOrSubcmd(args[i+1]) {
				opts.worktreeName = strings.TrimSpace(args[i+1])
				i++
			}
		case "--worktree-base":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			opts.worktreeBase, i = v, ni
		case "--mode":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			if !config.Mode(v).IsValid() {
				fmt.Fprintf(os.Stderr, "无效的 --mode: %s（支持 build / plan / ask / auto）\n", v)
				return opts, 1, true
			}
			opts.ov.Mode, i = config.Mode(v), ni
		case "--agent":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			preset := config.NormalizeAgentPreset(v)
			if preset == "" {
				fmt.Fprintf(os.Stderr, "无效的 --agent: %s（支持 default / explore / worker / verifier）\n", v)
				return opts, 1, true
			}
			opts.ov.PromptAgent, i = preset, ni
		case "--approval":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			if v != "all" && v != "writes" && v != "never" {
				fmt.Fprintf(os.Stderr, "无效的 --approval: %s\n", v)
				return opts, 1, true
			}
			opts.ov.Approval, i = config.ApprovalMode(v), ni
		case "--no-sandbox":
			opts.ov.NoSandbox = true
		case "--sandbox-egress-allow":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			opts.sandboxEgress, i = v, ni
		case "--computer-use":
			opts.ov.ComputerUse = true
		case "--browser":
			opts.ov.BrowserUse = true
		case "--browser-allow-loopback":
			opts.ov.BrowserAllowLoopback = true
		case "--computer-use-scope":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			scope := config.NormalizeComputerScope(v)
			if scope == "" {
				fmt.Fprintf(os.Stderr, "无效的 --computer-use-scope: %s（支持 capture / control / full）\n", v)
				return opts, 1, true
			}
			opts.ov.ComputerUseScope, i = scope, ni
		case "--computer-use-confirm":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			mode := config.NormalizeComputerConfirm(v)
			if mode == "" {
				fmt.Fprintf(os.Stderr, "无效的 --computer-use-confirm: %s（支持 session / always）\n", v)
				return opts, 1, true
			}
			opts.ov.ComputerUseConfirm, i = mode, ni
		case "--image":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			opts.images = append(opts.images, v)
			i = ni
		case "--serve-agui":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			opts.serveAGUI, i = v, ni
		case "--agui-token":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			opts.aguiToken, i = v, ni
		case "--limit":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			var n int
			if _, serr := fmt.Sscanf(v, "%d", &n); serr != nil || n < 0 {
				fmt.Fprintf(os.Stderr, "无效的 --limit: %s（需要 >= 0 的整数）\n", v)
				return opts, 1, true
			}
			opts.modelsLimit, i = n, ni
		case "--debug-log":
			v, ni, err := take(i, arg)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
				return opts, 1, true
			}
			opts.debugLogPath, i = v, ni
		default:
			if strings.HasPrefix(arg, "-") {
				if hint := suggestFlag(flag); hint != "" {
					fmt.Fprintf(os.Stderr, "未知参数: %s — 你是否想输入 %s？（输入 forge --help 查看用法）\n", arg, hint)
				} else {
					fmt.Fprintf(os.Stderr, "未知参数: %s（输入 forge --help 查看用法）\n", arg)
				}
				return opts, 1, true
			}
			opts.positional = append(opts.positional, arg)
		}
	}

	if opts.ov.Provider != "" && opts.ov.BaseURL == "" {
		prov := strings.ToLower(strings.TrimSpace(opts.ov.Provider))
		if _, ok := config.Presets[prov]; !ok && prov != "demo" && prov != "mock" {
			if sug := config.DetectProviderSuggestion(prov); sug != "" {
				fmt.Fprintf(os.Stderr, "未知 --provider: %s — 你是否想输入 %s？（自定义 OpenAI 兼容地址请同时传入 --base-url）\n", opts.ov.Provider, sug)
				return opts, 1, true
			}
		}
	}

	if len(opts.positional) > 0 && opts.positional[0] == "run" {
		opts.printMode = true
		opts.ov.PrintMode = true
	}
	if opts.rpcMode || opts.acpMode || opts.evalMode || opts.serveAGUI != "" {
		opts.ov.NonInteractive = true
	}
	return opts, 0, false
}

// surfaceEnabled reports whether a Tern TSP surface attempt is allowed.
// Interactive runs use TSP by default; --no-surface disables it, and an
// explicit --surface or FORGE_TERN_SURFACE=1 re-enables it even alongside
// --no-surface.
func surfaceEnabled(opts cliOptions) bool {
	if opts.surface || strings.TrimSpace(os.Getenv("FORGE_TERN_SURFACE")) == "1" {
		return true
	}
	return !opts.noSurface
}
