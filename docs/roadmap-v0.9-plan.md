# Forge v0.9 演进与全面对齐实施计划

> **文档目的**：基于 2026-12-12 对 **Forge（v0.8 收尾态）**、**Kimi Code（TypeScript monorepo）** 与 **mcode（`@minimax-ai/code` v0.8.5）** 的跨模块源码级核实对比，将所有已识别的工程短板与能力差距（含全部三个梯队）纳入 v0.9 统一实施路线，给出可直接落地的模块设计、文件清单、测试要求与验收标准（DoD）。

---

## 定位与边界

### 目标定位
保持 Forge **零 CGO 静态单二进制、开放协议面、跨平台 OS 沙箱、Memory v2 与可查证 Goal** 的核心优势，在 v0.9 补齐工具输出治理、上下文压缩韧性、PTC 真实收益、Worktree 多 Agent 审查闭环、CI/Release 门禁、企业治理与深水区沙箱。

### 明确不做（Non-Goals）
- **不做** Desktop / Electron 桌面端或 Web/H5 商业界面；
- **不做** 飞书 / Lark 等 IM 商业办公集成；
- **不做** 视频输入或泛媒体（音乐/图像/视频生成）商业能力扩展；
- **不做** 云端账号、订阅、积分或闭源计费体系。

### 必须守住的既有优势（回归红线）
- **零 CGO 编译**：`CGO_ENABLED=0 go build ./...` 全平台通过；
- **真实 OS 沙箱**：Seatbelt / Landlock / Windows 受限令牌（Kimi 源码中无同等 OS 沙箱）；
- **SSRF 与隐私卫生**：一次解析校验 IP 后直连、全工具输出自动脱敏、基于内容哈希的项目信任链；
- **可查证 Goal 与 Memory v2**：外部 Judge + 客观进度指纹 + 三连阻塞 + 证据引号准入；
- **内置 `realworld` 评测与 `--eval-compare` 门禁**。

---

## 一、三方源码对照结论摘要（2026-12-12 核实）

> 注：mcode 为打包混淆产物，常量/schema/资源文件已核实，运行时内部逻辑标注为参考；Forge 与 Kimi Code 均经源码核实。

| 维度 | Forge（v0.8 现状） | Kimi Code | mcode 0.8.5 | Forge v0.9 结论 |
| --- | --- | --- | --- | --- |
| **Windows 后台 Shell** | `internal/tools/bg.go:83-89` 在非沙箱分支硬编码 `cmd.exe /c`，忽视 `currentShell()` | 统一 `bashTool` + `shellPathBridge` | 统一 Shell 抽象 | **立即修复 Bug**（P0-1） |
| **工具输出与 Read 治理** | 仅 `bash`/`grep` 溢写；`read_file` 直接 `os.ReadFile` 整文件，无字符/单行上限 | `Read` 100k 字符/token 上限 + `Next Read`；全局 50k 字符溢写 + 2k 单行截断 | 声明级分页与 byte limit | **立即补齐**（P0-2） |
| **写前校验与编辑编码** | `CheckNotStale` 未读直接放行；`apply_patch` 跳过校验；UTF-16 可读不可编辑 | `Edit` 保留 BOM/换行；提示 `old_string` 过期 | 声明要求先读后写 | **立即补齐**（P0-3） |
| **`grep` 与后台/定时任务** | `grep` 强制忽略大小写，缺 `output_mode`/`-C`/`offset`；前台超时直接 kill；无 `cron` | `grep` 完整模式与分页；超时自动转后台 + 完成通知；`cron` | 超时自动转后台 + `cron` + `self_reminder` | **P0 补齐**（P0-4/5） |
| **评测基准与 PTC 效果** | `realworld` 10/10 饱和；PTC 同题 A/B 往返与错误率上升 | `testkit` + Playwright E2E，缺内建 LLM eval | 未公开 | **扩题破饱和 + 调优 PTC**（P0-6、P1-2） |
| **上下文压缩** | `engine_compact.go:189` 固定 80%、仅留 2 条、硬截 1600 runes、无重试 | `keepRecent` + 0.7/0.5/0.35 递进缩容重试 + 2% 余量 + handoff | `keepRecentTokens:20000` + 413 检测 | **P1 重点升级**（P1-1） |
| **Plan 与 Worktree 协作** | `plan.md` 仅 3 行；`worktree.go` 仅 `--detach` + `/team apply` 补丁 | `ExitPlanMode` 选项审批；`kimi -w` + Tower 分支审查合并门禁 | 命名分支 worktree + 脏状态快照 | **P1 闭环**（P1-3/4） |
| **CI 与 Release 工程** | `go vet` + 单测；缺安装后 smoke、lint 棘轮、ACP 契约、TUI 退场测试 | release-smoke + `testkit` 黄金测试 + oxlint/jscpd 棘轮 + PTY 测试 | 原生预编译包与许可审计 | **P1 选择性吸收**（P1-5） |
| **会话存储与导入** | `tree.go:576` 整棵树重写 JSON；无外部导入 | append-only `wire.jsonl` + 投影；Claude/Codex 导入 + 迁移 | `parentSessionId` + 迁移 skill | **P2 演进**（P2-1） |
| **插件/Skills/MCP 配置** | WASM-only 插件，无信任分层；缺 `~/.agents/skills` 与 `/mcp-config` | 多层插件包（skills/MCP/hooks）+ `availability` + `/mcp-config` | 双市场 `name@mkt` + 19 内置 skills | **P2 演进**（P2-2） |
| **企业治理与深水沙箱** | 无 Managed Policy；Hook 仅退出码；Linux 无 `seccomp`/域代理；Win 仅写隔离 | 完整 `managedPolicy` + JSON Hook；无 OS 沙箱 | `bwrap` + `apply-seccomp` + `srt-win` + `java-proxy-agent` | **P2 补齐**（P2-3/4） |

---

## 二、三阶段实施计划

### 阶段一（P0，第 1–2 周）：IO 治理止血、高性价比工具体验与非饱和评测

**阶段目标**：修复已核实的工具层 Bug，补齐工具输出/读取/写入防护，降低模型冗余读取与工具报错率，并建立非饱和 `realworld` 评测基准作为后续所有改动的度量标尺。

- [x] **P0-1：修复 Windows 后台任务硬编码 `cmd.exe` 的 Bug**
  - **涉及文件**：`internal/tools/bg.go`、`internal/tools/shell.go`、`internal/tools/shell_select.go`
  - **具体实施**：
    1. 检查 `TaskManager.Start`（`bg.go:83-89`），将 `runtime.GOOS == "windows"` 时硬编码的 `cmd.exe /d /v:off /c` 替换为复用 `currentShell()`（与前台 `bash` 保持一致的 Git Bash / pwsh / cmd.exe 选择与路径策略）；
    2. 确保 `FORGE_SHELL` 环境变量在后台任务中同样生效，并正确处理 Windows 控制台 UTF-16 输出解码；
    3. 在 `bg_test.go` 补充单元测试：验证 Windows 下当默认 Shell 为 Git Bash 或受控 `FORGE_SHELL` 时，后台任务不再回落 `cmd.exe`。
  - **实施记录（2026-12-13，`2e579a8`）**：`TaskManager.Start` 改为复用 `currentShell()`（`internal/tools/bg.go:297`），后台任务与前台 `bash` 共用 Git Bash / pwsh / cmd.exe 选择与路径策略，`FORGE_SHELL` 同样生效；Windows 控制台输出继续经 `textutil.DecodeConsoleOutput` 解码。
  - **实测/限制**：`internal/tools/bg_test.go` 的 `TestBackgroundDefaultsToGitBash`、`TestBackgroundHonoursForgeShellBash`、`TestBackgroundHonoursForgeShellCmd`、`TestBackgroundDecodesUTF16Output` 在本机 Windows 通过。未在没有 Git Bash 的纯 `cmd.exe` 宿主上单独实跑。

- [x] **P0-2：通用工具输出溢写治理与 `read_file` 上限保护**
  - **涉及文件**：`internal/tools/registry_exec.go`、`internal/tools/output_store.go`、`internal/tools/fs.go`
  - **具体实施**：
    1. 在 `guardedTool.Execute` 完成密钥脱敏（`registry_exec.go:358`）之后、返回模型之前，接入统一的输出治理层：
       - 对非豁免工具（除 `read_file`、`read_tool_output` 外的所有工具，含 `web_search`、`list_dir`、`mcp__*`）施加总字符上限（默认 `50,000` chars）与单行上限（`2,000` chars）；
       - 超限结果自动写入 `Outputs`（`output_store.go`），向上下文仅返回头尾预览（如前 4KB + 后 1KB）与 `read_tool_output` 检索指引；
    2. 重构 `read_file`（`fs.go:163-215`）：
       - 读取前先 `os.Stat` 检查文件大小（对超大单文件避免直接整文件 `os.ReadFile` 撑爆内存，按流式扫描定位 `offset` 行）；
       - 新增可选参数 `max_chars`（默认 `100,000`，上限 `100,000`）与单行截断/分片机制；
       - 返回末尾统一给出清晰的 `Next Read` 续读参数（含精确 `offset` 或字符/行提示）；
       - 将连续重复读同一文件同一区间的提示升级为类似 `3/5/8/12` 阶梯警示并在达到阈值时强拦截，避免无意义死循环。
  - **实施记录（`59a830e`）**：`guardedTool.Execute` 在脱敏后调用 `Outputs.GovernToolOutput`，对非豁免工具施加 50,000 字符总量与 2,000 字符单行上限，超限内容落 `Outputs`，上下文只留头尾预览与 `read_tool_output` 指引；`read_file` 增加 `max_chars`（默认/上限 100,000）、超大文件流式扫描、单行截断、末尾 `Next Read` 参数，以及 `3/5/8/12` 阶梯重复读警示（第 12 次直接拦截）。内容或文件版本变化后重复读计数会重置。
  - **实测/限制**：`internal/tools/fs_governance_test.go` 的 `TestGovernToolOutputLineAndTotalCaps`、`TestGuardedToolGovernanceExemptsPaginatedTools`、`TestReadFileMaxCharsAndLineCap`、`TestReadFileRepeatedRangeLadder`、`TestReadFileStreamsHugeFile` 覆盖治理与分页；超大文件测试使用临时生成文件，未在真实数 GB 仓库文件上计时。

- [x] **P0-3：封堵写前陈旧校验漏洞与补齐编辑编码一致性**
  - **涉及文件**：`internal/tools/fs.go`、`internal/textutil/`
  - **具体实施**：
    1. 在 `FileReadTracker`（`fs.go:45-64`）与 `write_file` 中：当目标文件**已存在且本次会话从未调用过 `read_file`** 时，拒绝直接覆盖（新建文件豁免），返回明确错误提示要求先调用 `read_file`；
    2. 在 `apply_patch`（`fs.go:636-727`）的预检查阶段，对所有 `update` / `delete` 目标文件调用 `guard.Files.CheckNotStale(abs)`；全部落盘成功后，对更新/新增文件调用 `guard.Files.Record(abs, newBytes)`；
    3. 补齐 `edit_file` / `write_file` 对非 UTF-8 编码（UTF-16 LE/BE BOM、GBK 等）的支持：编辑前复用 `textutil.DecodeTextBytes` 解码匹配，写回时保留原文件 BOM 与换行符风格（CRLF/LF），消除“可读不可编辑”的割裂。
  - **实施记录（`59a830e`）**：`write_file` 对“已存在且本会话从未 `read_file`”的目标直接拒绝（新建文件豁免）；`apply_patch` 对所有 `update`/`delete` 目标先 `CheckNotStale`，成功后 `Record`；`edit_file`/`write_file` 复用 `textutil.DecodeTextBytes` 与文本格式信息，写回保留 UTF-16 LE/BE BOM、GBK 与 CRLF/LF。
  - **实测/限制**：`TestWriteFileRequiresReadBeforeOverwrite`、`TestApplyPatchStaleCheckAndRecord`、`TestEditFilePreservesLegacyEncodings`、`TestWriteFilePreservesEncodingOnOverwrite` 通过。GBK 路径依赖 `golang.org/x/text` 既有解码器；未对二进制伪装文本做自动识别。

- [x] **P0-4：补强 `grep` 过滤与分页原语**
  - **涉及文件**：`internal/tools/fs.go`（`newGrepTool`、`grepWithRipgrep`）
  - **具体实施**：
    1. 新增 `output_mode` 参数：`files_with_matches`（默认仅返回文件路径，减少上下文污染）、`content`（返回匹配行）、`count`（返回计数）；
    2. 新增 `case_sensitive`（默认 `false` 或可显式开启，不再强制 `-i`）、`context`（对应 `rg -C`）、`multiline`（`rg -U`）、`offset` 与 `head_limit` 分页参数；
    3. 在 `files_with_matches` 模式下优先按修改时间或路径稳定排序，并同步对齐纯 Go fallback 实现。
  - **实施记录（`59a830e`）**：`grep` 支持 `output_mode=files_with_matches|content|count`（默认 `files_with_matches`）、`case_sensitive`（默认 false，不再强制 `-i`）、`context`（`rg -C`）、`multiline`（`rg -U`）、`offset`/`head_limit`；`files_with_matches` 按修改时间倒序，纯 Go fallback 与 ripgrep 后端契约一致。
  - **实测/限制**：`TestGrepContentModesAndCaseSensitivity`、`TestGrepContextMultilineAndPagination`、`TestGrepFilesWithMatchesSortsByMtime`、`TestGrepFallbackMatchesBackendContract` 通过。默认模式变化会让既有提示词下的模型看到更少行内容，属于预期行为。

- [x] **P0-5：前台命令超时自动转后台、完成通知与 `cron` 定时任务**
  - **涉及文件**：`internal/tools/shell.go`、`internal/tools/bg.go`、`internal/runtime/engine_loop.go`、新增 `internal/tools/cron.go`
  - **具体实施**：
    1. 修改 `bash` 前台执行超时逻辑：当达到前台默认/指定超时但命令仍在运行（非用户主动取消）时，将进程移交 `TaskManager` 转为后台任务并返回 `task_id` 与状态查询指引，而不是直接 kill；
    2. `TaskManager` 输出改为写入独立日志文件（不再只留 64KB 内存尾部），进程退出时触发完成事件队列，由 `engine_loop.go` 在下一轮或空闲唤醒时向模型注入 `<background-task-completed>` 状态通知；
    3. 新增 `cron_create` / `cron_list` / `cron_delete` 工具：支持标准 5 段本地时间表达式与一次性任务（`recurring=false`）、单会话任务数上限（如 50）、Prompt 长度上限（8KB）与默认 7 天自动过期，在 TUI/CLI 主循环空闲时按调度器触发。
  - **实施记录（`4169aa3`、`9e4948b` 及返工 `e8151d1`/`ca425f4`）**：前台 `bash` 达到超时且进程仍在运行时移交 `TaskManager` 并返回 `task_id`，用户主动取消仍会终止；任务输出写入独立日志文件（保留内存尾部之外的内容），退出完成事件在空闲/下一轮注入 `<background-task-completed>`；新增 `cron_create`/`cron_list`/`cron_delete`，5 段本地时间、`recurring=false`、单会话上限 50、Prompt 8KB、默认 7 天过期，TUI 与 CLI 主循环空闲触发。
  - **实测/限制**：`internal/tools/bg_handoff_test.go` 的 `TestForegroundTimeoutHandsOffInsteadOfKilling`、`TestForegroundCancelStillKillsTask`、`TestTaskLogFileKeepsOutputBeyondMemoryTail` 与 `internal/tools/cron_test.go` 的 `TestCronManagerCreateLimits`、`TestCronManagerDueRecurringAndOneShot`、`TestCronToolsCreateListDelete` 通过。cron 只随当前进程存活，退出后不持久化调度；`timeout` 交接依赖平台进程组清理。

- [x] **P0-6：重建非饱和 `realworld` 评测集与多次采样门禁**
  - **涉及文件**：`internal/eval/realworld.go`、`internal/eval/eval.go`、`docs/eval.md`
  - **具体实施**：
    1. 在现有 10 题基础上新增 **8–10 道高难度长程用例**：覆盖大型多包重构、复杂并发竞态定位、跨多轮 Goal 续轮与外部报错日志回放、上下文超长约束遵循、大文件分页读取与精确编辑；
    2. 支持 `--eval-runs N`（同题重复采样 $N \ge 3$ 次），输出 Pass@1 均值/方差、Pass^k、平均轮次、工具错误率、重复读率、截断率与 Token/费用；
    3. 产出新的 `docs/eval-baselines/realworld-v0.9-pre.md` 非饱和基线报告，后续所有 P0/P1 改动均用 `--eval-compare` 对比验证。
  - **实施记录（`691f030`、返工 `798f14d`）**：`realworld` 从 10 题扩到 **18 题**，新增多包重构、并发竞态、跨轮 Goal + 外部日志回放、超长规格约束、2600 行分页精确编辑、依赖倒置、panic 栈回溯、生成器契约漂移；`smoke` 仍为 27 题，`all` = 45 题。新增 `--eval-runs N`（同题重复采样），输出 Pass@1 均值/方差/标准差/区间、Pass@k、Pass^k、逐题多次采样与平均轮次；种子 `_test.go` 与关键文件在验证前做 SHA-256 校验，篡改直接 FAIL。
  - **离线基线（2026-12-13，`--eval-scripted --eval-runs 3`）**：脚本覆盖 11/18，Pass@1 = 61.1%，方差 0、工具错误/重复读/截断均为 0；报告见 [eval-baselines/realworld-v0.9-pre.md](eval-baselines/realworld-v0.9-pre.md)。**这是管线自检，不是模型能力基线。**
  - **真实模型基线（2026-12-14，`openkodo/deepseek-v4.1-flash-1017`，`--eval-runs 3 --eval-workers 4`）**：18/18 全部通过（Pass@1 = 100.0%、Pass@3 = Pass^3 = 100.0%、方差 0.00），3 次合计 503 次工具调用、错误率 **10.1%**（较 v0.8 10.8% 降 0.7 个百分点）、重复读率 **1.2%**（较 v0.8 11.5% 大幅下降）、0 截断、3,589,082 tokens、\$0.6016、1,032,971ms，`--eval-compare` 0 回归；报告见 [eval-baselines/realworld-v0.9-real.md](eval-baselines/realworld-v0.9-real.md)。
  - **残留风险**：该模型在 18 题上仍处于 100% 饱和（未落入 DoD 的 50%–85% 非饱和区间），效率指标改善已获实证，但作为能力区分门禁仍需更难题目或更弱参照模型。

- [x] **P0-7（追加）：修复 Synth ToolLearning 复用陈旧工具参数**
  - **背景**：Synth v8 在 Memory 可 `List` 时自动挂载 `MemoryToolLearner`，一次成功记录后会用它改写后续同名工具参数，导致 `write_file a.txt` 后 `write_file b.txt` 实际写回 `a.txt`，`read_file a` → `read_file b` 也被误计为重复读。
  - **实施记录（`ee3b5e0`）**：`Engine.agentMemory()` 返回包装 store，保留会话记忆与 `List` 历史回读，只隐藏 `tool_learning` 保留会话；审批、沙箱与重复读语义不变。
  - **实测/限制**：`internal/runtime/tool_learning_test.go` 覆盖同回合、跨回合、重复读计数与会话历史回读。该修复针对上游自动挂载行为做防御，Synth 后续版本若改变保留会话名需要同步更新。

**P0 验收标准（DoD）核对**：
- `go test ./... -count=1` 与 `go vet ./...` 100% 全绿：本次最终收尾已运行 `CGO_ENABLED=0 go test ./... -count=1`（24 个测试包 ok，62.8s）、`go vet ./...` 与 `CGO_ENABLED=0 go build ./...`，均通过。
- `realworld` 新基线不再 100% 饱和：**未达成**（2026-12-14 真实模型 `openkodo/deepseek-v4.1-flash-1017` 在 18 题 × 3 次采样下仍为 18/18、Pass@1 100.0%）。
- 重复读率与工具报错率下降：**已验证**（对比 v0.8 2026-12-12 基线，重复读率 11.5% → **1.2%**，工具错误率 10.8% → **10.1%**，`--eval-compare` 0 回归）。

---

### 阶段二（P1，第 3–5 周）：压缩韧性、PTC 调优、Worktree 审查闭环与工程门禁

**阶段目标**：补齐长程会话与多文件编排的核心短板——让上下文压缩抗超限、让 PTC 在真实评测中兑现收益、打通 Worktree 审查合并闭环，并引入高性价比的 CI/Release 自动化防线。

- [x] **P1-1：升级上下文压缩（Compaction）韧性与质量**
  - **涉及文件**：`internal/runtime/engine_compact.go`、`internal/runtime/engine_loop.go`、`internal/config/config.go`、`internal/session/tree.go`
  - **具体实施**：
    1. 新增配置项 `compaction`（`triggerRatio` 默认 0.85、`reservedTokens`、`keepRecentTokens` 默认 20,000），替代“固定只留 2 条消息 + 1600 runes 硬截断”的粗粒度策略；
    2. 实现**超限递进缩容重试**：压缩请求自身触发上下文溢出时，按 `[0.7, 0.5, 0.35]` 比例逐步缩减待摘要历史并重试（最多 5 次）；
    3. 实现 **413 / ContextLengthExceeded 被动应急压缩（Reactive Compact）**：主循环捕获模型 API 返回的上下文超限错误时，自动执行一次紧急压缩并原位重试当前 Turn，不再直接失败中断；
    4. 固化结构化交接摘要模板（当前目标、已修改文件与关键符号、架构决策、已验证测试结果、未完成 TODO 与阻塞项），支持可选独立 `compactionModel`。
  - **实施记录（`1ac9a25`、返工 `5178504`）**：新增 `compaction` 配置（`triggerRatio` 默认 0.85、`reservedTokens` 默认上下文 2% 且不低于 2048、`keepRecentTokens` 默认 20,000、可选 `model`）；压缩请求溢出时按 `[0.7, 0.5, 0.35]` 递进缩容重试（最多 5 次）；主循环识别 HTTP 413 / `context_length_exceeded` 后执行一次 reactive compact 并原位重试，不重放已执行工具、不重复注入用户输入；交接摘要固化为结构化模板。
  - **实测/限制**：`TestCompactProgressiveShrinkAndModelRouting`、`TestRunTurnReactiveCompactsAndRetriesOn413`、`TestRunTurnReactiveCompactOnlyOnce`、`TestRunTurnReactiveCompactDoesNotReplayExecutedTools`、`TestKeepRecentNodeCountUsesTokenBudget` 通过。413 恢复用 fake provider 模拟，未对真实厂商的上下文错误文本做全量枚举；极小上下文窗口受最小保留预算与回复余量约束，需按具体模型规格确认。

- [x] **P1-2：PTC（`run_code`）真实模型效果调优**
  - **涉及文件**：`internal/tools/run_code.go`、`internal/ptc/`、`internal/runtime/prompts/`
  - **具体实施**：
    1. 基于 P0-6 的非饱和 `realworld` 基准定位 PTC 退化原因（脚本语法试错、单步包壳调用代替批量聚合）；
    2. 优化工具描述与系统提示词：明确指导模型仅在“多文件批量检索/聚合/过滤”场景使用 `run_code`（使用 `tools.parallel` + `store`/`load`），单次简单读写直接走原生工具；
    3. 统计区分“模型发起 `run_code` 次数”与“PTC 内部桥接调用次数”，在多题 $N \ge 3$ 次采样下跑完 A/B 对比；只有当平均往返轮次、总 Token 或错误率达到正向收益时才在默认策略中推荐启用。
  - **实施记录（`f27b233`）**：`run_code` 工具描述明确限定为“多文件批量检索/聚合/过滤”，单次读写/编辑/搜索直接走原生工具；批量场景推荐 `tools.parallel` + `store`/`load`；指标层把“模型发起 `run_code` 次数”与 PTC 内部桥接工具调用分开统计。
  - **实测/限制（2026-12-14，18 题 × `--eval-runs 3` 真实模型 A/B）**：`openkodo/deepseek-v4.1-flash-1017` 下 Pass@1 均 18/18（0 回归），开启 `--run-code` 后工具调用 **−2.0%**（503 → 493）、错误率 **−0.4 个百分点**（10.1% → 9.7%）、重复读率持平（1.2%），且在多包迁移/超大规格/并发题上明显减量，止住了 v0.8 的错误/重复读劣化；但受 `realworld-goal-handoff-multiturn` 与 `realworld-paginated-precise-edit` 拖累，整体 **Tokens +21.6%**（3,589,082 → 4,362,909）、**费用 +21.6%**（\$0.6016 → \$0.7317）、**耗时 +20.4%**（1,032,971ms → 1,243,451ms）。未达到“整体 Token 与耗时正向收益”的默认开启门槛，`run_code` **继续保持 opt-in 默认关闭**。详情见 [eval-baselines/realworld-v0.9-real.md](eval-baselines/realworld-v0.9-real.md)。

- [x] **P1-3：Plan 模式结构化升级**
  - **涉及文件**：`internal/runtime/prompts/modes/plan.md`、新增 `internal/tools/plan.go`、`internal/tui/`、`internal/runtime/engine_loop.go`
  - **具体实施**：
    1. 新增持久化 Plan 文件管理（存放在 `<dataDir>/plans/<session>.md`）与 `exit_plan_mode` 工具（携带方案摘要与可选 `options[]` 供用户比选）；
    2. 完善 Plan 模式系统提示词与重入提醒（只读探索 -> 形成分步计划 -> 调用 `exit_plan_mode` 请求批准 -> 批准后自动切回写模式执行）；
    3. 在 TUI/CLI/RPC 层复用 `ask_user` 交互通道渲染 Plan 审阅与方案确认弹窗。
  - **实施记录（`b1b2dfc`、返工 `2df9323`）**：新增 `internal/tools/plan.go` 与 `exit_plan_mode`；方案持久化到 `<dataDir>/plans/<session>.md`，支持 `summary` + 完整 `plan` + 最多 8 个 `options[]`；批准后自动切 Build，选择“继续修订”或自由文本反馈则留在 Plan；非交互环境（demo / 未声明 `ask_user` 能力的 RPC）返回明确错误并保留 Plan 文件。Plan 系统提示词改为“探索 → 计划 → `exit_plan_mode` 批准 → 执行”，不再要求用户手输 `/build`。
  - **实测/限制**：`internal/tools/plan_test.go` 覆盖持久化、批准/拒绝、自由文本、选项选择、选项上限、无交互通道与模式校验；TUI 模式快照隔离有回归。Plan 文件本身不加密，包含工作区路径与计划内容。

- [x] **P1-4：Worktree 用户工作流与轻量级多 Agent 审查合并闭环**
  - **涉及文件**：`internal/team/worktree.go`、`internal/team/coordinator.go`、`internal/team/board.go`、`cmd/forge/`、`internal/tui/`
  - **具体实施**：
    1. **Worktree 基础体验补齐**：
       - `CreateWorktree` 从 `--detach` 升级为支持命名分支（`forge/<id>`），移除粗暴的 `os.RemoveAll(wtPath)` 冲突清理，改为检测脏状态与安全复用/报错；
       - 支持 `.worktreeinclude` 规则，自动复制指定的 gitignored 本地配置文件（如 `.env.local`）到新 worktree；
       - 新增 CLI 启动参数 `forge -w [name]` / `--worktree-base` 与 TUI `/worktree` 管理面板（列表、创建、切换、清理，退出时询问保留或删除）。
    2. **蚁群（Colony）轻量级审查合并门禁（避免重型编排复杂度）**：
       - 为 `team` 任务增加持久化的 `mission` 状态文件（记录分支名、worktree 路径、状态、审查结论）；
       - Write 角色子代理在各自命名分支完成开发并自测后，自动派发只读 `reviewer` 子代理基于该分支 diff 与测试结果进行独立审查；
       - 审查通过后由协调器按依赖顺序执行 rebase + merge gate（跑通验证命令才合入主分支），并支持用户通过共享消息板向运行中 worker 实时注入纠偏指令。
  - **实施记录（`8112416`、返工 `f3daff9`/`77e2722`）**：`CreateWorktree` 默认创建 `forge/<id>` 命名分支，检测脏状态与已注册分支后安全复用或报错，不再 `RemoveAll`；支持仓库根 `.worktreeinclude`（glob/路径/注释）复制 gitignored 本地文件，且不覆盖目标已有文件；CLI 新增 `forge -w [名称]` / `--worktree` 与 `--worktree-base`；TUI 新增 `/worktree [list|create|switch|cleanup]` 管理面板，退出时询问保留/删除 worktree 与分支。`team` 新增持久化 `MissionRecord`（分支、worktree、状态、审查结论、合并结果），写角色完成后自动派发只读 reviewer 审查分支 diff 与测试结果，通过后按依赖执行 rebase + 验证命令 + merge gate；共享消息板可向运行中 worker 注入纠偏指令。
  - **实测/限制**：`internal/team/worktree_gate_test.go` 覆盖命名分支/`.worktreeinclude`/脏状态拒绝、mission 往返、reviewer + rebase + verify + merge 流程、拒绝主检出复用、门禁配置防覆盖与 steering；`internal/tui` 覆盖 `/worktree` 列表/切换与退出选择。全流程使用本地临时 git 仓库与 fake reviewer，**未在真实 GitHub 远端或多人并发仓库上压测**；rebase 冲突时门禁按失败处理，需要人工解决。

- [x] **P1-5：CI 与 Release 工程门禁升级**
  - **涉及文件**：`.github/workflows/ci.yml`、`.github/workflows/release.yml`、新增 `scripts/release_smoke.sh` / `.ps1`、新增 `.golangci.yml`、`internal/runtime/acp_test.go`、`internal/tui/`
  - **具体实施**：
    1. **Release 安装冒烟**：在 `release.yml` 打包后新增跨平台（Linux/macOS/Windows）解包安装并执行 `forge --version` 与单轮离线 `demo` 对话的 smoke 脚本；
    2. **Lint 棘轮与安全扫描**：在 `ci.yml` 引入 `govulncheck ./...` 与 `golangci-lint run --new-from-rev=origin/main`（仅卡增量代码，不阻塞存量债务）；
    3. **ACP 黄金契约测试**：建立 `testdata/golden/` JSON-RPC 帧快照测试，锁定 `initialize`、`ask_user`、工具调用与取消等协议边界；
    4. **TUI 虚拟终端测试**：补充测试验证异常退出/Ctrl+C/Panic 时 Alt-Screen、Raw Mode 与光标状态能正确恢复，不污染宿主终端。
  - **实施记录（`9bbc4d8`）**：`release.yml` 打包后调用 `scripts/release_smoke.sh`（Linux/macOS）与 `scripts/release_smoke.ps1`（Windows），验证 `forge --version` 与离线 `demo` 单轮；`ci.yml` 增加 `govulncheck ./...` 与 `golangci-lint run --new-from-rev=<base>`；新增 ACP/RPC 黄金帧 `internal/runtime/testdata/golden/*.json`（initialize、session/new、权限请求、工具更新、取消、ask_user）；新增 TUI 终端状态恢复测试（正常退出、panic、双击 Ctrl+C）。
  - **实测/限制**：`TestACPProtocolGoldenFrames`、`TestRPCAskUserGoldenFrame`、`internal/tui/termstate_test.go` 与本次本机 `go vet ./...`、目标包测试通过。**Release 安装冒烟与 lint/govulncheck 只在工作流定义层落地，本次没有真实打包产物与 GitHub Actions 运行记录**；Linux/macOS 冒烟需 CI 执行。golangci-lint 棘轮只卡增量，不清理存量债务。

**P1 验收标准（DoD）核对**：
- 413 被动压缩 + 递进缩容无缝恢复：人造超限测试通过；真实厂商错误文本覆盖未验证。
- PTC 真实模型 A/B 正向收益：**未达默认开启门槛**（2026-12-14 18 题 × 3 次采样下调用 −2.0%、错误率 −0.4 个百分点、重复读持平，但 Tokens/费用 +21.6%、耗时 +20.4%；`run_code` 保持 opt-in 默认关闭）。
- `forge -w` / `/worktree` / reviewer + 门禁合并：本地集成测试跑通；无真实远端并发场景。
- CI 新门禁与 Release smoke：工作流与脚本已提交，**未在真实 CI/打包产物上执行**。

---

### 阶段三（P2，第 6–10 周）：生态扩展、会话存储演进与深水区安全加固

**阶段目标**：完成原第三梯队的全部中长期能力建设——提升长会话可靠性、打通外部会话与插件生态、补齐企业合规治理与跨平台底层 OS 隔离上限。

- [x] **P2-1：Append-Only 会话存储演进与外部会话导入**
  - **涉及文件**：`internal/session/tree.go`、`internal/session/session_index.go`、新增 `internal/session/log.go`、新增 `internal/session/import.go`、`cmd/forge/`
  - **具体实施**：
    1. **会话存储演进**：将 `Tree.Save` 的全量 JSON 重写演进为 `sessions/<id>/events.jsonl`（追加写事件日志，容忍末尾半行截断损坏）+ 周期性 `snapshot.json` 投影，保留原 `<id>.json` 只读兼容迁移；
    2. **外部会话导入**：新增 `forge import-sessions`（支持 Claude Code 与 Codex 会话目录扫描），将历史记录归档并生成结构化摘要首条消息导入 Forge，支持时间窗口（如近 30 天）与数量上限保护，并保留来源标记。
  - **实施记录（`d925efd`、返工 `f947235`/`238565a`）**：`Tree.Save` 改为 `sessions/<id>/events.jsonl` 追加写 + 周期性 `snapshot.json` 投影，事件以 commit 记录批量提交，读取只到最后一个 commit；末尾半行/未提交后缀会被截断修复，旧 `<id>.json` 只读兼容并在保存时迁移。并发句柄用 `ErrSessionChanged` 拒绝陈旧写入，节点冲突用 `ErrNodeConflict`。`forge import-sessions` 支持 `--source auto|claude|codex|all`、`--since`（30d/720h/日期/RFC3339）、`--root`（可重复）、`--limit`（默认 50，上限 500）、`--dry-run`、`--json`，首条消息为结构化摘要并保留来源标记，导入前脱敏，不读取密钥。
  - **实测/限制**：`TestAppendOnlyLogKeepsAppendsBounded`（1000+ 节点追加保持有界）、`TestTornTrailingLineRecovery`、`TestLegacyJSONMigration`、`TestBatchPrefixCrashKeepsCommittedState`、`TestConcurrentHandlesRejectStaleSave`、`TestImportClaudeSessionsWindowAndProvenance`、`TestImportLimitAndIdempotency`、`TestImportRedactsSecretsAndDryRun` 通过。性能测试是包内临时目录，**没有在真实 1000+ 节点长期会话与多进程并发下测延迟**；Claude/Codex 目录格式变化会使导入跳过并报告原因。

- [x] **P2-2：Skills 分层、统一插件包与对话式 MCP 配置**
  - **涉及文件**：`internal/tools/skills.go`、`internal/plugins/plugins.go`、`internal/mcpext/client.go`、`internal/mcpext/oauth.go`、`internal/config/config.go`
  - **具体实施**：
    1. **Skills 扩展**：支持 `~/.agents/skills` 与从 Git 根目录向上查找 `.agents/skills`；新增 `extra_skill_dirs` 与 `disabled_skills` 配置项，以及随二进制内置的标准技能包；
    2. **统一插件清单（超越 WASM-only）**：支持 `forge.plugin.json` 清单，允许插件打包 Skills、Slash Commands、MCP Server 定义与受限 System Prompt 片段；确立 `official`（内置公钥签名）、`custom`（用户自添市场）、`local`（本地未签名，安装与运行时显式警告）三级信任模型，安装时校验 symlink 逃逸；
    3. **对话式 MCP 配置**：内置 `mcp-config` 技能与 `/mcp login <server>` 命令，支持对话引导写入 `mcp.json` 并拉起 OAuth PKCE 授权；补充 MCP 懒加载工具机制（仅在启用/调用时拉取完整 schema）。
  - **实施记录（`4cca311`、返工 `06a60ef`/`6b2335a`）**：Skills 查找顺序为 `dataDir/skills` → `~/.agents/skills`（可用 `FORGE_AGENTS_HOME` 覆盖）→ `extra_skill_dirs` → 插件技能 → git 根到 cwd 的 `.agents/skills` → `.forge/skills`，`disabled_skills` 最后统一过滤；内置技能 19 个（18 个文件技能 + `mcp-config`）。`forge.plugin.json` 支持 Skills / Slash Commands / MCP Server / 受限 Prompt 片段，`official` / `custom` / `local` 三级信任；安装校验路径与 symlink/junction 逃逸，记录绑定 `bundleSha256`，加载时复验签名与内容哈希，篡改降级为 `local`。项目插件 MCP 定义需 `/mcp-trust` 预览并确认。`/mcp login <server>` 复用 OAuth PKCE；`mcp-config` 技能与 `mcp_add_server` 引导写 `mcp.json`；`mcpLazySchemas` 默认开启，先广播精简 schema，`mcp_describe_tool` 或首次调用时拉全量并校验必填参数。
  - **实测/限制**：`internal/tools/skills_test.go`、`internal/plugins/manifest_test.go`、`internal/mcpext` 与 `internal/config` 相关测试通过（含三级信任、symlink/junction 逃逸、篡改降级、OAuth、懒加载）。**已知边界**：`cmd/forge` 没有 manifest 安装子命令，统一清单通过 TUI `/plugins install <目录>` 安装；插件 Prompt 片段不自动注入，而是作为按需 `plugin-<name>-context` 技能暴露；Windows 无符号链接权限时测试用 junction 覆盖。

- [x] **P2-3：企业级 Managed Policy 与结构化 JSON Hook**
  - **涉及文件**：新增 `internal/security/managed.go`、`internal/config/config.go`、`internal/security/approval.go`、`internal/tools/hooks.go`
  - **具体实施**：
    1. **Managed Policy 层**：从不可被环境变量重定向的系统级路径（Linux `/etc/forge/`、macOS `/Library/Application Support/Forge/`、Windows `%ProgramData%\Forge\`）加载只读 `policy.json` 与 `managed.json`；校验目录权限防篡改，支持模型/工具/MCP/插件白黑名单、最低审批级别下限（approval floor）、强制沙箱开关与不可覆盖的企业级 Rules/Hooks（前置追加，fail-closed）；
    2. **Hook 能力升级**：在现有退出码阻塞基础上，支持 Hook 脚本通过 stdout 输出结构化 JSON（`decision: allow|deny|ask`、`updatedInput` 改写工具参数、`additionalContext` 注入上下文），并区分 Hook 来源标签（`managed` / `global` / `project`）。
  - **实施记录（`db7453b`、返工 `2cc8ac8`/`b04c9c0`）**：从 Linux `/etc/forge/`、macOS `/Library/Application Support/Forge/`、Windows `%ProgramData%\Forge\` 加载只读 `policy.json` 与 `managed.json`；Windows 通过 Known Folder API 解析 ProgramData、校验目录所有者与 ACL，环境变量不能重定向；加载失败/权限不安全时 fail-closed（最严审批 + 强制沙箱）。支持模型/工具/MCP/插件白黑名单、`approvalFloor`、`forceSandbox`、企业 Rules/Hooks 前置追加且不可被本地信任或项目配置绕过。Hook stdout 支持 `decision: allow|deny|ask`、`updatedInput`、`additionalContext`，保留旧退出码/纯文本行为；来源标签 `managed`/`global`/`project` 在审计与预览中可见，`updatedInput` 会重新走路径与审批校验。
  - **实测/限制**：`internal/config/managed_test.go`、`managed_windows_test.go`、`internal/security/managed_test.go`、`internal/tools/hooks_test.go` 覆盖不可绕过、fail-closed、ACL/所有者、白黑名单、审批下限、强制沙箱、JSON Hook 三态与 `updatedInput`/`additionalContext`。真实系统级路径（`/etc/forge`、真实 `%ProgramData%`）仅用临时根与注入 resolver 模拟，**未在受管企业机器上安装真实策略验证**；macOS/Linux 的目录权限校验未在对应平台实机执行。

- [x] **P2-4：深水区跨平台 OS 沙箱加固（对齐 mcode）**
  - **涉及文件**：`internal/security/sandbox_linux.go`、`internal/security/sandbox_windows.go`、新增 `internal/security/seccomp_linux.go`、新增 `internal/security/egress_proxy.go`
  - **具体实施**：
    1. **Linux `seccomp` + 出口域代理**：在无 `bwrap` 的 Landlock 路径及容器隔离中，通过纯 Go/BPF 规则注入 `seccomp-bpf` 过滤高危系统调用（`ptrace`、`mount`、`io_uring_setup` 等）；新增本地轻量级 HTTP/SOCKS 出口域过滤代理（强制经环境变量注入沙箱内命令，与 Landlock TCP 规则协同，弥补 Landlock 无法限制 UDP/域名的短板）；
    2. **Windows 读与网络隔离**：评估并落地基于 **AppContainer**（或低完整性级别 + 防火墙出站拦截规则）的 Windows 隔离方案，从当前的“仅写隔离”升级为“工作区外敏感目录读隔离 + 默认断网/代理白名单”，在 TUI 状态栏与工具描述中动态反映真实生效级别（继续保持 MSYS/Git Bash 的安全降级兼容）。
  - [x] **P2-4a（Linux，已合并 `fee3a27` / 返工 `abbd604`）**：纯 Go 构造 seccomp-bpf deny 表（`ptrace`、`mount`/`umount2`、`pivot_root`、`init_module`/`finit_module`、`io_uring_*` 等），在 Landlock/容器包装层 `exec` 前经 `prctl(PR_SET_NO_NEW_PRIVS)` + `PR_SET_SECCOMP` 安装；用一次性子进程探测可用性，失败时在 Note 中明说“未过滤”而不是虚假宣称。出口代理只监听 `127.0.0.1:0`，支持 HTTP absolute-form / CONNECT / SOCKS5 与 `host[:port]`/`*.domain` 白名单，解析一次后按 IP 直连，通过 `http_proxy`/`https_proxy`/`all_proxy`/`NO_PROXY` 注入且生命周期绑定沙箱子进程；`--sandbox-egress-allow` / `FORGE_SANDBOX_EGRESS_ALLOW` 配置。状态栏与 `PlanSandbox` 显示 `seccomp` / `egress` 附加层，执行期失败 fail-closed（命令不运行，exit 126）。
  - [x] **P2-4a 实测/限制**：`GOOS=linux GOARCH=amd64/arm64 CGO_ENABLED=0 go build ./...` 与 `GOOS=linux go vet` 通过；seccomp 指令构造、deny 表、代理解析/转发/SOCKS5/生命周期在平台无关测试与 Linux-only 测试中覆盖。**本机是 Windows，未在真实 Linux 内核上运行 seccomp/egress 端到端测试**，`internal/security/seccomp_linux_test.go` 在 Windows 被 build tag 排除，真实拦截需 Linux CI。已知限制：ABI<4 时代理仅靠环境变量引导、可被程序绕过；每个沙箱命令多一个代理进程；bwrap 路径只注入 seccomp，出口白名单仅 Landlock 路径生效。
  - [x] **P2-4b（Windows AppContainer，已合并 `2b89f63` / 加固 `649f3c5`，merge `9a8fb53`）**
    - **本机实测**：Windows 10/11 上 native 直接 argv 与 `run_code` 在 AppContainer 下实际执行；工作区 + `ExtraWritable` + 每次调用私有 temp 可写，cwd 外临时目录的读取与写入均被拒；未授予 `internetClient` 时 loopback TCP 连接被拒。依据 `internal/security/sandbox_windows_appcontainer_test.go` 与 `internal/tools/run_code_test.go` 的 `TestRunCodeRealPlanPythonWindows`。MSYS/Git Bash 的 `jobobject-only` 降级有本机测试；Node.js 由 `windowsAppContainerUnsupported` 判定降级，未单独注入测试。`restricted-token` 计划本身由 `sandbox_windows_test.go` 直接覆盖，但 **profile/ACL/探测失败触发回退到 `restricted-token` 的路径尚未注入模拟**。TUI 标签为 **`appcontainer (shell: jobobject-only)`**。
    - **由 token/ACL 保证（非上述单测探针）**：AppContainer token 不含用户 SID，因此 `%USERPROFILE%` 及 `.ssh`/`.aws`/`.gnupg`/`.kube`/`.docker`/凭据文件默认不可读（M32 人工探测确认）；未授予 `internetClient` 时 UDP 也不可用，这是能力约束推断，**没有专门的 UDP 探针单测**。引用这些边界时不应把它说成自动化测试已覆盖。
    - **限制**：AppContainer 下的 egress 白名单是 **advisory**——持有 `internetClient` 的程序忽略 `http_proxy`/`all_proxy` 仍可直连；只有 `Network=true` 且配置 allowlist 时才注入代理。容器回环默认被阻断，经代理的出站请求需要管理员执行 `CheckNetIsolation LoopbackExempt`，未配置时请求失败。MSYS/Git Bash 与 Node.js 仍只能 `jobobject-only`；不满足 AppContainer 条件的宿主回退 `restricted-token`（仅写入隔离）。

- [x] **P2-6（追加）：补齐 v0.9 新增界面的中英文覆盖**
  - **实施记录（`1fb47a8`）**：补齐 TUI worktree 面板、Plan 审阅、空闲通知与新增 CLI 文案的中英文条目；locale 从 431 条扩到 **541 条**，中英条目数与格式化动词一致性由 `internal/i18n` 守卫测试校验。
  - **实测/限制**：`go test ./internal/i18n` 通过；`forge --help` 与子命令 usage 仍是中文，未纳入运行时 locale。

**P2 验收标准（DoD）核对**：
- 1000+ 节点追加写与末行截断恢复：`TestAppendOnlyLogKeepsAppendsBounded`、`TestTornTrailingLineRecovery` 通过（临时目录，非真实长期会话）。
- 携带 Skill + MCP 的插件包与信任等级展示：清单加载、三级信任、篡改降级与 `/plugins` 状态有测试；`cmd/forge` 无 manifest 子命令，安装走 TUI。
- Managed Policy 不可绕过：临时根/注入 resolver 下覆盖不可绕过与 fail-closed；**未在真实 `/etc/forge` 或受管 `%ProgramData%` 上验证**。
- Linux seccomp / Windows AppContainer 平台 CI：Windows AppContainer 已在 Windows 本机测试通过（cwd 外读写拦截、无 `internetClient` 时 loopback TCP 被拒、降级路径），但**未在 CI 运行**；Linux seccomp 仍只有交叉编译与平台无关测试，**未在真实 Linux 内核运行**。此项 DoD 部分达成。

---

## 三、里程碑总览表

| 阶段 | 周期建议 | 核心交付物 | 关键验收指标 |
| --- | --- | --- | --- |
| **P0 止血与 IO 治理** | 第 1–2 周 | `bg.go` 修复、全局输出溢写、`read_file` 上限、写前防绕过、`grep` 增强、超时转后台+`cron`、非饱和 `realworld` | `go test ./...` 全绿；新 `realworld` 打破 100% 饱和；重复读与工具错误率下降 |
| **P1 核心与工程门禁** | 第 3–5 周 | 递进缩容+413 压缩、PTC 调优达标、结构化 Plan、`forge -w`+Reviewer 合并门禁、CI 棘轮+Release Smoke | 413 压缩无缝恢复；PTC A/B 指标正向；Release Smoke 与 ACP 黄金测试全绿 |
| **P2 生态、合规与深水沙箱** | 第 6–10 周 | Append-only 会话日志、会话导入、统一插件+信任分层、`/mcp-config`、Managed Policy、Linux `seccomp`/域代理、Windows AppContainer | 崩溃可恢复 $O(1)$ 存储；Managed Policy 不可绕过；跨平台真实读/网/系统调用隔离生效 |

---

## 四、实施顺序与工程纪律

1. **先立尺，再调优**：P0-6（非饱和评测集）必须在 P1-2（PTC 调优）之前完成；每次调整 Prompt、输出截断阈值或工具描述，均须附带 `--eval-compare` 前后对比数据。
2. **零 CGO 红线不可破**：引入 `seccomp-bpf` 过滤与 Windows AppContainer 均须使用纯 Go 系统调用封装（`golang.org/x/sys/unix` / `golang.org/x/sys/windows`），严禁引入 CGO 依赖。
3. **透明降级原则**：任何平台隔离能力受限或降级（如容器内缺权限无法挂载 `seccomp`、Windows MSYS 降级等），必须在 TUI 状态栏、工具描述与 `PlanSandbox` 中如实暴露，不得静默放行或虚假承诺。

---

## 五、v0.9 收尾核对（2026-12-13）

### 合并与验证基线

本核对基于 `main` 的 `9a8fb53`（M32 Windows AppContainer 合并后）。截至该提交，仓库共有 **34 个已合并 mission**（M1–M32 + M34 + M35；M33 为当前文档 mission，未计入）。下表先列 v0.9 直接相关的 16 个代码/收尾 mission，随后补充 M1–M18，16 + 18 = 34，且与 `git log --merges 9a8fb53` 的 34 条合并提交一一对应。

| 顺序 | 合并提交 | Mission | 状态 |
| --- | --- | --- | --- |
| 1 | `6107964` | P0-1 后台 Shell 选择 | 已合并 |
| 2 | `97a3c3b` | P0-2/P0-3/P0-4 IO 治理、写前校验、grep | 已合并 |
| 3 | `85219f7` | P0-5 超时转后台 + cron | 已合并 |
| 4 | `076005a` | P0-6 realworld 扩题 + 多次采样 | 已合并 |
| 5 | `a6a17f9` | P1-2 PTC 调优 | 已合并 |
| 6 | `7dcbf59` | P1-1 压缩韧性 | 已合并 |
| 7 | `ac1fe72` | P1-3 Plan 模式 | 已合并 |
| 8 | `13a1b83` | P1-4 Worktree 审查门禁 | 已合并 |
| 9 | `385a8ff` | P1-5 CI/Release 门禁 | 已合并 |
| 10 | `227757a` | P2-2 Skills/插件清单/MCP | 已合并 |
| 11 | `9d0084d` | P2-1 Append-only 会话 + 导入 | 已合并 |
| 12 | `17e5309` | P0-7 ToolLearning 修复 | 已合并 |
| 13 | `fc160e2` | P2-3 Managed Policy + JSON Hook | 已合并 |
| 14 | `4e5c9a9` | P2-4a seccomp + egress | 已合并 |
| 15 | `3d8252f` | P2-6 i18n 覆盖 | 已合并 |
| 16 | `9a8fb53` | P2-4b Windows AppContainer（`2b89f63` + `649f3c5`） | 已合并 |
| — | 本提交 | M33 最终文档同步 | 已提交，待蚁群（Colony）门禁合并 |

补充：其余 **18 个**已合并 mission 是 v0.8 收尾的 M1–M18。下表与 `git log --merges 9a8fb53` 的 34 条一一对应（16 + 18 = 34；M33 为当前文档 mission，未计入）：

| ID | Mission | 合并 SHA |
| --- | --- | --- |
| M1 | P0-1 run-code 安全沙箱与诚实描述 | `99889fe` |
| M2 | P0-2 流式空闲看门狗稳定性 | `0e8b346` |
| M3 | P0-3 tool_search 同回合 schema | `172c93f` |
| M4 | P0-4 web_search 多后端与卫生 | `c9ece54` |
| M5 | P1-1 realworld 评测套件 | `6fe5996` |
| M6 | P1-2 纯 Go PTC 沙箱 | `9a334ab` |
| M7 | P1-3 Memory v2 | `aace48a` |
| M8 | P2-1 跨平台沙箱落地 | `2bdefe7` |
| M9 | P1-4 Goal 证据审计与 ask_user | `eb4b116` |
| M10 | P2-2 浏览器 observe/ref/program | `d565d58` |
| M11 | P2-3a 拆分 runtime engine | `f943c05` |
| M12 | P2-3b 拆分 tool registry | `b9ac769` |
| M13 | P2-3c 拆分 CLI/main | `a314ab7` |
| M14 | P2-3d TUI 日常打磨 | `f960490` |
| M15 | P2-3e roadmap/docs/bootstrap/eval | `9f27f60` |
| M16 | P0-5 ACP 测试背压抖动修复 | `6631ab6` |
| M17 | P1-6 PTC 嵌套工具锁重入修复 | `ee68e5c` |
| M18 | P1-7 归档真实模型基线 | `2cd2518` |

### 本次实测命令与结果

```bash
# 在 .colony/worktrees/wt-33（Windows + Git Bash，Go 1.27；历史目录名 .tower/worktrees/wt-33）
CGO_ENABLED=0 go build ./...   # PASS
go vet ./...                   # PASS
CGO_ENABLED=0 go test ./... -count=1
# 24 个测试包全部 ok（cmd/forge 4.560s、eval 53.986s、runtime 20.250s、
# tools 19.782s、team 16.708s、security 5.234s、session 6.612s 等）；
# scripts/docs_site 无测试文件；整轮 62.8s
```

此前还跑过 11 个目标包（tools/runtime/session/plugins/mcpext/config/security/team/eval/i18n/cmd）的定向测试，全部通过。

**未执行或未验证**：`GOOS=linux go build/vet`（本次收尾未重复跑）、真实 Linux 内核上的 seccomp/egress 端到端、GitHub Actions、真实打包产物的 release smoke（18 题真实模型基线与 PTC A/B 已于 2026-12-14 补跑完成）。

### 未闭环风险登记

| ID | 风险 | 影响 | 当前处置 |
| --- | --- | --- | --- |
| **R1** | 2026-12-14 已补齐 18 题 × 3 次采样真实模型基线，重复读率降至 1.2%，但该模型仍 18/18（100% 饱和） | `realworld` 在 `openkodo/deepseek-v4.1-flash-1017` 上未落入 50%–85% 非饱和区间 | 已归档 [eval-baselines/realworld-v0.9-real.md](eval-baselines/realworld-v0.9-real.md) 并完成效率前后对比；后续如需非饱和区分度需补充更难题目或更弱参照模型 |
| **R2** | 2026-12-14 已完成 18 题 × 3 次采样 PTC A/B：调用 −2.0%、错误 −0.4 个百分点，但 Tokens/费用 +21.6%、耗时 +20.4% | 未达到默认开启门槛，P1-2 DoD 未全项达成 | `run_code` 继续保持 opt-in 默认关闭；已在报告中区分单题减量与长程退化场景 |
| **R3** | Linux seccomp/egress 未在真实 Linux 运行 | 过滤器安装、Landlock 协同、代理生命周期只有交叉编译与单测支撑 | 在 Linux CI/容器内跑 `internal/security/seccomp_linux_test.go` 与沙箱命令端到端；ABI<4 的代理绕过已在 Note 中写明 |
| **R4** | Windows AppContainer 已实现并本机验证，但受宿主权限与 `LoopbackExempt` 限制；MSYS/Git Bash、Node.js 仍降级 `jobobject-only`；egress 白名单在 AppContainer 下是 advisory | native/`run_code` 获得 cwd 外读写拦截与 loopback TCP 断网（UDP 为能力推断）；shell 与 Node 仍无隔离；代理无法阻止忽略代理变量的程序直连 | 文档拆分“本机实测”与“token/ACL 保证”；强制出站控制需 bwrap/网络策略；企业环境由管理员配置 `CheckNetIsolation LoopbackExempt` |
| **R5** | Managed Policy 只用临时根与注入 resolver 验证 | 真实 `/etc/forge`、`%ProgramData%` 的 ACL/所有者/挂载语义未实机验证 | 企业部署前在受管机器上做安装演练；加载失败已 fail-closed |
| **R6** | 插件清单安装入口只在 TUI `/plugins install`；`cmd/forge` 无 manifest 子命令；Prompt 片段按需 `plugin-<name>-context` 技能 | 脚本化安装与自动注入预期会落空 | 文档明确入口与按需语义；如需 CLI 子命令另立 mission |
| **R7** | 会话 1000+ 节点性能只在包内临时目录验证 | 真实长期会话与多进程并发延迟未知 | 保留 commit-boundary 与 stale-write 保护；后续用真实大会话压测 |
| **R8** | CI 棘轮、ACP 黄金测试与 release smoke 只提交了工作流/脚本 | 未在 GitHub Actions 与真实归档上执行 | 推送后观察 CI；本地可用 `scripts/release_smoke.sh` 对打包产物复跑 |
| **R9** | 全仓测试已在本机实测通过，但外部命令/网络用例仍可能受宿主环境影响 | 单次本机绿灯不等于所有 CI 环境稳定 | 记录 `CGO_ENABLED=0 go test ./... -count=1` 结果（24 包 ok / 62.8s，2026-12-13）；CI 继续复跑，外部依赖用例单独标注 |
| **R10** | `grep` 默认改为 `files_with_matches`，`read_file` 新增重复读拦截 | 既有提示词/脚本若依赖旧默认会看到行为变化 | 已在工具描述与本文档写明；需要行内容时显式 `output_mode=content` |
