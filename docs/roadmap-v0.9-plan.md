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

- [ ] **P0-1：修复 Windows 后台任务硬编码 `cmd.exe` 的 Bug**
  - **涉及文件**：`internal/tools/bg.go`、`internal/tools/shell.go`、`internal/tools/shell_select.go`
  - **具体实施**：
    1. 检查 `TaskManager.Start`（`bg.go:83-89`），将 `runtime.GOOS == "windows"` 时硬编码的 `cmd.exe /d /v:off /c` 替换为复用 `currentShell()`（与前台 `bash` 保持一致的 Git Bash / pwsh / cmd.exe 选择与路径策略）；
    2. 确保 `FORGE_SHELL` 环境变量在后台任务中同样生效，并正确处理 Windows 控制台 UTF-16 输出解码；
    3. 在 `bg_test.go` 补充单元测试：验证 Windows 下当默认 Shell 为 Git Bash 或受控 `FORGE_SHELL` 时，后台任务不再回落 `cmd.exe`。

- [ ] **P0-2：通用工具输出溢写治理与 `read_file` 上限保护**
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

- [ ] **P0-3：封堵写前陈旧校验漏洞与补齐编辑编码一致性**
  - **涉及文件**：`internal/tools/fs.go`、`internal/textutil/`
  - **具体实施**：
    1. 在 `FileReadTracker`（`fs.go:45-64`）与 `write_file` 中：当目标文件**已存在且本次会话从未调用过 `read_file`** 时，拒绝直接覆盖（新建文件豁免），返回明确错误提示要求先调用 `read_file`；
    2. 在 `apply_patch`（`fs.go:636-727`）的预检查阶段，对所有 `update` / `delete` 目标文件调用 `guard.Files.CheckNotStale(abs)`；全部落盘成功后，对更新/新增文件调用 `guard.Files.Record(abs, newBytes)`；
    3. 补齐 `edit_file` / `write_file` 对非 UTF-8 编码（UTF-16 LE/BE BOM、GBK 等）的支持：编辑前复用 `textutil.DecodeTextBytes` 解码匹配，写回时保留原文件 BOM 与换行符风格（CRLF/LF），消除“可读不可编辑”的割裂。

- [ ] **P0-4：补强 `grep` 过滤与分页原语**
  - **涉及文件**：`internal/tools/fs.go`（`newGrepTool`、`grepWithRipgrep`）
  - **具体实施**：
    1. 新增 `output_mode` 参数：`files_with_matches`（默认仅返回文件路径，减少上下文污染）、`content`（返回匹配行）、`count`（返回计数）；
    2. 新增 `case_sensitive`（默认 `false` 或可显式开启，不再强制 `-i`）、`context`（对应 `rg -C`）、`multiline`（`rg -U`）、`offset` 与 `head_limit` 分页参数；
    3. 在 `files_with_matches` 模式下优先按修改时间或路径稳定排序，并同步对齐纯 Go fallback 实现。

- [ ] **P0-5：前台命令超时自动转后台、完成通知与 `cron` 定时任务**
  - **涉及文件**：`internal/tools/shell.go`、`internal/tools/bg.go`、`internal/runtime/engine_loop.go`、新增 `internal/tools/cron.go`
  - **具体实施**：
    1. 修改 `bash` 前台执行超时逻辑：当达到前台默认/指定超时但命令仍在运行（非用户主动取消）时，将进程移交 `TaskManager` 转为后台任务并返回 `task_id` 与状态查询指引，而不是直接 kill；
    2. `TaskManager` 输出改为写入独立日志文件（不再只留 64KB 内存尾部），进程退出时触发完成事件队列，由 `engine_loop.go` 在下一轮或空闲唤醒时向模型注入 `<background-task-completed>` 状态通知；
    3. 新增 `cron_create` / `cron_list` / `cron_delete` 工具：支持标准 5 段本地时间表达式与一次性任务（`recurring=false`）、单会话任务数上限（如 50）、Prompt 长度上限（8KB）与默认 7 天自动过期，在 TUI/CLI 主循环空闲时按调度器触发。

- [ ] **P0-6：重建非饱和 `realworld` 评测集与多次采样门禁**
  - **涉及文件**：`internal/eval/realworld.go`、`internal/eval/eval.go`、`docs/eval.md`
  - **具体实施**：
    1. 在现有 10 题基础上新增 **8–10 道高难度长程用例**：覆盖大型多包重构、复杂并发竞态定位、跨多轮 Goal 续轮与外部报错日志回放、上下文超长约束遵循、大文件分页读取与精确编辑；
    2. 支持 `--eval-runs N`（同题重复采样 $N \ge 3$ 次），输出 Pass@1 均值/方差、Pass^k、平均轮次、工具错误率、重复读率、截断率与 Token/费用；
    3. 产出新的 `docs/eval-baselines/realworld-v0.9-pre.md` 非饱和基线报告，后续所有 P0/P1 改动均用 `--eval-compare` 对比验证。

**P0 验收标准（DoD）**：
- `go test ./... -count=1` 与 `go vet ./...` 100% 全绿；
- `realworld` 新基线不再 100% 饱和（Pass@1 落在 50%–85% 有效区分区间）；
- 启用 P0-2/P0-3/P0-4 后，新 `realworld` 基线的重复读率与工具报错率较改动前显著下降。

---

### 阶段二（P1，第 3–5 周）：压缩韧性、PTC 调优、Worktree 审查闭环与工程门禁

**阶段目标**：补齐长程会话与多文件编排的核心短板——让上下文压缩抗超限、让 PTC 在真实评测中兑现收益、打通 Worktree 审查合并闭环，并引入高性价比的 CI/Release 自动化防线。

- [ ] **P1-1：升级上下文压缩（Compaction）韧性与质量**
  - **涉及文件**：`internal/runtime/engine_compact.go`、`internal/runtime/engine_loop.go`、`internal/config/config.go`、`internal/session/tree.go`
  - **具体实施**：
    1. 新增配置项 `compaction`（`triggerRatio` 默认 0.85、`reservedTokens`、`keepRecentTokens` 默认 20,000），替代“固定只留 2 条消息 + 1600 runes 硬截断”的粗粒度策略；
    2. 实现**超限递进缩容重试**：压缩请求自身触发上下文溢出时，按 `[0.7, 0.5, 0.35]` 比例逐步缩减待摘要历史并重试（最多 5 次）；
    3. 实现 **413 / ContextLengthExceeded 被动应急压缩（Reactive Compact）**：主循环捕获模型 API 返回的上下文超限错误时，自动执行一次紧急压缩并原位重试当前 Turn，不再直接失败中断；
    4. 固化结构化交接摘要模板（当前目标、已修改文件与关键符号、架构决策、已验证测试结果、未完成 TODO 与阻塞项），支持可选独立 `compactionModel`。

- [ ] **P1-2：PTC（`run_code`）真实模型效果调优**
  - **涉及文件**：`internal/tools/run_code.go`、`internal/ptc/`、`internal/runtime/prompts/`
  - **具体实施**：
    1. 基于 P0-6 的非饱和 `realworld` 基准定位 PTC 退化原因（脚本语法试错、单步包壳调用代替批量聚合）；
    2. 优化工具描述与系统提示词：明确指导模型仅在“多文件批量检索/聚合/过滤”场景使用 `run_code`（使用 `tools.parallel` + `store`/`load`），单次简单读写直接走原生工具；
    3. 统计区分“模型发起 `run_code` 次数”与“PTC 内部桥接调用次数”，在多题 $N \ge 3$ 次采样下跑完 A/B 对比；只有当平均往返轮次、总 Token 或错误率达到正向收益时才在默认策略中推荐启用。

- [ ] **P1-3：Plan 模式结构化升级**
  - **涉及文件**：`internal/runtime/prompts/modes/plan.md`、新增 `internal/tools/plan.go`、`internal/tui/`、`internal/runtime/engine_loop.go`
  - **具体实施**：
    1. 新增持久化 Plan 文件管理（存放在 `<dataDir>/plans/<session>.md`）与 `exit_plan_mode` 工具（携带方案摘要与可选 `options[]` 供用户比选）；
    2. 完善 Plan 模式系统提示词与重入提醒（只读探索 -> 形成分步计划 -> 调用 `exit_plan_mode` 请求批准 -> 批准后自动切回写模式执行）；
    3. 在 TUI/CLI/RPC 层复用 `ask_user` 交互通道渲染 Plan 审阅与方案确认弹窗。

- [ ] **P1-4：Worktree 用户工作流与轻量级多 Agent 审查合并闭环**
  - **涉及文件**：`internal/team/worktree.go`、`internal/team/coordinator.go`、`internal/team/board.go`、`cmd/forge/`、`internal/tui/`
  - **具体实施**：
    1. **Worktree 基础体验补齐**：
       - `CreateWorktree` 从 `--detach` 升级为支持命名分支（`forge/<id>`），移除粗暴的 `os.RemoveAll(wtPath)` 冲突清理，改为检测脏状态与安全复用/报错；
       - 支持 `.worktreeinclude` 规则，自动复制指定的 gitignored 本地配置文件（如 `.env.local`）到新 worktree；
       - 新增 CLI 启动参数 `forge -w [name]` / `--worktree-base` 与 TUI `/worktree` 管理面板（列表、创建、切换、清理，退出时询问保留或删除）。
    2. **轻量级审查合并门禁（吸取 Kimi Tower 精髓，避免 8000 行复杂度）**：
       - 为 `team` 任务增加持久化的 `mission` 状态文件（记录分支名、worktree 路径、状态、审查结论）；
       - Write 角色子代理在各自命名分支完成开发并自测后，自动派发只读 `reviewer` 子代理基于该分支 diff 与测试结果进行独立审查；
       - 审查通过后由协调器按依赖顺序执行 rebase + merge gate（跑通验证命令才合入主分支），并支持用户通过共享消息板向运行中 worker 实时注入纠偏指令。

- [ ] **P1-5：CI 与 Release 工程门禁升级**
  - **涉及文件**：`.github/workflows/ci.yml`、`.github/workflows/release.yml`、新增 `scripts/release_smoke.sh` / `.ps1`、新增 `.golangci.yml`、`internal/runtime/acp_test.go`、`internal/tui/`
  - **具体实施**：
    1. **Release 安装冒烟**：在 `release.yml` 打包后新增跨平台（Linux/macOS/Windows）解包安装并执行 `forge --version` 与单轮离线 `demo` 对话的 smoke 脚本；
    2. **Lint 棘轮与安全扫描**：在 `ci.yml` 引入 `govulncheck ./...` 与 `golangci-lint run --new-from-rev=origin/main`（仅卡增量代码，不阻塞存量债务）；
    3. **ACP 黄金契约测试**：建立 `testdata/golden/` JSON-RPC 帧快照测试，锁定 `initialize`、`ask_user`、工具调用与取消等协议边界；
    4. **TUI 虚拟终端测试**：补充测试验证异常退出/Ctrl+C/Panic 时 Alt-Screen、Raw Mode 与光标状态能正确恢复，不污染宿主终端。

**P1 验收标准（DoD）**：
- 人造上下文超限测试中，413 被动压缩 + 递进缩容重试能无缝恢复对话；
- PTC 在新 `realworld` 多题多次采样 A/B 中达到轮次与错误率正向收益；
- `forge -w`、`/worktree` 及“子代理分支 -> Reviewer 审查 -> 门禁合并”全流程在集成测试中跑通；
- CI 全部新门禁与 Release smoke 绿灯通过。

---

### 阶段三（P2，第 6–10 周）：生态扩展、会话存储演进与深水区安全加固

**阶段目标**：完成原第三梯队的全部中长期能力建设——提升长会话可靠性、打通外部会话与插件生态、补齐企业合规治理与跨平台底层 OS 隔离上限。

- [ ] **P2-1：Append-Only 会话存储演进与外部会话导入**
  - **涉及文件**：`internal/session/tree.go`、`internal/session/session_index.go`、新增 `internal/session/log.go`、新增 `internal/session/import.go`、`cmd/forge/`
  - **具体实施**：
    1. **会话存储演进**：将 `Tree.Save` 的全量 JSON 重写演进为 `sessions/<id>/events.jsonl`（追加写事件日志，容忍末尾半行截断损坏）+ 周期性 `snapshot.json` 投影，保留原 `<id>.json` 只读兼容迁移；
    2. **外部会话导入**：新增 `forge import-sessions`（支持 Claude Code 与 Codex 会话目录扫描），将历史记录归档并生成结构化摘要首条消息导入 Forge，支持时间窗口（如近 30 天）与数量上限保护，并保留来源标记。

- [ ] **P2-2：Skills 分层、统一插件包与对话式 MCP 配置**
  - **涉及文件**：`internal/tools/skills.go`、`internal/plugins/plugins.go`、`internal/mcpext/client.go`、`internal/mcpext/oauth.go`、`internal/config/config.go`
  - **具体实施**：
    1. **Skills 扩展**：支持 `~/.agents/skills` 与从 Git 根目录向上查找 `.agents/skills`；新增 `extra_skill_dirs` 与 `disabled_skills` 配置项，以及随二进制内置的标准技能包；
    2. **统一插件清单（超越 WASM-only）**：支持 `forge.plugin.json` 清单，允许插件打包 Skills、Slash Commands、MCP Server 定义与受限 System Prompt 片段；确立 `official`（内置公钥签名）、`custom`（用户自添市场）、`local`（本地未签名，安装与运行时显式警告）三级信任模型，安装时校验 symlink 逃逸；
    3. **对话式 MCP 配置**：内置 `mcp-config` 技能与 `/mcp login <server>` 命令，支持对话引导写入 `mcp.json` 并拉起 OAuth PKCE 授权；补充 MCP 懒加载工具机制（仅在启用/调用时拉取完整 schema）。

- [ ] **P2-3：企业级 Managed Policy 与结构化 JSON Hook**
  - **涉及文件**：新增 `internal/security/managed.go`、`internal/config/config.go`、`internal/security/approval.go`、`internal/tools/hooks.go`
  - **具体实施**：
    1. **Managed Policy 层**：从不可被环境变量重定向的系统级路径（Linux `/etc/forge/`、macOS `/Library/Application Support/Forge/`、Windows `%ProgramData%\Forge\`）加载只读 `policy.json` 与 `managed.json`；校验目录权限防篡改，支持模型/工具/MCP/插件白黑名单、最低审批级别下限（approval floor）、强制沙箱开关与不可覆盖的企业级 Rules/Hooks（前置追加，fail-closed）；
    2. **Hook 能力升级**：在现有退出码阻塞基础上，支持 Hook 脚本通过 stdout 输出结构化 JSON（`decision: allow|deny|ask`、`updatedInput` 改写工具参数、`additionalContext` 注入上下文），并区分 Hook 来源标签（`managed` / `global` / `project`）。

- [ ] **P2-4：深水区跨平台 OS 沙箱加固（对齐 mcode）**
  - **涉及文件**：`internal/security/sandbox_linux.go`、`internal/security/sandbox_windows.go`、新增 `internal/security/seccomp_linux.go`、新增 `internal/security/egress_proxy.go`
  - **具体实施**：
    1. **Linux `seccomp` + 出口域代理**：在无 `bwrap` 的 Landlock 路径及容器隔离中，通过纯 Go/BPF 规则注入 `seccomp-bpf` 过滤高危系统调用（`ptrace`、`mount`、`io_uring_setup` 等）；新增本地轻量级 HTTP/SOCKS 出口域过滤代理（强制经环境变量注入沙箱内命令，与 Landlock TCP 规则协同，弥补 Landlock 无法限制 UDP/域名的短板）；
    2. **Windows 读与网络隔离**：评估并落地基于 **AppContainer**（或低完整性级别 + 防火墙出站拦截规则）的 Windows 隔离方案，从当前的“仅写隔离”升级为“工作区外敏感目录读隔离 + 默认断网/代理白名单”，在 TUI 状态栏与工具描述中动态反映真实生效级别（继续保持 MSYS/Git Bash 的安全降级兼容）。

**P2 验收标准（DoD）**：
- 长会话（1000+ 节点）写入延迟保持 $O(1)$，模拟进程崩溃截断最后一行后仍可完整恢复会话；
- 支持加载携带 Skill + MCP 的本地/签名插件包，并在 UI 清晰展示信任等级；
- 配置了 `/etc/forge/policy.json`（或 `%ProgramData%\Forge\policy.json`）后，用户本地配置与命令行参数无法绕过其审批下限与禁用工具约束；
- Linux `seccomp` 拦截测试与 Windows AppContainer 读/网拦截测试在对应平台 CI 中稳定通过。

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
