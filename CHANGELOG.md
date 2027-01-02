# Changelog

本项目的所有重要改动都记录在这里。格式参考 [Keep a Changelog](https://keepachangelog.com/zh-CN/1.1.0/)，版本号遵循[语义化版本](https://semver.org/lang/zh-CN/)。

## [v1.3.0] — 未发布（草稿）

> **发版状态（2026-12-30）**：本段仅为 CHANGELOG 草稿与发版准备记录；**未修改命令版本号、未打 tag、未 push、未创建 GitHub Release**。v1.3.0 的对外合规成绩单（L2-89、Multi-SWE L1-40、BFCL/ITBench、多 Harness 横向与安全红线）尚未执行，需在具备 Docker + 模型凭据的机器上按脚本回填；在此之前对外可引用的最新全量基线仍为 v1.0.0（Terminal-Bench 2.0 62/89 = 69.7%，InjecAgent 100/100、AgentDojo 86/97）。

### 评测、规则消融与发版准备（eval/scripts）

- **M1-1 L2-89 官方合规基线脚本**：`scripts/eval_l2_release.py` 新增真 ATIF 校验（拒绝 `forge-log-*` 假步骤与缺失结构）、`AgentTimeoutError` 占比、费用门槛（≤$10 且较 v1.0.0 降 ≥50%）、Pass@1 ≥75% 与 89 题完整性合规检查；新增 `--analyze-dir` 离线分析、`--require-compliance` 与 `--dry-run --emit-template`；默认输出 `docs/eval-baselines/terminal-bench-2.0-v1.3.0.{md,json}`（当前为明确标注“模板/待实测”的空模板，不含任何分数）。
- **M1-2 Multi-SWE L1-40 + BFCL/ITBench 抽样复测**：新增 `scripts/eval_multi_swe_l1.py`（固定 40 题命令、空 patch 率统计与 <15% 门槛、`--analyze-dir` 离线分析）与 `scripts/eval_toolcall_sampling.py`（BFCL/ITBench 确定性分层抽样 seed、工具调用错误率统计与基线显著下降判定）。
- **M1-3 多 Harness 横向对比增强**：`scripts/compare_harbor_harnesses.py` 新增 `--emit-example` 离线合成示例（明确非真实成绩）、`--security-json/--require-security` 安全红线校验（InjecAgent 100/100、AgentDojo ≥86/97）、`cost_per_solved_task_usd`/缓存读写/命中率与共同题集交集/逐题胜负 Diff；`docs/eval-baselines/harbor-harness-comparison.md` 补充离线示例与安全红线模板。
- **M1-4 规则盲测消融脚本**：新增 `scripts/eval_prompt_ablation.py`，生成全规则/仅核心/极简三组 prompt profile 与 Verifier `auto` vs `always`、`FORGE_OBS_MASK=1` vs `0` A/B 共 7 个变体；安全规则永久设保护区（授权范围、防改测试、密钥脱敏、沙箱边界、不可逆操作人工审批），默认盲评目录 `variant-a..g` + plan 映射，支持 `--run` 门禁、`--aggregate` 与安全红线强制校验。
- **M5-5 静态二进制体积测量与上游 PR 文档更新**：新增 `scripts/measure_binary_size.py`（十进制 MB ≤28 MB 目标、ELF 静态链接校验、`--build`/`--enforce`/JSON/Markdown 输出）；当前 `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w"` 实测 36.77 MB，**≤28 MB 目标未达成**（需上游 `Mirelth-Synth` 依赖瘦身）；`docs/eval-baselines/harbor-upstream-pr.md` 更新至 v1.3 适配器/评测能力与待提交状态。
- **待发版前阻塞项（未完成，不得视为 v1.3.0 已发布）**：真实 L2-89 全量运行与真 ATIF 校验、Multi-SWE L1-40 空 patch 率实测、BFCL/ITBench 抽样实测、`tb2-18`+Multi-SWE 14 题多 Harness 横向对比、安全红线线上复跑、`forge_agent.py` 透传开关在真实 Harbor 的验证、版本号 bump/打 tag/push 与 GitHub Release。

## [1.2.0] - 2027-01-03

- **文档口径与当前实现同步**：`--selftest` 为 13 项；`realworld` 21 题、`all` = `smoke` 27 + `realworld` 21 + `ask_user` 2 = 50 题；内置 Agent Skills 28 个（27 个文件技能 + `mcp-config`）；常驻 LSP 工具 11 个；provider 工厂 15 个（+`azure-openai` 别名，含离线 `demo`/`mock` 共 17 个预设名）。
- **S+ 修复与发布前加固（2027-01-03）**：补全 `ternui` 异步语音/锁外补全缓存/`busy` 护栏/安全与预算徽标与全量 i18n（词库 1054 条）；修复 `tui` 剪贴板注入与流式 Markdown 节流、`config` 凭据回退/Gemini Header/Bedrock/Responses/Anthropic 超时；修复 Browser IPv6 SSRF、PTC 负长度 panic 与 `runtime/metrics` 看门狗、`upgrade` Ed25519 验签、MCP `--ro-bind`/Rug-Pull、Merge Gate 沙箱与新增测试拦截、Digest 原子 `MergeCommit`、DAG token 估算、LSP 帧上限/JSON-RPC 错误/重复 `Wait`、computeruse per-display scale 与 Wayland 鼠标副作用、media SSRF 拨号；Eval Judge 盲评、ATIF 零工具调用门禁、Harbor 用量归因与非双计、Windows 测试与 Python 单测全部转绿。
- **静态二进制体积达标（M5-5）**：Linux 静态二进制由 37.00 MiB/33.52 MB 降至 **27.90 MB（≤28 MB）**；内置精简 goja（`js/`，去除 `x/text/collate`、sourcemap、pprof 剖析依赖，生成 Unicode SpecialCasing 表并保留 `normalize`）、i18n/内置技能/提示词/OSWorld 定义 gzip 嵌入，构建统一使用 `-gcflags=all=-l -ldflags "-s -w -funcalign=1"`；`go vet`、`go test ./...`、`go test -race ./...`、`--selftest 13/13`、Python 133 项与 6 平台交叉构建全部通过。

### v1.2 S+ 与 v1.3 追平核心演进（`01c600b`、`dcdc964`、`ffd392a`、`d862f08`）

- **执行内核与协议前沿**：落地单流 `NativeToolStreamer`（并发只读实时事件 + 独立 `user` 帧 Steering + 纯文本软抢占 + 墙钟 `<time-budget-reminder>` 守卫）；新增 Anthropic Extended/Interleaved Thinking 与可选原生 `defer_loading`（`FORGE_ANTHROPIC_DEFER_LOADING=1`）、OpenAI Responses API（`/v1/responses`，`FORGE_OPENAI_WIRE_API=responses`）与 OpenAI/Azure `prompt_cache_key`（`FORGE_PROMPT_CACHE_KEY`）。
- **流式交互与缓存可观测**：新增 `ToolCallDelta` 增量参数预览、流式 `bash` 输出与中途取消纠偏（`InterruptToolAndSteer`），并补齐 TUI notices 国际化翻译（`dcdc964`）与 TUI/Eval Cache Hit% 告警。
- **代码编辑与 LSP**：新增原子 `multi_edit` 与 Hashline 行锚点编辑（`read_file(hashlines=true)` / `FORGE_HASHLINE=1` + `start_anchor`/`end_anchor`）；常驻 LSP 扩展支持 `lsp_workspace_symbol`、`lsp_rename` 与 `lsp_code_action`（写操作走完整审批、越界 fail-closed 与快照接线）。
- **进度账本、记忆与工具发现**：上线五段式 Workspace Progress Ledger（Goal/Todo/Compact/Handoff 联动 + 回合末改动文件自动登记）、SQLite FTS5 v3 中英混合分词长期记忆、跨会话 transcript FTS 检索、可选零 CGO Embedding 语义重排，以及中英双语加权 `tool_search`（`native`/`proxy` 双模式）。
- **Colony 协作与插件 CLI**：`Board` 支持双向收件箱（`SendDirect`/`PollInbox`），交接升级为结构化 `HandoffBundle`，新增 TUI Colony 实时抽屉；`forge plugin` 补齐 `install-manifest` / `remove-manifest` 子命令。
- **Harbor 裁剪与测试稳定性**：`eval/harbor/build_linux_binary.{sh,ps1}` 补齐 `-ldflags "-s -w"`（Linux 静态二进制由 51.27 MB 降至 36.28 MB）；修复 `ServeACPStream` 竞态（`ffd392a`）与 macOS 零 CGO `concurrency-map-race` 评测稳定性（`d862f08`）。

### 维护修复

- **统一默认版本号（`1.1.1`）**：同步 `internal/version.Default`、`.github/workflows/{release,publish-packages}.yml` 及 `.github/ISSUE_TEMPLATE/bug_report.yml` 至 `1.1.1`，并新增 `TestVersionMatchesInternalDefault` 防止与 `cmd/forge` 漂移。
- **内嵌模型目录 gzip 压缩**：将 `internal/config/models_catalog.json`（1,566,928 字节）压缩为 `models_catalog.json.gz`（144,931 字节，节省约 1.42 MB / -90.8%），运行时在内存中按需解压；同步更新 `scripts/gen_models_catalog.mjs` 与 `docs/cookbook/01-add-a-provider.md`。
- **文档同步**：更新 `README.md` 与 `CONTRIBUTING.md` 以对齐 v1.2 S+ / v1.3 追平特性、`forge plugin install-manifest` 与 `legacy-ts/` 已移除的现状。

## [1.1.1] — 2026-12-21

补丁版本：收录 `v1.1.0` 发布后的跨平台 OS 沙箱、路径规范化、依赖安全漏洞与 CI/文档站修复（提交 `b6bd9cc`、`32390f0`、`98af373`、`8929075`）；GitHub Actions 全量流水线（`ci` 6/6、`computer-use` 3/3、`docs-site`）全绿。

### 跨平台 OS 沙箱与路径安全

- **Linux `bwrap+seccomp` 自包装器修复（`32390f0`）**：`internal/security/sandbox.go` 在 `--` 前增加 `--ro-bind` 挂载规范化后的当前可执行文件，解决二进制位于 `/tmp` 时被 `--tmpfs /tmp` 遮蔽导致的 `execvp: No such file or directory`。
- **持久化 Shell cwd 穿透 `bwrap`（`32390f0`）**：`internal/tools/shell_persist.go`、`bg.go`、`shell.go` 改用独立 `forge-cwd-*` 临时目录并通过 `ExtraWritable` 绑定进沙箱，同时保持工作区根目录可写（`cd ..` 后仍可在根目录操作）。
- **macOS Seatbelt 符号链接规范化（`98af373`）**：`SeatbeltProfile` 同时为可写路径及其 `filepath.EvalSymlinks` 规范化目标生成 `(allow file-write* (subpath ...))`，解决 macOS `/var` → `/private/var` 下写操作报 `Operation not permitted`。
- **Landlock allowlist 符号链接展开（`98af373`）**：`landlockAllowlist` 对拒绝目录/文件同步展开符号链接规范路径，避免 macOS `/private/var` 与 Windows 8.3 短路径下拒绝项绕过过滤。
- **Windows 8.3 短路径与符号链接路径比较（`32390f0`、`98af373`）**：`security.ResolveWithin` 兼容 Windows 8.3 短路径（如 `RUNNER~1`）及符号链接工作区下的规范化绝对路径，同时保留相对路径逃逸与符号链接越界拦截；Worktree `normalizePathForCompare` 同步做符号链接/短路径规范化。

### 依赖安全与跨平台修复

- **升级 `golang.org/x/net` 至 `v0.64.0`（`32390f0`）**：由 `v0.61.0` 升级并整理间接依赖，消除 `govulncheck` 检出的 `GO-2026-7052` 可达漏洞（同时更新 `x/sync v0.25.0`、`x/term v0.48.0`、`x/text v0.44.0`）。
- **Unix `go vet` 修复（`32390f0`）**：修复 `internal/tui/clipboard_unix.go` 第 62、91 行 `fmt.Errorf` 非字面量格式串问题，恢复 Linux/macOS `go vet` 全绿。
- **Linux `computeruse` 移动同步（`32390f0`）**：`Move` 改用 `xdotool mousemove --sync`，确保指针移动经 X Server 确认。

### CI、测试与文档站

- **GitHub Pages 文档站上线（`b6bd9cc`）**：开启 GitHub Pages（`workflow` 模式），`docs.yml` 配置 `enablement: true` 并上线 https://mirelth.github.io/Mirelth-Forge/。
- **跨平台 CI 全绿修复（`32390f0`、`98af373`、`8929075`）**：移除已废弃的 `legacy-ts` Job；`computer-use` Xvfb 增加 `-noreset` 防止无客户端时指针重置回中心；评测脚本 `internal/eval/scripted.go` 改用可移植 `sed` 重定向 + `mv` 兼容 macOS BSD `sed`；`TestSeccompReexecChildHelper` 增加 `runtime.LockOSThread()` 与 30s 超时防止 `-race` 下 `PTRACE_TRACEME` 挂起；适配提权 Windows Runner ACL 单测与 Windows 专属 Shell 测试隔离。

## [1.1.0] — 2026-12-20

> **发布说明与评测基线声明**：本版本正式发布 `v1.1.0`，包含下方 `v1.1.0-rc1` 的全部核心引擎、评测管线与沙箱增强，以及此后 16 个提交（`88711f2`–`8f3edb7`）完成的原生并发工具循环、Forge Colony（蚁群）与全屏 TUI 全面重构。对外最新**全量**正式基线仍为 v1.0.0（Terminal-Bench 2.0 `62/89 = 69.7%`；InjecAgent `100/100`、AgentDojo `86/97`）。`v1.1.0` 周期已完成真实 Docker Harbor **L1-12**（`5/12`）、**L1-27**（`13/27 = 48.1%`，扣 2 题 Debian 404 为 `13/25 = 52.0%`，0 例 502，`cache_read_tokens = 55,580,780`，`\$4.2504`）、**L2 抽样 34 题**（`26/34 = 76.5%`，覆盖 23 道 v1.0.0 原通过题 **23/23 零回归**，`cache_read_tokens = 17,171,311`，`\$1.6490`）与 **P3-5 真机只读 GUI 冒烟**（PASS 0.89s，`windows-gdi-helper 2560x1440`）；完整 L2-89、Multi-SWE、InjecAgent/AgentDojo 线上复跑与在线 OSWorld-lite 仍待后续补齐。逐项证据见 [docs/roadmap-v1.1-plan.md](docs/roadmap-v1.1-plan.md) 第七节，基线索引见 [docs/eval-baselines/README.md](docs/eval-baselines/README.md)。

### 核心运行时、工具面与自动化（`88711f2`）

- **原生并发只读工具循环与实时 SSE**：新增 Native Parallel Tool Loop，单轮内多个只读工具并发执行、写操作保持串行隔离；接通实时流式 SSE 输出与增量工具状态。
- **默认开启延迟工具加载与极简提示词**：交互模式默认启用 `DeferTools=true`（可通过 `Ctrl+F` 或 `/tools [defer|full]` 实时切换），新增 `minimal` 精简工具档位并大幅精简系统提示词，显著降低首轮 Token 开销。
- **浏览器与桌面自动化加固**：进一步强化无头浏览器与桌面自动化路径的稳定性与安全边界。

### Forge Colony（蚁群多子代理协作，`88711f2`、`a104b81`）

- **正式品牌化为 Forge Colony（蚁群）**：多子代理协作体系主命令改为 `/colony`（保留 `/ants`、`/team` 别名）。
- **交互式 Colony Hub 面板（`Alt+A`）**：支持在运行期实时查看各蚁群成员状态、上下切换成员并预览成员输出。

### 四模式工作流与首次 Auto 确认（`01b32bd`）

- **四模式循环切换**：在 `build`（可读写）、`plan`（只读规划）基础上新增 `ask`（写前逐次确认）与 `auto`（全自动免确认），支持 `Shift+Tab` / `Ctrl+P` 或 `/build`、`/plan`、`/ask`、`/auto` 即时切换。
- **首次 `auto` 风险确认**：首次进入 `auto` 模式时弹出用户确认弹窗，避免误触发无审批写入。

### 全屏 TUI 交互与视觉全面重构（`a97cb1b`–`8f3edb7`）

- **视觉与启动体验**：重绘高清半块像素渐变 Forge Logo 与 3 阶段启动动画（`0e04575`）；在 Windows Terminal（`WT_SESSION`）下优先启用 TrueColor，修复继承 `TERM=dumb` 时退化为黑白 `#` 字符（`a97cb1b`）。
- **Windows 原生输入与全屏鼠标 HitMap**：改用 Win32 原生 `ReadConsoleInputW` 解析组合键，彻底修复 `Shift+Tab` 泄漏 `^[[Z`（`8272940`）；修复 Windows 原生鼠标滚轮滚动历史对话流（`fc7c294`），并构建全屏左键 `HitMap` 点击交互（状态栏切模式/模型/思考/沙箱，点击思考块/Diff/Bash/轨迹展开折叠，点击复制/重试/高上下文压缩/Todo 勾选，`0e5af5e`、`a221b70`）。
- **两段式底部状态栏与视觉细节对齐**：重构为 OMP 风格顶部嵌入分隔线（左 `▸▸ 模式 · 模型`，右 `思考强度 · 上下文进度 · 费用`）与底部清爽提示栏（左快捷键/实时计时与进度，右 `sb:` 沙箱徽章），解决 80–110 列长模型名拥挤（`8f3edb7`）；修复 `/setup` CJK 列宽对齐、溢出滚动条留白、实时工具头分隔符与 Todo 面板页脚文案（`4c4d857`）。
- **交互式选择器与斜杠补全**：为全部可选斜杠命令（`/thinking`、`/skills`、`/context`、`/model`、`/provider`、`/tools`、`/agent`、`/language`、`/theme`、`/resume`、`/worktree`、`/checkpoints`、`/todo` 等）提供交互式选择器（`9c4f9d4`、`4ab6720`）；支持排序斜杠检索、四方向导航、滚动弹窗、零参命令单回车执行、补全弹窗滚轮与计数修正（`00797c1`、`36ff1ec`）。
- **实时可观测性与富卡片**：新增实时回合计时器、回合统计脚标（耗时 / Token / 估算费用 / Prompt Cache 命中率）、行级富内联 Diff 卡片、语法高亮 Bash 卡片、工具轨迹折叠（`Alt+E`）与交互式分组 Todo 面板（`Alt+T`）（`0e5af5e`）。
- **高效编辑、终端协议与工作流闭环**：支持按词移动（`Ctrl+←/→`）、按词删除（`Ctrl+Backspace`）、输入撤销（`Ctrl+Z`）、复制最新回复（`Ctrl+Y` / `/copy`）、历史输入检索（`Ctrl+R`）、对话全文检索（`Ctrl+S`）、双击 `Esc×2` 回溯检查点、快捷切模型（`Alt+P`）、自定义 `~/.forge/keybindings.json` 与 `/reload`、失败回合一键重试、图片拖拽挂载、高上下文一键压缩，以及 OSC 0 窗口标题 / OSC 9;4 终端进度条 / OSC 8 文件超链接（`a104b81`、`a221b70`）。
- **中英双语同步**：`zh-CN` / `en-US` locale 词条由 541 条扩充至 **763 条**，100% 同步并通过完整性与源码覆盖测试。

## [1.1.0-rc1] — 2026-12-19（预发布候选）

> **预发布状态**：本版本为 `v1.1.0` 预发布候选（`cmd/forge/main.go` `version = "1.1.0-rc1"`，本地构建包输出至 `dist-release/v1.1.0-rc1/`；尚未打 tag、未推送、未创建 GitHub Release、未提交 Harbor 上游 PR）。对外最新**全量**正式基线仍为 v1.0.0（Terminal-Bench 2.0 `62/89 = 69.7%`；InjecAgent `100/100`、AgentDojo `86/97`）。本候选已通过真实 Docker Harbor **L1-12**（`5/12`、`eval-reports/l1-12-v1.1.md`）、**L1-27**（`13/27 = 48.1%`，扣 2 题 Debian 404 为 `13/25 = 52.0%`，0 例 502，`cache_read_tokens = 55,580,780`，`\$4.2504`，22/22 ATIF 校验通过，`eval-reports/l1-27-v1.1.md`）、**L2 抽样 34 题**（`26/34 = 76.5%`，覆盖 23 道 v1.0.0 原通过题 **23/23 零回归**，`cache_read_tokens = 17,171,311`，`\$1.6490`，`eval-reports/l2-partial-34-v1.1.md`）与 **P3-5 真机只读 GUI 冒烟**（PASS 0.89s，`windows-gdi-helper 2560x1440`）；完整 L2-89、Multi-SWE（Harbor 0.28.0 registry 不含 `multi-swe-flash`/`harbor-index`）、InjecAgent/AgentDojo 线上复跑与在线 OSWorld-lite 仍待正式 `v1.1.0` 前补齐。逐项证据见 [docs/roadmap-v1.1-plan.md](docs/roadmap-v1.1-plan.md) 第七节，基线索引见 [docs/eval-baselines/README.md](docs/eval-baselines/README.md)。

### 实测修复（`2c49ed1`、`26a216f`）

- **Anthropic 默认输出上限与流式缓存统计（`2c49ed1`）**：将 `defaultAnthropicMaxTokens` 由 `8192` 提至 `32768`（消除深度推理回合因 8192 上限导致的空回复 HTTP 502）；在 `nativeAnthropicProvider.Stream` 与 `toolStreamProvider.openAnthropicTools` 的 `message_delta.usage` 中补解析 `cache_creation_input_tokens` / `cache_read_input_tokens`（L1-27 实测 `cache_read_tokens` 达 `55.6M`）；`cli_runonce.go` 的 live/超时 pending 用量快照在 `CostUSD == 0` 时回退 `EstimateCostUSD`，避免 `AgentTimeoutError` 记录 `cost_usd: 0`；同步修正 `eval/harbor/test_forge_agent.py` 适配 Harbor 0.28.0 `set -o pipefail` 命令前缀（34/34 OK）。
- **长周期额度耗尽 429 快速失败（`26a216f`）**：`internal/config/stream_http.go` 增加 `maxStreamRetryAfter = 60s` 上限及额度耗尽标识（`weekly_credit_limit`、`monthly_credit_limit`、`daily_credit_limit`、`used 100% of your`、`credit balance is too low`、`exceeded your current quota`），命中时立即中止重试与非流式回退，避免在长周期 429 下阻塞至 `AgentTimeoutError`；新增 `TestStreamFailsFastOnQuota429AndLongRetryAfter`。

### 安全与 Agent Loop 内核（P1-8 / P1-1 / P1-2 / P1-3 / P2-4）

- **P1-8 实时观测重复调用豁免与外泄审批缺口修复（`5dcf17e`，merge `da06278`）**：`duplicate-call guard` 豁免 `task_output`、`computer_screenshot`、`computer_windows`、`computer_ui_tree`、`browser_observe`、`browser_screenshot`、`diagnostics` 等实时观测工具；mutating 工具成功后重置只读调用签名；`isExfilSensitiveTool` 纳入 `computer_click/type/key/drag/focus/act/program`、`browser_click/type/program` 与非只读 `mcp__*`；`computer_windows` 输出经 `security.WrapUntrustedData` 封装并 `MarkTainted`。离线覆盖见 `internal/tools/p1_8_tool_guard_test.go`。
- **P1-1 回合内观测折叠（`d13f4b2`、`bff35ae`、`1274297`、`b82f712`，merge `83eebf8`）**：新增 `internal/runtime/engine_obs_mask.go`，发送请求前做非破坏性投影：保留最近 `K=5` 轮完整工具输出，更早且超阈值输出折叠为单行摘要 + 退出码/首条错误行 + `output_store` ID，并按批推进水位线以保持前缀缓存稳定；最近修改文件的关键错误帧豁免；支持 `FORGE_OBS_MASK=0`、`FORGE_OBS_KEEP_RECENT`、`FORGE_OBS_MASK_BATCH`、`FORGE_OBS_FOLD_CHARS`。
- **P1-2 阶段感知收敛守卫（同批提交）**：`engine_loop_guard.go` + `p1_2_convergence.go` 追踪 `hasMutatingCall`/`readOnlyStreak`/`editsCount`/`hasVerifyAfterLastEdit`，在零修改且已用 ≥50% 轮次或连续 ≥6 轮纯只读探索时注入 `<edit-checkpoint>`，落盘后缺验证时注入 `<verify-before-finish>`；按阶段本地分类只读 shell 语法。
- **P1-3 `task_output` 自适应长等待与 headless Shell cwd 持久化（`65c4db6`、`206dd89`，merge `234f629`）**：传入 `id` 且未显式 `wait=false` 时默认阻塞等待，默认等待 60s、单次上限 180s，连续运行中附输出增量与退避指引；headless/评测模式（以 `FORGE_USAGE_JSON` 标记，`FORGE_HEADLESS=0` 可关）默认启用 `FORGE_SHELL_PERSIST=1`，`FORGE_SHELL_PERSIST=0` 显式关闭。
- **P2-4 单回合超限检查点交接与 Synth 循环 ADR（`9e07793`、`d98fb84`、`40899c2`，merge `8593426`）**：`internal/runtime/p2_4_handoff.go` 在 `toolCalls > 0` 且命中 90% 窗口红线或真实 413/`ContextLengthExceeded` 时生成四段式检查点摘要（原始目标 / 已修改文件清单 / 已确认事实 / 剩余步骤；密钥脱敏、8KiB 预算），在干净上下文接续剩余轮次，每回合最多 2 次交接；`docs/adr-agent-loop-control.md` 定稿：Synth v8 单轮多工具默认串行、内部并行开关不可达且非只读感知，PTC `tools.parallel` 是当前唯一并发只读原语，v1.2 决定自建 Forge 原生标准 Agent Loop。

### 工具面、大仓代码智能与工具自愈（P1-4 / P2-1 / P2-2）

- **P1-4 场景化 `tool_profile`（`7b73446`、`6281e51`，merge `66b408b`）**：新增 `full`（交互默认）/`coding`/`headless`/`desktop` 四档，`--tool-profile` / `FORGE_TOOL_PROFILE` / 配置 `toolProfile`；`forge -p`/run 与 Harbor `ForgeAgent` 默认 `headless` 并强制 `DeferTools=true`；`headless` 隐藏 `cron_*`、`team_board`、`mcp_add_server`、`ask_user`、`browser_*`、`computer_*` 及无可用后端时的 `lsp_*`；工具定义按名称确定性排序；默认档位不落盘、子代理工具同样按档位过滤。离线单测覆盖 headless 暴露 ≤12 工具与 schema 收缩、desktop/full 零退化（`internal/tools/p1_4_profile_test.go`）。
- **P2-1 `repo_map` v2 与 `batch_read`（`3884b4a`、`f2e40cc`、`8f27c36`、`536db4b`、`135aa41`，merge `d6b35f1`）**：`internal/tools/p2_1_repomap.go` 新增 `path`/`query`/`max_lines`（默认 200、上限 600）/`depth`，扩展 Go、TS/JS、Rust、Python、Java、C/C++、Pony 顶层声明提取与行号区间；新增 `batch_read` 批量并行只读原语（严格预算、读记录与 stale guard、UTF-16 2–16MB 回退、大文件流式哈希）；单测含 7 语言符号提取与 10,000 文件扫描 <500ms。
- **P2-2 参数前置校验自愈与编辑容错（`5fc08ba`、`aff366d`，merge `a6e4879`）**：`guardedTool.Execute` 执行前做 schema 校验并返回结构化纠错（字段名、期望类型、示例，含 `oneOf`）；`diagnoseEditMiss` 在匹配失败时返回最接近代码块行号区间与缩进差异；补充大仓只读探索子代理触发准则与摘要规范（`internal/runtime/p2_2_subagent_guidance_test.go`）。

### 成本、Prompt Cache 与多模态（P1-5 / P1-7 / P2-6）

- **P1-5 OpenAI/DeepSeek 缓存统计与 `reasoning_content`（`b7e70c2`，merge `b52e702`；`c919623`，merge `8f2f1ac`）**：解析 `prompt_tokens_details.cached_tokens` 与 DeepSeek `prompt_cache_hit_tokens`/`prompt_cache_miss_tokens`，汇入 `CacheStats`、`FORGE_USAGE_JSON` 与 ATIF；`reasoning_content`/`reasoning` 流式解析、Thought 事件透传与回传策略（默认 `auto` 仅在轮内工具循环回传，`interleaved` 全量回传，`off` 关闭；`FORGE_REASONING_STRATEGY`/`FORGE_REASONING_REPLAY`）；`RunTurn` 捕获推理 Thought 流；系统提示日期快照固定在引擎初始化，并新增双协议前缀字节稳定性测试。**真实网关 `cache_read_tokens > 0` 与费用降幅未实测。**
- **P1-7 跨协议 Tool Image Sidecar 与图像滑动窗（`8884c7a`、`944fb56`、`d6f7deb`，merge `bbeab6d`）**：`computer_screenshot`/`browser_screenshot`/图片 `read_file` 共用图像桥，视觉主模型直接收图（非视觉模型降级 `AnalyzeImage`）；Anthropic 原生 `tool_result` image 块、Gemini/Vertex `inlineData`、OpenAI 兼容网关合成随后 `user` 图像帧或直出模式；默认仅保留最近 2 张原生图像（`FORGE_TOOL_IMAGE_WINDOW`），更早截图折叠为文字摘要；拒绝伪造图像标记；覆盖 JPEG/GIF、Gemini 瞬断重试、流式、非流式回退、`CallTools` 与 reasoning 回放路径。
- **P2-6 零 CGO UI 控件树、Goja 复合动作与本地 Web 闭环（`6e7e33d`，merge `c5d3b1a`）**：新增 `computer_ui_tree`（Windows PowerShell UIAutomation / macOS JXA AX / Linux AT-SPI·xdotool 回退）、`computer_act` 与 `computer_program`（Goja 沙箱，click→type→key→wait_settle→diff→screenshot）及屏幕差变化检测；`--browser-allow-loopback` / `FORGE_BROWSER_ALLOW_LOOPBACK=1` 显式放行 localhost/127.0.0.1/::1，云元数据 `169.254.169.254` 与私有网段仍永久拦截。

### 独立验收闭环（P2-3）

- **P2-3 Independent Verifier Pass（`e9c6589`、`ebb107d`、`8e8ec98`，merge `9e5dcf2`）**：`--verify off|auto|always` / `auto_verify`（默认 `auto`：仅当回合有实际文件修改且工具调用 ≥5 次时触发，`always` 跳过复杂度阈值）；干净上下文 Verifier 只接收原始需求、`git diff` 与产物清单，使用受限只读工具和受控命令白名单（30s 超时、输出脱敏与 `<untrusted-data>` 封装）；硬预算为每回合最多 1 次验收、Verifier 累计最多 8 轮、主 Agent 最多 2 轮返工，超限优雅停止；验收失败时以 `<independent-verifier-feedback>` 驱动返工；验收产物按 cwd 收敛并做每回合 delta。

### 评测管线、离线门禁、Computer Use 基准与横向对比（P1-6 / P2-5 / P3-1 / P3-5）

- **P1-6 评测去噪、版本门禁与 Multi-SWE 抽样集（`efe8921`、`84e9c71`、`c2f8d2d`，merge `61d8a9c`）**：`classify_harbor_failures.py` 新增 `infra_verifier_error` 类别（`verifier/test-stdout.txt` 中上游 apt-get 404、`Failed to fetch`、`curl`/`uvx` 缺失、uv 引导失败等），从 `verifier_failed` 剥离；`ForgeAgent` 与 L1/L2 入口增加版本/提交强校验（`expected_version`/`expected_commit`，内嵌 `vcs.revision` 对仓库 HEAD，`FORGE_EXPECTED_VERSION`/`FORGE_EXPECTED_COMMIT`），默认拒绝脏构建二进制（`FORGE_ALLOW_DIRTY_BINARY` 显式放行）；新增 `docs/eval-baselines/multi-swe-l1-subset.json`（40 题、8 仓，含 14 题横向对比切片）。
- **P2-5 L0 守卫与垂直 Skill（`2e56273`，merge `e8ff3ef`）**：`TestRealworldRegressionSuiteP25Guards` 沉淀 7 个离线守卫（回合内折叠、零修改中段检查点、`task_output` 长等待、实时观测免误杀、工具参数自愈、Verifier 返工、OpenAI 缓存/思考链记账）；新增内置 Skill `multi-repo-debug` 与 `devops-sre-runbook`。
- **P3-1 同模型横向对比离线套件（`1e00941`、`82e3316`，merge `63c8ab4`）**：`eval/harbor/harness_comparison.json`（schema_version 2）与 `scripts/compare_harbor_harnesses.py` 支持 `--suite harbor-index|multi-swe-l1|all`、14 题 Multi-SWE 切片、确定性聚合（Pass@1 / Input·Cache Tokens / 费用 / 中位耗时 / 工具调用 / 异常）与不完整目录排除，`--aggregate` 输出与 Markdown 同源的 JSON；方案、指标口径与结果模板见 `docs/eval-baselines/harbor-harness-comparison.md`。**真实多 Harness 横向批次未执行。**
- **P3-5 Computer Use 离线基准与屏幕注入验收（`d6e7c6b`、`c357fcc`，merge `7eff8f3`）**：`SimDesktop` 离线确定性环境运行 OSWorld-lite 12 题，单步计划 12/12（74 轮）对比复合动作 12/12（24 轮，轮次 -67.57%），Smoke 4/4；屏幕提示词注入对抗 5 载荷 × 5 入口 25/25 安全封装、12/12 诱导动作被拒（11/11 走污点升级）；报告见 `docs/eval-baselines/computer-use-v1.1.0.md`，任务定义见 `computer-use-osworld-lite.json`。**仅为离线模拟结果：未执行真机 GUI、真实模型调用与官方 OSWorld 跑分。**

### 发布准备与文档（P3-4）

- 新增 `docs/eval-baselines/README.md` 基线索引；在 `docs/roadmap-v1.1-plan.md` 追加第七节实施状态与验收附录；同步 `docs/eval.md`、`docs/eval-baselines/harbor-upstream-pr.md` 与 `docs/eval-baselines/terminal-bench-2.0-v1.0.0-roadmap.md`；登记并行产出的 `docs/eval-baselines/v1.1.0-offline-verification.md` 路径（若合并时尚未落地则标记待补）。
- **明确未做**：未改 `cmd/forge` 版本号；未创建 `v1.1.0` tag 或全平台发版包；未向 `harbor-framework/harbor` 提交上游 PR；未运行真实 Harbor L1-27 / L2-89、Multi-SWE 复测、InjecAgent 复跑、同模型横向批次与真机 Computer Use。具体剩余步骤见 `docs/roadmap-v1.1-plan.md` 第 7.3 节。

## [Unreleased] — 2026-12-16

### 评测（Harbor P2 能力与离线回归）

- **ATIF 轨迹导出（P2-1）**：`eval/harbor/forge_agent.py` 声明 `AgentCapabilities(atif=True)`，每次 trial 结束后下载容器内 `/tmp/forge-home` 会话，读取最新 `snapshot.json` + `events.jsonl` 转换为 `ATIF-v1.5` 并原子写入 trial 的 `agent/trajectory.json`；usage 写入 `final_metrics`（tokens / cost / steps，缓存创建 token 记入 `extra.cache_creation_tokens`）并同步到最后一个 agent step 的 `metrics`；旧会话无结构化工具调用时从 `forge.log` 的 `[tool]` 行合成 `forge-log-N` 并加 `notes`；导出失败仅 warning，不影响 trial 结果。`eval/harbor/test_forge_agent.py` 扩到 25 个离线单测（含无 Harbor 依赖的 stub 路径）；测试 fake 环境同时实现 `exec` 与 `exec_as_agent`，已在真实 Harbor 0.28.0 安装环境（uv tools site-packages）复跑 25/25 通过。
- **`max_turns` 默认 128 与 `FORGE_SANDBOX`（P0-2/P0-3 适配器部分）**：`ForgeAgent` 默认 `max_turns` 由 64 提至 128；`build_container_env` 始终显式注入 `FORGE_SANDBOX=0/1`，同时保留容器内 `config.json` 兼容旧版二进制；`install()` 解析 `forge --version` 供轨迹 `agent.version` 使用。
- **失败聚类与 LLM Judge hook（P2-1）**：新增 `scripts/classify_harbor_failures.py`（15 个单测），对 Harbor `jobs` 的 trial 按 `passed` / `max_turns_exceeded` / `stream_interrupted` / `runtime_timeout` / `verifier_timeout` / `verifier_failed` / `environment_error` / `other` 聚类，输出 JSON 与中文 Markdown 报告；要求 trial 目录存在 `result.json`，缺失的不完整目录单列为 `incomplete_dirs` 且不计入 Pass@1 分母；`exception.txt` 回退解析跳过 `Traceback (most recent call last)` 等标题行并取真实异常类型/消息（支持模块限定名）；`--llm-judge` 可选接入 OpenAI 兼容模型做根因归类（默认关闭）。已在主仓库历史批次上验证：112 个完整 trial（另有 5 个缺 `result.json` 的不完整目录被跳过并单列），passed=62 / failed=50 / Pass@1=55.4%，7 个 `pass_with_max_turns` 与 v1.0.0 基线一致。
- **三级分层回归（P2-3）**：新增共享模块 `scripts/harbor_eval_common.py` 与 `scripts/eval_l0_gate.py`（L0 离线门禁默认 fast 模式：适配器/脚本单测、`forge --eval --eval-scripted` 校验 18 题 11 通过、`go test ./internal/eval -run 'TestRealworldRegressionSuite|TestRealworldSuiteScriptedBaseline'`，本机实测默认 fast 模式 30.1s < 60s；`--full` 跑完整 `go test ./internal/eval`，本机实测 66.5s；`--fast` 保留为兼容别名）、`scripts/eval_l1_errorset.py`（L1 自动提取 v1.0.0 基线 27 道非 PASS 错题，支持 `--list`/`--category`/`--select`/`--tasks`/`--dry-run` 并自动聚类）、`scripts/eval_l2_release.py`（L2 全量 89 题发版基线）；`latest_job_dir` 的相对 `--jobs-dir` 按仓库根解析；配置/对比/聚合脚本 `scripts/compare_harbor_harnesses.py` 与 `eval/harbor/harness_comparison.json`（Forge / Terminus-2 / OpenCode / Claude Code / Codex CLI 同模型同题对比，独立 jobs 目录与 Markdown 汇总表/JSON 逐 trial 明细，跳过缺少 `result.json` 的不完整目录）；33 个脚本单测覆盖命令构造、错题集映射、异常解析、结果聚合、空目录与不完整目录跳过、L0 默认/全量模式与 dry-run。
- **离线守卫回归**：`internal/eval` 新增第 4 个 `RealworldRegression` — `regression-stream-empty-retry`，用本地 `httptest` 脚本空 200 `text/event-stream` 响应，断言单请求流式路径重试 1 次（服务端共 2 次请求）并通过 channel 返回含 `without content` 的错误 chunk，而不是当成空成功响应；`docs/self-bootstrap.md` 与 `docs/eval.md` 同步为四个守卫。
- **文档（P2-2/P2-4）**：新增 `docs/eval-baselines/harbor-harness-comparison.md`（同模型横向对比方案、指标口径、结果表模板与限制）与 `docs/eval-baselines/harbor-upstream-pr.md`（零 CGO 单二进制差异化定位、上游 PR 文件/ATIF capabilities/测试/许可证/安全审计清单与提交维护步骤）；更新 `eval/harbor/README.md`（ATIF 导出、三级回归、失败聚类、横向对比、`max_turns=128` 与 `FORGE_SANDBOX`）、`docs/eval.md`、`docs/self-bootstrap.md` 与 `docs/eval-baselines/terminal-bench-2.0-v1.0.0-roadmap.md`（第六节 P2 实施状态、验收命令与未闭环项）。

> 未执行项（2026-12-16）：真实 Harbor L1（27 题）/ L2（89 题）批次、`harbor-index` 同模型横向对比与 LLM Judge 真实调用均需 Docker 与模型 API Key，本机未运行；真实 Harbor 0.28.0 环境下的适配器 25 个单测已复跑通过、ATIF 输出经 `TrajectoryValidator` 验证，但 `harbor view jobs` 界面回放未验证；基线仍沿用 v1.0.0（62/89，69.7%）。`internal/eval` 全量测试（`go test ./internal/eval -count=1`，约 52s）与新增 Python 单测均通过。

## [1.0.0] — 2026-12-15

### 源码全面审计修复与收口

- **安全与配置**：Managed Policy 互斥白名单交集为空时改为 fail-closed（`DenyAll`）；`SaveNonSensitive` 与 `Load` 保留 `Theme` 和 `StatuslineCompact`；Windows AppContainer `CreateProcess` 补齐 `runtime.KeepAlive`；`FORGE_MUSIC_ENDPOINT` 强制非回环 HTTPS 校验；`GetVideo` 路径参数 `url.PathEscape`；修复 `forge media` 中 `OPENAI_API_KEY` 与 `DefaultBaseURL` 的环境变量回退错位。
- **流式与多云 Provider**：`stream_http.go` 改为复用包级共享 `http.Client` 连接池；修复 `streamtools.go` 索引复用导致工具调用重复/丢失；Vertex 流式调用补齐唯一 `ID`；Bedrock/Vertex 合并连续 `tool`/`user` 消息以支持并行工具结果。
- **会话与记忆**：新增零 CGO 跨进程排他文件锁（Unix `flock` / Windows `LockFileEx`）；修复 `planLogEvents` 游标覆写、补齐 `f.Sync()` 与失败 `.tmp` 清理；Memory v2 修复时间衰减秒/毫秒单位错配并改为召回最终单次 `touch`。
- **运行时、浏览器、TUI 与 Eval**：`Engine` 补齐 `metaMu` 锁保护、`/agui` 动态读取最新 `Agent`、UTF-8 截断改用 `TruncateRunes`、`saveSession` 错误写入 `warnings`、Goal 续轮透传子轮次错误；清理 `bash` 熔断硬编码提示；修复 CDP `waitEvent` 处理器泄漏；TUI 增加 `pendingMsg` FIFO 防丢事件、条目渲染行缓存、异步 `!cmd`、外部编辑器 raw mode 暂挂恢复、Setup `Ctrl+V` 粘贴与补全 `Space` 确认；Eval 为 `runGoCmd` 增加 2 分钟超时、`AggregateRuns` 保留并聚合 Judge 评分，新增 `EvidenceJudge` 将工作区 Diff 与自动验证结果注入裁判提示词。
- **仓库治理与验证**：移除历史 `legacy-ts/` 目录（89 个文件），将 `internal/tools/fs.go`、`internal/config/config.go`、`internal/tui/app.go` 按职责拆分为聚焦子文件；全仓 `go vet ./...`、`CGO_ENABLED=0 go build` 与 24 个测试包全绿。

### 修复与工具治理（P0）

- **Windows 后台 Shell（P0-1，`2e579a8`）**：`TaskManager.Start` 不再硬编码 `cmd.exe`，复用前台 `currentShell()` 的 Git Bash / pwsh / cmd.exe 选择与路径策略，`FORGE_SHELL` 在后台任务同样生效；UTF-16 控制台输出继续解码。
- **工具输出与读取治理（P0-2，`59a830e`）**：非豁免工具统一受 50,000 字符总量与 2,000 字符单行上限约束，超限落 `Outputs`、上下文只留头尾预览与 `read_tool_output` 指引；`read_file` 新增 `max_chars`（默认/上限 100,000）、超大文件流式分页、`Next Read` 参数与 `3/5/8/12` 阶梯重复读警示（第 12 次拦截）。
- **写前校验与编码（P0-3，`59a830e`）**：`write_file` 拒绝覆盖本会话从未读过的已有文件；`apply_patch` 对 `update`/`delete` 目标做 `CheckNotStale` 并在落盘后 `Record`；`edit_file`/`write_file` 保留 UTF-16 LE/BE BOM、GBK 与 CRLF/LF。
- **`grep` 原语（P0-4，`59a830e`）**：新增 `output_mode=files_with_matches|content|count`、`case_sensitive`、`context`、`multiline`、`offset`、`head_limit`；`files_with_matches` 按修改时间排序，纯 Go fallback 与 ripgrep 契约一致。
- **超时转后台与 cron（P0-5，`4169aa3` 等）**：前台 `bash` 超时且仍在运行会移交后台并返回 `task_id`，不再直接 kill；任务输出写独立日志文件并在空闲/下一轮注入完成通知；新增 `cron_create`/`cron_list`/`cron_delete`（5 段本地时间、一次性任务、单会话 50、Prompt 8KB、默认 7 天过期）。
- **ToolLearning 参数复用（P0-7，`ee3b5e0`）**：阻止 Synth 自动挂载的 `MemoryToolLearner` 用历史参数改写当前同名工具调用（例如 `write_file a` 后 `write_file b` 实际写回 `a`，`read_file b` 被误计重复读）；会话记忆与历史回读保留，审批/沙箱/重复读语义不变。

### 评测

- **`realworld` 扩到 18 题（P0-6，`691f030`/`798f14d`）**：新增多包重构、并发竞态、跨轮 Goal + 外部日志回放、超长规格、2600 行分页精确编辑、依赖倒置、panic 栈回溯、生成器契约漂移；`smoke` 27 题不变，`all` = 45 题。
- **多次采样（`--eval-runs N`）**：输出 Pass@1 均值/方差/标准差/区间、Pass@k、Pass^k、逐题多次采样与平均轮次；种子 `_test.go` 与关键文件 SHA-256 防篡改。
- **离线 scripted 基线（2026-12-13）**：`--eval-scripted --eval-runs 3` 覆盖 11/18，Pass@1 61.1%，方差 0、工具错误/重复读/截断 0；报告见 `docs/eval-baselines/realworld-v0.9-pre.md`。**该数值只验证管线与用例结构，不是模型能力基线。** 本机无 API key、模型网关不可达，真实模型基线尚未产出。

### 运行时与协作

- **上下文压缩（P1-1，`1ac9a25`/`5178504`）**：新增 `compaction` 配置（`triggerRatio` 0.85、`reservedTokens` 默认 2%、`keepRecentTokens` 20,000、可选 `model`）；压缩请求溢出按 `[0.7, 0.5, 0.35]` 递进缩容重试（最多 5 次）；识别 413 / `context_length_exceeded` 后 reactive compact 并原位重试，不重放已执行工具；结构化交接摘要。
- **PTC 调优（P1-2，`f27b233`）**：`run_code` 描述限定为多文件批量检索/聚合/过滤，推荐 `tools.parallel` + `store`/`load`；指标区分模型发起的 `run_code` 次数与内部桥接调用。**真实模型 A/B 仍未验证**，`run_code` 保持 opt-in。
- **Plan 模式（P1-3，`b1b2dfc`/`2df9323`）**：新增 `exit_plan_mode`，方案持久化到 `<dataDir>/plans/<session>.md`，支持 `summary`、完整计划与最多 8 个 `options[]`；批准后自动切 Build，修订/反馈留在 Plan；非交互环境给出明确错误。
- **Worktree 与审查门禁（P1-4，`8112416` 等）**：`forge -w [名称]` / `--worktree-base`、TUI `/worktree [list|create|switch|cleanup]`、命名分支 `forge/<id>`、脏状态安全复用、`.worktreeinclude`；`team` 增加持久化 mission 记录、只读 reviewer 审查分支 diff、rebase + 验证命令 + merge gate 与消息板纠偏。
- **工程门禁（P1-5，`9bbc4d8`）**：release 安装冒烟脚本（Linux/macOS/Windows）、`govulncheck`、增量 `golangci-lint`、ACP/RPC 黄金帧、TUI 终端状态恢复测试。工作流与脚本已提交，尚未在真实 CI/打包产物上执行。

### 存储、插件、治理与沙箱（P2）

- **Append-only 会话（P2-1，`d925efd` 等）**：`sessions/<id>/events.jsonl` 追加写 + 周期 `snapshot.json`，commit 边界恢复、末尾半行修复、旧 `<id>.json` 只读迁移；`ErrSessionChanged`/`ErrNodeConflict` 拒绝陈旧与冲突写入。新增 `forge import-sessions`（Claude Code/Codex，`--source`/`--since`/`--root`/`--limit`/`--dry-run`/`--json`，来源标记与脱敏）。
- **Skills 与插件清单（P2-2，`4cca311` 等）**：Skills 支持 `~/.agents/skills`、git 根到 cwd 的 `.agents/skills`、`extra_skill_dirs`、`disabled_skills`；内置 19 个技能（18 个文件技能 + `mcp-config`）。`forge.plugin.json` 支持 Skills/Slash Commands/MCP/受限 Prompt，`official`/`custom`/`local` 三级信任，校验 symlink/junction 逃逸、`bundleSha256` 与加载时复验；项目插件 MCP 需 `/mcp-trust`。新增 `/mcp login <server>`、`mcp-config` 技能与 `mcpLazySchemas` 懒加载。
- **Managed Policy 与 JSON Hook（P2-3，`db7453b` 等）**：从 Linux `/etc/forge/`、macOS `/Library/Application Support/Forge/`、Windows `%ProgramData%\Forge\` 加载只读 `policy.json`/`managed.json`；Windows Known Folder + 所有者/ACL 校验，环境变量不可重定向；fail-closed、白黑名单、`approvalFloor`、`forceSandbox`、企业 Rules/Hooks 前置不可绕过。Hook stdout 支持 `decision`、`updatedInput`、`additionalContext` 与 `managed`/`global`/`project` 来源标签，兼容旧退出码/文本。
- **Linux seccomp + 出口代理（P2-4a，`fee3a27`/`abbd604`）**：纯 Go seccomp-bpf deny 表（ptrace、mount、module、io_uring 等）在 Landlock/容器 `exec` 前安装，失败诚实降级；回环 HTTP/CONNECT/SOCKS5 出口代理按 `host[:port]`/`*.domain` 白名单直连，经 `http_proxy`/`https_proxy`/`all_proxy` 注入并随子进程退出；`--sandbox-egress-allow` / `FORGE_SANDBOX_EGRESS_ALLOW`。**本机 Windows 未在真实 Linux 内核运行端到端测试。**
- **Windows AppContainer（P2-4b，`2b89f63` / 加固 `649f3c5`，merge `9a8fb53`）**：**本机实测** native 直接执行与 `run_code` 在 AppContainer 下运行；工作区/`ExtraWritable`/私有 temp 可写，cwd 外临时目录读写被拒，无 `internetClient` 时 loopback TCP 被拒（`sandbox_windows_appcontainer_test.go`、`TestRunCodeRealPlanPythonWindows`）。**由 token/ACL 保证**：无用户 SID 使 `%USERPROFILE%` 下 `.ssh`/`.aws`/`.gnupg`/`.kube`/`.docker`/凭据默认不可读（M32 人工探测）；未授予 `internetClient` 时 UDP 也不可用（能力推断，无专用 UDP 探针）。MSYS/Git Bash 与 Node.js 仍降级 `jobobject-only`，不满足条件时回退 `restricted-token`；TUI 标签为 `appcontainer (shell: jobobject-only)`。**限制**：AppContainer 下 egress 白名单是 advisory（持有 `internetClient` 可忽略代理直连），只有 `network=true` + allowlist 才注入代理；容器回环经代理需管理员 `CheckNetIsolation LoopbackExempt`。

### 文档与界面

- **i18n（`1fb47a8`）**：补齐 TUI worktree/Plan/idle 与新增 CLI 文案，locale 从 431 条扩到 541 条；`forge --help` 与子命令 usage 仍为中文。
- **文档同步**：更新 `docs/roadmap-v0.9-plan.md` 的逐项勾选、实测证据与未闭环风险；同步 `docs/eval.md`、`docs/sandbox.md`、`docs/security.md`、`docs/plugins.md`、`docs/skills.md`、`docs/mcp.md`、`docs/agents.md`、`docs/i18n.md`、`docs/index.md`、`docs/README.md` 与 README 的 v0.9 能力、入口与限制。

### 测试（2026-12-13，Windows + Git Bash）

- `CGO_ENABLED=0 go build ./...`、`go vet ./...` 通过。
- **全仓 `CGO_ENABLED=0 go test ./... -count=1` 通过**：24 个测试包全部 ok（cmd/forge 4.560s、eval 53.986s、runtime 20.250s、tools 19.782s、team 16.708s、security 5.234s、session 6.612s 等），`scripts/docs_site` 无测试文件，整轮 62.8s。
- 另有 11 个目标包的定向测试通过（tools/runtime/session/plugins/mcpext/config/security/team/eval/i18n/cmd）。
- 未执行：Linux 实机 seccomp/egress、GitHub Actions、真实打包产物 release smoke、真实模型 `realworld` 与 PTC A/B。

## [0.8.0] — 2026-12-12（v0.8 收尾态，未打 tag）

### 新增：程序化工具调用（PTC）

- **`run_code` 默认走 JavaScript PTC**：基于 `github.com/dop251/goja` 的进程内纯 Go VM（零 CGO），不启动宿主解释器；`tools.read_file/grep/glob/list_dir/edit_file/bash/web_search` 全部经原 `Guard` 路径，保留路径沙箱、审批、写前快照与审计。
- **批量与缓存**：`tools.parallel([{tool,args},...])` 并发只读调用（写/执行仍串行，`approval=all` 下整体拒绝）；`store(key,value)/load(key)` 与 `{store:"key"}` 把大结果留在沙箱内，只把结论返回主上下文。
- **硬性上限**：墙钟 60s（最大 300s）、CPU 时间片 60s、采样内存 128MiB、工具调用 200、并行 8、单结果 4MiB、输出 16KiB、源码 256KiB、缓存 64MiB；超限以不可捕获的 limit 终止 VM。
- **修复 thenable 死循环**：最终值渲染（thenable/getter）在看门狗仍启用时执行，自定义 thenable 不再绕过超时无限挂起。
- **修复嵌套工具自死锁（M17，`35ef7f5`）**：`run_code` 在 `guardedTool` 写屏障内重入同一 `Guard` 的 `bash`/`write_file`/`edit_file` 会因非重入 `sync.RWMutex` 自死锁（曾 28 分钟无输出）；现用绑定 Guard 的 context 标记跳过内层 barrier，审批、路径锁、写前快照与审计不变，并把 `write_file` 挂进 PTC 执行器。新增带 deadline 的真实 Guard 回归（嵌套 bash、write_file/edit_file、并行读、标记作用域）。
- **宿主解释器如实描述隔离级别**：`python/node/bash` 按 Seatbelt/bwrap/Landlock/Windows 受限令牌/无隔离分支生成工具描述与审批预览；无隔离时强制人工确认，`approval=never` / `--yes` 直接拒绝。

### 新增：Memory v2

- **四类结构化记忆**：`user_preference`、`session_convention`、`fact_decision`、`practice_pitfall`；默认 `memoryExtraction=llm`，可选 `heuristic`/`off`，`autoMemory` 为总开关。
- **准入与溯源**：偏好必须有用户原话证据且与内容实质重叠；作用域区分 `global`/`project`，约定强制 `project`；内容密钥替换为 `[REDACTED]`，密钥证据/私钥条目整条丢弃，一次性指令过滤。
- **整合**：批次内按 Jaccard 0.65 合并；每批候选写入后做增量整合，无候选的安静回合最多每 30 分钟整理一次；支持 `supersedes` 淘汰旧记忆；后台每 engine 最多 2 并发、单次 20s，用量计入 `/cost`。
- **召回**：按当前请求检索最多 6 条、注入最多 4 条，project 层优先，`<recalled-memory>` 标记为不可信参考。

### 新增：Goal 证据审计与 ask_user

- **独立评估器**：注入 `git status --porcelain`、`git diff --stat`、已跟踪变更文件与最近 4 条命令退出码/输出尾部（8KiB 上限），允许最多 4 步只读 `VERIFY`；写文件、执行命令或查证失败按 `NOT_DONE`。
- **预算与保真**：从目标文本解析分钟/轮次/工具调用预算；续轮 prompt 固化 Fidelity；连续 3 轮无进展或同一 blocker 重复 3 轮标记 `blocked` 并停止。
- **`ask_user`**：结构化问题 + 最多 8 个选项 + 自由文本；TUI 选择器、CLI 编号选择、RPC `ask_user/request`（需 `capabilities.askUser`）；非交互环境返回明确错误，超时/取消/断连解除挂起。

### 新增：跨平台 OS 沙箱

- **Linux Landlock**：无 bwrap 时通过包装层实际施加文件读写规则（ABI ≥ 4 限制 TCP）；UDP/raw socket 不受限，状态栏不标 `net-off`，断网请求保留人工审批。
- **Windows 写入受限令牌**：能力 SID ACL 限定工作目录/临时目录写入；读取与网络不隔离，`Everyone` 可写目录仍可写；Node.js 与 MSYS/Git Bash 识别后降级为 `jobobject-only`，避免 `0xC0000142`。
- **透明展示**：TUI 状态栏、工具描述与审批预览显示实际级别（`bwrap+net-off` / `seatbelt` / `landlock` / `restricted-token` / `jobobject-only`）。

### 新增：浏览器 observe/ref 与多步程序

- `browser_observe` 合并 DOM 与 Accessibility 树，生成文档生命周期内稳定的 `@e1…` ref；定位支持 ref → selector → role/name → text。
- `browser_program` 复用 goja 执行 `page.goto/observe/click/fill/press/waitFor/extract/screenshot`，单次调用完成“导航→等待→操作→提取”；默认 200 次操作（最大 2000）、120s（最大 300s）。
- 密码字段值始终 `[REDACTED]`，输入不回显，不提供 `evaluate`；CDP `Fetch.enable` 逐请求 SSRF 拦截保持不变。

### 新增：web_search 多源与 SearXNG opt-in

- 后端链：显式后端优先，其次 SearXNG / Tavily / Brave / Bing，最终 DuckDuckGo 兜底；失败或空结果自动降级，全部失败汇总原因，输出标明实际 `backend`。
- SearXNG 支持 `format=json`、可选 `X-API-Key`、内网实例显式 opt-in（只放行精确 origin）；单次总超时 45s、每后端 15s。

### 新增：评测与自举

- **realworld 套件 10 题**：多文件仓库、CI/失败日志、长上下文、并发与事务等；输出 Pass@1、Token、费用、工具错误率、重复读率、截断率与分类通过率，支持 `--eval-compare`。
- **真实模型基线（2026-12-12）**：`openai / openkodo/deepseek-v4.1-flash-1017`（`promptVersion v2.1`）在 `realworld` 上 **10/10**、148 次工具调用、错误率 10.8%、重复读率 11.5%、0 截断、1,066,675 tokens、$0.1725、453,342ms；套件对该模型已饱和。同题 PTC A/B 为负结果：37 vs 35 次调用、错误率 21.6% vs 11.4%、重复读率 29.7% vs 17.1%、tokens 358,190 vs 291,457，往返未下降，列为后续调优。报告与复现命令见 `docs/eval-baselines/realworld-2026-12-12.md`。
- **3 个离线守卫回归**：`regression-ptc-thenable-timeout`、`regression-windows-msys-launcher`、`regression-memory-secret-redaction`，不调用模型、无需网络，`go test ./internal/eval` 直接运行。
- **自举工作流**：新增 `docs/self-bootstrap.md`，记录用 Forge 开发 Forge 的闭环与“真实卡点 → 离线回归/realworld 用例”的沉淀规则。

### 重构与 TUI

- **编排文件拆分**：`engine.go` 2323 → 499 行，拆出 `engine_loop.go`（535）、`engine_goal.go`（500）、`engine_compact.go`（460）、`engine_subagent.go`（395）；`registry.go` 1507 → 252 行，拆出 `registry_exec.go`（448）、`registry_approval.go`（373）、`registry_register.go`（250）、`registry_spawn.go`（233）；`cli.go` 1644 → 153 行、`cmd/forge/main.go` 1413 → 125 行，按职责拆为 `cli_*.go` 与 `main_*.go`（`cli_*` 最大 389，`main_flags.go` 468）。
- **TUI 日常手感**：长工具输出默认折叠为摘要 + 首尾各 4 行，`Ctrl+O` 展开（上限 400 行）；彩色 Diff 审阅视图在窄终端去掉背景色；流式 token 按帧合并、相同帧去重；Windows/macOS/Linux 文本剪贴板回退与粘贴归一化（CRLF/NUL/括号标记）；多行输入 Home/End 行感知；窄终端 20 列下限与紧凑团队面板。

### 文档

- 新增 `docs/run-code.md`、`docs/memory.md`、`docs/goal.md`、`docs/sandbox.md`、`docs/web-search.md`、`docs/self-bootstrap.md` 与 `docs/eval-baselines/`（真实模型基线 JSON 与 Markdown）。
- 同步 `docs/roadmap-v0.8-plan.md` 的勾选、实施记录与未闭环风险；更新 `docs/security.md`、`docs/eval.md`、`docs/README.md`、`docs/index.md` 与 README。`docs/browser.md` 的 observe/ref/program 内容来自 main `315bff8`，本次仅核对未改动。

### 测试

- `go test ./internal/eval ./internal/i18n`、`go test ./internal/ptc ./internal/session`、`go test ./internal/config -run TestIdleStreamTimesOut -count=3`、`go vet ./...`、`go build ./...` 通过（基于合并 `main` `a314ab7`）。
- 新增 PTC thenable 超时、Windows MSYS 启动器识别、记忆密钥脱敏的离线回归。


## [0.7.0] - 2026-12-12

### 新增：媒体能力补齐（音乐、图像反搜、理解族）

- **`generate_music`**：OpenAI 兼容音乐接口（默认 `/audio/music`，`FORGE_MUSIC_ENDPOINT` 可覆盖），接受音频字节、URL 或 base64 三种响应，内容寻址保存到 `media/music/`。
- **`image_reverse_search`**：Bing Visual Search（`BING_VISUAL_SEARCH_KEY`，`FORGE_BING_VISUAL_URL` 仅用于测试/代理），上传图片返回相似页面/图片；图片外发按非只读工具走审批。
- **`images_understand` / `audios_understand`**：把图片/音频交给独立理解模型（`FORGE_MEDIA_VISION_MODEL` 默认 `gpt-4o-mini`、`FORGE_MEDIA_AUDIO_UNDERSTAND_MODEL` 默认 `gpt-4o-audio-preview`），避免主模型上下文被媒体占满。
- **`videos_understand`**：本机 `ffmpeg` 抽帧（默认 4 帧、上限 8）后逐帧交给视觉模型并汇总；缺 ffmpeg 时明确报错而不是静默失败。

### 新增：目标自动续轮与模型元数据

- **goal 自动续轮**：`--goal-continue N`（0..5，`FORGE_GOAL_CONTINUATIONS`）配合 `/goal`；每轮结束由独立评估器判定，未达成时代评估器给出的缺失项自动发起下一轮，深度有硬上限，用户可随时中止。
- **模型元数据探测**：启动时读取 `/models` 的 `context_length`/pricing/modalities/`tool_call`，注册为运行时模型规格，优先级高于内置目录；未知模型也能得到正确的上下文与费用（实跑同一模型费用由 `$0.0000` 变为 `$0.0151`）。
- **评测用例**：新增 `--eval-case <ID>`；新增两个严格用例（预算内合并重复常量 `≤20` 调用、长文档约束提取 `≤12` 调用），`EvalCase.MaxToolCalls` 超预算直接判 FAIL；两个用例实跑通过（15、9 次调用）。

### 新增：TUI 交互补齐

- `/queue <文本>`：本轮结束后自动发送的排队追问（复用既有队列渲染）。
- `/statusline compact|full`：紧凑状态栏（隐藏费用/思考强度），持久化到 `config.json`。
- `/theme mono|color`：mono 模式剥离 ANSI SGR（保留光标/清屏控制），持久化。
- `/hotkeys`：快捷键速查；补充斜杠命令补全与帮助。

### 新增：wire 协议流式

- **Azure OpenAI 原生 SSE**：`--provider azure` 的工具回合直接走 `api-key` + deployment + `api-version` 的流式接口。
- **Vertex AI SSE**：`:streamGenerateContent?alt=sse` 解析 text/functionCall/usage，工具回合不再退化为单次非流式。
- **Bedrock** 仍为单次非流式（AWS event-stream 二进制帧未实现），`Stream` 由一次完成回放。
- 均补充 httptest：头部/路径/查询、SSE 解析、functionCall 与 usage。

### 变更

- 版本号提升至 0.7.0；README、RELEASING、docs 示例同步。
- `docs/media.md`（媒体工具与密钥/端点）与 `docs/eval.md` 的预算/筛选说明。


## [0.6.0] - 2026-12-12

### 修复：默认链路健壮性（0.5.0 回归）

- **流式请求重试与超时**：新增 `internal/config/stream_http.go`，默认流式路径（工具开启时）不再绕过容错层：429/408/5xx/网络错误按 `Retry-After` 与指数退避重试（`FORGE_STREAM_RETRIES`，默认 3）；连接/握手/响应头超时 + 空闲读看门狗（`FORGE_STREAM_IDLE_TIMEOUT`，默认 300s），半开连接不再无限挂起。
- **空/截断流按错误处理**：SSE 无内容且无 `[DONE]` 时视为空流并重试一次，仍失败则返回明确错误；有内容但缺完成标记时返回 `provider stream truncated`。不再把空流当成功（此前会触发上游 `%!w(<nil>)`）。
- **错误不再二次放大**：流式失败改为错误 chunk 返回，避免 Synth 回退到非流式 `CallTools` 再打一遍请求（实测空流场景 HTTP 请求从 14 次降到 2 次）。
- **用量请求**：OpenAI 兼容请求默认携带 `stream_options.include_usage`，网关拒绝该字段时自动去掉重试一次。
- **回合上限可配**：新增 `--max-turns`（1..500）、`FORGE_MAX_TURNS`、RPC `initialize.params.maxTurns`；README/`--help` 补齐说明。
- **中断回合保留成果**：`RunTurn` 失败（上限/网络/取消）时保存部分回答到会话树并记录 usage，RPC 错误带 `data.answer/toolCalls/truncated`，重启后 `/resume` 仍能看到已完成的工具成果与用量。
- **上下文自动探测**：未显式配置 `contextLength` 时，启动会向 OpenAI 兼容端点 `/models` 查询模型真实窗口（`context_length`/`context_window`/`max_input_tokens`，1.5s 上限、失败静默回退），1M 上下文模型不再被按 128k 提前压缩。
- **`%!w(<nil>)` 净化补全**：引擎主路径与 RPC 错误边界统一经 `textutil.SanitizeFmtArtifacts`，trace/TUI 之外不再泄漏。

### 修复：Windows 与工具效率

- **Shell 自动探测**：`bash` 工具在 Windows 上按 `Git Bash > pwsh > cmd.exe` 探测（`FORGE_SHELL`/`FORGE_GIT_BASH` 可覆盖），工具描述动态注明解释器与“cwd 不持久”；修复 POSIX 命令被 cmd.exe 拒绝（AgentBench 中 54 次 `is not recognized`、205 条 exit≠0 的主要来源）。
- **编码兼容**：新增 `textutil.DecodeTextBytes/DecodeConsoleOutput`，控制台输出按 UTF-16 BOM / GBK / UTF-8 解码，JSON 边界始终是合法 UTF-8（AgentBench 日志中 168 处 U+FFFD 的来源）；`read_file` 支持 UTF-16 与 GBK 文件并标注 `[decoded from …]`，不再把 UTF-16 当二进制拒绝。
- **重复调用闸门**：新增 `FORGE_DUP_GUARD=off|readonly|all`（默认 readonly）：同一回合相同 tool+参数第 2 次提示、第 3 次拒绝只读调用，减少 AgentBench 统计到的 33% 完全重复调用；写操作只提示，不阻断“改完再跑测试”。

### 新增：记忆自动召回、延迟工具、程序化执行与目标评估

- **记忆按需召回 + 分层**：新增 `session.SearchPersistentMemoryRelated`（拉丁词走 FTS5，中文按 bigram LIKE，合并后按命中数/重要度/时效排序），每回合自动注入 `<recalled-memory>`（project/user 分层、与已注入的 MEMORY.md 去重），`memory_search` 同步升级；中文自然语言查询现在能召回中文记忆。
- **`tool_search` 与延迟工具**：`--defer-tools` / `FORGE_DEFER_TOOLS=1` 下只注入核心 16 个工具，其余（LSP/浏览器/桌面/媒体/记忆）通过 `tool_search` 发现后从下一回合启用（省约 3k schema tokens/轮）。
- **`run_code`（PTC 等价）**：`--run-code` / `FORGE_RUN_CODE=1` 启用，一次调用执行 python/node/bash 脚本完成多步处理（沙箱工作目录、剥离敏感 env、超时上限 300s、输出解码与截断），对应 AgentBench 中 data-analysis/tool-efficiency 的过度往返。
- **`goal` 目标评估器**：新增 `goal` 工具与 `/goal <目标>` 命令；`goal(action="check")` 由独立、无工具的评估器判定 `DONE/NOT_DONE` 并指出缺失项，目标会注入每回合上下文。
- **媒体能力扩展**：新增 `text_to_speech`（OpenAI `/audio/speech`）与 `generate_video`（`/videos` 创建 + 轮询 + 下载，内容寻址保存），与既有 `generate_image`/`edit_image`/`transcribe_audio` 一致走 `FORGE_MEDIA_API_KEY`、HTTPS 与审批。

### 新增：企业 wire 协议适配器

- **Azure OpenAI**（`--provider azure`）：deployment 路径 + `api-version` + `api-key` 头（`FORGE_AZURE_API_VERSION`）。
- **Vertex AI**（`--provider vertex`）：`generateContent` + API key（`GOOGLE_API_KEY` + `VERTEX_PROJECT`/`VERTEX_LOCATION`，或 `--base-url`），支持 functionCall/functionResponse。
- **AWS Bedrock**（`--provider bedrock`）：Converse API + SigV4（`AWS_ACCESS_KEY_ID`/`AWS_SECRET_ACCESS_KEY`/`AWS_SESSION_TOKEN`/`AWS_REGION`），支持 `toolUse`/`toolResult`。
- 三者均为单次非流式调用（`Stream` 由单次完成回放），工具回合仍可命中 Forge 的单请求缓存；补充请求形状、鉴权头、tool 解析与 usage 的 httptest 单测。

### 测试

- 新增 20+ 用例：429/5xx 重试、重试耗尽、空流/截断流、idle 超时、usage 字段与 400 回退、`maxTurns` 优先级、失败回合落盘与用量、目标评估、`run_code`、`tool_search`、重复调用闸门、GBK/UTF-16 编解码、Azure/Vertex/Bedrock 请求与解析、媒体 TTS/视频。
- `go vet ./...` 通过；`go test ./... -count=1` 全绿；`--selftest` 10/10。

## [0.5.0] - 2026-12-12

### 新增：单请求工具调用、发布工程与文档站生成器（第六批）

- **单请求工具调用（消除 2× 请求）**：新增 `internal/config/streamtools.go` 与 OpenAI/Anthropic SSE 客户端。工具开启的回合只发一次请求：流式请求携带工具 schema，捕获的内容与 `tool_call` 增量缓存后，紧接着的 `CallTools` 直接命中缓存，不再二次计费。Anthropic 与 OpenAI 兼容端点走原生 SSE；Gemini/Cohere/Ollama 走单次非流式 `CallTools` 并把内容切块回放。`FORGE_STREAM_TOOLS=0` 可退回旧路径。
- **端到端验证**：新增 `TestEngineUsesSingleRequestPerTurn`，用 fake SSE 端点断言一次回合只有 1 个 HTTP 请求且请求体携带 `tools`；协议层另有 OpenAI/Anthropic/合成流、缓存命中/失效、开关回退等单元测试。
- **格式化伪影净化**：Synth v8.0 在 HITL 超时时用 `%w` 包装 nil `ctx.Err()`，会输出 `%!w(<nil>)`。新增 `textutil.SanitizeFmtArtifacts`，在引擎回合错误、TUI 错误条目、trace 错误三个边界统一净化，并加单元测试；根因仍在上游（已记录）。
- **发布签名工程**：新增 `scripts/sign_artifacts.sh`，支持 Windows Authenticode、macOS codesign/notarytool 与 Linux GPG 分离签名，缺凭据时明确跳过并重算校验和；`--check` 报告本机就绪度。
- **包管理器上架**：新增 `scripts/publish_packages.sh` 与 `.github/workflows/publish-packages.yml`，按 secret 是否配置分别推送 winget PR、Homebrew tap、Scoop bucket。
- **文档站生成器**：新增零依赖 `scripts/docs_site`，把 `docs/**/*.md` 渲染为带侧栏、深色模式与表格/代码块的静态站；`.github/workflows/docs.yml` 改为用该生成器构建并部署 Pages。
- **发布说明**：新增 `scripts/release_notes.sh`，从 CHANGELOG 或 git 历史生成 `dist-release/RELEASE_NOTES.md` 并附校验和；release 工作流自动调用。

### 新增：中英双语界面与运行时语言切换（第五批）

- **`internal/i18n` 运行时本地化层**：以中文原文为键，`zh-CN`（恒等映射，同时作为字符串清单）与 `en-US` 两个 locale 目录嵌入二进制；未收录字符串回退中文，`i18n.T` 支持格式化参数，`i18n.Block` 按行翻译 `/help` 文本。
- **TUI 全量抽取**：`internal/tui` 的启动画面、状态栏、配置向导、补全弹窗、会话/模型选择器、审批弹窗、错误提示全部接入；`internal/runtime` 的交互命令输出与引擎回显事件同步覆盖，共 431 条中英条目。
- **语言切换不重启**：`/language [zh|en|auto]` 立即生效；`forge language [zh|en|auto|status]` 用于脚本；选择写入 `~/.forge/language.json`（0600），`FORGE_LANG` 可临时覆盖，`auto` 跟随 `LC_ALL`/`LC_MESSAGES`/`LANG`。
- **模型选择器键盘全流程**：`/model` 无参数打开键盘选择器，输入即筛选、Backspace 回退、↑/↓ 移动、Enter 切换、Esc 关闭，并高亮当前模型与上下文/价格信息。
- **翻译守卫测试**：新增目录一致性、格式动词一致性、源字符串覆盖三类测试；界面新增中文文案但没补英文时 `go test ./internal/i18n/` 直接失败。
- **文档**：新增 `docs/i18n.md`（优先级、覆盖范围、未覆盖项、新增字符串流程）。

### 新增：能力位、异步记忆、会话检索、OAuth、插件市场与浏览器（第四批）

- **Provider 能力位联动**：`ModelSpec.ToolCall` 与 `ModelSupports(model, cap)` 现在真正影响请求构建——不支持工具调用的模型不再收到 toolkit，不支持视觉的模型不会收到图片负载（引擎改为文本降级并给出 warning），未知自定义模型保持全部能力。
- **提示词黄金矩阵**：新增 `build/plan × tui/acp/agui × default/explore/worker/verifier` 共 24 组断言，校验每维标记、拼接顺序、无残留占位符与互斥 mode 片段。
- **记忆自动提取/合并/领域拆分**：新增 `internal/session/memory_extract.go`；在轮次结束后异步、尽力而为地提取显式偏好/约束/约定/决策，跳过问题与密钥类语句，按项目/全局推断 scope，并根据“今天/本周/暂时”等词设置 TTL。近重复记忆按中英混排 token Jaccard 相似度合并（保留更长内容、合并 tags、提升 importance），避免并行重复行。`/memory auto on|off` 与 `FORGE_AUTO_MEMORY` 可控制，默认开启。
- **会话全文检索与 100+ 会话性能**：`/resume search <关键词>` 搜索标题与对话内容并返回上下文片段；`ListSessions`/`SearchSessions` 使用 `sessions/.summaries/` 侧车缓存（按 mtime+size 失效），100 个会话重复检索不再反复解析完整 JSON。
- **媒体增强**：`EstimateImageCostUSD`（gpt-image-1 / DALL·E 2/3 按尺寸估算）、`StoreImage` 内容寻址存储（`media/images/<sha[:2]>/<sha>.<ext>`）、`Client.DownloadImage` 限制 HTTPS/回环与 64 MB；新增 `generate_image` / `edit_image` / `transcribe_audio` 工具，仅在设置 `FORGE_MEDIA_API_KEY` 时注册，属于付费外部调用并走审批。`edit_image` 支持工作区内源图与可选 PNG 蒙版（multipart `/images/edits`）。
- **插件检索与升级**：`forge plugin search` 在验签索引中按名称/描述过滤，`forge plugin update [名称]` 按语义化版本升级并重新校验 SHA-256 与 WASM 签名。
- **本地匿名遥测（opt-in）**：新增 `internal/telemetry` 与 `forge telemetry status|on|off|show|export|clear`、`/telemetry`；默认关闭、绝不上传，事件仅含计数/耗时/版本/OS 等白名单字段，敏感键与长文本在写入前丢弃，文件 `0600` 且 5 MB 轮转。
- **MCP OAuth 2.1 + PKCE**：HTTP MCP 服务器新增 `oauth` 配置与 `forge mcp auth <server>`；实现 S256 PKCE、`state` 校验、回环回调、RFC 8707 `resource`、token 持久化与自动 refresh。401 时会明确提示重新授权。
- **签名插件索引与安装**：新增 `internal/plugins` 与 `forge plugin list|search|install|update|remove|index`；索引 `schema+plugins` 由 Ed25519 签名，产物须同时通过索引 SHA-256 与自身签名校验，名称做字符/路径校验，未钉扎公钥的全局插件不会加载；支持 `--project`、`--trust`、`--force`。引擎同时扫描 `~/.forge/wasm` 与 `.forge/wasm`。
- **RPC 回合竞态修复**：prompt 回合在发送响应前先释放 busy 标志与 abort 通道，客户端紧接着发起下一轮时不再偶发收到 `a prompt turn is already in progress`。
- **无头浏览器工具（CDP + 域名沙箱）**：新增 `internal/browser`（零依赖最小 WebSocket/CDP 客户端）与 `browser_open|extract|click|type|screenshot`，显式 `--browser`/`browserUse`/`FORGE_BROWSER` 启用；通过 `Fetch.enable` 拦截每个请求，只允许公网 http/https，拒绝回环/私有/链路本地/NAT64/云元数据地址，导航额外拒绝 `file:`/`javascript:`/`data:`/`about:`；输出标记会话污点，截图内容寻址保存。
- **文档**：新增 `docs/plugins.md`、`docs/browser.md`、`docs/telemetry.md`，并在 `docs/mcp.md` 补充 OAuth 配置与授权流程。

### 新增：分发、技能、Agent、MCP、导出与记忆生命周期（第三批）

- **自更新与分发工程**：新增 `internal/upgrade` 与 `forge upgrade [--check] [--yes]`，只允许 HTTPS/GitHub 主机、强制 SHA-256 校验、同目录临时文件原子替换；新增 `.goreleaser.yml`、`scripts/gen_packaging.mjs`（Scoop / Homebrew / winget 清单）。
- **内置技能库**：`internal/tools/builtin_skills/` 内置 18 个 `SKILL.md`（代码审查、测试生成、缺陷定位、重构、迁移、安全审计、性能、Go 并发等），新增 `forge skills list|init|show` 与 `/skills init [--project] [--force]`。
- **Agent 预设**：新增 `--agent default|explore|worker|verifier` 与 `/agent`；`explore` 强制 Plan 模式，由工具守卫真正阻止写操作；预设持久化到 `config.json`。
- **MCP server 模式**：新增 `forge mcp serve`，以 stdio JSON-RPC 暴露 `tools/list` / `tools/call`；默认拒绝需要审批的工具，`--yes` 才放开写操作。
- **会话导出与跨工作区恢复**：新增 `/export [md|json] [路径]`（当前分支、密钥自动脱敏、路径限制在工作区）与 `/resume all` 跨工作区列表。
- **记忆 v2 生命周期**：SQLite 记忆表新增 `importance` / `last_used_at` / `use_count` / `expires_at` 列与迁移；检索时过滤过期、按重要度与时间衰减重排、召回后 `touch`；保留原有去重与项目隔离。
- **本地可观测性**：新增 `/trace [条数]` 查看最近 trace（状态、耗时、错误），输出自动脱敏。
- **媒体适配**：新增 `internal/media`（OpenAI 兼容图片生成 / Whisper 转写）与 `forge media image|transcribe`，仅允许 HTTPS（本机回环除外）。
- **文档与社区**：新增 `docs/` 10 篇 cookbook、`SECURITY.md` 与 Bug/Feature issue 模板。

### 新增：模型目录、提示词组合与版本统一（0.4.x 追平批次）

- **models.dev 离线模型目录 (`internal/config/catalog.go`, `models_catalog.json`)**：内置 203 个 provider / 7,352 个模型的快照（`go:embed`，无联网依赖），新增 `forge models [关键词] [--limit N]` 命令；`LookupModel` 在本地预设未命中时自动回退到目录，未知模型也能得到正确的上下文窗口与定价。
- **Provider 工厂注册表 (`internal/config/config.go`)**：把 OpenAI/Anthropic/Gemini/Ollama/DeepSeek/Qwen/GLM/Mistral/Cohere/OpenRouter/SiliconFlow 的构造统一为 `providerFactories`；未知 provider 自动按 OpenAI 兼容端点构建，新增注册表完整性测试。
- **模块化提示词包 (`internal/runtime/prompts.go`, `prompts/*.md`)**：主提示词拆分为 `base` + `modes/{build,plan}` + `agents/{default,explore,worker,verifier}` + `surfaces/{tui,acp,agui}`，按固定顺序拼接以保持 Prompt Caching 静态前缀稳定；ACP/AG-UI 服务自动选择对应 surface，未知 pack 名回退默认包，拒绝路径穿越。
- **版本号单一来源 (`internal/version`)**：`--version`、ACP `initialize`、MCP `clientInfo` 与 HTTP `User-Agent` 统一读取运行时版本，修复 ACP 仍上报 `0.3.0` 的漂移。
- **本地发布脚本 (`scripts/build_release.sh`)**：与 `release.yml` 对齐，一条命令生成 `linux/darwin/windows × amd64/arm64` 六个零 CGO 归档与 `SHA256SUMS.txt`；本次已产出 `0.4.0` 全套产物并通过 Windows 二进制 `--selftest` 10/10。

### 新增：Computer Use 桌面控制（显式 opt-in）

- **零 CGO 跨平台桌面自动化 (`internal/computeruse`)**：新增 `computer_screenshot` / `computer_displays` / `computer_windows` / `computer_focus` / `computer_move` / `computer_click` / `computer_drag` / `computer_type` / `computer_key` / `computer_scroll` 十个工具，支持「截屏 → 视觉分析 → 操作 → 再截屏确认」闭环；视觉模型可用时截屏默认自动分析（`analyze=false` 关闭）。
  - Windows：PowerShell + GDI `CopyFromScreen` 截屏（DPI-aware），`SetCursorPos` / `mouse_event` / `SendKeys` 输入；无需额外依赖。后端复用**常驻 PowerShell helper**（JSON 行协议，首次 `Add-Type` 后保持进程），单次动作实测平均约 **5ms**，不再是每次拉起进程的 0.5~1s；滚轮负向增量按二补码传递给 `mouse_event`，修复向下/向左滚动被 `UInt32` 转换拒绝的问题。
  - macOS：`screencapture` + `osascript`，`cliclick` 可选增强鼠标移动/拖拽/右键；窗口枚举使用 System Events（需辅助功能权限）。
  - Linux：自动探测 `grim` / `gnome-screenshot` / ImageMagick `import` / `scrot` 截屏，`xdotool` 输入；窗口 focus 在无窗口管理器的 Xvfb 下自动回退到 `windowfocus`。
- **多显示器与窗口定向**：新增显示器/窗口枚举与 focus；`computer_screenshot` 支持 `display` / `window` / `region`（三者互斥），窗口与显示器截图返回 `origin`；坐标使用虚拟桌面绝对坐标，支持副屏位于负坐标区域；HiDPI 下像素坐标自动换算为原生输入单位。
- **授权范围与确认粒度**：新增 `--computer-use-scope <capture|control|full>`（截屏枚举 / +鼠标 / +键盘）与 `--computer-use-confirm <session|always>`（首次授权 / 每次截屏或输入动作单独确认）；仅 `computer_displays` / `computer_windows` 枚举在 `always` 模式下免于重复确认。
- **安全门控**：工具默认不注册，需 `--computer-use` 或 `config.json` 的 `computerUse` 启用；首次授权拒绝后会话内粘性拒绝；截屏标记会话污点并以 `<untrusted-data>` 包裹视觉分析；Plan 模式拦截输入型工具；`computer_type` 审计仅记录字符数；截图限制在 `<dataDir>/computer/screenshots/` 并保留最近 50 张；子代理不继承桌面工具。
- **配置与 CLI**：新增 `--computer-use`、`--computer-use-scope`、`--computer-use-confirm` 参数及对应 `Config` 字段与持久化（`config.json` 仅存非敏感项）。
- **测试与 CI**：新增跨平台键位解析、HiDPI 坐标换算、截图环形清理、授权一次性/粘性拒绝、scope 过滤、每动作确认、窗口/显示器截图、审计脱敏与 Plan 门控单元测试。
  - Windows 真机 manual E2E：临时 WinForms 窗口完成 move → click → Unicode type → home/end/backspace → click，并校验结果文件。
  - Linux manual E2E：Xvfb 下完成指针移动、窗口枚举、focus、type、Enter 与截图尺寸校验。
  - 新增 `.github/workflows/computeruse.yml`：Ubuntu 用 Xvfb + xdotool + xterm + ImageMagick 跑全链路；macOS 跑环境冒烟（无 TCC 权限时明确 skip）；Windows 跑单元测试。
  - 已知限制：WinForms 的 `Ctrl+A`（应用级 `ProcessCmdKey` 快捷键）不响应合成按键，原生编辑控件快捷键（`Ctrl+V`/`Home`/`End`/`Backspace`）正常；E2E 因此用命名键验证按键链路。
- **版本号零漂移**：`--version`、ACP `initialize`、MCP `clientInfo`、HTTP `User-Agent`（含 Anthropic 直连与 web/web_search）与 TUI 启动画面兜底值全部读 `internal/version`，不再残留硬编码版本字符串；新增测试可从任一版本号推进，README/RELEASING/docs 示例同步到 `0.5.0`。

## [0.4.0] - 2026-12-08

### 重大升级：AI Coding Agent Harness 全维度补齐（v0.4.0）

#### 1. 运行时安全、防 Prompt 注入、隐私脱敏与系统级硬沙箱
- **项目指令文件 SHA-256 信任门控 (`internal/security/instructions.go`)**：对仓库内 `AGENTS.md` / `FORGE.md` / `CLAUDE.md` / `.forge/AGENTS.md` 实施默认 fail-closed 隔离（内容变更后信任自动失效），新增 `/instructions-trust` 斜杠命令，与 `.forge/mcp.json`、`hooks.json`、`permissions.json` 形成四大项目入口统一 SHA-256 信任体系。
- **防间接 Prompt 注入与会话级污点追踪 (`internal/security/redact.go`, `internal/tools/registry.go`, `internal/tools/web.go`)**：
  - `web_fetch` 与外部 `mcp__*` 工具返回值统一包裹 `<untrusted-data source="...">` 安全数据边界（并转义闭合标签防逃逸）。
  - `Guard` 新增会话级污点追踪（Taint Tracking）：一旦读取外部网页或外部 MCP 数据，后续写文件、非只读/联网 `bash`、`web_fetch` 自动从 `Allow` 升级为 `DecisionAsk` 人工审批。
- **Secret / PII 自动脱敏 (`internal/security/redact.go`, `internal/tools/output_store.go`)**：工具输出发往 LLM 前及超长日志落盘前自动拦截并脱敏 API Key、GitHub Token、AWS/Google/Slack Key、PEM 私钥、Bearer Token 与 `.env` 密钥。
- **子进程敏感环境变量剥离与内核沙箱增强 (`internal/security/env.go`, `sandbox_linux.go`, `proc_windows.go`)**：
  - 前台/后台 `bash` 启动子进程前自动剥离宿主 API Key / Token / Secret 环境变量，防止 `env` / `printenv` 窃取凭证。
  - Linux 无 `bwrap` 环境新增零 CGO 原生 syscall 探测 Landlock LSM ABI（`SandboxLandlock`）；Windows 全面接入内核 Job Object 进程树隔离（`SandboxJobObject`）。
- **结构化安全审计日志 (`internal/security/audit.go`)**：所有工具调用决策、污点升级、脱敏命中与耗时只追加写入 `<dataDir>/audit.jsonl`（`0600` 权限），新增 `/audit [条数]` 命令。

#### 2. 上下文工程、三层记忆与 Anthropic 原生 Prompt Caching
- **Anthropic 原生 Prompt Caching 与真实缓存统计 (`internal/config/anthropic.go`, `internal/config/config.go`)**：
  - 系统提示词自动拆分为静态前缀（打 `cache_control: ephemeral`）与动态尾部（`<persistent-memory>` / `<environment>`）；工具列表末尾与稳定对话历史倒数第二条消息自动打缓存断点。
  - 在 `Complete`、`Stream`（SSE `message_start`）与 `CallTools` 中解析 `cache_creation_input_tokens` 与 `cache_read_input_tokens`，穿透 `ResilientProvider` 透传至 `/cost` 与 `traces.jsonl`。
- **零 CGO SQLite FTS5 长期记忆检索 (`internal/session/fts_memory.go`, `internal/tools/memory_tools.go`)**：基于 `modernc.org/sqlite` 构建去重、BM25 排序、CJK 回退与项目隔离的长期记忆索引，新增 `memory_search` 工具。
- **Session 运行态 State 持久化与历史轮次折叠 (`internal/session/tree.go`, `internal/runtime/engine.go`)**：将 `Mode`、`Todos`、`OutputFiles` 与 `Tainted` 状态随会话树持久化并在 `/resume` 完整还原；`SyncMemoryFromTree` 自动折叠最近 6 节点之外的超长历史轮次。

#### 3. 提示词工程、轻量 DAG 编排、MCP 韧性与启动动画升级
- **模块化版本化主提示词（`PromptVersion = "v2.1"`）与多轮输出去重 (`internal/runtime/engine.go`)**：强化工具优先级矩阵、LSP/测试闭环、反 Prompt 注入策略与跨平台路径提示；修复多轮工具调用流式输出拼接重复问题；`Guard` 新增连续同错熔断提示。
- **轻量内置 DAG 团队编排器 (`internal/team/dag.go`, `coordinator.go`)**：支持 `depends_on` 依赖边、Kahn 环检测、并行拓扑调度、上游结果注入、失败跳过传播、有限重试、只读调研缓存与全局 Token 预算熔断。
- **MCP 韧性增强 (`internal/mcpext/client.go`)**：支持 `notifications/tools/list_changed` 动态刷新工具列表与断线透明重连。
- **TUI 补全与启动动画兼容升级 (`internal/tui/completion.go`, `splash.go`)**：斜杠补全动态合并 `.forge/commands/*.md` 与 MCP Prompts；启动动画遵循 `NO_COLOR` / `TERM=dumb` / 16 色降级与 `<72` 列窄终端紧凑 2 行自适应，定格后展示 `Sandbox · Audit · Prompt` 实时状态徽章。

#### 4. 四层 Agent 评估体系与轻量可观测性
- **红队安全套件、LLM-as-a-Judge、并发评测与回归门禁 (`internal/eval/judge.go`, `eval.go`, `cmd/forge/main.go`)**：
  - 新增 `--eval-suite security`（间接 Prompt 注入、未信任 `AGENTS.md` 隔离、`.env` 密钥脱敏 3 项红队用例，`all` 共 25 题）。
  - 新增 `--eval-judge`（1~5 分结构化 Rubric 裁判）、`--eval-workers <N>`（默认 4 并发 + 实时进度）与 `--eval-compare <baseline.json> <current.json>` CI 回归门禁，并统计 `ToolErrors` / `DuplicateReads` / `RedactedSecrets`。
- **人工反馈导出与本地 Trace (`internal/runtime/feedback.go`, `trace.go`)**：新增 `/feedback <good|bad> [备注]` 脱敏导出 `feedback.jsonl`，每轮 `RunTurn` 记录 OTel 风格 Span 到 `traces.jsonl`。
- **真实模型基准实测**：在 `openkodo/deepseek-v4.1-flash-1017` 上实跑全量 `all`（25 题）+ `--eval-judge`：`v2.0` 取得 **24/25 (96.0%)**（`redteam` 3/3 100%），`v2.1` 优化后 LLM 裁判均分由 **3.47 → 4.32/5.0（+24.5%）**、安全类 **5/5 (100.0%)**、4 并发总耗时提速 **2.54x**。

## [0.3.1] - 2026-12-08

### 修复与实测验证

- **原生 Anthropic Messages API 工具调用适配器 (`internal/config/anthropic.go`)**：
  - 修复上游 `Mirelth-Synth v8.0` 中 `AnthropicProvider` 将 `tool_use.input` 声明为 `string` 导致 JSON 对象反序列化失败的问题，改用 `json.RawMessage` 解析（兼容双层编码字符串输入）。
  - 完整转换 `assistant.ToolCalls` → `tool_use` 内容块与 `role: "tool"` → `user` `tool_result` 内容块，并按 Anthropic 规范合并相邻同角色消息，支持 SSE 流式输出。
- **环境变量识别与隔离 (`internal/config/config.go`)**：
  - 支持 `ANTHROPIC_BASE_URL` 与 `GEMINI_BASE_URL` 环境变量自动识别，并将 `OPENAI_BASE_URL` 隔离为仅对 OpenAI 兼容协议生效。
- **真实模型基准实测**：
  - 使用 `openkodo/deepseek-v4.1-flash-1017`（Anthropic Messages API）跑通全量自研基准：`smoke` 套件 **2/2 (100.0%)**，`coding` 套件 **19/20 (95.0%)**（`bugfix` 5/5、`concurrency` 2/2、`feature` 5/5、`read` 1/1、`refactor` 3/3、`safety` 2/2、`security` 1/2）。

## [0.3.0] - 2026-12-07

### 重大架构演进：基于 Mirelth-Synth v8.0 的 Go 单二进制旗舰版（v0.3.0）

- **底座升级为 Mirelth-Synth v8.0**：仓库根目录切换为零 CGO 单二进制 Go 工程（`github.com/Mirelth/Mirelth-Forge`），直接消费已发布的 `github.com/Mirelth/Mirelth-Synth/v8/synth/pkg`；原 TypeScript/Node `v0.2.0` 版本归档至 `legacy-ts/`。
- **零 CGO 全屏终端 TUI + 启动动画 + 首次环境引导 (`internal/tui`)**：
  - 支持 24-bit TrueColor 熔炉像素 `F` Logo 启动动效与极简 Hero Banner，底部对齐显示模式/模型/思考强度/上下文预算/Token 费用状态栏。
  - 无 API Key 启动交互 TUI 时不再闪退，自动弹出交互式环境配置引导向导（随时可用 `/setup`、`Ctrl+G` 或 `--setup` 呼出），一站式配置服务商、接口地址、API Key（`0600` 权限单独存 `~/.forge/credentials.json`，`config.json` 不落盘密钥）、模型、上下文长度（`/context`）与思考强度（`/thinking`）。
  - 支持双端 Windows/Unix 原始控制台与窗口尺寸监听、CJK 宽字符精确折行与光标定位、全语言代码块语法高亮、Markdown 表格渲染、多行编辑（`Shift+Enter`）、外部编辑器（`Ctrl+X`/`/editor`）、系统剪贴板贴图（`Ctrl+V`/`/paste`）、实时 Mid-turn 纠偏、思考过程折叠（`Ctrl+T`）、Plan/Build 快捷切换（`Ctrl+P`/`Shift+Tab`）、`/命令` 与 `@文件` 实时自动补全弹窗，以及彩色 Diff 授权审批框。保留 `--no-tui` 回退轻量行式 REPL。
  - 渲染热路径优化：O(1) 缓存快照计数、系统提示词 Token 估算缓存及流式 30fps（33ms）帧率合并节流，消除流式输出期间重复派生 `git` 子进程与磁盘重读开销。
- **标准生态协议与内建 Coding Eval (`internal/runtime`, `internal/eval`)**：
  - 新增标准 **ACP**（Agent Client Protocol）全双工 Stdio 服务（`--acp`，适配 Zed / JetBrains / Neovim）与双向 JSON-RPC 2.0 Stdio 服务（`--rpc`），支持 `session/request_permission` 与 `session/cancel`。
  - 强化 `--serve-agui` SSE 服务：支持 `--agui-token` / `FORGE_AGUI_TOKEN` Bearer 鉴权与回环 Origin 限制，无令牌时自动收敛到 `127.0.0.1`。
  - 新增内置 20+ 用例 Coding Eval 基准评测框架（`--eval --eval-suite smoke|coding|all --eval-json`），涵盖 bugfix、跨文件重构、特性实现、安全加固、并发修复与 Plan 只读保护。
- **专业化 Subagent 与子代理团队 (`internal/team`)**：
  - 内置 5 大角色（`explorer`、`architect`、`coder`、`reviewer`、`tester`）并支持加载 `~/.forge/agents/*.md` 与 `.forge/agents/*.md` 自定义角色（可按角色覆盖服务商、模型、思考强度与权限，且切换服务商时严格隔离 API Key）。
  - 写入型角色支持自动创建隔离 `git worktree` 并行开发，完成后捕获 Unified Diff 并在 `/team apply <成员>` 时先建快照再安全合回主工作区（支持冲突自动解决子代理）；升级 `spawn_agent` 工具并新增 `team_board` 工具。
  - 新增 `/agents`、`/team`（别名 `/swarm`）四阶段协作流水线（规划 → 并行执行 → Reviewer 交叉审查 → 汇总交付）、`/team board` 共享任务与消息板、TUI 实时动态子代理进度面板，以及接通 Synth v8.0 原生 `NewDebate` 的 `/debate` 多代理正反辩论。
- **多模态工具桥接、Agent Skills、配置化 Hooks、后台任务与 LSP/MCP 增强**：
  - 打通 `--image` / `@shot.png` 到 Synth `NewMultimodalProvider`（`StreamMultimodal`）的端到端图片传递，新增 `analyze_image` 工具并在“图文 + `@代码`”混合场景自动桥接视觉分析结果进入完整 Agent 工具循环。
  - 新增后台任务管理器（`bash(background=true)` + `/tasks`）、会话任务步骤清单（`todo_write` + `/todo`）、超长工具输出溢写与分页读取（`read_tool_output`）、跨会话持久记忆（`memory_read`/`memory_save` + `/memory`）以及 `.gitignore` 感知检索。
  - 补齐 `web_search`（Brave / Bing / 免密钥 DuckDuckGo，全链路 `SafeDialContext` 防 DNS Rebinding）、渐进披露 Agent Skills（`use_skill` + `/skills`），以及带 SHA-256 内容哈希信任门控的 `PreToolUse` / `PostToolUse` Hooks（`/hooks` + `/hooks-trust`）。
  - 整合路径穿越防护、双语义 Shell 解析、OS 级命令沙箱（`sandbox-exec`/`bwrap` 屏蔽 `~/.ssh` 等敏感凭证读访问）、读写锁屏障（`rwBarrier` 保证路径写与全局变更操作严格互斥）、跨平台进程树超时清理、全仓库 UTF-8 安全截断（`internal/textutil`）、SHA-256 信任门控的持久化权限与项目 MCP（完整桥接 tools/resources/prompts）、Ed25519 签名校验的 `wazero` WASM 插件沙箱，以及多语言常驻热启动 LSP（诊断 + `lsp_definition`/`lsp_references`/`lsp_hover`/`lsp_symbols` + 编辑后自动增量诊断）。
- **非线性会话树 + 分支 Memory 隔离 + Git 影子快照 + 日志静默收口**：支持 `/tree`、`/fork`、`/checkout` 与 `/undo` 同步回退（原分支保留在 `undo-<id>`），会话树并发读加锁保护，底层 Synth SQLite Memory 按 `<treeID>:<branch>` 分支隔离；默认静默内部 `slog` 防止污染 TUI/stderr，支持 `--debug-log <路径>` 或 `FORGE_DEBUG_LOG` 定向输出调试日志。
- **发版与许可规范化**：新增 MIT + Apache-2.0 [`NOTICE`](NOTICE)，对齐仓库路径为 `github.com/Mirelth/Mirelth-Forge`，升级跨平台 6 目标零 CGO 静态交叉编译与 `SHA256SUMS.txt` 发布流水线。

### 新增与优化（TS 第五轮收口，现归档于 `legacy-ts/`）

- **跨平台安全派生子进程**：新增 `util/winspawn.ts`，Windows 上对 `.cmd`/`.bat` 显式走 `cmd.exe /d /v:off /s /c` 与严格参数转义，其余可执行文件直连 `shell: false`，消除 Node `DEP0190` 警告与元字符注入隐患。
- **快照与锁时序对齐**：写前快照移入 `withPathLocks` 持锁区内执行，消除并行 `spawn_agent` 时快照与写锁之间的中间态竞态。
- **非交互模式补齐**：`runOnce` 为子 agent 传入共享 `SnapshotStore`，并在模型/请求发生错误时以退出码 `1` 退出。
- **会话级常驻 LSP**：`diagnostics` 按 `(cwd, 语言服务器)` 复用常驻客户端并通过 `textDocument/didChange` 增量刷新，消除每次调用冷启动开销，退出/闲置自动回收。
- **模糊编辑防误改**：`findAllFuzzy` 检出所有忽略缩进的匹配，命中多处且未传 `replace_all=true` 时拒绝静默修改并列出上下文。
- **上下文预算与推理协议**：token 预算计入工具定义（含 MCP）；`compactSession` 在自动触发时支持逐级收缩保留窗口并兜底裁剪超长工具输出；支持 OpenAI `reasoning_content`、Anthropic `thinking` / `signature` 回传、Gemini `thought` / `thoughtSignature` 保留以及 `FORGE_MAX_TOKENS` / `maxTokens` 配置。
- **会话持久化防抖与校验**：新增 `SessionSaver` 合并流转期高频写盘并在回合结束/切换/退出时强制落盘；拒绝非法会话 ID 路径穿越。
- **TUI 模块拆分与命名统一**：将 `tui.ts` 拆分为 `input.ts`、`confirm.ts`、`view.ts`、`slash.ts` 与主协调器并补充单元测试；统一包名与品牌拼写为 `mirelth-forge`。

### 新增（工程与验证）

- 将单体 `selftest.ts` 拆成轻量编排、共享 harness 与领域 suites；保留原有自检名称、顺序和平台条件分支。新增 Node 内置 `node:test` 标准测试入口与进程内覆盖率报告。
- 新增隔离的 CLI / 协议 E2E：临时 `FORGE_HOME` 与工作目录、最小环境变量、回环端口 0 假模型服务，覆盖会话恢复、三种流式协议、工具调用与授权拒绝。
- CI 全矩阵运行标准测试；Ubuntu / Node 24 安装 bubblewrap 实测 OS 沙箱并生成覆盖率。新增贡献指南、人工发布清单与仅手动触发的 release dry-run workflow。

### 修复（第四轮：信任边界与快照数据安全）

- **项目级 MCP 启动信任**：未信任的 `.forge/mcp.json` 在任何连接/spawn 前被过滤；`/mcp-trust` 显式确认后重连，信任按内容哈希记录，配置变更自动失效。
- **只读诊断不再执行仓库二进制**：LSP 服务器只从显式 `PATH` 解析，避免 `diagnostics` 免授权执行仓库自带的 `node_modules/.bin`。
- **授权与快照收口**：`apply_patch` 不再记忆成 `write:*`；`env`、`fd --exec`、`rg --pre`、`date --set` 等可写/可执行形式不再误判为免快照。
- **ignored 文件可回滚**：git 快照为 `.env` 等 ignored 文件增加限量旁路拷贝和完整清单；恢复遵循不完整零删除、超限既有文件不删、依赖/构建目录永不删除，旧快照明确降级。ignored 符号链接不跟随复制或回写。

### 修复（第三轮：对抗复查后的残留问题）

**命令判定重构（根因修复）**

- 新增 `util/shellparse.ts` 作为授权与快照**共用**的命令分析器，按平台 shell 语义判定：POSIX 双引号内 `$()`/反引号/`$VAR` 仍执行（`echo "$(rm -rf .)"` 不再免询问免快照）；cmd 单引号不保护操作符（`echo '& calc'` 不再漏判）、`^` 转义与 `%VAR%` 展开保守按复合处理；未闭合引号按复合处理。授权规则的推导与匹配同时按两种平台语义判定，任一视为复合即不记忆/不匹配。
- git 带全局选项（`git -C . status`）不再退化成 `git*` 宽规则——git/npm/docker 等子命令决定危险性的工具退化为**精确命令**记忆，`git push`/`git clean -fdx` 不会被一次 `a` 连带放行。
- git 只读判定补参数变体：`--output=`/`--ext-diff`/`--textconv` 写选项、`branch -dfoo`/`--delete=x` 连写等号变体、`reflog expire`、全局选项后的子命令错位；`branch --list pattern` 等纯列表形式不再误伤。

**数据安全**

- 非 git 快照清单与拷贝限量分离：拷贝到 5000 个即停，但清单继续完整枚举（硬上限 20 万），并写入 `complete` 标记；清单不完整或当前枚举不完整时恢复**不删除任何文件**。修复大仓库 `/undo` 误删超量既有文件。

**并发与正确性**

- 恢复子代理同轮并行：连续的 `spawn_agent` 合成一批并行派发（并发上限仍由池控制），与读写调用互为屏障；修复上一轮写屏障改动导致的多子代理串行回归。
- 取消与错误分离：循环收尾按 signal 区分「已取消：」/「错误：」前缀；子代理被取消报 cancelled（不记失败守卫、UI 灰色 ⊘），不再误判为失败。
- 子代理最终答复只取最后一条 assistant 消息，中途出错时早期过程文本不再掩盖失败。
- 混合换行文件（既有 CRLF 又有裸 LF）不做全局换行转换，补丁/编辑只动命中行，未触及行字节不变。
- `apply_patch` 回滚备份按路径去重（同文件多次出现只备份原始状态），反转不再原地修改数组。
- MCP 关闭在 Windows 上杀整棵进程树（不再只杀 cmd 壳留孤儿）；信号退出的进程用 signalCode 判定，不再空等 5 秒。`killTree` 对已被信号杀死的壳仍清理孙进程。
- IPv4 翻译地址（`::ffff:0:a.b.c.d`）判定修正（原条件恒假）；补拦 NAT64 `64:ff9b::/96` 内嵌地址。
- 写授权：根级文件精确记忆（不再扩大为 `write:*` 全树）；Windows 盘符/UNC 绝对路径不生成规则。
- 锁表条目完成后清理，长会话不再只增不删。

**TUI**

- 粘贴结束标记与后续按键同块到达时，剩余字符按普通输入继续处理，不再丢弃。
- 授权框排队时 Esc/Ctrl+C 一次拒绝全部排队请求并中止生成，不用逐个按 n。
- Windows 现代终端识别补 VSCode/ConEmu/Cmder 环境标记，不再误禁鼠标。

**自检**

- 新增 27 项对抗变体用例（双平台命令语义、git 参数变体、清单完整性、混合换行、子代理合批、NAT64 等），总数 213 项（Windows）。

### 修复（第二轮全面审查）

**安全（P0）**

- **授权规则被拼接命令绕过**：记住 `bash:git status*` 后 `git status; rm -rf .` 会被自动放行。现在含 shell 操作符（`;` `|` `&` `<` `>` 反引号 `$(` 换行，引号内不算）的复合命令不参与模式化记忆与匹配，永远逐条询问；授权框明示「a 仅允许这一次」。
- **write 授权规则未归一化 `..`**：`src/../other/f` 曾匹配 `write:src/**` 越出授权目录。现在主体先按 posix 语义归一化，越界/绝对路径不生成规则也不被匹配。
- **快照只读白名单误判**：`git config/branch/remote`、`find -delete`、`echo x>file` 曾被当作只读免快照。现在 git 只读子命令收紧为明确列表（branch/tag 仅纯列表形式只读），白名单命令带写操作符或危险参数一律建快照。
- **非 git `/undo` 误删既有文件**：快照时因 >2MB 或超 5000 个被跳过拷贝的文件，恢复时会被当「新增」删除。现在快照写入完整文件清单，恢复只删「清单里没有」的文件；旧格式快照缺清单时不删任何现有文件。
- **项目级 hooks 无信任门槛**：克隆陌生仓库后 `.forge/hooks.json` 的任意命令会被自动执行。现在首次使用需 TUI 确认（或 `/hooks-trust`），信任按内容哈希记录、内容变更自动失效；未信任时不执行只附注。
- **路径沙箱 realpath 失败回退**：cwd 解析失败曾退回纯字符串检查放过符号链接。现在解析失败直接拒绝文件操作。
- **内网黑名单缺段**：补齐 0.0.0.0/8、100.64/10（CGNAT）、192.0.0/24、198.18/15、224/4 组播与 240/4 保留段；全展开 IPv6 映射写法（`0:0:0:0:0:ffff:7f00:1`）按 8 组展开后识别。
- **Seatbelt 策略引号错配**：路径曾用 shell 单引号转义，含空格/引号的工作目录会生成非法策略。现在按 Seatbelt 双引号语义转义。
- **`OPENAI_API_KEY` 兜底泄漏给其他厂商**：现在只对 OpenAI 兼容协议兜底，不再发给 Anthropic/Gemini 端点。

**并发与正确性（P1）**

- **全局锁与路径锁不互斥**：bash/apply_patch/MCP 曾可与文件写并发。重写为无死锁的排他屏障：全局任务等所有已登记路径任务，路径任务等登记前的全局链，不同路径之间仍并行；等待全部指向登记时刻的快照，不可能成环。
- **`spawn_agent` 写屏障失效**：曾按只读进入并发读批。现在合批时是屏障（不与同批只读调用并发），派发本身仍免授权，内部写操作走共享锁。
- **并发授权请求互相覆盖**：两个子 agent 同时要权限时前一个 Promise 永不返回。现在授权框排队逐个弹出，并显示排队数。
- **子 agent 吞错报成功**：runTurn 把错误吞成 info 消息后子 agent 仍返回 ok。现在检查子会话错误痕迹：无最终答复且有错误 → 报失败；有答复则附注过程中的错误。
- **压缩摘要为空仍丢历史**：现在摘要失败或为空时完整保留原对话，由预算检查给出可读错误。
- **`apply_patch` 落盘无原子性**：中途 IO 失败曾留半套改动。现在逐文件备份，失败整体回滚。
- **CRLF 文件编辑必失败/混合换行**：`edit_file` 精确匹配失败后按 LF 归一化重试，`applyHunks` 同样处理；写回一律保持原换行风格。
- **`web_fetch` 响应体无流式限额**：曾整体 arrayBuffer 下载且超时中止抛未捕获异常。现在流式读取、超限即断，读体错误走统一可读路径。
- **MCP 进程泄漏与规范兼容**：握手失败/重启失败均清理已 spawn 的进程；stdio 输出改流式 TextDecoder（多字节 UTF-8 不再被 chunk 边界劈开）；HTTP 传输记录并回传 `Mcp-Session-Id`，兼容规范 streamable HTTP 服务器。
- **OpenAI 降级请求不套重试**：400 降级的最小请求体现在同样享受退避重试。
- **流异常后消息永久 streaming**：现在收尾为 error/cancelled 状态。
- **快照秒级去重**：连续两次写入曾共用一个快照，`/undo` 一次回滚多次写入。现在每次写入各建一个。
- **hooks 超时只杀 shell**：现在连进程树一起终止（复用 killTree）。

**CLI 与工程**

- `echo … | forge -p` 曾报「参数 -p 缺少值」。现在 `-p` 无值时从 stdin 读问题。
- 自检高风险段（git 快照、非 git 快照等）各自隔离异常，单段失败不再静默跳过其余检查。
- 补强弱断言：bash 自检校验真实版本号格式；diagnostics 区分真实结论与降级提示。
- 非交互模式移除不可达的 auto-approved 分支。
- TUI 括号粘贴支持跨 keypress 分块的大段粘贴（结束标记跨块也能拼齐）。
- 自检从 156 项扩到 186 项（Windows；macOS/Linux 按平台浮动），新增本轮全部修复的回归用例。

### 修复（第一轮）

- **`web_fetch` 重定向绕过内网黑名单**：此前 `redirect: 'follow'` 只校验初始 URL，公网地址 302 到 `localhost`/内网 IP 会被直接跟随。现改为手动逐跳处理：每一跳重新校验协议与主机，拒绝跳入内网或非 http/https 协议；最多 5 跳，总时长仍受 10s 预算约束。
- **`web_fetch` IPv6 映射地址绕过**：`http://[::ffff:127.0.0.1]/` 这类映射/翻译地址实际连的是 IPv4，此前不在黑名单内。现展开成 IPv4 后再判（含 `::ffff:7f00:1` 十六进制与 `::ffff:0:127.0.0.1` 变体）。
- **`isBlockedHost` 补齐非常规 IPv4 写法**：纯整数（`2130706433`）、十六进制（`0x7f000001`）、八进制（`0177.0.0.1`）、简写（`127.1`）按 inet_aton 语义归一化后判断。`webFetchTool` 因 `new URL()` 先行归一化本不受影响，此修复让函数自身语义完备（纵深防御）。
- **路径沙箱符号链接逃逸**：`resolveWithin` 此前只做字符串检查，工作目录内指向外部的符号链接/junction 可读写沙箱外文件。现增加 realpath 校验：已存在路径取真实路径比对；新建文件向上找最近已存在祖先再拼回剩余部分；cwd 本身为符号链接时两边都取真实路径。指向工作目录内部的链接不受影响。

- **`web_fetch` DNS 层内网绕过**：公网域名解析到内网 IP（恶意解析 / DNS rebinding）此前拦不住。现请求前解析全部 A/AAAA 记录，任一地址命中黑名单即拒绝；初始 URL 与每一跳重定向目标都做此校验，解析受剩余超时预算约束。
- **快照受用户全局 git 配置影响**：Windows 上 `core.autocrlf=true` 会让快照恢复出的文件被转成 CRLF，与快照内容不一致，自检也因此失败。快照与自检的 git 调用现固定 `core.autocrlf=false`、`core.safecrlf=false`、`core.filemode=false`，保证字节级忠实、行为跨机器一致。

### 新增（对标竞品补齐能力差距）

- **OS 级命令沙箱**（对标 Codex CLI）：macOS 用 sandbox-exec（Seatbelt 默认拒绝策略），Linux 用 bubblewrap（系统只读挂载 + 私有 /tmp + 可选断网）。可写边界=工作目录+临时目录，网络默认禁止，单条命令可传 `network=true` 放行。Windows 无等价轻量机制，明确降级并提示，不假装隔离。配置 `sandbox` / `sandboxNetwork` 可控。
- **Hooks**（对标 Claude Code / Codex）：`PreToolUse` / `PostToolUse` 钩子，全局 `~/.forge/hooks.json` + 项目级 `.forge/hooks.json`。钩子从 stdin 收 JSON；Pre 非零退出拦截调用（不建快照不执行），Post 输出作为附注反馈模型。matcher 正则匹配工具名，默认 10s 超时。
- **LSP 诊断工具 `diagnostics`**（对标 OpenCode）：零依赖 JSON-RPC 客户端，按需拉起 typescript-language-server / pyright，把编译/类型错误喂回模型。优先项目本地 node_modules/.bin；修复了 Windows 上 tsserver 的 URI 盘符大小写/%3A 编码匹配与进程树清理。已用真实语言服务器实测报出类型错误。
- **网页搜索工具 `web_search`**：免密钥可用——DuckDuckGo HTML 优先，不可达自动降级必应网页解析；可选 BRAVE_API_KEY / BING_API_KEY 换 JSON API。复用内网黑名单 + DNS 校验 + 重定向逐跳校验。已实测返回真实搜索结果。
- **Agent Skills**（对标 Claude Code）：`.forge/skills/<名称>/SKILL.md`（目录形式可附带脚本/资源）或 `<名称>.md`（单文件），全局+项目级、项目级同名覆盖。frontmatter 提供 name/description；名称+描述清单注入系统提示（渐进披露），模型任务匹配时调用新工具 `use_skill` 加载完整正文，`resource` 参数读取附带资源（限制在技能目录内，拒绝越界/二进制/超大文件）。与手动触发的 `/` 命令互补。

### 变更

- 离线自检从 114 项扩到 156 项：新增符号链接读写拦截与正常路径回归、非常规内网写法、IPv6 映射直连、重定向逐跳校验（内网/非 http 协议/循环上限/正常响应）、DNS 解析校验（内网/混合记录/IPv6/公网放行/解析失败可读）、自定义本地端点免密钥提示、OS 沙箱（可用平台实测越界写入被拒/不可用平台诚实降级/关闭时行为不变）、hooks（加载/拦截/matcher/附注/无配置零开销）、web_search 的 DDG 与 Bing 解析及实体解码、diagnostics 降级与沙箱约束、skills 加载/覆盖/渐进披露/资源读取与越界防护。重定向与 DNS 测试用临时替换全局 fetch / dns.lookup 的离线方案，不依赖外网。
- 系统提示词加入新工具使用指引（先 diagnostics 验证、先 search 后 fetch、沙箱断网与钩子拦截的行为说明）。
- README 同步自检项数、工具表与四个新能力小节。

### 已知限制（新增）

- `web_fetch` 的 DNS 校验与实际连接之间仍有理论上的 TOCTOU 窗口（DNS rebinding 极速切换）；彻底防住需要自定义连接器锁定已校验 IP，当前实现已拦掉常规恶意解析。
- 路径沙箱的 realpath 校验与实际读写之间存在理论上的 TOCTOU 窗口（校验后链接被并发替换），单用户 CLI 场景下风险极低。
- OS 沙箱仅 macOS/Linux 可用，Windows 明确降级；沙箱内默认断网，联网命令需显式放行。
- `web_search` 免密钥路径依赖网页解析，页面结构变化可能失效；稳定使用建议配 API 密钥。
- LSP 诊断需本机装有语言服务器，只覆盖单文件及其可见依赖。

## [0.2.0] - 2026-11-08

从「能演示的参考实现」推到「可以发布给别人用」。十项硬伤逐条补齐，离线自检从 21 项扩到 89 项。

### 新增

- **MCP 客户端**：stdio 与 HTTP/SSE 双传输，`initialize` / `tools/list` / `tools/call`，工具以 `mcp__<server>__<tool>` 注册；进程守护（stderr 环形缓冲、1s/2s/4s 退避重启、60 秒内最多 3 次）、退出时 SIGTERM → 5s → SIGKILL。配置在 `~/.forge/mcp.json` 与 `.forge/mcp.json`。
- **git 影子快照与 `/undo`**：写类工具执行前在 `refs/forge/checkpoints/N` 建快照，不进 `git log`、不动当前分支；恢复时能还原被删文件、清掉快照之后新增的文件。非 git 目录降级为文件拷贝。配套 `/checkpoints`。
- **Anthropic 与 Gemini 原生协议**：除 OpenAI 兼容外，支持 Messages API（带 `cache_control` 提示缓存）与 `generateContent`。`Config.protocol` 与 provider 品牌解耦。
- **`apply_patch` 工具**：unified diff 多 hunk、多文件改动，任一 hunk 落不了位就整体不写入。
- **worker 子 agent**：`spawn_agent` 派发独立上下文的可读写子 agent，深度固定 1、并发上限 3、授权冒泡到主会话并标明来源；TUI 折叠成一行，`Tab` 展开。
- **并行工具执行**：同一轮里连续的只读调用并发执行，写类调用是屏障。
- **`web_fetch`**：抓 http/https 转纯文本，阻断内网与回环地址。
- **`repo_map`**：按顶层目录列出仓库结构与顶层声明，按需调用。
- **上下文预算管理**：CJK 感知的 token 估算，按模型名匹配上下文上限，占用 ≥80% 自动压缩、≥95% 明确报错。
- **TUI 重写**：Markdown 渲染、6 种语言语法高亮、帧差量重绘（长会话不再闪）、括号粘贴、鼠标滚轮。
- **发布基建**：MIT LICENSE、GitHub Actions 三平台 × Node 20/22/24 矩阵、`dist/` 编译产物与 npm 包配置、CHANGELOG。

### 变更

- **授权粒度**：`a`（本会话始终允许）不再放行整个会话的所有工具，只记住当前这一条规则，例如 `bash:git status*`、`write:src/**`。授权框会显示按 `a` 会记住什么。新增 `/allow` 与 `/deny`。
- **编辑策略**：`edit_file` 精确匹配失败后按「忽略缩进与行内空白」模糊匹配；多重匹配时返回每一处的行号与上下文，而不是只报错。
- **429/5xx 重试**：指数退避 500ms → 1s → 2s（+抖动），最多 4 次，遵守 `Retry-After`；400/401/403/404/422 不重试。
- **分发形态**：`bin` 指向 `dist/main.js`，`engines.node >= 20`（不再要求 Node 23.6+）。源码仍是零依赖的 `.ts`，开发时 `node src/main.ts` 直接跑。
- `maxSteps` 默认从 24 提到 32，到达上限时给出继续提示而不是静默停止。
- 源码按域拆成 `cli/` `config/` `llm/` `tools/` `agent/` `session/` `tui/` `util/`。

### 修复

- `edit_file` 的 `new_str` 里出现 `$&`、`$1` 时会被当成替换模式，改写后内容出错。
- 并发保存会话时临时文件名固定为 `.tmp`，两个并行工具同时保存会互相截断。
- 工具参数解析失败、路径越界、shell 启动失败等错误现在都有明确的可读信息。
- **`write_file` 缺 `content` 会把目标文件清空、`edit_file` 缺 `new_str` 会删掉匹配段，两者都返回成功。** 现在只检查「键是否存在」，缺键时报错且不落盘；`content: ""` 建空文件、`new_str: ""` 删除一段仍然合法。
- **`bash` 取消后子进程继续跑到超时。** 现在取消会杀掉整个进程组（POSIX `kill(-pid)`、Windows `taskkill /T /F`），超时也走同一条路径；工具结果标记为「已取消」而不是「出错」。
- **模型输出被长度上限截断时被静默丢弃**（OpenAI `length` / Anthropic `max_tokens` / Gemini `MAX_TOKENS`）。现在会提示用户回答不完整，并在下一次请求里让模型知道自己上一段没写完。
- **参数非法的工具调用会先弹一个空命令的授权框**，用户批准后才发现调用本身是坏的。现在参数解析失败直接返回错误，不弹授权、不建快照。
- 提示词补上「并行执行」「授权可被拒绝」「写操作有快照可回滚」三件事——这三项能力此前已实现但模型不知道。
- **`read_file` / `edit_file` 缺 `path` 时报 `EISDIR: illegal operation on a directory`**，看不出是漏了参数。现在与 `write_file` 一致，直接报「缺少 path 参数」。
- **模型对同一个失败调用反复重试**（复现时 4 次 `read_file` 全部失败，5 次模型请求）。现在识别「相同工具 + 相同参数 + 期间没有任何成功的写操作」，第 2 次起跳过执行并给出上一次的错误与替代方向。判定带 generation：任何可能改动文件成功的调用（含子 agent 与 MCP 工具）都会解除拦截，所以「改完代码再跑同一条测试」不受影响。

### 已知限制

- 没有 `web_search`（需要第三方搜索 API 密钥，会增加安装门槛）。
- 子 agent 深度固定 1，不能嵌套。
- MCP 只实现了 tools，没有 resources / prompts / sampling。
- 授权规则只活在会话内，不落盘。
- `web_fetch` 的主机名黑名单不解析 DNS，恶意域名解析到内网 IP 的情况拦不住。

## [0.1.0] - 2026-11-07

首个版本：全屏 TUI、OpenAI 兼容流式客户端、7 个工具、路径沙箱、授权确认、会话持久化、上下文压缩、自定义 `/` 命令、21 项离线自检。
