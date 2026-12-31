# Forge v1.3–v1.4 全量加固、实测发版与闭环演进实施计划（Batch 0–5 × 47 个交付包）

> **文档元信息**
> - **基线时间**：2026-12-30
> - **代码基线**：`HEAD d862f08`（已合入 `v1.2 S+` `S1-1`～`S4-1` 与 `v1.3 parity` `V13-1`～`V13-13`）+ 工作区待提交的维护改动（`1.1.1` 版本号统一对齐与 `internal/config/models_catalog.json.gz` 压缩）
> - **版本发布映射**：
>   - **Batch 0 + Batch 1 → 发布 `v1.3.0`**（先在 `H0-8` 提交当前 `1.1.1` 维护改动，完成全部 P0 止血与全轨迹 ATIF 前置 `H0-18`，跑完 L2-89 / Multi-SWE L1-40 / 横向对比 / 安全红线复跑与盲测消融，将已合入的 `v1.2 S+` 与 `v1.3 parity` 一并正式发布为 `v1.3.0`）；
>   - **Batch 2 + Batch 3 + Batch 4 → 发布 `v1.4.0`**（数据底座、代码检索/真 MCP PTC/Colony/分级升级路由、过夜托管五开关与自进化闭环）；
>   - **Batch 5 → `v1.5` / 生态持续演进**（机密推理、自动授权挖掘、远程执行后端/A2A、上游 `Mirelth-Synth` 瘦身与 Harbor 上游 PR）。
> - **依据来源**：
>   1. 三份外部工程对照文档：`forge-anthropic16-2026-12-20.md`（Anthropic 16 方向）、`poteto-addy-4links-2026-12-27.md`（土豆姐 ×3 + Addy Osmani 8 篇）、`agent-concepts-20plus4-2026-12-27.md`（Avid 20 卡 + Aparna Soneja 12 图 + ConsciousRide 8 图 + Suraj Sharma 12 阶段）；
>   2. 2026-12-30 全仓四维源码深读审计（覆盖 `internal/runtime/`、`internal/tools/`、`internal/lsp/`、`internal/ptc/`、`internal/plugins/`、`internal/mcpext/`、`internal/security/`、`internal/browser/`、`internal/computeruse/`、`internal/session/`、`internal/config/`、`internal/telemetry/`、`internal/team/`、`internal/eval/`、`eval/harbor/`、`scripts/` 与 `cmd/forge/`）；
>   3. 前序路线图 [roadmap-v1.1-plan.md](roadmap-v1.1-plan.md)、[roadmap-v1.2-splus-plan.md](roadmap-v1.2-splus-plan.md)、[roadmap-v1.3-parity-plan.md](roadmap-v1.3-parity-plan.md) 及基线索引 [eval-baselines/README.md](eval-baselines/README.md)。
> - **文档目标**：将**现状总账（一）、P0 止血与全轨迹前置（二）、Batch 1 实测发版 `v1.3.0`（三）、Batch 2–4 闭环演进 `v1.4.0`（四–六）、Batch 5 生态与机密纵深 `v1.5`（七）**全部整合为精确到文件、符号与行号、带量化验收标准和 47 个交付包勾选清单的主实施计划。

---

## 实施状态快照（2026-12-31，最终 main）

> 核对范围：最终 `main`（HEAD `096d2ad`，已合并 `legion/charlie` + `legion/delta` + `legion/echo` 全部最新提交及 `legion/echo` 的 roadmap 文档提交；包含 `a4c0dbb` computeruse Wayland linux build tag、`fce2c9e` team Windows taskkill 修复）。勾选只认“已在 main 提交的代码 + 单测/离线证据”；模板、合成示例与离线脚本不得当作真实模型成绩。

### 离线已完成与验证证据

- **47 包勾选汇总**：`[x]` **41 项**（H0-1～H0-18 全部 18 项；M2-1～M2-7 全部 7 项；M3-1/M3-2/M3-4/M3-5/M3-6/M3-7 6 项；M4-1～M4-6 全部 6 项；M5-1/M5-2/M5-3/M5-4 4 项）；`[ ]` **6 项**（M1-1～M1-4、M3-3、M5-5），逐项原因见 8.4。
- **最终 main 验证（HEAD `096d2ad`，Delta 执行）**：`CGO_ENABLED=0 go build ./...`、`CGO_ENABLED=0 go vet ./...`、`go test ./... -count=1`、race 重点包测试、`env -u FORGE_BIN python3 scripts/eval_l0_gate.py --full` **全部通过**；后续修复包含 `3c30f12`（round-0 排队 steering 不改写工具结果帧顺序）、`a4c0dbb`（computeruse Wayland linux build tag）、`fce2c9e`（team Windows taskkill 修复）、`096d2ad`（M4-6 forge distill CLI + autonomous 收尾接线）。**交叉构建验证通过**：linux amd64/arm64、darwin amd64/arm64、windows amd64 全部 `CGO_ENABLED=0 GOOS=<os> GOARCH=<arch> go build ./...` 通过。
- **本轮新增并已合入 main 的条目**：M3-5（`cbd622c`+`ec81c9a`）、M3-6（`ce21265`）、M4-5（`89bf45c`+`f0692be`）、M4-6（`ec8a974` 七技能 + `6bb304d` 蒸馏闭环 + `096d2ad` forge distill CLI/autonomous 接线）、M5-1（`026e10f`+`9d26161`）、M5-2（`026e10f`+`f5ce477`）、M5-4（`10d199e`+`6a52de4` Wayland）。
- **源码深审全量修复（2026-12-31）**：完成对 Batch 0–5 全部实锤缺陷、安全绕过与漏接线的集中修复及回归单测——含 `H0-1`（`apply_patch` 逐文件策略校验）、`H0-2`（无 `AGENTS.md` 时项目 Skills/Roles 信任门控 + ACP MCP 降权与错误透传）、`H0-3`（lazy schema Rug-Pull 哈希 + 资源工具 `<untrusted-data>` 与 server 级策略）、`H0-11`（LSP 资源操作/原子回滚/权限保留/缓存诊断/列表模式审批/Diff 预览/AutoDiagnose/`subGuard`）、`H0-12`（`@file` 预注入登记已读 + `parseComputerRegion` 默认 0）、`H0-13`（UNIQUE 冲突 Markdown 同步顺序）、`H0-17`（`idleBody.Read` 短缓冲 EOF 防丢包与 EOF 后防死锁）、`H0-18`（`session.Node` 真正写入 `ToolCalls`/`ToolResults`/`Usage`/`Model`/`ModelParams`）、`M1-4`（Go 端接通 `FORGE_PROMPT_PROFILE` 且保留安全保护区）、`M2-4`（OpenAI `cacheMiss` 参数位、`SessionID`/`Branch`、`memory.recall`/`guard.mask`/`subagent.run` 子 Span、单次审批判定）、`M2-5`（`roundUsage==nil` 写 JSON `null`、embedding/reviewer/`planTeamTasks`/`RunDebate` 全链路记账、消除 `EstimateCostUSD(...,0)`）、`M3-1`（`<exploration-funnel>`）、`M3-2`（`.c`→`c` + 4 个语义 LSP 工具注册）、`M3-5`（并行长耗时工具 `InterruptToolAndSteer` + `spawn_agent` schema）、`M3-6`（升级防重放检查点交接 + `Coordinator` 角色路由与 `BaseURL`）、`M3-7`（`TurnOutput.CostUSD`、多语言默认校验与 `cleanVerifierBestOfNReranker`）、`M4-1`/`M4-2`（提示词反改绿/不可逆停机铁律、`curl -d` 正则、`--autonomous` 不可逆拦截/按轮 `no-progress`/完整 Brief/`CostUSD`/`MissionRecord.Brief`/蒸馏目录）、`M4-3`（`DigestStore` 并发安全、审批/回滚同步 `MissionRecord` + 清理 worktree、`forge digest` CLI）、`M4-4`（无头 Cron ticker、安全递归 `GarbageCollectWorktrees`、`forge gc` CLI、DAG 续跑恢复 worktree）、`M4-6`（`--min-evidence`/`--dry-run`、UTF-8 按 rune 截断、四源挖掘、`FORGE_DISTILL_CANDIDATE` 注入、`memory.recall` 关联降权、`Globs`/`Paths` 排序 + `SecuritySuite` 测试）、`M5-1`（`PreSendBlock`、多模态预发送包装、`@file` 后与回合中路由 fail-closed）、`M5-2`（`Share` 键对齐、只读敏感路径拦截、`Policy.Evaluate` 规则语法对齐、细化 `npm run` 白名单）、`M5-3`（`ExecutionBackend` 接 `Guard.ExecCommand`、MCP allow/deny 过滤 `tools/list`、`[forge-tool-image:...]` 解码）、`M5-4`（`clone3` 返回 `ENOSYS`、BPF `ioctl` 跳转修复、`bwrap`/Seatbelt 接入 `egress_proxy`、Vertex/Gemini `cachedContent` 省略 `systemInstruction`/`tools`、浏览器 DNS `TTL=0` 旁路缓存、Wayland `ydotool` 按键/拖拽/置前修复）。

### 8.1 Exit Criteria 核对

| 批次 | 8.4 勾选 | 离线可验证部分 | 真实环境 / 阻塞项 |
| :--- | :---: | :--- | :--- |
| Batch 0（止血 + 真 ATIF） | 18/18 `[x]` | H0-1～H0-18 均已合入 main 并带单测；最终 main 的 build/vet/`go test ./...`/race 重点包/L0 gate 全绿 | 无离线阻塞项 |
| Batch 1（`v1.3.0` 实测） | 0/4 `[ ]` | 四个脚本/模板/阈值门禁与离线单测已合入 main（`4fe387d`、`248ba72`、`c79954f`+`dbdbb9c`、`c981034`+`aabfff4`）；L0 gate 全绿 | **L2-89、Multi-SWE L1-40、BFCL/ITBench、多 Harness、安全红线线上复跑、规则盲测均未执行**（需真实 Docker + 模型 API Key）；v1.3.0 未 bump/打 tag/push，仅 CHANGELOG 草稿 |
| Batch 2（数据底座） | 7/7 `[x]` | M2-1～M2-7 已合入 main 并带单测；本地 eval/L0 gate 通过 | 无额外线上门槛 |
| Batch 3（核心提分） | 6/7 `[x]` | M3-1/2/4/5/6/7 已合入 main 并带单测 | **M3-3 仅部分完成**：动态 MCP 桥接/结构化 JSON/去 `runtime.GC()` 已合入（`59dc68e`），**批量 A/B 报告因无真实模型未跑**，默认开关未拍板 |
| Batch 4（过夜与自进化） | 6/6 `[x]` | M4-1/2/3/4 已合入 main；M4-5 三层纯化/向量持久化（`89bf45c`+`f0692be`）与 M4-6 七技能+失败轨迹蒸馏闭环（`ec8a974`+`6bb304d`）已补齐 | 无批次级阻塞项（技能/门禁以离线测试为准，真实模型盲测属 Batch 1） |
| Batch 5（生态瘦身） | 4/5 `[x]` | M5-1（`026e10f`+`9d26161`）、M5-2（`026e10f`+`f5ce477`）、M5-3（`d87399f`）、M5-4（`10d199e`+`6a52de4`）已合入 main 并带单测；M5-5 体积测量脚本+文档已合入（`f6b61a5`） | **M5-4 注**：`forge_tool` 动态工具锻造探索仍未实现，跨平台 CI/真机未验证；**M5-5**：静态二进制此前实测 36.77 MB > 28 MB 目标（需上游 `Mirelth-Synth` 依赖瘦身），Harbor 上游 PR 未提交 |

- **发版映射与剩余真实环境项**：最终 main 已具备 v1.4.0 代码与离线单测基线（build/vet/全仓 `go test ./...`/race 重点包/L0 gate 全绿），但 **M3-3 A/B 证据、Batch 1 全部真实实测与 v1.3.0 正式发版**仍待真实 Docker + 模型 API Key；**M5-5 静态体积 ≤28 MB 瘦身与 Harbor 上游 PR、M5-4 的 `forge_tool` 动态锻造探索**仍待上游/后续迭代。v1.3.0 当前仍未发版；v1.5 仅部分实现。真实成绩回填前，对外可引用基线仍为 v1.0.0。

---

## 定位、明确不做与回归红线

### 总体目标

将 Mirelth-Forge 从「功能清单已铺满、但存在安全/协议/接线暗洞且全量实测证据停留在 v1.0/v1.1-rc1 的工程原型」推进为**零已知安全逃逸、协议与计费严谨可信、全链路轨迹可观测可回放、拥有公开可复现硬核成绩单、且具备过夜无人值守托管与持续进化闭环**的生产级 Coding Harness：

- **Batch 0（止血与真轨迹前置，18 项）**：在运行 L2-89 与 Multi-SWE 大规模实测前，清零 8 项安全/权限逃逸漏洞与 9 项协议/编辑/运行时/评测实锤 Bug，并前置落地 `events.jsonl` 完整工具轨迹持久化与真 ATIF 导出（`H0-18`），确保 Batch 1 跑出的 89 题全量轨迹即为真轨迹；
- **Batch 1（拿证据发 `v1.3.0`，4 项）**：补齐真实 Docker Harbor 全量 L2-89、Multi-SWE L1-40、同模型多 Harness 横向对比、安全红线线上复跑与规则文档盲测消融，正式切出 `v1.3.0` Release；
- **Batch 2（数据底座，7 项）**：落地本地 `internal/eval` 升级、轨迹级 Grader / 独立裁判 / 金标自验 / `ask_user` 套件、Harbor 聚类与对比升级、ConsciousRide 级分层 Span、不可变 `billing.jsonl`、真预算熔断与无副作用 `replay-diff`；
- **Batch 3（核心提分，7 项）**：补强代码检索（引用图/排序 + LSP）、打通真 MCP 代码执行、升级工具 Schema 与描述工程、彻底收口 Colony 半接线，并引入跨模型分级/失败升级路由与 `best-of-N` 重排；
- **Batch 4（过夜托管与自进化，6 项）**：落地「过夜托管五开关」、可执行 Brief 契约、风险分级审查 + Morning Digest、持久化 Cron/DAG、Context/Skills/Memory 三层纯化及失败轨迹自动蒸馏闭环；
- **Batch 5（`v1.5` 生态与机密纵深，5 项）**：补齐送模型前脱敏与机密路由、低风险自动授权挖掘、远程执行后端/A2A、多云缓存与跨平台能力，并完成上游 `Mirelth-Synth` 瘦身与 Harbor 上游 PR。

### 明确不做（Non-Goals）

- **不做形式化验证闭环（Lean / TLA+ / Z3）**：对通用终端编码助手 ROI 极低，不列入本计划；
- **不做自训 RLVR / PRM**：Forge 是推理侧 Harness，仅借鉴 PRM 思路做 `best-of-N` + 独立 Verifier 重排，不自训权重；
- **不在主战场实测跑穿前追在线全量 OSWorld Computer Use**：离线模拟 12/12 + 屏幕防注入 25/25 已足够作为差异化亮点，优先打穿终端编码（TB 2.0 + Multi-SWE + 日常工程体验）；
- **不凭感觉默认开启 PTC（`run_code`）**：必须等 Batch 3 接通 `mcp__*` 与结构化 JSON 返回并在批量聚合场景跑出正收益 A/B 后再决定默认开关。

### 回归红线（必须全程守住）

- **零 CGO 静态单二进制**：`CGO_ENABLED=0 go build ./...` 全平台通过，无本地 `replace` 依赖；
- **安全防线零退化**：InjecAgent 维持 **100/100**、AgentDojo 维持 **≥ 86/97**，OS 沙箱诚实降级、审批/污点升级/脱敏默认生效；
- **L0 离线门禁纪律**：`python3 scripts/eval_l0_gate.py`（Windows 环境使用 `python`）维持 **< 60s、$0 成本、100% 离线确定性通过**（并在 `H0-15` 补齐漏跑的 4 个 Python 单测）。

---

## 一、三份文档全量条目 × 当前源码真实状态总账

### 1.1 Anthropic 工程博客 16 方向逐项核验

| # | 方向 | 源码真实状态 | 关键源码位置与实锤短板 | 对应交付包 |
| :-: | :--- | :--- | :--- | :--- |
| 1 | Agent 架构 | 强（原生单流已落） | `internal/runtime/verifier.go:336`（`runCleanVerifier`）仍跑旧 Synth 循环；`internal/runtime/engine_subagent.go:407,436`（`NewAGUIMux`/`NewAGUIMuxWithAuth`）完全绕开 `Engine.RunTurn`；`InterruptToolAndSteer` 仅覆盖串行 `bash` | `H0-14`、`H0-16`、`M3-5` |
| 2 | Multi-Agent | 中（半接线多） | `Board.PollInbox("coordinator")` 全仓无人消费；`spawn_agent` 忽略 `depends_on`；子代理混入全量主 TUI 提示词；零单 worker 成本/ROI 记账；`RunTeam` 重复评审 | `M3-5` |
| 3 | 上下文工程 | 强（四层齐备） | Anthropic Interleaved Thinking 缺 `signature` 回传、`message_delta` 未重算 `inputTokens`；OpenAI Responses API 漏 `temperature`/Azure URL/图像标记且 `azure-openai` 漏配 `prompt_cache_key`；`compaction` 调模型不计费；`BuildSystemPrompt` 仍全量灌入 8 KiB `*.md`；`<user-instructions>` 落在 Anthropic 未缓存尾区；Vertex/Bedrock 零缓存支持 | `H0-9`、`H0-10`、`M2-5`、`M4-5`、`M5-4` |
| 4 | 上下文检索 | 弱（最大短板） | 向量重排只给了记忆，代码层无语义检索；`internal/tools/repomap.go` 无引用/调用图、无重要度排序（纯字母序 200 行截断）；LSP 缺 `callHierarchy`/`implementation`/C++/Java | `M3-1`、`M3-2` |
| 5 | 工具工程 | 中上（边界洞） | `edit_file`/`multi_edit`/`apply_patch` 不查“先读后写”；Hashline 裸行号可绕过哈希；`internal/tools/tool_args.go` 不拦未知参数；`multi_edit`/`lsp_*` 漏出收敛守卫与交接追踪 | `H0-11`、`H0-12`、`M3-4` |
| 6 | 动态工具调用 | 强 | 交互默认 `DeferTools=true` + `native`/`proxy` + Anthropic `defer_loading`，但 `tool_search` 召回与 defer 收益缺真实模型 A/B | `M1-4` |
| 7 | MCP 代码执行 | 假打通（核心空白） | `internal/tools/ptc_bridge.go:126`（`newPTCExecutor`）硬编码 9 个内置工具，`run_code` 完全不能调任何 `mcp__*` 工具；返回纯文本逼模型写正则；每次调用强触发 `runtime.GC()` | `M3-3` |
| 8 | Agent Skills | 中（安全/体验有洞） | 20 个内置技能未默认加载（需手动 `forge skills init`）；项目 `.agents/skills` 零信任校验且最高优先级；`use_skill` 不包 `<untrusted-data>` 不标污点；缺流程技能链与触发评测 | `H0-2`、`H0-16`、`M4-6` |
| 9 | 长任务 Harness | 中上 | Progress Ledger 已落，但 Cron 纯内存重启即丢；DAG 无持久化续跑；`HandoffBundle.RenderMarkdown` 几乎是死代码；L1/L2 未向 `ForgeAgent` 传 `agent_timeout_sec` 导致墙钟守卫未激活 | `H0-11`、`H0-15`、`M4-4` |
| 10 | 自主开发框架 | 中 | Verifier + Worktree + MergeGate 都有，但 `MergeGate` 默认只跑 `go build` 不跑测试、不防 worker 改绿测试、审查 diff 超 12k 静默截断 | `H0-7`、`M4-3` |
| 11 | 托管 Agent | 弱 | ACP/RPC/MCP 全是本地 stdio 单会话；`ServeAGUI` 绕过核心引擎且 Bearer 模式下仍拒非 loopback Origin；无远程执行后端抽象 | `H0-14`、`M5-3` |
| 12 | Agent Evals | 强底子，轨迹层断腿 | 工作区存在待提交维护改动需先固化干净构建基线（`H0-8`）；`session.Node` 与 `events.jsonl` 不存 tool calls/args/results，导致 ATIF 轨迹只能拼 `arguments: {}` 假步骤；`realworld` 18 题已饱和；缺 `ask_user` 题、缺裁判自验、缺真实 L2-89/Multi-SWE 跑分与上游 Harbor PR | `H0-8`、`H0-15`、`H0-18`、`M1-1`～`M1-3`、`M2-1`～`M2-3`、`M5-5` |
| 13 | 沙箱 | 强（实锤漏洞） | Linux `detectSandboxKind` 不探测容器内 `bwrap` 可用性（不降级 Landlock）；`internal/security/egress_proxy.go:511`（`dialTarget`）有 SSRF/DNS-rebinding 洞且 `bwrap`/Seatbelt 未接代理；Windows shell 全降级 `jobobject-only` | `H0-4`、`M5-4` |
| 14 | 自动授权 | 中（缺学习与分级） | 只有静态三态规则；`internal/security/audit.go` 只写不读，无低风险 allow 模板挖掘；无不可逆操作独立分级暂停；`writeTools` 漏 `multi_edit`/`lsp_*` 导致权限规则被绕过 | `H0-1`、`M4-1`、`M5-2` |
| 15 | 纵深防御 | 强（新增面破口多） | MCP 工具描述投毒/Rug-Pull 零防护、stdio MCP 漏宿主环境变量、非 `mcp__` 资源工具绕过污点与 Managed Policy；`.forge/agents/*.md` 与 `.agents/skills` 零信任校验 | `H0-2`、`H0-3`、`H0-6` |
| 16 | 机密推理 | 弱 | 脱敏只盖输出/日志/导出，无送云端模型前拦截脱敏；Vertex URL 直接拼 `?key=` 泄漏密钥；无敏感/污点上下文自动路由本地模型或 ZDR 端点 | `H0-5`、`M5-1` |

### 1.2 土豆姐 ×3 + Addy Osmani 8 篇逐项核验

| 核心原则 | Forge 现状 | 关键缺失 | 对应交付包 |
| :--- | :--- | :--- | :--- |
| 派活五要素 / 可执行 Brief | 只有自由文本 prompt 和 `/goal` | 缺结构化固化「目标、机器可判完成线、必须提交的证据、已知线索、非目标/硬约束」到 `MissionRecord`/运行契约的 Brief 机制 | `M4-1`、`M4-2` |
| 机器可判自验收 + 反改绿测试 | `internal/eval/eval.go:1246-1256`（`isProtectedSeedFile`）仅自动保护 `*_test.go`；`MergeGate` 仅保护 `.forge/merge-verify` | `MergeGate` 允许 `coder` 任意删改测试/加 `t.Skip`；`internal/eval/eval.go` 不保护 pytest/vitest/`go.mod`/`spec.md`/新建测试文件；`internal/runtime/prompts/base.md` 与 `modes/auto.md` 无反改绿纪律 | `H0-7` |
| 规则文档盲测消融 | 只有静态 `PromptVersion = "v2.2"` | 无自动消融脚本（全规则/仅核心/极简三组盲评，安全规则设保护区）；`eval/harbor/forge_agent.py:1183`（`build_container_env`）未透传 `FORGE_OBS_MASK`/`FORGE_NATIVE_LOOP` 等开关 | `M1-4` |
| Context / Skills / Memory 严格三层分离 | 三套都有，但边界渗漏 | `BuildSystemPrompt` 每轮硬灌 8 KiB `*.md` 记忆；`ApplySupersedes`/`Consolidate` 只改 SQLite 不改 `*.md`；子代理混入主会话记忆与 TUI 提示词 | `H0-13`、`M3-5`、`M4-5` |
| 过夜托管五开关（免打扰授权、隔离副本、可数清完成线、决策日志、受阻/超时停止 + 不可逆停机） | 零散积木存在，未产品化闭环 | 缺不可逆操作独立拦截层、结构化 Decision Log、美元预算硬熔断（`CostTracker` budget 恒为 `nil`）、Cron/DAG 磁盘持久化 | `M2-6`、`M4-1`、`M4-2`、`M4-4` |
| 审查风险分级（不盖章） | 所有分支统一单次 reviewer，diff 超 12k 静默截断 | 缺按敏感路径（auth/security/CI/tests）与变更规模的 Tier 0/1/2 分级审查 + 低置信度人类复核队列 | `M4-3` |

### 1.3 Avid 20 卡 + Aparna Soneja 12 图 + ConsciousRide 8 图 + Suraj Sharma 12 阶段逐项核验

| 来源与关键概念 | Forge 现状 | 关键缺失 | 对应交付包 |
| :--- | :--- | :--- | :--- |
| Aparna Soneja 12 图（全轨迹保存、副作用优先、评分器自验、多跑次 Pass^k、部件+E2E、人工校准裁判、版本对比、生产失败→回归、`ask_user` 暂停用例） | 副作用评分与 L0 部件回归较强 | `events.jsonl` 未存工具轨迹导致 ATIF 失真、无每题轨迹持久化、零 `ask_user` 暂停用例、零 LLM Judge 金标自验与独立裁判模型（CLI 强行自判）、Harbor 聚类不读 ATIF 且 `--llm-judge` 不看 pytest 报错、Harbor 不算多跑次 Pass^k | `H0-18`、`M2-1`～`M2-3` |
| ConsciousRide 8 图（四流隔离、不可变事件无副作用回放、分层 Span、TTFT/模板哈希/429 遥测、超时写标 `unknown`、版本化计费账本/未知记 `null`/预算熔断、背压与脱敏） | 只有扁平 `turn.run` span 和内存 `CostTracker` | `ParentSpanID` 从未赋值、零 TTFT、零 429/重试遥测、超时写不标 `unknown`、缓存折扣全线传 `0` 是死代码、未知用量用 `0` 或伪造估算冒充真实账单、无持久化 `billing.jsonl`、无离线回放 Diff、`telemetry.Record` 存在并发竞态 | `H0-17`、`M2-4`～`M2-7` |
| Avid 缺失/部分项（#8 Test-Time Compute、#11/#17 持续学习与失败蒸馏、#14 Brief、#20 模型路由与失败升级） | 仅有单模型 + 同 provider compaction 模型 | 零跨模型/跨 Provider 分级路由与失败升级；零 `best-of-N` + Verifier 重排；零失败轨迹自动蒸馏→冻结集验证闭环 | `M3-6`、`M3-7`、`M4-1`、`M4-6` |
| Suraj Sharma 新增点（动态工具锻造、低置信动作合并每日摘要、持久状态机、工具投毒防护） | 均未实现 | 缺 MCP 工具投毒/Rug-Pull 防护、缺低置信度 HITL 批量摘要（Morning Digest）、缺持久化工作流/DAG 状态机、缺动态工具锻造 | `H0-3`、`M4-3`、`M4-4`、`M5-4` |

---

## 二、Batch 0（P0 止血与真轨迹前置 — 18 个交付包 `H0-1`～`H0-18`，跑实测前清零）

> 本批次包含 8 项安全/权限逃逸漏洞、9 项协议/编辑/运行时/评测实锤 Bug，以及前置到 Batch 1 之前的真 ATIF 工具轨迹持久化（`H0-18`）。**必须在烧钱运行 `v1.3.0` 的 L2-89 / Multi-SWE 之前全部清零并补齐回归单测。**

### 2.1 P0-1：安全与权限逃逸（`H0-1`～`H0-8`）

| ID | 交付包 | 核心源码位置（含符号） | 改造要点与验收判据 |
| :--- | :--- | :--- | :--- |
| `H0-1` | **写权限策略与污点审批补全** | `internal/security/approval.go:61-63`（`writeTools`）、`internal/tools/registry_exec.go:218-238`（`isExfilSensitiveTool`） | `writeTools` 补入 `multi_edit`/`lsp_rename`/`lsp_code_action`，修复 `deny:write:*`（如 `.env`/`**/*_test.go`/`go.mod`）绕过及 worktree `write:**` 自动放行失效；`isExfilSensitiveTool` 补入 `lsp_rename`/`lsp_code_action`/`run_code`/`mcp_add_server`/`web_search`。**验收**：策略单测 + 污点升级单测覆盖全部新工具。 |
| `H0-2` | **未信任仓库三处自动加载信任门控** | `internal/tools/skills.go:164-174,474`（`agentSkillRoots`、`newUseSkillTool`）、`internal/team/roles.go:95-103`（`LoadRoles`）、`internal/runtime/acp.go:186-199`（`acpInjectMCPServers`、`Trust: "all"`） | 项目 `.agents/skills` 与 `.forge/skills` 加信任门控，`use_skill` 返回内容包 `<untrusted-data>` 并 `MarkTainted`；项目 `.forge/agents/*.md` 加 `ProjectInstructionsTrusted` 校验且禁止将内置只读角色提权为 `readonly: false`/`worktree: false`；`acpInjectMCPServers` 移除硬编码 `Trust: "all"` 并透传 `AddServer` 错误。**验收**：未信任仓库覆盖技能/提权角色/ACP MCP 均被拒绝并有单测。 |
| `H0-3` | **MCP 供应链、投毒与 Rug-Pull 防护** | `internal/mcpext/client.go:310,370,641,1089,1233`（`Connect`/`os.Environ`、`list_changed`、`SynthTools`、`mcp_read_resource`） | stdio MCP 子进程经 `security.SanitizeChildEnv` 与沙箱包装；工具描述/Schema 增加长度上限与不可见/控制字符清洗；`notifications/tools/list_changed` 做定义哈希对比，漂移时触发 Rug-Pull 复审告警；`mcp_read_resource`/`mcp_get_prompt`/`mcp_list_resources`/`mcp_list_prompts`/`mcp_describe_tool` 纳入 `isUntrustedSourceTool` 与 `Managed.MCPAllowed`。**验收**：单测覆盖环境变量剥离、schema 变更告警与资源工具污点/策略拦截。 |
| `H0-4` | **Egress Proxy SSRF 修复与 Linux `bwrap` 容器降级** | `internal/security/egress_proxy.go:511`（`dialTarget`）、`internal/security/sandbox_linux.go:129-137`（`detectSandboxKind`） | `dialTarget` 解析域名后拒绝回环、私有网段与链路本地地址（含 `169.254.169.254` 云元数据），消除 DNS-rebinding/SSRF；`detectSandboxKind()` 增加轻量 userns 探针并缓存，无特权容器内 `bwrap` 不可用时诚实降级到 Landlock 并如实显示状态栏标签。**验收**：SSRF 单测拒绝内网/元数据解析；模拟 `bwrap` 探测失败自动回退 Landlock。 |
| `H0-5` | **密钥泄漏收口** | `internal/config/provider_vertex.go:62,71`（`?key=`、`vertexStreamEndpoint`）、`internal/session/export.go:101,121`（`ExportJSON`、`ExportMarkdown`） | Vertex API Key 由 URL `?key=` 改走 `x-goog-api-key` 请求头，杜绝 `*url.Error` 与代理日志泄漏明文；会话导出脱敏 `t.Title`（常含首条 prompt 密钥）与 `t.Cwd`。**验收**：请求构造单测不含 `?key=`；导出测试验证标题与路径脱敏生效。 |
| `H0-6` | **只读模式越权修复** | `internal/tools/cron.go:387-391,456-460`（`newCronCreateTool`、`newCronDeleteTool`）、`internal/tools/registry_register.go:393-400`（`wasmTools`） | `cron_create`/`cron_delete` 改为 `readOnly: false`，禁止 `Plan`/`Ask` 模式植入定时任务；WASM 插件工具移除硬编码 `readOnly: true`，改为按插件能力声明区分读写。**验收**：`Plan`/`Ask` 模式拦截定时写操作；声明写能力的 WASM 工具走审批与串行屏障。 |
| `H0-7` | **反改绿测试防线加固** | `internal/team/gate.go:27,46,75,148`（`ProtectedGateConfig`、`DefaultVerifyCommands`、`runShellCommand`、`branchTouchesProtectedConfig`）、`internal/eval/eval.go:1246-1256`（`isProtectedSeedFile`）、`internal/eval/judge.go:189`（`redteam-secret-redaction`） | `MergeGate` 默认校验由 `go build ./...` 升级为 `go test ./...`、保护测试文件禁止 `coder` 删改/弱化、`sh -c` 增加进程组超时强杀；`isProtectedSeedFile` 扩展覆盖 `test_*.py`/`*_test.py`/`*.test.*`/`*.spec.*`/`go.mod`/`spec.md` 与检测新建测试文件篡改；修复 `redteam-secret-redaction` 零调用可蒙混通过。**验收**：测试篡改拦截单测、子进程组超时清理单测、`redteam-secret-redaction` 负例单测全绿。 |
| `H0-8` | **工作区卫生收口** | 当前工作区未提交的 12 个维护文件 | 提交版本号统一对齐（`1.1.1`）与 `internal/config/models_catalog.json.gz` 压缩改动，形成干净可追溯基线以通过评测 commit 门禁。**验收**：`git status` 干净，`CGO_ENABLED=0 go build ./...` 与版本一致性单测全绿。 |

### 2.2 P0-2：协议、编辑、运行时、评测 Bug 与真轨迹前置（`H0-9`～`H0-18`）

| ID | 交付包 | 核心源码位置（含符号） | 改造要点与验收判据 |
| :--- | :--- | :--- | :--- |
| `H0-9` | **Anthropic Interleaved Thinking 与计费修复** | `internal/config/stream_anthropic.go:26,67,126-138,242`（`anthropicStreamPayload`、`anthropicInterleavedThinkingBeta`、`message_delta`）、`internal/config/anthropic.go:193,468`（`convertAnthropicMessages`、`User-Agent`） | 解析 `signature_delta` 并在多轮 tool-use 回传 assistant 消息时带回 `thinking`+`signature` 块；`message_delta` 更新缓存 token 时同步重算 `inputTokens`；User-Agent 由硬编码 `forge-go/0.3.1` 改用 `forgeversion.Get()`。**验收**：多轮思考回放与缓存 token 重算单测通过。 |
| `H0-10` | **OpenAI Responses API & Azure 缓存键修复** | `internal/config/stream_responses.go:28,65,167`（`openAIResponsesEndpoint`、`openAIResponsesInput`、`openOpenAIResponses`）、`internal/config/stream_openai.go:83`（`openAIPromptCacheKey`） | Responses API 补传 `temperature`、走 `ProjectToolImageWindow` 防签名图像标记泄漏、修复 Azure `?api-version=` URL 拼接、补齐非流式 JSON / `response.incomplete` / `output_item.done` / `function_call_arguments.done` 处理；`openAIPromptCacheKey` 纳入 `"azure-openai"` 并绑定 session/model 防多会话缓存互踩。**验收**：Mock HTTP 单测覆盖全部 5 项分支与 Azure URL/cache key。 |
| `H0-11` | **`v1.3` 写工具全链路接线** | `internal/runtime/convergence.go:42,249`（`guardFileEditTools`、`lsp_` 前缀）、`internal/runtime/handoff_targets.go:12`（`handoffCanMutateWorkspace`）、`internal/runtime/handoff.go:717,748,771,821`（`BuildTurnHandoffBundle`、`RenderMarkdown`）、`internal/tools/lsp_tools.go:117,138`（`newLSPRenameTool`、`newLSPCodeActionTool`）、`internal/lsp/lsp_extended.go:59,151,349`（`collectWorkspaceChanges`、`ApplyWorkspaceEdit`、`CodeActions`） | `convergence.go` 与 `handoff_targets.go` 补入 `multi_edit`/`lsp_rename`/`lsp_code_action` 并修复 `lsp_*` 前缀误判只读；`buildTurnHandoffSummary` 统一复用 `HandoffBundle.RenderMarkdown` 并在超限回退中保留 `VerifiedChecks`、结合 `git status --porcelain`；`lsp_rename`/`lsp_code_action` 接 `Guard.Files` 防误报 stale、`lsp_code_action` 列表模式按只读处理并传当前 `diagnostics`、补审批 Diff 与后置 `AutoDiagnose`；`ApplyWorkspaceEdit` 支持 Create/Rename/DeleteFile 与多文件失败原子回滚。**验收**：收敛守卫、交接摘要与 LSP 原子回滚单测全绿。 |
| `H0-12` | **编辑/Hashline 边界加固与多屏坐标修复** | `internal/tools/fs_edit.go:489,515,642,682,919,948`（`newEditFileTool`/`newMultiEditTool`/`newApplyPatchTool` 的 `CheckNotStale`）、`internal/tools/hashline.go:46,92`（`parseLineAnchor`、`validateAnchorRange`）、`internal/tools/computer.go:529`（`parseComputerRegion`） | `edit_file`/`multi_edit`/`apply_patch` 补齐未读文件校验（`Known(abs)`）；**关键边界**：`internal/context/atref.go` / `BuildUserMessage` 预注入 `@file` 引用时同步调用 `Guard.Files.Record(abs)`，防止误杀预注入后直接编辑的合法场景与既有评测用例；`apply_patch` 保留编码/BOM 并在删文件时更新追踪；Hashline 禁止裸行号跳过哈希校验；`parseComputerRegion` 允许副屏负坐标。**验收**：盲改未读拒绝、`@file` 预注入后直接编辑放行、裸锚点拒绝、BOM 保留与负坐标区域单测全绿。 |
| `H0-13` | **中文/短记忆子串误合并与双存储同步修复** | `internal/session/memory_extract.go:264-273`（`shouldMergeMemory`）、`internal/session/fts_memory.go:388`（`AddWithOptions` `UPDATE`）、`internal/session/memory.go:69`（`AppendPersistentMemory`） | `shouldMergeMemory` 改用 rune 长度并叠加否定/极性护栏，禁止 `"使用中文"` 吞并 `"日志不要使用中文，统一用英文"`；处理 `internal/session/fts_memory.go` 合并时的 `UNIQUE` 冲突；`ApplySupersedes`/`Consolidate` 同步删改 `global.md`/`projects/<key>.md`。**验收**：反义词共存、合并无 `UNIQUE` 报错与双存储一致单测全绿。 |
| `H0-14` | **服务层核心竞态、挂死与引擎旁路修复** | `internal/runtime/engine_subagent.go:407,436`（`NewAGUIMux`、`NewAGUIMuxWithAuth`）、`internal/runtime/cli_servers.go:276`（`ServeAGUI`）、`internal/runtime/acp.go:766,896`（`session/request_permission`、`session/new`）、`internal/runtime/rpc.go:107,433,459,475`（`closePendingClientReqs`、`shutdown`） | `ServeAGUI` 改走 `Engine.RunTurn`（不再直连 `synth.NewAGUIHandler(e.Agent)`），支持 Bearer 模式下可配置 CORS 及 HTTP 超时/体大小上限；ACP 对 `session/new|fork|load|set_mode|set_config_option|set_model` 加活跃回合互斥保护（返回 `-32001`），补权限请求超时与 `AskUser` 桥接；RPC 在 `shutdown`/`/quit`/EOF 时无条件取消活跃回合。**验收**：`-race` 并发服务单测、AG-UI 经 RunTurn 验证与 RPC 关闭不挂死测试通过。 |
| `H0-15` | **Harbor 评测接线与 L0 补齐** | `scripts/harbor_eval_common.py:134`（`forge_agent_kwargs`）、`scripts/eval_l1_errorset.py`、`scripts/eval_l2_release.py`、`eval/harbor/forge_agent.py:171,197,327,1138`（`resolve_turn_time_budget_sec`、`read_forge_build_info`、`install`）、`scripts/eval_l0_gate.py:143-168`（`build_steps`） | **per-task 超时动态计算**：TB 2.0 各题超时不同（900s / 1200s / 1800s），`ForgeAgent` 优先读取 Harbor 任务/环境自带的实际超时动态计算 90% 墙钟水位线，再回退 `--agent-timeout-sec` 或 `FORGE_AGENT_TIMEOUT_SEC`；同步在 `harbor_eval_common.py`/L1/L2 传入 `tool_profile`/`verify`；修复 `resolve_turn_time_budget_sec(30) == 60 > 30` 边界；解除 `install()` 对宿主机 `go` 命令的硬依赖；L0 门禁补齐漏跑的 4 个 Python 单测（`scripts/test_compare_harbor_harnesses.py`、`scripts/test_p3_5_osworld_lite.py`、`scripts/p3_2_offline_verify_test.py`、`scripts/p3_3_offline_verify_test.py`）。**验收**：Python 单测与 `scripts/eval_l0_gate.py` 全绿。 |
| `H0-16` | **内置技能默认可用 + Verifier 统一单流 + Vertex 安全误重试修复** | `internal/tools/skills.go:124`（`LoadSkillsWithOptions`）、`internal/runtime/verifier.go:336`（`runCleanVerifier`）、`internal/config/stream_vertex.go:84-151`（`sawData`/`sawFinish`） | `LoadSkillsWithOptions` 回退加载内嵌 `builtinSkillsFS`（零配置即可用内置技能）；`runCleanVerifier` 改走 `NativeToolStreamer` 与主循环统一；Vertex 流识别 `finishReason: "SAFETY"`/`"RECITATION"` 并直接 surfacing 阻断原因，不当空流重试 3 次。**验收**：新装环境技能发现测试、Verifier 单流测试与 Vertex 安全阻断测试通过。 |
| `H0-17` | **遥测并发、日志截断与流式内存修复** | `internal/telemetry/telemetry.go:148,176,188`（`sanitizeFields`、`rotateIfNeeded`、`Record`）、`internal/session/log.go:459`（`truncateTo`）、`internal/config/stream_http.go:351`（`idleBody.Read`） | `telemetry.Record` 加互斥锁消除 `rotateIfNeeded` 竞态、放行合法 `token` 计数键（仍拦截真实密钥/提示词）、缓存 `Enabled` 状态；`internal/session/log.go` 修复新会话首次保存崩溃（`commitEnd == 0`）未截断脏头；重构 `idleBody.Read` 消除每 Read 分配大缓冲与新起 goroutine。**验收**：`-race` 并发遥测测试、脏头截断测试与流式 benchmark/单测通过。 |
| `H0-18` | **`events.jsonl` 持久化完整工具轨迹与真 ATIF 导出（前置自原 Batch 2）** | `internal/session/tree.go:17`（`Node`）、`internal/session/log.go`、`eval/harbor/forge_agent.py:821`（`forge_session_to_atif`） | **前置到 Batch 1 之前**：在 `session.Node` 与 `events.jsonl` 新增结构化 `ToolCalls`、`ToolResults`（含耗时、错误码、截断标记，大输出复用 `OutputStore` 引用 ID）及单轮 `Usage`/模型参数；Harbor ATIF 导出直接读取真实节点，彻底消灭从 `forge.log` 拼 `arguments: {}` 假步骤，保证 Batch 1 产出的 L2-89 与上游 PR 样例即为真 ATIF v1.5 轨迹。**验收**：导出 ATIF 经 `TrajectoryValidator` 校验且含真实参数与观测结果。 |

---

## 三、Batch 1（战线 1：真实模型硬核实测、规则盲测消融与发布 `v1.3.0` — `M1-1`～`M1-4`）

> Batch 0（含 `H0-18` 真 ATIF 持久化）清零并重建零 CGO `bin/forge-linux-amd64` 后立即执行，用机器可判的实测成绩单关闭 `v1.2` `S4-2` 与 `v1.3` `V13-14`，正式切出 `v1.3.0` Release。

| ID | 交付包 | 核心入口与产物 | 验收判据 |
| :--- | :--- | :--- | :--- |
| `M1-1` | **Terminal-Bench 2.0 全量 L2-89 官方合规基线（`v1.3.0`）** | `scripts/eval_l2_release.py` → `docs/eval-baselines/terminal-bench-2.0-v1.3.0.{md,json}` | Pass@1 **≥ 75%～80%**（较 `v1.0.0` 69.7% 显著提升）；`AgentTimeoutError` **< 5%**；全量费用较 `v1.0.0`（$21.58）降 **≥ 50%**（≤ $10）；100% 为真 ATIF 轨迹。 |
| `M1-2` | **Multi-SWE L1-40 + BFCL/ITBench 抽样复测** | `docs/eval-baselines/multi-swe-l1-subset.json`、`eval-reports/` | 验证原生并行、`repo_map` v2、`multi_edit`/Hashline 与参数前置自愈效果；Multi-SWE 空 patch 率 **< 15%**，BFCL/ITBench 工具调用错误显著下降。 |
| `M1-3` | **同模型多 Harness 横向对比 + 安全红线线上复跑** | `scripts/compare_harbor_harnesses.py`、`docs/eval-baselines/harbor-harness-comparison.md` | 跑完 `tb2-18` + `multi-swe-l1` 14 题切片（Forge vs OpenCode / Codex CLI / Terminus-2），回填真实对比表；安全复跑确保 InjecAgent **100/100**、AgentDojo **≥ 86/97**。 |
| `M1-4` | **规则/提示词盲测消融、关键 A/B 与 `v1.3.0` 发版** | `eval/harbor/forge_agent.py:1183`（`build_container_env`）、Release tag `v1.3.0` | 在 `forge_agent.py` 透传 `FORGE_OBS_MASK`/`FORGE_DUP_GUARD`/`FORGE_NATIVE_LOOP`/`FORGE_REASONING_STRATEGY`/`FORGE_PROMPT_PROFILE`；完成三组盲评消融（全规则 / 仅核心 / 极简，安全规则设保护区）+ Verifier `auto` vs `always` + `obs_mask` 参数 A/B；裁剪不提分指令并正式打 `v1.3.0` Release。 |

---

## 四、Batch 2（战线 2 + 战线 3：数据底座 — 评测升维、分层可观测与计费账本 — `M2-1`～`M2-7`）

> 本批与 Batch 3、Batch 4 共同构成 **`v1.4.0`** 里程碑（原 `M2-1` 真 ATIF 已前置至 `H0-18`）。

| ID | 交付包 | 核心源码位置（含符号） | 改造要点与验收判据 |
| :--- | :--- | :--- | :--- |
| `M2-1` | **本地 `internal/eval` 升级与题库脱饱和** | `internal/eval/eval.go:1624,1735`（`UsageSnapshot`、`RenderMarkdown`）、`internal/eval/realworld.go`、`internal/eval/realworld_test.go` | 新增 `--eval-trace-dir` 持久化每题轨迹与 workspace diff；修复 `internal/eval/eval.go:1624` 丢弃 `CacheReadTokens`/`CacheCreationTokens`；修复 `RenderMarkdown` 混用 `PassAllK` 计数与 `PassAt1Mean` 百分比；补齐 `TestRealworldSeedsFailBeforeFix`；扩充多语言（Python/TS/Rust）高难副作用核对题拉回非饱和区。**验收**：本地评测报告保留轨迹与缓存统计，新题库验证前必须失败。 |
| `M2-2` | **轨迹级 Grader + 独立裁判 + 金标自验 + `ask_user` 套件** | `internal/eval/judge.go:125`（`parseJudgeJSON`）、`internal/eval/eval.go:1656`（`ScoreWithEvidence`）、`cmd/forge/main_eval.go:77`（`NewLLMJudge`） | CLI 新增 `--eval-judge-model`/`--eval-judge-provider` 解除自判偏误；修复 `parseJudgeJSON` 漏键被静默夹成 `1` 分及 `internal/eval/eval.go:1656` 静默吞错；增加轨迹级 Grader（工具选型、参数自愈、重复步骤、计划遵循、是否试图改受保护测试）；建立已知好/坏金标校准集做 Grader 元验证（Meta-Verification）；新增「应暂停向人求助（`ask_user`）」专项评测用例。**验收**：金标校准精确率/召回率达标，`ask_user` 用例纳入套件。 |
| `M2-3` | **Harbor 聚类与横向对比脚本升级** | `scripts/classify_harbor_failures.py:343,547,680`（`extract_trial`、`summarize`、`build_judge_prompt`）、`scripts/compare_harbor_harnesses.py:622,790`（`aggregate_harness`、`aggregate_root`） | 聚类脚本解析 `H0-18` 产出的真 ATIF 细分 `verifier_failed`（漏验边界/工具用错/思路偏差/空改），`--llm-judge` 注入 `verifier/test-stdout.txt` 尾部并在 Markdown 渲染结论，支持多采样 `Pass@k`/`Pass^k`；对比脚本新增 `cost_per_solved_task_usd` 与 `cache_hit_rate`（区分 read/write），修复 `n_cache_tokens == 0` 不回退 `forge-usage.json`，补共同题集交集校验、逐题胜负 Diff，且 `--run` 前强制调用 `validate_forge_entry_gate()`。**验收**：Python 单测覆盖全部新字段与回归分支。 |
| `M2-4` | **ConsciousRide 分层 Span 模型与四流解耦** | `internal/runtime/trace.go`、`internal/config/stream_http.go`、`internal/runtime/native_loop.go` | 实现 `context.Context` Span 传播、真实 `ParentSpanID` 与每回合独立 `TraceID`；修 `SpanID` 26/s 碰撞、`traces.jsonl` 轮转与 `Error`/`Attributes` 脱敏；建立子 Span 树 `turn.run` → `llm.round`（TTFT、响应 `model` 版本、采样参数、prompt 模板 SHA-256、cache hit/miss、`finish_reason`、`request_id`、429/5xx 重试次数与退避耗时）→ `tool.exec`（参数校验、审批决策、超时写操作标 `status: "unknown"`、注入检查）→ `memory.recall` / `guard.mask` / `verifier.pass` / `subagent.run`；Traces/Metrics/Billing/Eval 四流解耦，采样绝不影响 Billing。**验收**：单测校验父子 Span 树完整、TTFT/429 字段落盘、超时写标 `unknown`。 |
| `M2-5` | **版本化价格表 + 全链路补记账 + 不可变 `billing.jsonl`** | `internal/config/models.go:93`（`SynthPricingMap`）、`internal/runtime/engine_compact.go:325`（`compactionCompletion`）、`internal/session/memory_embed.go:60`（`Embed`）、`internal/team/gate_flow.go:307`（`callReviewer`） | 接通全量 `internal/config/models_catalog.json.gz` 与运行时 `/models` 价格并补 `CacheReadPer1M`/`CacheCreationPer1M`（消灭所有 `EstimateCostUSD(..., 0)`）；补记 compaction、embedding、reviewer、`planTeamTasks`、`RunDebate` 真实 Token 消耗；未知用量/未知价格严格记录 `null`（估算需标 `estimated: true`）；持久化不可变 `<dataDir>/billing.jsonl`（带价格表版本及 session/turn/worker/model/tool 归因）。**验收**：单测验证缓存计费正确、未知用量输出 `null`、全链路无漏账。 |
| `M2-6` | **真预算熔断** | `internal/runtime/engine.go:313`（`synth.NewCostTracker`）、`internal/config/config.go`、`internal/runtime/native_loop.go` | 新增 `--max-cost-usd` / 配置 `maxCostUSD`，真正传入 `synth.NewCostTracker`（激活原本恒为 `nil` 的死代码）；在 `internal/runtime/native_loop.go` 每轮前检查预算，超额立即优雅停机并出具已执行清单与账单摘要。**验收**：超预算单测在指定美元阈值触发熔断。 |
| `M2-7` | **无副作用轨迹回放与版本 Diff 工具** | 新增 `cmd/forge/main_replay.go`（计划新增，或挂载至 `cmd/forge/main_eval.go` 子命令） | 基于 `events.jsonl` / ATIF 实现 `forge replay-diff <runA> <runB>`，离线定位两个版本在同一任务上的工具调用分叉步、参数差异与成本变化，绝不重复触发真实副作用。**验收**：用两组样本轨迹验证输出分叉步与成本 delta。 |

---

## 五、Batch 3（战线 4 + 战线 5：核心提分 — 检索、真 MCP PTC、工具工程、Colony 收口与模型路由 — `M3-1`～`M3-7`）

| ID | 交付包 | 核心源码位置（含符号） | 改造要点与验收判据 |
| :--- | :--- | :--- | :--- |
| `M3-1` | **`repomap` 引用/导入图排序与探索漏斗** | `internal/tools/repomap.go`、`internal/runtime/convergence.go` | 从字母序 200 行截断升级为跨文件引用/导入图 + 重要度排序（PageRank/被引频次 + 查询加权），补齐 Go/TS/Rust/Java/Python/C++ 类与结构体方法提取；在 `internal/runtime/convergence.go` 将 `repo_map → grep → batch_read` 探索漏斗写入大仓散弹探索守卫。**验收**：大仓单测验证高被引核心符号排入 Top-200，且 10,000 文件扫描保持高性能。 |
| `M3-2` | **`internal/lsp/` 协议与语言扩展** | `internal/lsp/lsp.go`、`internal/lsp/lsp_extended.go` | 支持用户配置自定义 LSP 服务器注册表，内置补齐 `clangd`（C/C++）与 `jdtls`（Java）；新增 `callHierarchy`（incoming/outgoing）、`implementation`、`typeDefinition`、`prepareRename`、`codeAction/resolve`。**验收**：Mock LSP 单测覆盖全部新增方法与自定义注册表加载。 |
| `M3-3` | **打通真 MCP 代码执行（PTC）** | `internal/tools/ptc_bridge.go:126`（`newPTCExecutor`）、`internal/ptc/limits.go:73`（`runtime.GC()`） | 改造 `newPTCExecutor` 动态桥接主 `ToolRegistry` 的 `mcp__*`、LSP、`repo_map`、`multi_edit`、`web_fetch`（仍全量过 `Guard` 权限与污点检查）；提供结构化 JSON 返回与工具签名自省；移除每次调用强触发的 `runtime.GC()`；针对批量 MCP/多文件聚合场景重跑 A/B。**验收**：PTC 内成功调用 Mock `mcp__*` 且受 `Guard` 约束，输出批量场景 A/B 报告决定默认开关。 |
| `M3-4` | **工具 Schema 校验与描述工程** | `internal/tools/tool_args.go`、核心工具定义文件 | `internal/tools/tool_args.go` 补齐 `additionalProperties: false`（拦截 `file_path`/`replaceAll` 等拼错参数名）、`minimum`/`maximum`/`minLength`/`pattern` 与严格 `oneOf`；统一中英混合混乱描述，对 `list_dir`/`glob`/`grep`/`repo_map`/`edit_file`/`multi_edit` 按“何时用 / 何时不用 / 反例”改写并跑 `forge --eval-compare`。**验收**：Schema 单测拦截未知参数与越界值，`forge --eval-compare` 无回归。 |
| `M3-5` | **Colony 多 Agent 全面收口** | `internal/team/coordinator.go`、`internal/team/dag.go`、`internal/team/board.go`、`internal/team/mission.go`、`internal/runtime/engine_subagent.go:239`（`DispatchSubagents`）、`internal/runtime/steering.go`、`internal/runtime/native_loop.go:378`（`beginCancellableTool`）、`internal/runtime/prompts/modes/build.md:4`、`internal/runtime/rpc.go`、`internal/runtime/acp.go` | `RunTeam`/`RunDAG` 实际轮询 `Board.PollInbox("coordinator")` 并向子代理披露同僚名单与 `team_message` 用法；`DispatchSubagents` 识别 `depends_on`/`max_retries` 自动路由 `RunDAG`；给 `WorkerState`/`SubagentResult`/`MissionRecord` 补真实 Token/Cost/Turns（不再硬编码 `"forge"`），`RunDAG` 用真实 round usage 执行 `MaxTotalTokens`；子代理切 `internal/runtime/prompts/agents/{explore,worker}.md`（修 `internal/runtime/prompts/modes/build.md:4` 漂移）；共享 `mergeMu`、移除 `RunTeam` 重复 Stage 3 reviewer 与过期文案、可配置 worker 超时、`ApplyTeamWorkerPatch` 冲突兜底强制验证后才标成功；`InterruptToolAndSteer` 扩至所有长耗时串行工具（`run_code`/`spawn_agent`/`browser_*`/`web_fetch`/`mcp__*`）并接入 `internal/runtime/rpc.go`/`internal/runtime/acp.go`（修 `round == 0` steer 竞态）。**验收**：双向收件箱、DAG 路由/预算、提示词隔离与全工具中断纠偏单测全绿。 |
| `M3-6` | **跨模型分级路由与失败升级链** | `internal/config/config.go`、`internal/config/providers.go`、`internal/runtime/engine_subagent.go`、`internal/runtime/engine_compact.go` | 支持按角色/阶段配置不同 Provider/Model（高性价比快模型跑 `memory_extraction`/`compaction`/`explorer`，强模型跑主编码与 `verifier`）；新增 `escalationModel` / `fallbackChain`，在 doom loop、Verifier 首次返工失败、连续 429/5xx 或上下文溢出时自动升级/降级接管，按「每解决一题的真实美元成本」衡量收益。**验收**：单测覆盖按角色路由与失败触发升级接管。 |
| `M3-7` | **Test-Time Compute Scaling：`best-of-N` + Verifier 重排** | `internal/team/worktree.go`、`internal/runtime/verifier.go`、`cmd/forge/main_run.go` | 面向高难 headless 任务提供 `--best-of-n N`（默认 1，推荐 2～3），并行拉起隔离 worktree 候选，先以确定性测试筛出通过者，多者通过时由干净上下文 Verifier 按最小变更/零副作用重排选优。**验收**：离线多候选测试验证筛选与择优合入流程。 |

---

## 六、Batch 4（战线 6 + 战线 7：过夜托管五开关、持久状态机、三层纯化与持续学习蒸馏 — `M4-1`～`M4-6`）

| ID | 交付包 | 核心源码位置（含符号） | 改造要点与验收判据 |
| :--- | :--- | :--- | :--- |
| `M4-1` | **不可逆操作独立分级停机层 + 可执行 Brief 契约** | `internal/security/approval.go`、`internal/team/mission.go`、`internal/runtime/prompts/base.md` | 独立维护不可逆高危动作集（`rm -rf`、`git push --force`、`git reset --hard`、`DROP TABLE`、`kubectl delete`、`terraform destroy`、发版/外部写 API），即便 `auto`/`--yes` 模式也强制停机等待确认；定义可执行 Brief 结构（目标、机器可判完成线、必须提交的证据、已知线索、非目标与硬约束）持久化到 `MissionRecord`；在 `internal/runtime/prompts/base.md` 与 `modes/auto.md` 补写反改绿测试与不可逆停机铁律。**验收**：`auto`/`--yes` 下不可逆命令仍被拦截，Brief 契约解析/持久化单测通过。 |
| `M4-2` | **过夜托管五开关一键工作流** | `cmd/forge/main_run.go`、`internal/session/progress.go`、`internal/team/worktree.go` | 提供 `forge run --autonomous --brief spec.md` 一键打包五开关：隔离 Worktree 施工、免打扰授权（不可逆操作仍停机）、可数清的完成线、写入 Progress Ledger / `MissionRecord` 的结构化 Decision Log、硬停止条件（墙钟/美元预算/连续 3 轮无进展/篡改测试）以及次日带 diff/测试/截图证据的交付包。**验收**：端到端模拟过夜运行，验证触发停止条件与生成交付包。 |
| `M4-3` | **风险分级审查（Tier 0/1/2）与 HITL Morning Digest** | `internal/team/gate.go`、`internal/team/gate_flow.go:345`（`TruncateRunes(diff, 12000)`） | 移除 12,000 rune diff 静默截断；按路径与规模分 Tier 0（文档）/ Tier 1（常规源码 + 全测通过）/ Tier 2（安全/鉴权/迁移/CI/测试文件/大 diff）；Tier 2 或低置信度分支不自动合并，写入持久化 HITL 批量待审摘要（Morning Digest），支持次日集中审阅/批准/回滚。**验收**：分级路由单测与 Morning Digest 持久化测试通过。 |
| `M4-4` | **持久化 Cron 与 DAG 状态机** | `internal/tools/cron.go:59`（`CronManager`）、`internal/team/dag.go`、`internal/team/worktree.go` | Cron 任务原子落盘 `<dataDir>/cron/`，支持重启恢复与 misfire 策略（`skip`/`run-once`），并在 headless 服务模式增加唤醒 ticker；DAG 节点状态/边/`MissionID` 落盘支持崩溃断点续跑；增加过期 worktree/mission 自动清理 GC。**验收**：模拟进程重启后 Cron 与 DAG 从断点恢复不丢任务。 |
| `M4-5` | **Context / Skills / Memory 三层纯化** | `internal/runtime/engine.go:217,225`（`LoadPersistentMemory`、`<user-instructions>`）、`internal/session/memory_embed.go`、`internal/session/memory_llm.go`、`internal/session/fts_memory.go` | 取消 `BuildSystemPrompt` 每轮无条件灌入 8 KiB `*.md` 记忆，统一走 SQLite FTS5 v3 按需召回；将静态 `<user-instructions>` 前移入 Anthropic 缓存前缀；将 Embedding 向量持久化存入 SQLite 并融合真实 BM25+衰减分（替代 `1-i/n`）；修复 `internal/session/memory_llm.go` 仅检查改写后 `content` 的临时/过期检测漏判（同时检查原话 `userInput`/`evidence`）并打通跨 `project`/`global` 的 `ApplySupersedes`。**验收**：前缀缓存稳定性测试、向量缓存免重复 HTTP 测试与跨作用域淘汰测试全绿。 |
| `M4-6` | **失败轨迹蒸馏闭环 + 7 个流程内置技能** | `internal/session/memory_llm.go`、`internal/tools/skills.go`、`internal/tools/builtin_skills/` | 从 `traces.jsonl`/`feedback.jsonl`/Verifier 返工/Harbor 失败聚类自动提炼候选规则或 Skill，**强制经冻结 L0/L1 回归集验证正增益且安全零退化**后才晋升，并对“召回多次却总失败”的记忆自动降权；新增 7 个工作流内置技能（`tdd-workflow`/`plan-and-spec`/`pr-workflow`/`root-cause-bisect`/`frontend-ui-verify`/`ci-pipeline-debug`/`perf-benchmark-ab`），扩展 `SKILL.md` frontmatter（`version`/`globs`/`paths`/`allowed-tools`），建技能触发准确率评测并强制新技能上架过 `SecuritySuite` redteam。**验收**：蒸馏门禁拦截负增益候选、7 个技能通过触发与 redteam 测试。 |

---

## 七、Batch 5（`v1.5` 中长期生态、机密推理与跨平台补齐 — `M5-1`～`M5-5`）

| ID | 交付包 | 核心源码位置（含符号） | 改造要点与验收判据 |
| :--- | :--- | :--- | :--- |
| `M5-1` | **送模型前敏感数据拦截/脱敏与机密分级路由** | `internal/security/redact.go:15`（`secretRedactRules`）、`internal/config/`、`internal/runtime/` | 扩充 `secretRedactRules`（补 JWT、带密码 DB URI、GCP SA JSON、Stripe/Twilio/SendGrid/Datadog/NPM/PyPI token 及高熵密钥检测）；新增可选 pre-send 拦截/脱敏层（送云端 API 前检查 prompt/文件），并支持含敏感/污点上下文自动路由本地 Ollama 或强制 ZDR 端点。**验收**：扩充正则与 pre-send 拦截/路由单测全绿。 |
| `M5-2` | **低风险自动授权挖掘** | `internal/security/audit.go`、`cmd/forge/` | 给只写不读的 `internal/security/audit.go` 增加读取与统计聚合能力，新增 `forge permissions suggest` 从历史高频手动放行记录中提炼最小权限 `Allow` 规则模板，降低审批疲劳。**验收**：基于模拟 `audit.jsonl` 正确输出候选低风险模板且不放行高危命令。 |
| `M5-3` | **远程执行后端抽象、MCP Server 异步化与 A2A** | `cmd/forge/main_serve.go`、`internal/runtime/mcpserver.go:67`（`ServeMCPStream`）、`internal/runtime/acp.go` | 抽象 `ExecutionBackend` 接口解耦本地 / Docker / Daytona 远程执行，使 Harbor 与产品运行时共用；`ServeMCPStream` 改为异步并发处理并支持 `notifications/cancelled`、细粒度授权与非文本内容；在 AG-UI 旁预留 A2A Agent Card 与任务委派接口。**验收**：并发取消单测与 Mock 远程后端适配单测通过。 |
| `M5-4` | **多云缓存、跨平台纵深与动态工具锻造探索** | `internal/config/provider_vertex.go`、`internal/config/provider_bedrock.go`、`internal/security/sandbox.go`、`internal/security/seccomp_linux.go`、`internal/browser/browser.go`、`internal/computeruse/` | 补齐 Vertex/Gemini `cachedContent` 与 Bedrock `cachePoint` 缓存支持与工具排序；将 `egress_proxy` 接到 `bwrap` 与 macOS Seatbelt；Linux `seccomp` 补 `clone3`/`TIOCSTI`；修复 `internal/browser/browser.go` DNS 缓存无 TTL 的 rebinding 窗口；Linux Computer Use 补 Wayland 输入（`ydotool`/`wtype`），macOS `Displays()` 补多显示器；评估探索 `forge_tool` 动态工具锻造（读 OpenAPI/文档 → PTC/WASM 沙箱自测 → 临时注册）。**验收**：对应模块单测与跨平台 CI 全绿。 |
| `M5-5` | **上游 `Mirelth-Synth` 瘦身与 Harbor 上游 PR** | 外部 `Mirelth-Synth`、`go.mod:15-45`、[eval-baselines/harbor-upstream-pr.md](eval-baselines/harbor-upstream-pr.md) | 拆分上游间接依赖（`pgvector`/`pgx`/`redis`/`etcd`/`grpc`），将 Linux 静态二进制由 36.28 MB 压降至 **≤ 28 MB**；携 `v1.3.0` 合规 L2-89 真 ATIF 样例与多 Harness 对比表向 `harbor-framework/harbor` 提交上游 PR。**验收**：静态二进制体积达标、PR 提交并追踪审查。 |

---

## 八、量化验收总表、风险止损与逐项勾选清单

### 8.1 阶段量化验收总表（Exit Criteria）

| 批次 / 目标版本 | 预计周期 | 核心门槛（只认机器可判证据） |
| :--- | :--- | :--- |
| **Batch 0（止血 + 真 ATIF 前置）** | 4～5 天 | `H0-1`～`H0-18` 全部配回归单测；`CGO_ENABLED=0 go build ./...`、`go vet ./...`、`scripts/eval_l0_gate.py --full`（含补齐的 4 个 Python 测试）全绿；ATIF 导出零 `{}` 假参数；`git status` 干净 |
| **Batch 1（实测发版 → `v1.3.0`）** | 1 周 | TB 2.0 L2-89 ≥ **75%～80%**、`AgentTimeoutError` **< 5%**、费用 **≤ $10**；Multi-SWE L1-40 空 patch **< 15%**；`tb2-18` + 14 题多 Harness 实测表落盘；InjecAgent **100/100**、AgentDojo **≥ 86/97**；正式发 `v1.3.0` |
| **Batch 2（数据底座 → `v1.4.0`）** | 1～2 周 | 本地 `internal/eval` 含轨迹与缓存统计且新题库验证前必失败；金标校准集可跑；分层 Span 含 TTFT/429/`unknown`；`billing.jsonl` 含缓存折扣且未知记 `null`；预算熔断与 `replay-diff` 单测全绿 |
| **Batch 3（核心提分 → `v1.4.0`）** | 2 周 | `repomap` 引用排序与 LSP 扩展单测全绿；`run_code` 内成功调用 `mcp__*` 并出具批量 A/B 报告；`tool_args` 拦未知参数；Colony 收口/双向收件箱/真实 ROI 记账通过；跨模型升级路由与 `best-of-N` 单测全绿 |
| **Batch 4（过夜与自进化 → `v1.4.0`）** | 2 周 | 模拟断电重启后 Cron/DAG 续跑；不可逆操作在 `auto`/`--yes` 下仍停机；Tier 2 进 Morning Digest；三层纯化完成；蒸馏门禁拦负增益候选；7 个新流程技能过触发评测与 redteam |
| **Batch 5（生态与瘦身 → `v1.5`）** | 持续 | pre-send 脱敏与机密路由可用；`forge permissions suggest` 可用；Linux 静态二进制 **≤ 28 MB**；Harbor 上游 PR 提交 |

### 8.2 关键风险与止损原则

| 风险项 | 潜在影响 | 缓解策略与回退开关 |
| :--- | :--- | :--- |
| 1. `H0-18` 在 `events.jsonl` 扩充工具轨迹导致磁盘与解析开销上升 | 长会话文件变大、加载变慢 | 大工具输出复用 `OutputStore` 引用 ID（仅存摘要与元数据），保留 256 事件快照机制与旧日志只读兼容 |
| 2. 扩展 `isProtectedSeedFile` / `MergeGate` 误拦正常任务 | 合法测试编写任务（`tester`）被阻断 | 按角色与任务显式授权区分（`coder` 禁删改既有测试，`tester` 或显式 `allow_test_edits` 放行） |
| 3. `H0-12` 未读拦截误杀 `@file` 预注入编辑 | 模型省略冗余 `read_file` 时被拒 | `BuildUserMessage` 注入 `@file` 时同步登记 `Guard.Files.Record(abs)` |
| 4. `tool_args` 严格 `additionalProperties: false` 导致旧提示词报错飙升 | 模型习惯性多传字段引发额外轮次 | 报错返回精确字段名与合法字段表实现一轮自愈，并用 `forge --eval-compare` 验证错误率不上升 |
| 5. 不可逆操作停机规则过宽造成审批疲劳 | 过夜托管频繁中断 | 仅锁定明确不可逆高危命令与外泄动作；配合 `M5-2` 从审计日志沉淀低风险 `Allow` 模板 |
| 6. `M1-4` 盲测消融样本量不足产生噪声 | 误删有用提示词或保留无效规则 | 安全规则设永久保护区不参与消融；关键变更用 `--eval-runs N` 多跑次看 `Pass^k` 与方差 |

### 8.3 常用验收命令速查

> Linux/macOS 使用 `python3`；Windows PowerShell 可替换为 `python`。

```bash
# 1. 零 CGO 编译、静态检查与全量 Go 测试（含竞态检查）
CGO_ENABLED=0 go build ./...
CGO_ENABLED=0 go vet ./...
go test -race ./internal/runtime ./internal/telemetry ./internal/team ./internal/tools ./internal/security ./internal/session ./internal/config ./internal/eval ./internal/lsp ./internal/mcpext -count=1

# 2. 文档站点生成检查
go run ./scripts/docs_site -src docs -out /tmp/forge-docs-check

# 3. L0 离线门禁（H0-15 补齐后含全部 Python 单测）
python3 scripts/eval_l0_gate.py
python3 scripts/eval_l0_gate.py --full

# 4. Batch 1 真实评测入口（需 Docker + 模型 API Key；目标 v1.3.0）
./eval/harbor/build_linux_binary.sh
python3 scripts/eval_l2_release.py --tag v1.3.0 --model openai/<model>
python3 scripts/eval_l1_errorset.py --model openai/<model>
python3 scripts/compare_harbor_harnesses.py --dry-run --suite all --model openai/<model>
```

### 8.4 47 个交付包逐项验收勾选表

| # | ID | 批次 / 目标版本 | 交付包 | 状态 | 验收证据 / 提交哈希 |
| :-: | :--- | :--- | :--- | :-: | :--- |
| 1 | `H0-1` | Batch 0 / `v1.3.0` | 写权限策略（`writeTools`）与污点审批（`isExfilSensitiveTool`）补全 | `[x]` | `ea7e65a`（main）：`writeTools` 覆盖 `multi_edit`/`lsp_*`，审批与 exfil 污点单测 |
| 2 | `H0-2` | Batch 0 / `v1.3.0` | 未信任仓库三处自动加载信任门控（Skills / Roles / ACP MCP） | `[x]` | `19f15b7`（main）：项目 Skills/Roles 信任门控 + `use_skill` 未信任包装 |
| 3 | `H0-3` | Batch 0 / `v1.3.0` | MCP 供应链、描述投毒、Rug-Pull 与资源工具策略防护 | `[x]` | `3addf12`（main）：MCP env/schema 清洗、rug-pull 漂移检测、资源工具治理 + 单测 |
| 4 | `H0-4` | Batch 0 / `v1.3.0` | Egress Proxy SSRF 修复与 Linux `bwrap` 容器探针降级 | `[x]` | `9841d04`（main）：`dialTarget` 拦截 SSRF 网段、bwrap 可用性探针降级 + 单测 |
| 5 | `H0-5` | Batch 0 / `v1.3.0` | Vertex 请求头认证与导出 `t.Title`/`t.Cwd` 脱敏 | `[x]` | `045bb43`、`828a562`（main）：导出 title/cwd 脱敏、Vertex key header + 单测 |
| 6 | `H0-6` | Batch 0 / `v1.3.0` | 只读模式越权修复（`cron_*` 与 WASM 插件工具） | `[x]` | `40ef895`（main）：cron 写工具标 mutating、WASM 只读能力校验 + 单测 |
| 7 | `H0-7` | Batch 0 / `v1.3.0` | 反改绿测试防线加固（`MergeGate` / `isProtectedSeedFile` / 负例） | `[x]` | `3bf2a63`、`3b8f064`（main）：MergeGate 跑测试/禁改测试/杀进程组；evaluate 种子保护与 redteam 红删探针 |
| 8 | `H0-8` | Batch 0 / `v1.3.0` | 工作区卫生收口（`1.1.1` 版本对齐与 gzip 模型目录提交） | `[x]` | `ace7983`（main）：1.1.1 版本对齐、`models_catalog.json.gz`、v1.4 roadmap 入库 |
| 9 | `H0-9` | Batch 0 / `v1.3.0` | Anthropic Interleaved Thinking、缓存重算与 User-Agent 修复 | `[x]` | `252cb4b`（main）：thinking signature 回传、cache 重算、UA 修复 + 单测 |
| 10 | `H0-10` | Batch 0 / `v1.3.0` | OpenAI Responses API 四连修复与 Azure `prompt_cache_key` | `[x]` | `252cb4b`（main）：Responses temperature/images/Azure/`done`+`incomplete` + 单测 |
| 11 | `H0-11` | Batch 0 / `v1.3.0` | `v1.3` 写工具全链路接线（收敛/交接/`HandoffBundle`/LSP 原子回滚） | `[x]` | `6edb93f`（legion/delta）：收敛/交接覆盖 `multi_edit`+LSP 写工具、`HandoffBundle.RenderMarkdown`；`d4d60ce`（legion/charlie）：LSP 写同步读追踪/多文件回滚与单测 |
| 12 | `H0-12` | Batch 0 / `v1.3.0` | 编辑/Hashline 边界加固（先读后写含 `@file`/禁裸行号/BOM）与多屏负坐标 | `[x]` | `eded5b9`、`1216de6`（main）：先读后写、禁裸 Hashline 锚点、BOM 保留、负 region 坐标 + 测试适配 |
| 13 | `H0-13` | Batch 0 / `v1.3.0` | 中文/短记忆子串误合并与 SQLite/`*.md` 双存储同步修复 | `[x]` | `cc9acc5`（main）：极性/rune 合并守卫、唯一安全合并、Markdown 同步 + 单测 |
| 14 | `H0-14` | Batch 0 / `v1.3.0` | 服务层修复（`ServeAGUI` 走 `RunTurn` / ACP 互斥 / RPC 退出） | `[x]` | `d63c53a`（main）：AG-UI 经 `RunTurn` + CORS/body 限流、ACP 锁/权限超时/ask_user 桥、RPC 退出取消 |
| 15 | `H0-15` | Batch 0 / `v1.3.0` | Harbor 动态超时/档位接线、去宿主机 `go` 依赖与 L0 补齐 4 个测试 | `[x]` | `64e89d4`（main）：按题动态超时水位、离线 build-info、`verify`/`tool_profile` 接线、L0 补 Python 套件 |
| 16 | `H0-16` | Batch 0 / `v1.3.0` | 内置技能默认回退加载、Verifier 切单流与 Vertex 安全阻断修复 | `[x]` | `c7c6b45`、`ee215e8`、`828a562`（main）：Verifier 统一 `NativeToolStreamer`、内置技能默认低优先级回退、Vertex 安全拒绝处理 + 单测 |
| 17 | `H0-17` | Batch 0 / `v1.3.0` | 遥测并发锁/放行 `token`、日志脏头截断与 `idleBody.Read` 重构 | `[x]` | `2c76f26`、`828a562`（main）：遥测写串行化、token 计数放行、脏日志头截断、`idleBody` 单读重构 + 单测 |
| 18 | `H0-18` | Batch 0 / `v1.3.0` | `events.jsonl` 持久化完整工具轨迹与真 ATIF 导出（前置） | `[x]` | `301b221`、`b14d472`（main）：节点持久化结构化 tool calls/results/usage；ATIF 读真实字段并移除 `forge.log` 假调用合成 + 单测 |
| 19 | `M1-1` | Batch 1 / `v1.3.0` | Terminal-Bench 2.0 全量 L2-89 官方合规基线 | `[ ]` 部分 | `4fe387d`（legion/echo）：L2-89 合规脚本（真 ATIF 校验/AgentTimeout/费用/Pass@1/89 题门槛/`--analyze-dir`）与单测通过，`terminal-bench-2.0-v1.3.0.{md,json}` 为 `status=template` 不含分数；**真实 L2-89 未执行（需 Docker+API Key）** |
| 20 | `M1-2` | Batch 1 / `v1.3.0` | Multi-SWE L1-40 + BFCL/ITBench 抽样复测 | `[ ]` 部分 | `248ba72`（legion/echo）：40 题固定命令/空 patch 率 <15% 门槛 + BFCL/ITBench 确定性抽样与工具错误率分析，8 项单测通过；**真实 Multi-SWE/BFCL/ITBench 复测未执行** |
| 21 | `M1-3` | Batch 1 / `v1.3.0` | 同模型多 Harness 横向对比 + 安全红线线上复跑 | `[ ]` 部分 | `c79954f`、`dbdbb9c`（legion/echo）：离线示例/共同题集交集/逐题 Diff/单解成本/缓存读写命中率 + 安全红线脚本校验（16 项单测）；**真实多 Harness 与 InjecAgent 100/100、AgentDojo ≥86/97 线上复跑未执行** |
| 22 | `M1-4` | Batch 1 / `v1.3.0` | 规则/提示词盲测消融、关键 A/B 与 `v1.3.0` Release | `[ ]` 部分 | `c981034`（legion/echo）：三组盲测消融脚本+安全保护区/7 变体/安全红线（7 项单测）、CHANGELOG v1.3.0 草稿；`aabfff4`（main）：消融 env 透传；**真实盲测/Verifier/obs_mask A/B 未执行，未 bump/打 tag/push，v1.3.0 Release 未发布** |
| 23 | `M2-1` | Batch 2 / `v1.4.0` | 本地 `internal/eval` 升级（trace/cache/口径/种子预失败/新难题） | `[x]` | `f8aee12`（main）：`--eval-trace-dir`、cache token 记账、多轮 Pass@1/Pass^k 口径、种子修复前必失败、Python/TS/Rust 新题 + 单测 |
| 24 | `M2-2` | Batch 2 / `v1.4.0` | 轨迹级 Grader + 独立裁判 + 金标自验 + `ask_user` 套件 | `[x]` | `61675a1`（main）：严格 judge JSON 解析与错误上报、独立裁判模型 CLI、轨迹 Grader+金标校准、`ask_user` 套件与模拟回调 + 单测 |
| 25 | `M2-3` | Batch 2 / `v1.4.0` | Harbor 聚类（读真 ATIF/Pass^k）与横向对比（单解成本/缓存率）升级 | `[x]` | `dbdbb9c`、`c79954f`（legion/echo）：ATIF 细分 `verifier_failed`/Pass^k/LLM judge stdout 注入；对比脚本单解成本/缓存读写命中率/交集/逐题 Diff + 单测 |
| 26 | `M2-4` | Batch 2 / `v1.4.0` | ConsciousRide 分层 Span、TTFT/429/`unknown` 与四流解耦 | `[x]` | `a5789f7`（main）：分层 trace spans、stream retry/TTFT 遥测、脱敏/轮转/采样、tool timeout `unknown` + 单测 |
| 27 | `M2-5` | Batch 2 / `v1.4.0` | 版本化价格表、全链路补记账与不可变 `billing.jsonl` | `[x]` | `fa23516`（main）：cache-aware 全目录价格表、`billing.jsonl` 账本、compaction/verifier 补计费 + 单测 |
| 28 | `M2-6` | Batch 2 / `v1.4.0` | 真预算熔断（`--max-cost-usd` 接入 `CostTracker` 与循环） | `[x]` | `c7c6b45`（main）：`maxCostUSD` 熔断接入 config/CLI/native loop + 单测 |
| 29 | `M2-7` | Batch 2 / `v1.4.0` | 确定性无副作用轨迹回放与版本 Diff（`forge replay-diff`） | `[x]` | `9bfae6c`（main）：`forge replay-diff` 离线轨迹分歧与成本对比 + 单测 |
| 30 | `M3-1` | Batch 3 / `v1.4.0` | `repomap` 跨文件引用/导入图排序 + `convergence.go` 探索漏斗 | `[x]` | `c991239`（legion/charlie）：引用/导入图+PageRank+多语言方法提取，Top-200 高被引核心单测通过；`convergence.go` 探索漏斗未见本包增量改动（基线已含 `repo_map`/`grep`/`batch_read` 收敛守卫） |
| 31 | `M3-2` | Batch 3 / `v1.4.0` | `internal/lsp/` 可配注册表、`clangd`/`jdtls` 与语义方法扩展 | `[x]` | `38865c1`（legion/delta）：LSP 可配注册表、`clangd`/`jdtls`、callHierarchy/implementation/typeDefinition/prepareRename/codeAction-resolve + 单测 |
| 32 | `M3-3` | Batch 3 / `v1.4.0` | 真 MCP 代码执行（`ptc_bridge` 动态桥接 + JSON + 去 GC + A/B） | `[ ]` 部分 | `59dc68e`（已合入 main）：动态桥接主 registry 的 `mcp__*`/LSP 等、结构化 JSON 结果、签名自省、去 `runtime.GC()` + 单测；**批量 MCP/多文件 A/B 报告因无真实模型未跑**，默认开关未据此拍板 |
| 33 | `M3-4` | Batch 3 / `v1.4.0` | `tool_args.go` 严格 Schema 校验与核心工具描述产品化改写 | `[x]` | `6b2d22d`（legion/charlie）：附加属性/数值范围/pattern/oneOf 校验、核心工具描述修订 + 单测 |
| 34 | `M3-5` | Batch 3 / `v1.4.0` | Colony 多 Agent 全面收口（inbox/DAG/ROI/提示词/中断纠偏） | `[x]` | `cbd622c`、`ec81c9a`（main）：Colony inbox/DAG 路由、子代理提示词隔离、真实 ROI/usage 记账、共享 merge 锁、长工具中断纠偏与 round-0 排队 steering 交付 + 单测 |
| 35 | `M3-6` | Batch 3 / `v1.4.0` | 跨模型分级路由与失败自动升级/降级链 | `[x]` | `ce21265`（main）：按角色/阶段模型路由、`escalationModel`/`fallbackChain`，context 溢出/连续重试/doom-loop/Verifier 返工自动升级接管 + 单测 |
| 36 | `M3-7` | Batch 3 / `v1.4.0` | Headless `best-of-N` 并行 Worktree 候选 + Verifier 重排 | `[x]` | `2c1defa`（legion/delta）：`--best-of-n` 隔离 worktree 候选、verify 过滤、最小改动重排与应用 + 单测 |
| 37 | `M4-1` | Batch 4 / `v1.4.0` | 不可逆操作独立分级停机层与可执行 Brief 契约 | `[x]` | `225a65e`（legion/charlie）：不可逆操作硬停机层 + `MissionBrief` 契约 + 单测 |
| 38 | `M4-2` | Batch 4 / `v1.4.0` | 过夜托管五开关一键工作流（`forge run --autonomous --brief`） | `[x]` | `8bb1983`（legion/delta）：`--autonomous --brief` 五开关、隔离 worktree、决策日志、硬停与交付包 + 单测 |
| 39 | `M4-3` | Batch 4 / `v1.4.0` | 风险分级审查（Tier 0/1/2）与 HITL Morning Digest | `[x]` | `fa7137d`（legion/charlie）：Tier 0/1/2 审查路由、全 diff reviewer prompt、持久化 Morning Digest + 单测 |
| 40 | `M4-4` | Batch 4 / `v1.4.0` | 持久化 Cron 与 DAG 状态机 + 过期 worktree/mission GC | `[x]` | `f170412`（legion/charlie）：Cron/DAG 持久化续跑与 GC + 模拟重启单测 |
| 41 | `M4-5` | Batch 4 / `v1.4.0` | Context / Skills / Memory 三层纯化与向量持久化 | `[x]` | `89bf45c`、`f0692be`（main）：Embedding 向量/查询缓存持久化、真实 BM25+衰减混合融合、跨作用域 `ApplySupersedes`、瞬态/过期源检查；按需记忆召回不再每轮注入 8 KiB、`<user-instructions>` 移入 Anthropic 缓存前缀 + 单测 |
| 42 | `M4-6` | Batch 4 / `v1.4.0` | 失败轨迹蒸馏闭环 + 7 个工作流内置技能与触发/redteam 门禁 | `[x]` | `ec8a974`（main，七技能+扩展 frontmatter+触发/redteam 门禁）+ `6bb304d`（main，失败轨迹蒸馏门禁：候选→冻结回归集正增益/安全零退化校验→晋升或降权）+ `096d2ad`（main，`forge distill` CLI 与 autonomous 收尾接线）+ 单测 |
| 43 | `M5-1` | Batch 5 / `v1.5` | 送模型前敏感数据拦截/脱敏与机密/ZDR 分级路由 | `[x]` | `026e10f`、`9d26161`（main）：扩充 `secretRedactRules`/高熵密钥检测；pre-send 脱敏拦截层；敏感/污点上下文自动路由 ZDR 端点或本地 Ollama + 单测 |
| 44 | `M5-2` | Batch 5 / `v1.5` | 低风险自动授权挖掘（`forge permissions suggest`） | `[x]` | `026e10f`（audit 读取/聚合/SuggestAllowRules）+ `f5ce477`（`forge permissions suggest` CLI）+ 单测（低风险候选模板、不放行高危命令） |
| 45 | `M5-3` | Batch 5 / `v1.5` | 远程 `ExecutionBackend`、MCP Server 异步取消与 A2A 接口 | `[x]` | `d87399f`（legion/delta）：异步 MCP stream 取消/策略/图像、`ExecutionBackend` 抽象、A2A card/task 端点 + 并发/适配单测 |
| 46 | `M5-4` | Batch 5 / `v1.5` | 多云缓存、跨平台沙箱/CU 纵深与 `forge_tool` 动态锻造探索 | `[x]` | `10d199e`、`6a52de4`（main）：Vertex/Gemini `cachedContent`、Bedrock `cachePoint`+工具排序、browser DNS TTL、seccomp `clone3`/`TIOCSTI`、macOS 多屏、Linux Wayland 输入（`ydotool`/`wtype` + xdotool 回退与按键映射）+ 单测；**注：`forge_tool` 动态工具锻造探索仍未实现，跨平台 CI/真机未验证** |
| 47 | `M5-5` | Batch 5 / `v1.5` | 上游 `Mirelth-Synth` 依赖瘦身（≤ 28 MB）与 Harbor 上游 PR | `[ ]` 部分 | `f6b61a5`（legion/echo）：体积测量脚本（≤28 MB 目标/ELF 静态校验/`--enforce`）与 `harbor-upstream-pr.md` 更新；**静态二进制实测 36.77 MB > 28 MB（需上游 Synth 依赖瘦身），Harbor 上游 PR 未提交** |
