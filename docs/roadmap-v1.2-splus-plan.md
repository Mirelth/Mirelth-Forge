# Forge v1.2 S+ 旗舰演进实施计划（5 大方案 × 5 大支柱 × 4 阶段落地）

> **文档元信息**
> - **基线时间**：2026-12-27
> - **代码基线**：`v1.1.1`（已完成 P0 移除 `go.mod` 本地 `replace` 并固定 `github.com/stencil-hq/tern/sdk/go/tern v1.0.4`；已完成 P1 语义化重命名 43 个路线图前缀 Go 文件，并拆分 `handoff.go`、`convergence.go`、`manifest.go`、`ternui/chat.go` 四个超大生产文件；`CGO_ENABLED=0 go vet ./...` 与 `--selftest` 10/10 全绿）
> - **依据来源**：
>   1. 2026-12-27 全仓 **10 大智能体核心机制 + 8 大 Harness 组件** 源码深读与二次反思审计（覆盖 `internal/runtime/`、`internal/config/`、`internal/tools/`、`internal/session/`、`internal/team/`、`internal/plugins/`、`internal/security/`、`cmd/forge/`）；
>   2. 外部 **Terminal-Bench 2.0 全量 89 题基线**（[terminal-bench-2.0-v1.0.0.md](eval-baselines/terminal-bench-2.0-v1.0.0.md)）与 v1.1 **L1-27 真实 Docker Harbor 错题复测报告**（仓库根 `eval-reports/l1-27-v1.1.md`）；
>   3. 架构决策记录（[adr-agent-loop-control.md](adr-agent-loop-control.md)）与上一周期路线图（[roadmap-v1.1-plan.md](roadmap-v1.1-plan.md)）。
> - **文档目标**：将评估后的 **5 个核心方案** 与反思纠偏后的 **5 大架构支柱** 整合为可直接排期、精确到文件与接口边界、具备离线/实测双重验收标准与逐项勾选清单的 `v1.2` 工程实施方案（风格对齐 [roadmap-v1.1-plan.md](roadmap-v1.1-plan.md)）。

---

## 定位、明确不做与回归红线

### 目标定位

将 Mirelth-Forge 从“工程底子扎实、但存在若干底层缝隙的 A 级 Coding Agent”推进为**10 大核心机制与 8 大 Harness 组件全部达到 S / S+ 水准、拥有无可辩驳实测成绩单的可对外宣传旗舰版（`v1.2.0`）**：

- **执行内核无缝化**：消灭 `Stream() + CallTools()` 双步缓存耦合与旁路推理回调，实现单流原生执行、并发只读实时事件流、循环层独立 `user` 帧 Steering 与纯文本软抢占；
- **跨多天连续作业能力闭环**：建立工作区级统一进度账本 **Workspace Progress Ledger** 作为跨会话单一事实源（SSOT），彻底解决上下文重置后无法从上次进度续接的问题；
- **中文/双语召回与工具发现精度跃升**：修复 SQLite FTS5 在整句自然语言与中英混查下的漏检硬伤；把 `tool_search` 从单串 `strings.Contains` 升级为多维度标签/同义词/BM25 加权检索引擎；
- **长程超时止损与实测护城河**：补齐墙钟时间预算守卫（`<time-budget-reminder>`），直击 `AgentTimeoutError`；在 Terminal-Bench 2.0 全量 L2-89 与同模型多 Harness 横向对比中交付可公开复现的数据。

### 明确不做（Non-Goals）

- **不盲目堆砌边缘功能**：保持 `media` 模块冻结，不再新增外围办公 IM 或非核心娱乐功能，全部研发精力聚焦于核心 Agent Loop、记忆与进度续接、工具发现与发版评测；
- **不用元工具强制替换原生工具定义**：默认不将延迟工具塞入通用 `invoke_tool(name, arguments)` 代理（避免二次 JSON 嵌套破坏中端模型 Function Calling 准确率）；仅在 30+ MCP 动态工具的极端场景通过显式开关提供 `proxy` 模式；
- **不牺牲安全边界换分数**：禁止通过放宽三态审批、关闭 OS 沙箱、跳过污点升级或削弱密钥脱敏来“刷榜”。

### 回归红线（必须守住）

- **零 CGO 单二进制**：`CGO_ENABLED=0 go build ./...` 全平台通过，无本地 `replace` 依赖，`go install` 开箱即用；
- **安全防线零退化**：InjecAgent 维持 **100/100**、AgentDojo 维持 **≥ 86/97**，三平台 OS 沙箱诚实降级、PreToolUse Hook 改写参数后全套复检、污点升级与 `RedactSecrets` 默认生效；
- **L0 离线门禁纪律**：`python scripts/eval_l0_gate.py` 维持 **< 60s、\$0 成本、100% 离线确定性通过**。

---

## 一、18 项能力现状矩阵与二次深读 4 项架构纠偏

### 1.1 十个核心智能体机制现状与目标

| # | 机制 | 现状评级 | 核心源码位置 | 现状实证与真实短板 | S+ 目标归属 |
| :-: | :--- | :-: | :--- | :--- | :--- |
| 1 | **模型与执行器** | **A-** | `internal/config/streamtools.go`、`internal/config/providers.go` | 15 个 Provider + 离线目录 + 429 快速失败 + 跨协议图像 Sidecar；但因 Synth v8 接口限制，`native_loop.go` 仍被迫走 `Stream() → CallTools()` 两步缓存指纹契约，`reasoning_content` 走旁路回调。 | **支柱 1**（`M2`） |
| 2 | **上下文组装** | **A+** | `internal/runtime/engine.go`、`internal/runtime/native_loop.go` | 静态前缀固定、动态记忆/环境置尾，L1-27 实测缓存命中 5,558 万 tokens；仅无 `@代码引用` 的多模态请求走 `runMultimodalTurn` 退化为固定节点数截断。 | **支柱 4**（`M3`） |
| 3 | **工具发现（工具搜索）** | **B** | `internal/tools/tool_search.go`、`internal/tools/profile.go` | 默认 `DeferTools=true` 只加载 12 核心工具，支持同回合下一轮立即可用；但检索只是单串 `strings.Contains` + 字母序截断，无分词/同义词/打分，动态 reveal 会改动顶层 `tools` 数组且只增不减。 | **支柱 3**（`M1`） |
| 4 | **工具调用循环** | **A** | `internal/runtime/native_loop.go` | 单轮连续只读调用并发（上限 8）、写/执行/交互严格串行并按原序回写；但 `wg.Wait()` 结束后才批量发射 `onTool("call"/"result")`，导致并行期间前端 UI 假死；仍保留 `demo`/`mock` 双循环。 | **支柱 1**（`M2`） |
| 5 | **权限审批** | **S** | `internal/tools/registry_exec.go`、`internal/security/sandbox.go` | `JSON → Schema 自愈 → 重复拦截 → Managed → Mode → ComputerUse 授权 → PreToolUse（改写全量复检）→ Deny>Ask>Allow + 污点升级 → 锁序不变量 → 写前快照 → 脱敏 → LSP → PostToolUse → 输出治理`，已达行业标杆。 | 守住红线 |
| 6 | **中途改口（Steering）** | **B** | `internal/runtime/engine_subagent.go`、`internal/tools/registry_exec.go` | `native_loop.go` 未消费 `DrainPendingSteer()`；纠偏靠工具返回末尾拼接 `<user-steering-instruction>`，并发只读存在 goroutine 抢占竞态，纯文本/长思考阶段完全失灵。 | **支柱 1**（`M2`） |
| 7 | **子任务交接** | **A+** | `internal/runtime/handoff.go`、`handoff_targets.go`、`internal/team/coordinator.go`、`mission.go` | 90% 红线/413 四段式 8 KiB 检查点交接 + Colony Worktree/`ResumeID`/`MissionRecord`；短板是失败子代理缺少一键断点续跑 `/colony retry`，子代理未默认走原生并行循环。 | **支柱 4**（`M3`） |
| 8 | **上下文压缩** | **A+** | `internal/runtime/engine_obs_mask.go`、`engine_compact.go` | 四层防线：8 轮批进水位线非破坏性观测折叠（含关键错误帧豁免）→ 历史旧轮折叠 → 85% 自动语义压缩（留 `pre-compact-*` 分支）→ 413 递进缩容重试。 | 守住红线 |
| 9 | **重复调用保护** | **A+** | `internal/tools/registry_exec.go`、`internal/runtime/engine_loop_guard.go` | 同参只读第 3 次硬拦截（豁免 7 类实时观测工具，写后重置）+ 连续失败熔断 + 10 步窗 `<reflection-interruption>` + `read_file` `3/5/8/12` 阶梯拦截；但**缺少墙钟时间预算守卫**。 | **支柱 1**（`M2`） |
| 10 | **跨会话跟进（记忆笔记）** | **B-** | `internal/runtime/engine_compact.go`、`internal/session/memory.go` | `Todos`/`Outputs` 仅随单会话恢复，`plans/<session>.md` 按会话隔离，`Memory v2` 刻意过滤临时进度指令；**缺少跨多天/上下文重置的工作区统一进度账本**。 | **支柱 2**（`M1`） |

### 1.2 Harness（哈密斯）8 个组成部分现状与目标

| # | 组件 | 现状评级 | 核心源码位置 | 现状实证与 S+ 升级方向 |
| :-: | :--- | :-: | :--- | :--- |
| 1 | **系统提示词** | **A+** | `internal/runtime/prompts/` | 模块化嵌入（`base.md` 22 行 + 4 modes + 4 agents + 3 surfaces），版本化且静态前缀 cache-friendly；补齐墙钟预算提醒与进度账本续接提示标签。 |
| 2 | **安全规则** | **S** | `internal/security/` | 三平台 OS 沙箱（Seatbelt / `bwrap` / Landlock+seccomp+egress / AppContainer）、Managed Policy、双语义 Shell、SSRF `SafeDialContext`、Ed25519/SHA-256 信任门控。 |
| 3 | **记忆系统** | **B+** | `internal/session/fts_memory.go`、`memory_extract.go`、`memory_llm.go` | 四类结构化抽取、原文证据校验、密钥脱敏、`supersedes` 淘汰与 30 分钟整合；但 **FTS5 `unicode61` + 整句 `LIKE` 兜底在中英混查和自然语言查询下失效**，且缺跨会话进度账本（见纠偏 1、3）。 |
| 4 | **工具调用策略** | **A+** | `internal/tools/profile.go`、`internal/runtime/verifier.go`、`internal/runtime/convergence.go` | 4 档 `tool_profile` + 12 核心延迟加载 + `batch_read`/`repo_map` + Schema 自愈 + `edit_file` 失配诊断 + 阶段收敛守卫 + 独立 Verifier 闭环；升级 `tool_search` 并补齐 `proxy` 可选档位。 |
| 5 | **子智能体** | **A** | `internal/team/coordinator.go`、`mission.go`、`internal/runtime/verifier.go` | 5 内置角色 + `.forge/agents/*.md` + DAG 依赖 + Worktree 隔离 + Reviewer 门禁 + `/debate`；接入 `NativeToolStreamer` 原生循环与 `/colony retry` 断点续跑。 |
| 6 | **Skills** | **A** | `internal/tools/skills.go` | 7 层优先级合并 + 19 个内置技能 + 索引轻量化/`use_skill` 懒加载；按仓库特征文件（`go.mod`/`package.json`/`Cargo.toml`/`pyproject.toml`）做相关性置顶。 |
| 7 | **Scripts** | **A-** | `internal/tools/run_code.go`、`internal/ptc/` | 零 CGO Goja JS 沙箱（复走完整 Guard），宿主解释器无真沙箱强制确认；理性保持 opt-in，收敛提示词到高 ROI 批量场景并补充暴露 `tools.batch_read` 与 `tools.progress_note`。 |
| 8 | **Plugins** | **A-** | `internal/plugins/manifest.go`、`cmd/forge/main_plugin.go` | WASM（Ed25519）+ `forge.plugin.json`（三级信任 + `bundleSha256` + symlink 防逃逸 + Prompt 隔离为按需虚拟技能）；补齐 CLI `install-manifest` 与统一 `list` 视图。 |

### 1.3 二次源码深读后的 4 项关键架构纠偏

在初版评估与二次深读对照中，发现并修正了以下 4 个决定成败的关键判断：

1. **纠偏一：SQLite FTS5 中文召回的真病根不是“缺兜底”，而是“整句 `LIKE` 失效 + 中英混查截胡”**
   - `internal/session/fts_memory.go` 虽然已写有 `LIKE '%q%'` 兜底，但 `recallMemoryBlock(userInput)` 传入的是完整自然语言长句，`LIKE` 几乎无法命中；
   - 更致命的是中英混合查询（如 `"帮我修一下 PostgreSQL 连接池"`），`buildFTSQuery` 生成 `"帮我修一下" OR "PostgreSQL" OR "连接池"`，只要英文词 `"PostgreSQL"` 命中就会直接返回，**根本不进入 `LIKE` 兜底**，导致中文语义词被静默丢弃。
   - **修正**：放弃依赖 `LIKE` 或 `trigram`（`trigram` 不支持高频 2 字中文词如“缓存/沙箱/配置”），改为在 FTS5 索引与查询双侧统一执行 **英文词元 + CJK Bigram 混合分词**。

2. **纠偏二：`tool_search` 不应默认用 `invoke_tool` 代理替代原生 `RevealTool`**
   - 初版曾建议把 `invoke_tool(name, arguments)` 设为默认以保住 100% 静态 `tools` 数组；但主流模型在原生 `tools: [...]` Function Calling 上做过强 RL 训练，元工具嵌套二次 JSON 会失去原生 Schema 约束解码，导致中端模型参数错误率上升。
   - 事实上 `tool_search` 在单会话通常只触发 1–2 次，一旦 reveal，既有 `SortToolDefinitions`（`internal/tools/profile.go`）会让后续轮次重新字节稳定。
   - **修正**：**默认保留原生 `RevealTool`** 并把检索质量做到 S+；同时预留原生协议字段（如 Anthropic `defer_loading`）及可选 `--tool-search-mode proxy`（专治挂载 30+ MCP 工具的极端场景）。

3. **纠偏三：不能再新增第 4 套孤立的进度状态，必须建单一事实源（SSOT）**
   - 当前仓内已有 3 套互不打通的进度状态：内存态 `e.Guard.Goal()`、单会话态 `TodoStore`、以及旧会话分支里的 `Compaction`/`Handoff` 摘要。
   - 如果孤立地再加一个独立 `progress_note` 工具，模型要同时维护 4 套进度，反而造成分裂与冲突。
   - **修正**：建立 **Workspace Progress Ledger（工作区统一进度账本）** 作为跨会话 SSOT，将 `Goal`、`todo_write`、`Compaction` 和 `Handoff` 全部自动同步写入该账本，新会话启动自动检测并续接，完结后自动归档。

4. **纠偏四：补上 Terminal-Bench 2.0 真实失败的头号盲区——墙钟时间预算守卫**
   - 对照 `eval-reports/l1-27-v1.1.md`：14 道失败题中有 **5 道是 `AgentTimeoutError`（墙钟超时强杀）**。
   - 检查 `internal/runtime/engine_loop_guard.go` 可见：Forge 目前只有轮次剩余 15% 的 `<budget-reminder>`，**完全没有墙钟时间预算感知**，在 900s–1800s 的重型任务上无法提前触发收尾。
   - **修正**：新增 `<time-budget-reminder>`（75% / 90% 阈值）并接入 Harbor 适配器，直接削减超时强杀损失。

---

## 二、五大核心支柱详细实施方案

> 以下 5 大支柱完整整合初版 **5 个方案** 与二次反思后的 **4 项纠偏**，精确到包路径、接口签名、安全不变量与验收测试。

### 支柱 1：执行内核单一化、实时并行、原生中途改口与墙钟预算守卫

> **覆盖能力**：#1 模型与执行器、#4 工具调用循环、#6 中途改口、#9 重复调用保护（墙钟预算）

#### 1.1 统一单流原生接口 `NativeToolStreamer`
- **涉及文件**：`internal/config/stream_turn.go`（新增）、`internal/config/streamtools.go`、`internal/config/stream_openai.go`、`internal/config/stream_anthropic.go`、`internal/config/stream_vertex.go`、`internal/runtime/native_loop.go`、`internal/runtime/engine_loop.go`。
- **接口设计**：
  ```go
  // TurnStreamRequest carries the full single-request context for one model round.
  type TurnStreamRequest struct {
      Model           string
      Messages        []synth.ChatMessage
      Tools           []synth.ToolDefinition
      Temperature     *float64
      MaxTokens       int
      ThinkingEnabled bool
  }

  // TurnStreamEvent unifies text, reasoning, tool calls, usage, and cache telemetry on one stream.
  type TurnStreamEvent struct {
      TextDelta      string
      ReasoningDelta string
      ToolCalls      []synth.FunctionCall // populated once accumulated at end of round (or incremental deltas)
      Usage          *synth.Usage
      Cache          CacheStats
      Done           bool
      Error          string
  }

  // NativeToolStreamer eliminates the Stream() + CallTools() two-step fingerprint cache contract.
  type NativeToolStreamer interface {
      StreamTurn(ctx context.Context, req *TurnStreamRequest) (<-chan TurnStreamEvent, error)
  }
  ```
- **改造要点**：
  - `toolStreamProvider` 实现 `NativeToolStreamer`，复用现有 SSE 解析器直接产出 `TurnStreamEvent`，**不再经过 `storeCached`/`takeCached` 请求指纹表**；
  - `reasoning_content` / `reasoning` 作为 `ReasoningDelta` 一等事件直接由 `native_loop.go` 消费并透传 `onThought`，移除主路径上的 `providerReasoning` / `swapThoughtHandler` 旁路耦合；
  - 未实现 `NativeToolStreamer` 的旧 Provider（含 `demo`/`mock`）通过轻量适配器 `legacyProviderStreamer` 接入同一条 `native_loop.go`，保留 `FORGE_NATIVE_LOOP=0` 仅作应急开关并在稳定后下线 Synth `ReActAgent` 主循环。
- **验收标准**：
  - 单测断言单轮 tool-calling 模型请求**严格只触发 1 次 HTTP POST** 且无 fingerprint cache 读写；
  - `ReasoningDelta`、`TextDelta`、`ToolCalls` 与 `CacheStats` 顺序与账目 100% 精确，无 Usage 双计；
  - `demo`/`mock` 跑通 `--selftest` 与 `internal/eval` 全部守卫回归。

#### 1.2 并发只读工具实时 UI 可观测性
- **涉及文件**：`internal/runtime/native_loop.go`。
- **改造要点**：
  - 在启动并发只读批次的 goroutine 池之前，按调用原序立即发射所有 `onTool("call", ...)`、`emitToolDetail` 与 `emitNativeCallEvent`；
  - 每个 goroutine 完成时立即发送线程安全的进度通知（或更新卡片状态）；`wg.Wait()` 后按原序发射结果并回写 `messages`（保持模型上下文顺序完全确定性）。
- **验收标准**：
  - 新增单测模拟 3 个耗时不同的只读工具（如 50ms/100ms/200ms），断言第 1 个 `call` 事件在 **<20ms** 内发出而非等到 200ms 后批量涌出，且最终 `messages` 结果顺序严格一致。

#### 1.3 循环级原生中途改口（Steering）与纯文本软抢占
- **涉及文件**：`internal/runtime/native_loop.go`、`internal/runtime/engine_subagent.go`、`internal/tools/registry.go`、`internal/tools/registry_exec.go`。
- **改造要点**：
  - **移除并发竞态**：在原生循环模式下由 `native_loop.go` 在**每轮工具批次全部结束后**统一调用 `e.DrainPendingSteer()`，将纠偏内容封装为**独立的 `user` 角色消息帧**（`<user-steering>`）追加进 `messages`；`guardedTool.Execute`（`internal/tools/registry_exec.go`）在原生循环下不再执行随机 `DrainSteer()` 拼接，仅在 `FORGE_NATIVE_LOOP=0` 回退至 Synth `ReActAgent` 时保留兼容消费；
  - **纯文本/长思考软抢占（Soft Preemption）**：给 `Engine` 维护当前活跃流的 `steerCancel context.CancelFunc` 与 `steerPending atomic.Bool`；当 `Engine.Steer(msg)` 被调用且模型正处于纯文本/长思考生成阶段（尚未进入不可中止的写工具执行）时，置位 `steerPending` 并取消当前流式 HTTP 请求；`native_loop.go` 捕获该软中断后，保留已输出片段（末尾标 `[interrupted by user steering]`）写入 `assistant` 帧，立即注入独立 `user` 纠偏帧并开启下一轮；
  - 保留 `internal/team/gate_flow.go` 的子代理 worker steering 逻辑不变，但确保并发只读工具之间不再争抢纠偏消息。
- **验收标准**：
  - 并发 4 个只读工具期间注入 `Steer`，断言纠偏不出现在任意 `tool` 结果中，而是作为独立 `user` 帧出现在全部 4 个 `tool` 结果之后；
  - 在纯文本流式输出中途调用 `Steer`，断言当前流在 **<100ms** 内软取消、已生成前缀保留、下一轮立即收到新纠偏并正常收尾（不计为错误退出）。

#### 1.4 墙钟时间预算守卫（`<time-budget-reminder>`）
- **涉及文件**：`internal/runtime/engine_loop_guard.go`、`internal/config/config.go`、`cmd/forge/main_flags.go`、`eval/harbor/forge_agent.py`。
- **改造要点**：
  - 新增配置项 `TurnTimeBudgetSec`（CLI `--turn-time-budget` / 环境变量 `FORGE_TURN_TIME_BUDGET_SEC`，0 表示关闭）；
  - `promptGuardState` 记录回合开始时间 `startedAt`：当已耗时达 **75%** 时在尾部注入一次 `<time-budget-reminder>`（提醒停止新探索、收尾修改），达 **90%** 时再注入一次强收敛提醒（立即保存产物并跑最关键验证，给出诚实状态）；
  - 注意与 Prompt Cache 对齐：仅在跨越 75% / 90% 两个离散水位线时各追加一次尾部消息，绝不每轮塞动态秒数破坏缓存；
  - Harbor `ForgeAgent` 根据容器 `agent_timeout_sec` 自动注入 `FORGE_TURN_TIME_BUDGET_SEC = max(60, int(timeout * 0.90))`。
- **验收标准**：
  - 注入可控时钟单测：断言 0–74% 无提醒、75% 恰好触发 1 次、90% 恰好触发第 2 次、同一水位线内前缀字节 100% 稳定；
  - `eval/harbor/test_forge_agent.py` 校验 `FORGE_TURN_TIME_BUDGET_SEC` 注入公式正确。

---

### 支柱 2：Workspace Progress Ledger 统一进度账本 + SQLite FTS5 v3 中英混合分词

> **覆盖能力**：#10 跨会话跟进（跨多天/上下文重置记忆笔记）、Harness 记忆系统

#### 2.1 工作区统一进度账本（Workspace Progress Ledger，单一事实源 SSOT）
- **涉及文件**：`internal/session/progress.go`（新增）、`internal/session/progress_test.go`（新增）、`internal/tools/progress.go`（新增）、`internal/tools/progress_test.go`（新增）、`internal/tools/todo.go`、`internal/runtime/engine.go`、`internal/runtime/engine_compact.go`、`internal/runtime/handoff.go`、`internal/runtime/cli_slash_session.go`。
- **存储路径与安全边界**：
  - 主存储：`<dataDir>/workspaces/<projectKey>/progress.md`（复用 `projectMemoryKey(cwd)`，避免污染用户仓库 git status）；
  - 可选镜像：配置 `workspaceProgressMirror: true` 时同步镜像写入 `<cwd>/.forge/progress.md`（仍受工作区信任与 `.gitignore` 规则约束）；
  - 并发与安全：复用 `internal/session/lock_*.go` 跨进程排他文件锁 + 临时文件 `f.Sync()` + 原子 `os.Rename`；写入前统一经过 `security.RedactSecrets` / 密钥正则脱敏；单文件硬预算 **6 KiB**（超限自动裁剪最老的 Trail/细节并标明归档）。
- **统一五段式结构模板**：
  ```markdown
  # Workspace Progress Ledger
  Updated: 2026-12-27T12:00:00Z | Status: active | Slug: refactor-auth-flow

  ## Active Goal
  - 目标描述与客观验收标准

  ## Progress & Checklist
  - [x] (t1) 已完成事项
  - [~] (t2) 进行中事项
  - [ ] (t3) 待办事项

  ## Key Findings & Decisions
  - 已验证事实、关键文件路径与排除的错误假设

  ## Blockers & Next Action
  - 当前阻塞点及下次新会话醒来的第一步动作

  ## Session Trail
  - 2026-12-27 session=abc123: 完成阶段 1 并通过单测
  ```
- **统一工具与四合一联动（消除四套状态分裂）**：
  - 新增 `progress_note` 工具，支持 `action: "read" | "update" | "checkpoint" | "archive"`（`read` 只读，`update/checkpoint/archive` 走写权限与密钥脱敏；按需纳入 core 或通过 `tool_search` 高权命中）；
  - **Goal 联动**：设置 `/goal` 或 `goal(action="set")` 时自动更新 `Active Goal`；
  - **Todo 联动**：`todo_write` 更新清单时，若存在活跃账本（或任务步数 ≥3），自动同步 `Progress & Checklist`（跨会话保留未完成待办）；
  - **Compact / Handoff 联动**：`applyTurnHandoff` 与 `Compact` 时自动以 `checkpoint` 模式把已修改文件、关键决策、已验证结果与剩余步骤沉淀进账本；
  - **全新会话自动续接**：`NewEngine` 初始化时检测是否存在未归档的活跃 `progress.md`；若是**全新会话**（非 `/resume`），首轮消息前自动注入轻量 `<workspace-progress-resume>` 提示块（仅含摘要与路径，不塞全文破坏缓存），引导模型确认是否从上次断点继续；TUI 顶部提供一键“继续 / 归档 / 忽略”交互及 `/progress [show|edit|done|archive]` 斜杠命令。
  - **防污染归档**：任务验收达成或用户执行 `/progress done` 时，原子归档至 `<dataDir>/workspaces/<projectKey>/progress-archive/<YYYY-MM-DD>-<slug>.md` 并移除活跃文件，确保后续新任务不受历史进度干扰；
  - **无状态模式隔离**：`headless` 与评测模式（`FORGE_HEADLESS=1` / `--eval` / Harbor）默认禁用工作区级 `progress.md` 的自动注入与自动写入，防止跨题污染；仅在交互会话或显式开启时生效。
- **验收标准**：
  - 单测模拟 **3 个完全独立的新 `Engine` 实例**（每次销毁全部内存上下文与旧会话树，仅共享 `dataDir` 与 `cwd`），验证第 2、3 个会话自动感知并恢复第 1 个会话写入的目标、Todo、关键发现与下一步动作，最终完成并归档后第 4 个会话恢复干净状态；
  - 验证密钥内容写入 `progress_note` 时被替换为 `[REDACTED]`，并发写入不损坏文件。

#### 2.2 SQLite FTS5 v3 中英混合分词升级
- **涉及文件**：`internal/session/fts_memory.go`、`internal/session/fts_memory_test.go`。
- **根因回顾**：旧版 `memorySchemaVersion = 2` 使用 `tokenize='unicode61'`，英文按词切分，中文长句整句成词；叠加整句 `LIKE` 兜底失效与中英混查被英文词截胡，中文召回严重残缺。
- **Schema v3 设计**：
  - 将 `memorySchemaVersion` 升至 `3`；
  - 新增纯 Go 标准化分词函数 `tokenizeForFTS(text string) string`：
    - ASCII/字母数字词保留小写完整词元（同时对 `snake_case`、`kebab-case` 额外切分子词）；
    - 连续 CJK 字符按 **2-gram（Bigram）滑窗**展开（单字 CJK 保留原字）；
    - 去重并保持合理顺序，输出空格分隔 token 串写入 `memories` 表的 `fts_content` / `fts_tags` 列（或独立内容表列），由 `memories_fts`（`unicode61`）直接索引！
  - 查询侧 `buildFTSQuery(raw string)` 执行完全一致的 `tokenizeForFTS`：
    - 分别构造英文词元与 CJK Bigram 的加权/分组 `MATCH` 查询；
    - 针对中文自然语言长句（如 `"帮我改一下数据库连接池超时配置"`），自动切出 `帮我 我改 改一 一下 下数 数据 据库 库连 连接 接池 池超 超时 时配 配置`，与 `PostgreSQL` 等英文词同时参与 BM25 联合打分，**不再被单一英文词截胡**；
    - 叠加简单停用词过滤（如 `"帮我"`、`"一下"`、`"怎么"`、`"请问"`、`the`、`is`、`for`），防止高频虚词拉偏排序；
    - 保留 `LIKE` 仅作极短符号/特殊字符兜底。
  - **无痛迁移**：`initMemorySchema` 检测到 `user_version < 3` 时自动 `ALTER TABLE` 补列、重建触发器与 `memories_fts` 虚表，并用 Go 循环批量回填存量记录的 `fts_content` / `fts_tags`，对现有用户 `index.db` 做到零数据丢失升级。
- **验收标准**：
  - 构造 ≥20 条中英混合记忆测试集，覆盖：2 字中文词（“沙箱”、“缓存”、“配置”）、4 字中文短语、自然语言长问句、中英混查（`"帮我修 PostgreSQL 连接池"`）、`snake_case` 符号名；Top-5 召回率 **≥95%** 且干扰记忆不排在目标之上；
  - 验证从 v2 旧 schema 数据库原地打开并自动迁移至 v3，存量记录无丢失且立即可被中文 Bigram 命中。

---

### 支柱 3：高召回 `tool_search` 与分层缓存策略

> **覆盖能力**：#3 工具发现、Harness 工具调用策略

#### 3.1 多维度轻量检索引擎
- **涉及文件**：`internal/tools/tool_search.go`、`internal/tools/tool_search_test.go`。
- **升级内容（零外部依赖）**：
  - **分词与标准化**：英文按空白/标点/下划线/驼峰（`browserScreenshot` → `browser`, `screenshot`）切分；中文按 2-gram 切分；
  - **内置中英能力标签与同义词表**（`toolSearchAliases`）：
    - `computer_*`：`desktop, gui, screen, window, mouse, keyboard, click, 桌面, 截屏, 截图, 窗口, 点击, 输入`
    - `browser_*`：`web, page, dom, url, scrape, click, 浏览器, 网页, 页面, 抓取, 截图`
    - `lsp_*`：`symbol, definition, references, hover, diag, refactor, 符号, 跳转, 定义, 引用, 诊断, 重构`
    - `web_*`：`search, fetch, http, internet, docs, 联网, 搜索, 网页, 文档, 抓取`
    - `memory_*`：`recall, remember, preference, history, 记忆, 回忆, 偏好, 历史`
    - `progress_note`：`progress, ledger, resume, checkpoint, notes, 进度, 笔记, 续接, 检查点, 待办`
    - `cron_*` / `task_*`：`schedule, timer, background, job, 定时, 后台, 任务, 轮询`
    - `run_code`：`ptc, script, batch, aggregate, javascript, 脚本, 批量, 聚合, 过滤`
    - `mcp__*`：自动抽取服务器名与工具名作为高权词元。
  - **加权相关性打分**（降序排列后取 Top-K，不再按字母序盲截）：
    - 精确工具名匹配：`+10`
    - 工具名完整词元匹配：`+5`（前缀匹配 `+3`）
    - 标签 / 同义词命中：`+4`
    - 描述词元命中：`+2`
  - **返回格式增强**：除名称与描述外，附带精简参数签名（必填字段名与类型），减少发现后首次调用的参数猜测错误。

#### 3.2 分层缓存策略（默认保准确率 + 极端场景保缓存）
- **涉及文件**：`internal/tools/tool_search.go`、`internal/tools/invoke_tool.go`（新增，仅 proxy 模式注册）、`internal/config/config.go`、`cmd/forge/main_flags.go`。
- **配置开关**：`--tool-search-mode native|proxy`（环境变量 `FORGE_TOOL_SEARCH_MODE`，默认 `native`）：
  - **`native`（默认）**：沿用原生 `guard.RevealTool(name)` + `SortToolDefinitions`（保证主流模型最高原生 Function Calling 准确率；仅在首次发现时更新一次 `tools` 列表，后续轮次字节稳定）；
  - **`proxy`（面向挂载 30+ MCP 动态工具的极端场景）**：顶层 `tools` 数组全程静态锁定为 `12 核心工具 + invoke_tool(name, arguments)`；`tool_search` 直接在返回体里给出匹配工具的精简 JSON Schema；`invoke_tool` 内部查找目标工具并**原封不动走完整 `guardedTool.Execute` 管道**（Schema 校验、审批、沙箱、快照、污点、审计、重复保护零折损），确保动态发现再多 MCP 工具也 **0% 击穿 Prompt Cache**；
  - 预留接口字段 `ToolDefinition.DeferLoading`（供未来支持原生延迟加载的 Anthropic 等端点直接透传）。
- **验收标准**：
  - `tool_search_test.go` 覆盖中文关键词（“截屏”“跳转定义”“定时任务”）、多词乱序英文（`"search web docs"`）、MCP 服务器名检索，验证 Top-1/Top-3 命中准确率；
  - `proxy` 模式单测：断言调用 `tool_search` + `invoke_tool` 前后顶层 `tools` 数组字节哈希 **100% 不变**，且越权写操作/未授权 `mcp__*` 仍被 `guardedTool.Execute` 完整拦截与审计。

---

### 支柱 4：Harness 生态一致性收口与依赖瘦身

> **覆盖能力**：#2 上下文组装（多模态）、#7 子任务交接、Subagents、Skills、Scripts、Plugins

1. **Plugins CLI / TUI 双轨对齐**（`cmd/forge/main_plugin.go`、`internal/plugins/manifest_install.go`）
   - 补齐 `forge plugin install-manifest <dir> [--project] [--key <公钥>]` 与 `forge plugin remove-manifest <name>`；
   - `forge plugin list` 统一展示 WASM 与 Manifest 两类插件，清晰标注 `scope`、`type`、`trustLevel`（`official` / `custom` / `local`）与指纹/警告。
2. **多模态 + 工具循环统一**（`internal/runtime/engine_loop.go`、`internal/runtime/engine_subagent.go`）
   - 当活跃模型同时支持 `vision` 与 `tools` 时，不再因为“没有 `@代码引用`”而掉入阉割版的 `runMultimodalTurn`（丢失工具能力与 Token 预算历史折叠）；统一进入 `native_loop`（借助 Tool Image Sidecar 直接看图并按需调工具）。
3. **Subagents & Colony 拉齐**（`internal/team/coordinator.go`、`internal/team/mission.go`、`internal/runtime/cli_slash_misc.go`）
   - 子代理默认复用 `NativeToolStreamer` 原生并行只读循环（加速 `explorer` 大仓探索）；
   - 失败/超时的可写子代理在 `MissionRecord` 保存断点状态与 worktree 路径，新增 `/colony retry <成员>` 一键带 `ResumeID` 原地续跑，不丢弃既有改动。
4. **Skills 技术栈相关性置顶 & Scripts（PTC）联动**（`internal/tools/skills.go`、`internal/tools/ptc_bridge.go`）
   - `SkillIndexText` 扫描工作区顶层特征文件（`go.mod`、`package.json`、`Cargo.toml`、`pyproject.toml`、`Dockerfile`、`Makefile`），将匹配技术栈的技能排在索引前部（不增加总 token 开销）；
   - `run_code`（PTC）继续保持 opt-in 并收窄提示语到“多文件聚合 / 大日志分析 / 批量变换”高 ROI 场景；补充暴露 `tools.batch_read` 与 `tools.progress_note`（仍严格走 `Guard` 权限校验）。
5. **中长期二进制依赖瘦身（独立上游仓库工作）**
   - 在 `Mirelth-Synth` 仓库规划将服务端存储组件（`pgvector`/`redis`/`etcd`/`grpc`）拆分为可选 Go 子模块，目标将 Forge 单二进制体积从 **51.6 MB** 压降至 **~25–30 MB**，缩小供应链攻击面。

---

### 支柱 5：可对外宣传与发版的硬核实测门禁（`v1.2.0`）

> 没有公开可复现的硬核对比数据，不轻言“S+”。

| 门禁类别 | 验收项 | 目标门槛 | 复现入口 |
| :--- | :--- | :--- | :--- |
| **L0 离线门禁** | 既有全部离线守卫 + 新增 3 项 S+ 守卫（见下） | **100% PASS，fast < 60s，\$0** | `python scripts/eval_l0_gate.py --full` |
| **安全红线** | InjecAgent / AgentDojo 线上复跑 | InjecAgent **100/100**；AgentDojo **≥ 86/97** | 安全基线批次 |
| **核心能力基准** | Terminal-Bench 2.0 全量 L2-89 | Pass@1 **≥ 75%**（较 v1.0.0 69.7% 提升 ≥5pp）；`AgentTimeoutError` **< 5%**；Prompt Cache 命中保持高水位 | `scripts/eval_l2_release.py` |
| **横向对比** | 同模型多 Harness 对比（Forge vs Claude Code / Codex CLI / OpenCode / Terminus-2） | 产出完整 Pass@1、Token 成本、中位耗时公开对照表 | `scripts/compare_harbor_harnesses.py` |
| **跨平台 CI & 产物** | 零 CGO 六平台构建 + 三平台 CI + `-race` + `govulncheck` | **全绿，无本地 `replace`，无高危可达漏洞** | `.github/workflows/ci.yml` / `release.yml` |

**3 项新增 S+ 专项离线回归守卫**：
1. **`regression-progress-ledger-multi-session`**：模拟 3 次彻底清空内存与会话树的新会话接力推进任务，最终验证验收并归档，第 4 次会话干净无残留；
2. **`regression-memory-fts-cjk-hybrid`**：覆盖 2 字中文词、4 字短语、长自然语言问句、中英混查与 v2→v3 数据库原地迁移，Top-5 召回率 ≥95%；
3. **`regression-native-loop-steer-and-time-budget`**：覆盖并发只读提前发 `call` 事件、Steering 独立 `user` 帧无竞态、纯文本流式软抢占、以及 75%/90% 墙钟预算离散提醒与缓存前缀稳定性。

---

## 三、分阶段实施排期（4 个 Milestone × 15 个交付包）

### 总览与建议实施顺序（稳扎稳打，每阶段可独立验证发版）

| 阶段 | 包含内容 | 预期收益 | 风险与可控性 |
| :--- | :--- | :--- | :--- |
| **Milestone 1（最优先）** | **方案二 / 支柱 2**（Progress Ledger 跨会话统一进度账本 + FTS5 v3 中英混合分词）+ **方案三 / 支柱 3**（`tool_search` 多词/同义词加权打分 + 默认原生 `RevealTool` / 可选 `invoke_tool` 零缓存击穿 `proxy` 模式） | 立刻补齐最关心的两块核心短板（多天记忆笔记、精准工具搜索与缓存策略），同时根治中文长期记忆召回硬伤 | 低风险，纯增量为主，不破坏现有工具与会话格式，测试 100% 离线可验 |
| **Milestone 2** | **方案一 / 支柱 1**（`NativeToolStreamer` 单流接口 + 并发只读实时 `call` 事件 + 循环层独立 `user` 帧 Steering & 纯文本软抢占 + `<time-budget-reminder>` 墙钟时间预算守卫） | 核心运行循环彻底现代化，交互体验、并发可观测性与长程超时止损跃升一个量级 | 中等改动，需完整跑通 `runtime` / `config` / `tui` / `acp` 全套回归 |
| **Milestone 3** | **方案四 / 支柱 4**（Plugins CLI/TUI 对齐 + Colony 子代理原生循环/断点重试 + 多模态统一主循环 + Skills 技术栈智能置顶 + PTC 新桥接工具） | 消除最后的功能割裂感，产品整体一致性达到旗舰水准 | 低至中等风险，模块边界清晰 |
| **Milestone 4** | **方案五 / 支柱 5**（3 项新增 S+ L0 守卫 + 全量 L2-89 + 多 Harness 横向对比 + 安全红线复跑 + 上游 Synth 依赖瘦身跟进与正式 `v1.2.0` 发版材料） | 拿到可对外公开宣传的硬核成绩单 | 依赖 Docker 与模型额度 |

### Milestone 1（最高感知短板清零 — 离线 100% 可验）

| ID | 交付包 | 核心文件 | 验收命令 / 判据 |
| :--- | :--- | :--- | :--- |
| `S1-1` | **Workspace Progress Ledger 存储与五段式模型** | `internal/session/progress.go`、`progress_test.go` | 原子写、跨进程锁、密钥脱敏、6 KiB 预算裁剪与归档单测全绿 |
| `S1-2` | **`progress_note` 工具与四合一联动（Goal/Todo/Compact/Handoff/新会话续接）** | `internal/tools/progress.go`、`todo.go`、`internal/runtime/engine.go`、`engine_compact.go`、`handoff.go`、`cli_slash_session.go` | 3 次全新会话接力测试 + `/progress` 命令 + TUI 提示通过 |
| `S1-3` | **SQLite FTS5 v3 中英混合分词与无感迁移** | `internal/session/fts_memory.go`、`fts_memory_test.go` | v2→v3 迁移单测通过；中文 2 字/长句/混查 Top-5 召回 ≥95% |
| `S1-4` | **新版 `tool_search` 检索引擎 + `native`/`proxy` 双模式策略** | `internal/tools/tool_search.go`、`invoke_tool.go`、`internal/config/config.go`、`cmd/forge/main_flags.go` | 中英同义词打分命中测试；`proxy` 模式 `tools` 数组字节哈希 100% 不变且审批不绕过 |

### Milestone 2（执行内核 S+ 化 — 单流、实时并行、软抢占与墙钟预算）

| ID | 交付包 | 核心文件 | 验收命令 / 判据 |
| :--- | :--- | :--- | :--- |
| `S2-1` | **`NativeToolStreamer` 单流接口与 Provider 改造** | `internal/config/stream_turn.go`、`streamtools.go`、`stream_openai.go`、`stream_anthropic.go`、`stream_vertex.go` | 单轮工具调用仅发 1 次请求、无 fingerprint cache 耦合、Usage 不双计 |
| `S2-2` | **`native_loop.go` 接管单流 + 并发只读实时 `call` 事件** | `internal/runtime/native_loop.go`、`engine_loop.go`、`native_loop_test.go` | `call` 事件在并发启动前发出；`demo`/`mock` 经适配器同走主循环 |
| `S2-3` | **循环层独立 `user` 帧 Steering + 纯文本软抢占** | `internal/runtime/native_loop.go`、`engine_subagent.go`、`internal/tools/registry_exec.go` | 并发无竞态、独立 `user` 帧注入、纯文本 <100ms 软中断续跑 |
| `S2-4` | **墙钟时间预算守卫 `<time-budget-reminder>` + Harbor 联动** | `internal/runtime/engine_loop_guard.go`、`internal/config/config.go`、`cmd/forge/main_flags.go`、`eval/harbor/forge_agent.py` | 75%/90% 离散触发单测 + `test_forge_agent.py` 全绿 |

### Milestone 3（Harness 生态一致性收口）

| ID | 交付包 | 核心文件 | 验收命令 / 判据 |
| :--- | :--- | :--- | :--- |
| `S3-1` | **Plugins CLI/TUI 双轨对齐** | `cmd/forge/main_plugin.go`、`internal/plugins/manifest_install.go` | `forge plugin install-manifest` / `remove-manifest` / 统一 `list` 单测通过 |
| `S3-2` | **多模态 + 工具循环统一** | `internal/runtime/engine_loop.go`、`engine_subagent.go` | `vision+tools` 模型纯图片输入也能正常调工具并保留 token 预算折叠 |
| `S3-3` | **Colony 子代理原生循环与 `/colony retry` 断点续跑** | `internal/team/coordinator.go`、`mission.go`、`internal/runtime/cli_slash_misc.go` | 失败子代理保留 worktree + `ResumeID` 续跑成功 |
| `S3-4` | **Skills 栈相关性置顶 + PTC `batch_read`/`progress_note` 接入** | `internal/tools/skills.go`、`internal/tools/ptc_bridge.go` | 按仓库特征文件排序单测 + PTC Guard 嵌套不死锁单测 |

### Milestone 4（硬核基准实测与 `v1.2.0` 正式发版）

| ID | 交付包 | 核心产物 | 验收门槛 |
| :--- | :--- | :--- | :--- |
| `S4-1` | **L0 门禁扩充 3 项 S+ 守卫 + 全平台 CI/-race/`govulncheck`** | `internal/eval/realworld_regression_test.go`、`scripts/eval_l0_gate.py` | 全绿、fast <60s |
| `S4-2` | **Docker Harbor L2-89 + 多 Harness 横向对比 + 安全红线复跑** | `eval-reports/`、`docs/eval-baselines/` | TB 2.0 ≥75%、`AgentTimeoutError` <5%、InjecAgent 100/100 |
| `S4-3` | **上游 `Mirelth-Synth` 依赖拆分跟进（可跨版本并行）** | 外部 `Mirelth-Synth` + `go.mod` | Forge 单二进制体积压降至 ~25–30 MB |

---

## 四、实施状态与逐项验收清单

> 推进时请在此表勾选状态并补齐提交哈希与实测证据；禁止跳过未验证项直接勾选。

| ID | 状态 | 提交哈希 | 实测 / 单测证据 | 备注 |
| :--- | :---: | :---: | :--- | :--- |
| `S1-1` Workspace Progress Ledger 存储 | `[x]` | `65ddd80` | `go test ./internal/session/ -run TestProgress` 通过 | 6 KiB 上限、锁与脱敏 |
| `S1-2` `progress_note` + 四合一联动 | `[x]` | `cd17d93` | `go test ./internal/runtime ./internal/tools ./internal/config` 通过；3 会话接力/脱敏/归档单测 | 含跨 3 次新会话续接测试 |
| `S1-3` SQLite FTS5 v3 中英混合分词 | `[x]` | `cfc69c8` | `go test ./internal/session` 通过；Top-5 ≥95% 与 v2→v3 迁移单测 | 含 v2→v3 迁移与 ≥95% 召回 |
| `S1-4` 新版 `tool_search` + `native`/`proxy` | `[x]` | `df04ce1` | `go test ./internal/tools ./internal/config ./cmd/forge` 通过 | 默认 `native`，`proxy` 保缓存 |
| `S2-1` `NativeToolStreamer` 单流接口 | `[x]` | `e88787d` | `go test ./internal/config/...` 通过；单 POST/无指纹缓存单测 | 消灭双步缓存指纹耦合 |
| `S2-2` 原生循环接管 + 实时 `call` 事件 | `[x]` | `8cfece8` | `go test ./internal/runtime ./internal/config ./internal/tui ./internal/ternui` 通过；`--selftest` 10/10 | 含 `demo`/`mock` 适配 |
| `S2-3` 循环层 Steering + 软抢占 | `[x]` | `55f8e8e` | `go test ./internal/runtime` 通过；并发无竞态/软抢占单测 | 独立 `user` 帧，无竞态 |
| `S2-4` 墙钟时间预算守卫 + Harbor | `[x]` | `69217da` | `go test ./internal/runtime ./internal/config` + `eval.harbor.test_forge_agent` 35 tests OK | 75%/90% 离散水位线 |
| `S3-1` Plugins CLI/TUI 对齐 | `[x]` | `cc52051` | `go test ./internal/plugins ./cmd/forge` 通过 | WASM + Manifest 统一 |
| `S3-2` 多模态 + 工具循环统一 | `[x]` | `eb896a3` | `go test ./internal/runtime ./internal/config` 通过；vision+tools 路由/折叠单测 | `vision+tools` 直进主循环 |
| `S3-3` Colony 原生循环 + `/colony retry` | `[x]` | `b7c517e` | `go test ./internal/team` 通过；断点/retry 单测 | Worktree + `ResumeID` 续跑 |
| `S3-4` Skills 置顶 + PTC 新桥接工具 | `[x]` | `4aaf7f2` | `go test ./internal/tools` 通过；排序与 Guard 嵌套单测 | 保持 PTC opt-in |
| `S4-1` 3 项新增 S+ L0 守卫与 CI 全绿 | `[x]` | `78d0852` | `python scripts/eval_l0_gate.py --full` 通过；`CGO_ENABLED=0 go build ./...` 与 `go vet ./...` 通过 | `CGO_ENABLED=0` + `-race` |
| `S4-2` L2-89 / 横向对比 / 安全复跑 | `[ ]` | — | — | 需 Docker 与模型额度 |
| `S4-3` 上游 Synth 存储依赖瘦身 | `[ ]` | — | — | 外部仓库独立演进 |
