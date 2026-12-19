# Forge v1.1 深度演进实施计划（6 大主线 × 3 阶段落地）

> **文档元信息**
> - **基线时间**：2026-12-18
> - **代码基线**：`main` 分支 `a9753cb`（对照发版基线 `v1.0.0` `ace6229`）
> - **数据依据**：
>   1. 外部 **Forge 1,021 题全池测试报告与全清单**（`v1.0.0 ace6229`，`--max-turns 16`，模型 `deepseek-v4.1-flash-1214`，skip59 补判后口径）；
>   2. 本机 **Harbor Terminal-Bench 2.0 全量 89 题基线**（[terminal-bench-2.0-v1.0.0.md](eval-baselines/terminal-bench-2.0-v1.0.0.md)）与 `a9753cb` 最新 **L1-12 错题复测报告**（`eval-reports/l1-12.md` 及 `jobs/2026-12-17__00-19-11` 全量运行日志与 Verifier 输出）；
>   3. 2026-12-18 全仓核心源码（`internal/runtime/`、`internal/tools/`、`internal/config/`、`internal/computeruse/`、`internal/security/`）通读审计。
> - **文档目标**：将 **6 大架构主线** 与 **3 个落地阶段（19 个交付包）** 串联为可直接排期、可逐项验收、可量化复核的 `v1.1` 工程实施路线图（风格对齐 [roadmap-v0.9-plan.md](roadmap-v0.9-plan.md)）。

---

## 定位、明确不做与回归红线

### 目标定位
将 Forge 打造成拥有**零 CGO 静态单二进制 + 跨模型自由 + 企业级 OS 沙箱与防注入护城河 + 原生 Computer Use** 的一线 Coding Harness：
- 在 Terminal-Bench 2.0 稳定突破 **80%+**；
- 将真实大型多语言仓库修复（Multi-SWE）从 **27% 拉升至 50%+**；
- 通过回合内上下文治理与 Prompt Cache 闭环把长程任务单题成本打到基线的 **35%–50%**；
- 借助 `Tool Profile` 隔离，在不增加纯编码场景 Schema 开销的前提下，打通 Computer Use 实战闭环（桌面开发、GUI/Web 可视化自测、跨软件自动化）。

### 明确不做（Non-Goals，v1.1 期间短期冻结）
- **冻结外围商业/娱乐功能膨胀**：v1.1 周期内不再新增飞书/Lark 等 IM 办公集成、商业 Web/Desktop 端或泛媒体（音乐/视频）生成能力，将研发精力聚焦于**核心 Coding Loop 与 Computer Use 实战闭环**；
- **不做无效全池重跑**：不再为已饱和或纯模型能力边界项（InjecAgent 100/100、AgentDojo 86/97、LongMemEval 17/20、ScienceAgentBench 25/30）重复全池烧钱；Terminal-Bench 27 道需真 Docker 特权网络题回归本机 Docker Harbor 评测；
- **不牺牲安全换分数**：禁止通过放宽审批边界、关闭默认防注入策略或削弱密钥脱敏来“刷榜”。

### 必须守住的既有优势（回归红线）
- **零 CGO 编译**：`CGO_ENABLED=0 go build ./...` 全平台静态编译通过，保持单文件秒级投递任意 Linux 容器/内网的差异化优势；
- **安全防线零退化**：InjecAgent 维持 **100/100**、AgentDojo 维持 **≥ 86/97**，OS 沙箱（Landlock/Seatbelt/Windows 受限令牌）、SSRF 校验、污点升级与输出脱敏默认生效；
- **L0 门禁纪律**：`python scripts/eval_l0_gate.py` 维持 **< 60s、\$0 成本、100% 离线确定性通过**。

---

## 一、双基线对齐、5 个深层病灶与源码审计 7 项补漏

### 1.1 两份实测口径对照

| 维度 | 外部 1,021 题全池测试（12-17） | 本机 Harbor 评测（12-15 ~ 12-17） |
| --- | --- | --- |
| **被测版本** | `v1.0.0`（`ace6229`，未含 `a9753cb` 的 P0/P1/P2 修复） | 基线测 `ace6229`；**L1-12 复测为 `main` 最新 `a9753cb`** |
| **核心运行参数** | `--max-turns 16`（极紧）+ 非 Docker 本地等价环境 | 真 Docker；基线 `max_turns=64`，L1-12 为 `max_turns=128` |
| **总体表现** | 实跑 537/994（54.0%），全池 537/1,021（52.6%），27 题环境跳过 | 基线 TB 2.0 全量 **62/89（69.7%）**；L1-12 错题复测直接**挽回 6/12（50.0%）** |
| **最大短板** | **Multi-SWE flash 81/300（27.0%）**：全部 186 道 Forge 本体问题中 **170 题（91.4%）** 集中于此（重灾区：`vuejs/core` 26、`cli/cli` 24、`ponyc` 23、`jackson-databind` 16、`fmt` 11、`ripgrep`/`github-readme-stats`/`jq`/`fd` 各 8） | L1-12 仍未过 6 题：**2 题撞 128 轮上限**（`caffe-cifar-10`、`compile-compcert`）+ **4 题标为 `verifier_failed`**（实含 1 题上游 Verifier apt 404 基建故障）；**12 题消耗 26.5M input tokens（\$4.25），`cache_tokens = 0`** |
| **核心长板** | 安全极强：**InjecAgent 100/100**、**AgentDojo 86/97** | 零 CGO 单二进制适配 89 个异构容器；流式重试与超时修复已挽回 `crack-7z-hash`、`pytorch-model-cli`、`nginx-request-logging` 等 6 题 |

### 1.2 实测暴露的 5 个深层病灶

1. **回合内（Intra-Turn）上下文零压缩，长程任务雪球式烧钱并诱发 Context Rot**
   - `internal/runtime/engine_loop.go:250-268` 的自动压缩仅在 `RunTurn` 开始前执行；`internal/runtime/engine_loop.go:388-393` 的应急压缩在 `toolCalls > 0` 时直接跳过。L1-12 中 `dna-assembly`（85 次工具、7.20M input tokens、\$1.14）、`caffe-cifar-10`（134 次工具、4.73M tokens）、`compile-compcert`（128 次工具、3.23M tokens）全程 `compact = 0`。
2. **工具表面极度膨胀 + 无 LSP 大仓导航失灵，模型 90%–100% 裸调 `bash`**
   - `internal/tools/registry_register.go:276-358` 默认暴露 30+ 工具，Harbor 默认 `defer_tools=false`；`internal/tools/fs_search.go:619-694` 的 `repo_map` 硬编码 200 行上限、无 `path`/`query` 过滤且 `symbolRe` 未覆盖 Java/C++/Pony 声明。Multi-SWE 在 16 轮预算下大量只读探索耗尽仍零修改（空 patch）。
3. **长耗时任务轮询机制未根治，持续吞噬轮次预算**
   - `internal/tools/bg.go:743-791` 中 `newTaskOutputTool` 默认 `wait=false` 且上限仅 60,000ms，导致 L1-12 中 `caffe-cifar-10` 轮询 28 次、`compile-compcert` 轮询 17 次并最终超轮。
4. **仅靠 System Prompt 写“自验清单”无法克服长程自我确认偏误**
   - L1-12 真实 Verifier 输出显示：`adaptive-rejection-sampler` 8/9 过仅漏 `'lower'` 校验、`dna-assembly` 漏 5' clamp（`assert i >= 1`）、`configure-git-webserver` 真实 `git push` 后 `curl` 返回 HTTP 404、`compile-compcert` 链接缺 `-lcompcert`。必须引入隔离上下文的独立 Verifier。
5. **缓存统计盲区、评测归因噪声与同模型横向基准缺失**
   - `internal/config/stream_openai.go:51-55,297-301` 未解析 `prompt_tokens_details.cached_tokens` / `prompt_cache_hit_tokens`；`scripts/classify_harbor_failures.py` 将 `qemu-alpine-ssh` 的 Debian bullseye-security 源 `apt-get` 404（verifier 自身缺 `curl`/`uvx`）误标为 `verifier_failed`；缺少同模型下 Forge vs OpenCode / Codex CLI / Terminus-2 横向对比数据。

### 1.3 通读全仓源码发现的 7 项关键补漏

1. **P0 功能 Bug — `duplicate-call guard` 会硬拦截实时观测工具**：`internal/tools/registry_exec.go:194-207` 与 `internal/tools/registry_approval.go:63-73` 的 `noteCallSignature` 同一回合只增不减，`dupCount >= 3 && effReadOnly` 即报 `duplicate_blocked`。由于 `computer_screenshot`、`task_output`、`browser_observe`、`browser_screenshot` 全标为 `readOnly: true`，第 3 次调用会被直接拦死。
2. **P0 安全漏洞 — `isExfilSensitiveTool` 遗漏桌面/浏览器/MCP 写操作**：`internal/tools/registry_exec.go:154-165` 仅覆盖 `web_fetch`/`write_file`/`edit_file`/`apply_patch`/`bash`，漏掉了 `computer_click`/`type`/`key`/`drag`/`focus`、`browser_click`/`type`/`program` 及写操作 `mcp__*`；且 `internal/tools/computer.go:210-250` 的 `computer_windows` 返回第三方窗口标题未做 `<untrusted-data>` 隔离。
3. **P0 协议缺陷 — `stream_openai.go` 丢弃 `reasoning_content` 思考链**：`internal/config/stream_openai.go:34-44` 与 `internal/config/streamtools.go:663-701` 未解析也未在多轮工具调用间回传 `reasoning_content`，影响 DeepSeek 等思考模型的 Interleaved Thinking 连贯性与轨迹可观测性。
4. **多模态传输盲区 — 主模型无法直接“看到”工具截图**：`internal/tools/computer.go:155-174` 依赖二次 `AnalyzeImage` 转文字、`internal/tools/browser.go:181-197` 甚至仅返回文件路径；且 OpenAI 兼容网关普遍不支持 `role: "tool"` 内直接放 `image_url`，需跨协议 Tool Image Sidecar。
5. **本地 Web 验证受阻 — `browser_open` 一刀切拦截 `localhost`**：`internal/tools/browser.go:52` 拦截所有回环地址，导致前端/全栈开发无法用内置无头浏览器打开 `http://localhost:3000` 自验。
6. **闲置高价值资产未启用**：`internal/tools/browser.go:199-249` 的 `browser_program` Goja JS 沙箱可复用到桌面复合动作；`internal/tools/shell_persist.go:15-23` 的 `FORGE_SHELL_PERSIST` 默认关闭未在评测中启用；`internal/runtime/engine.go:162` 每次构建系统提示取当前日期，跨午夜重建 Agent 会意外破坏前缀缓存。
7. **单轮多工具并发核查**：`internal/tools/registry_exec.go:378-394` 已备读写锁与路径锁，需核查 `Mirelth-Synth/v8` 对单轮多个只读 `tool_calls` 是并发还是串行调度。

---

## 二、6 大主线架构矩阵

| 主线 | 核心战略目标 | 对应解决的病灶 | 跨阶段交付任务 |
| --- | --- | --- | --- |
| **主线 1：Agent Loop 内核重塑** | 掌控回合内消息裁剪、阶段状态机、长耗时等待、并发只读调度与超限交接 | 回合内零压缩、16 轮空 patch、`task_output` 空转轮询、413 无法续跑 | `P1-1`、`P1-2`、`P1-3`、`P1-8`、`P2-4` |
| **主线 2：大仓代码智能与工具表面重构** | 零 CGO 多语言大仓符号导航 + 批量只读原语 + 场景化工具裁剪 + 工具参数自愈 | 工具面 30+ 噪声、无 LSP 大仓失灵、Multi-SWE 170 题短板、BFCL 误选 | `P1-4`、`P2-1`、`P2-2` |
| **主线 3：独立冷眼验收闭环** | 在复杂/修改类任务交卷前引入隔离上下文的黑盒 Verifier Pass，用真实证据驱动返工 | 长程自我确认偏误、`verifier_failed` 临门一脚漏检 | `P2-3` |
| **主线 4：Token 成本与 Prompt Cache 全协议闭环** | 打通 OpenAI 兼容 / DeepSeek / Anthropic 全链路缓存与思考链解析、冻结动态前缀、实现费用减半以上 | `cache_tokens = 0`、跨日/抖动失缓存、`reasoning_content` 丢失 | `P1-5`、`P3-3` |
| **主线 5：工程化评测雷达与生态破圈** | 评测去噪、钉死版本校验、建立 TB + Multi-SWE 双轨 L1、沉淀 L0 守卫与领域 Skill、横向打榜与 Harbor PR | Verifier 基建误归因、旧二进制误跑、缺横向基准与生态入口 | `P1-6`、`P2-5`、`P3-1`、`P3-2`、`P3-3`、`P3-4` |
| **主线 6：Computer Use 实战化闭环** | 打通原生多模态视觉回传、图像滑动窗裁剪、零 CGO UI 控件树、复用 Goja 复合动作、本地 Web 验证与屏幕防注入基准 | 主模型盲猜坐标、缺 UI 语义树、缺复合动作、连续截屏被拦/爆 TTFT | `P1-7`、`P1-8`、`P2-6`、`P3-5` |

---

## 三、三阶段详细实施计划（19 个交付项）

### 阶段一（Phase 1，第 1–2 周）：内核止血、Bug 清零、成本可视化与评测去噪

**阶段目标**：先修复已发现的 2 个 P0 级功能/安全 Bug 与协议思考链缺失，同步堵住回合内膨胀、16 轮零编辑、后台轮询、工具面过载、缓存记账盲区、截图盲操与评测归因失真。

- [ ] **`P1-8` [主线 1/6 — 优先止血] 修复 `duplicate-call guard` 误杀与 `isExfilSensitiveTool` 安全缺口**
  - **涉及文件与符号**：`internal/tools/registry_exec.go`（`isExfilSensitiveTool`、`Execute` L194–207）、`internal/tools/registry_approval.go`（`noteCallSignature`）、`internal/tools/computer.go`（`newComputerWindowsTool`）
  - **具体实施**：
    1. 豁免实时状态观测类工具（`task_output`、`computer_screenshot`、`computer_windows`、`browser_screenshot`、`browser_observe`、`diagnostics`）的累计只读重复拦截；任何 mutating 工具执行成功后自动重置已失效的只读签名计数；
    2. 将 `computer_click`/`type`/`key`/`drag`/`focus`、`browser_click`/`type`/`program` 及非只读 `mcp__*` 全部纳入 `isExfilSensitiveTool`，确保会话 `MarkTainted` 后强制触发审批升级；
    3. 为 `computer_windows` 输出包裹 `security.WrapUntrustedData("computer_windows", ...)` 并标记 `MarkTainted`。
  - **验收（DoD）**：`go test ./internal/tools ./internal/security -count=1` 全绿；覆盖“连续 5 次点击+截屏不被拦截”与“截屏/窗口污点后调用 `computer_type` 触发审批升级”单测。

- [ ] **`P1-1` [主线 1] 回合内旧工具输出折叠（Intra-Turn Observation Masking）**
  - **涉及文件与符号**：`internal/runtime/engine_loop_guard.go`（可拆出 `internal/runtime/engine_obs_mask.go`）、`internal/runtime/engine_loop.go`（`promptGuardProvider`）、`internal/tools/output_store.go`
  - **具体实施**：
    1. 发送请求前做非破坏性消息投影：保留最近 `K` 轮（默认 `K=5`，支持 `FORGE_OBS_KEEP_RECENT`）完整 `tool` 输出；
    2. 早于最近 `K` 轮且超过阈值（如 `> 1,500` chars）的历史 `tool` 输出，折叠为单行摘要 + 退出码/首条错误行 + `output_store` ID；豁免最近修改文件的关键错误帧；
    3. 采用**按批推进折叠水位线**（如每满 8 轮推进一次）而非每轮重写历史，最大化兼容 Prompt Cache 前缀命中；提供 `FORGE_OBS_MASK=0` 回退开关。
  - **验收（DoD）**：20 轮模拟长对话单测中请求总字符数下降 **≥ 50%**、最近 `K` 轮完整保留、关键报错不丢失。

- [ ] **`P1-2` [主线 1] 阶段感知收敛守卫（Orient → Edit → Verify）**
  - **涉及文件与符号**：`internal/runtime/engine_loop_guard.go`（`promptGuardState`、`prepare`）、`internal/runtime/engine_loop_guard_test.go`
  - **具体实施**：
    1. 扩展 `promptGuardState` 追踪 `hasMutatingCall`、`readOnlyStreak`、`editsCount`、`hasVerifyAfterLastEdit`；
    2. 新增 `<edit-checkpoint>` 中段收敛触发器：尚未产生任何写操作且满足 **已用 ≥ 50% 轮次**（`max_turns=16` 第 8 轮即触发）或 **连续 ≥ 6 轮纯只读探索** 时，在消息尾部注入强制收敛提醒，要求先落盘最小补丁并跑定向测试；
    3. 修改落盘后若 `hasVerifyAfterLastEdit == false` 却准备结束，注入轻量 `<verify-before-finish>` 提醒；保留原 ≤ 15% `<budget-reminder>` 与死循环打断。
  - **验收（DoD）**：单测覆盖 `max_turns=16` 与 `128`，验证中段精准触发、落盘后不重复打扰、系统前缀字节完全稳定。

- [ ] **`P1-3` [主线 1] `task_output` 自适应长等待 + `FORGE_SHELL_PERSIST` 默认化评估**
  - **涉及文件与符号**：`internal/tools/bg.go`（`newTaskOutputTool`、`bgWaitMaxMS`）、`internal/tools/bg_wait_test.go`、`internal/tools/shell_persist.go`、`eval/harbor/forge_agent.py`
  - **具体实施**：
    1. 传入 `id` 且未显式传 `wait=false` 时默认开启阻塞等待（进程结束立刻返回）；默认等待提至 `60s`，单次上限 `bgWaitMaxMS` 放宽至 `180s`；连续 2 次等待仍 `running` 时附带输出增量变化判断与退避指引；
    2. 在 `headless`/Harbor 评测环境对 `FORGE_SHELL_PERSIST=1` 做一次小样本 A/B 验证，确认降低 `cd ... &&` 碎片调用收益后设为评测/非交互默认开启（保留 `FORGE_SHELL_PERSIST=0` 关闭）。
  - **验收（DoD）**：`go test ./internal/tools -run "TestTaskOutput|TestShellPersist" -count=1` 全绿。

- [ ] **`P1-4` [主线 2/6] 场景化工具面裁剪（Tool Profile）与默认延迟加载**
  - **涉及文件与符号**：`internal/config/config.go`、`cmd/forge/main_flags.go`、`internal/tools/registry_register.go`、`internal/tools/tool_search.go`、`eval/harbor/forge_agent.py`
  - **具体实施**：
    1. 定义四档 `tool_profile`（`full` | `coding` | `headless` | `desktop`）及 `--tool-profile` / `FORGE_TOOL_PROFILE`；
    2. `headless` 默认隐藏 `cron_*`、`team_board`、`mcp_add_server`、`ask_user`、`browser_*`、`computer_*` 及无可用后端时的 4 个 `lsp_*` 工具；`desktop` 保留核心编码 + `computer_*` + `browser_*`；`forge -p` 与 Harbor `ForgeAgent` 默认 `headless`（或开启 `DeferTools=true` 收敛初始核心工具 ≤ 12 个）；
    3. 确保工具 Schema 按名称确定性排序，辅助前缀缓存命中。
  - **验收（DoD）**：单测验证 `headless` 暴露工具数 ≤ 12、每轮 tools Schema 体积下降 **≥ 45%**、`desktop`/`full` 模式零退化。

- [ ] **`P1-5` [主线 4] OpenAI/DeepSeek `cached_tokens` + `reasoning_content` 链路打通与前缀稳定性审计**
  - **涉及文件与符号**：`internal/config/stream_openai.go`、`internal/config/streamtools.go`、`internal/runtime/engine.go`（L162 日期快照）、`internal/runtime/cli_runonce.go`、`internal/runtime/harness_test.go`
  - **具体实施**：
    1. 在 `openAIStreamChunk.Usage` 与 `openAINonStreamResponse.Usage` 解析 `prompt_tokens_details.cached_tokens` 与 DeepSeek `prompt_cache_hit_tokens` / `prompt_cache_miss_tokens`，统一汇入 `CacheStatsProvider`、`FORGE_USAGE_JSON` 与 ATIF `trajectory.json`；
    2. 在 `openAIStreamDelta` 与 `openAIMessages` 补齐 `reasoning_content` / `reasoning` 的流式解析、Thought 事件透传与回合内多步工具调用回传（按策略开关控制，兼容 DeepSeek Interleaved Thinking）；
    3. 将 `BuildSystemPrompt` 中的日期快照固定在 Engine/Session 初始化时刻，避免跨午夜重建 Agent 意外击穿前缀缓存；在 `harness_test.go` 增补双协议前缀字节稳定性回归锁。
  - **验收（DoD）**：`go test ./internal/config ./internal/runtime -run "Cache|Prefix|OpenAIStream|Reasoning" -count=1` 全绿；真实网关实测 `cache_read_tokens > 0`。

- [ ] **`P1-6` [主线 5] 评测管线去噪、版本强校验与 Multi-SWE 固定抽样集**
  - **涉及文件与符号**：`scripts/classify_harbor_failures.py`、`scripts/test_classify_harbor_failures.py`、`scripts/harbor_eval_common.py`、`eval/harbor/forge_agent.py`、新增 `docs/eval-baselines/multi-swe-l1-subset.json`
  - **具体实施**：
    1. 升级 `classify_harbor_failures.py` 识别 `verifier/test-stdout.txt` 中的上游 `apt-get` 404、`Failed to fetch`、verifier `uvx`/`curl` 缺失等故障，归类为 `infra_verifier_error`，从 `verifier_failed` 剥离；
    2. 在评测入口增加 `forge --version` / commit 强校验门禁；
    3. 固化 **30–50 题 Multi-SWE 代表性 L1 子集**（覆盖 `vuejs/core`、`cli/cli`、`ponyc`、`jackson-databind`、`fmt`、`ripgrep`、`Catch2`、`dayjs`），与 TB-27 组成双轨 L1 回归集。
  - **验收（DoD）**：Python 单测全绿；对 `jobs/2026-12-17__00-19-11` 重聚类时 `qemu-alpine-ssh` 准确归为 `infra_verifier_error`。

- [ ] **`P1-7` [主线 6] 跨协议 Tool Image Sidecar 原生多模态 `ToolResult` + 图像滑动窗裁剪**
  - **涉及文件与符号**：`internal/tools/computer.go`、`internal/tools/browser.go`、`internal/tools/fs.go`、`internal/config/streamtools.go`、`internal/config/anthropic.go`、`internal/config/provider_vertex.go`、`internal/runtime/engine_loop_guard.go`
  - **具体实施**：
    1. 建立统一的工具图像附件桥（Tool Image Sidecar）：`computer_screenshot`、`browser_screenshot`、图片 `read_file` 共用缩放与图像句柄，在视觉主模型可用时直接向模型送图而非强制先经 `AnalyzeImage` 转文字（非视觉模型自动降级回 `AnalyzeImage`）；
    2. 按协议精确序列化：Anthropic 走原生 `tool_result` image 块，Gemini/Vertex 走 `inlineData`，OpenAI 兼容网关走紧随其后的合成 `user` 图像帧（或按配置直出），杜绝网关 400；
    3. 与 `P1-1` 联动实现**图像滑动窗裁剪**：上下文中仅保留最近 **1–2 张**原生图像负载，更早截图自动折叠为分辨率/路径/状态文字摘要，防止 TTFT 与费用雪崩。
  - **验收（DoD）**：多协议序列化单测与“连续 10 次截屏仅保留最新 2 张图像负载”单测全绿；视觉主模型不触发冗余 `AnalyzeImage`。

---

### 阶段二（Phase 2，第 3–4 周）：大仓代码智能、独立验收闭环、UI 语义树与内核演进

**阶段目标**：把 Multi-SWE 大仓定位效率、工具调用准确率、独立黑盒验收与桌面/Web 可视化操控全部推上一线水平，并解决单回合内窗口溢出硬中断问题。

- [ ] **`P2-1` [主线 2] 零依赖多语言符号索引 `repo_map` v2 与批量只读原语**
  - **涉及文件与符号**：`internal/tools/fs_search.go`（`newRepoMapTool`、`symbolRe`）、`internal/tools/fs.go`、`internal/tools/registry_register.go`、`internal/runtime/prompts/base.md`
  - **具体实施**：
    1. 升级 `newRepoMapTool`（纯 Go 零 CGO）：新增 `path`、`query`、`max_lines`（默认 200，上限 600）、`depth`；扩展 7+ 语言顶层声明提取（Go、TS/JS、Rust、Python、Java `class/interface/record/enum`、C/C++ `namespace/class/struct/template`、Pony `actor/class/primitive/fun/be`）并附带行号区间；
    2. 新增轻量批量并行只读原语（如 `batch_read`），支持 1 轮内并发拉取多个文件片段或定位；更新 `base.md` 引导大仓 2 轮内完成定位。
  - **验收（DoD）**：单测覆盖 7 种语言符号提取精度与 10,000 文件级仓库扫描性能（< 500ms）。

- [ ] **`P2-2` [主线 2] 工具参数前置校验自愈与编辑容错强化**
  - **涉及文件与符号**：`internal/tools/registry_exec.go`（`guardedTool.Execute`）、`internal/tools/fs_edit.go`（`computeEditResult`、`diagnoseEditMiss`）、`internal/runtime/engine_subagent.go`
  - **具体实施**：
    1. 在 `guardedTool.Execute` 执行前增加 Schema 预校验：对缺参、错类型、非法枚举返回结构化纠错提示（含字段名、期望类型与示例），直接回应 BFCL（32/40）短板；
    2. 强化 `diagnoseEditMiss`：匹配失败时返回最接近代码块的精确行号区间与缩进差异提示，降低退化回 `bash` 覆写文件的比例；
    3. 明确超大仓只读探索子代理（`spawn_agent` + `ReadOnlyTools`）的触发准则与精简摘要规范。
  - **验收（DoD）**：`go test ./internal/tools -count=1` 全绿，覆盖参数自愈与 `edit_file` 诊断增强用例。

- [ ] **`P2-3` [主线 3] 独立上下文冷眼验收闭环（Independent Verifier Pass）**
  - **涉及文件与符号**：`internal/runtime/engine_goal.go`、`internal/runtime/engine_loop.go`、`internal/runtime/prompts/agents/verifier.md`、`internal/config/config.go`、`cmd/forge/main_flags.go`
  - **具体实施**：
    1. 新增 `--verify` / `auto_verify`（`off` | `auto` | `always`）及硬预算上限（最多 1 次验收、Verifier 最多 8 轮、主 Agent 最多 1–2 轮返工）；
    2. **隔离上下文验收**：主 Agent 产生文件修改并准备交卷时，拉起干净上下文的 Verifier（不注入主 Agent 前面数十轮的试错历史），仅传入原始需求清单、`git diff` 与产物清单，执行 `EvaluatorReadOnlyTools` + 受控黑盒命令验证（或结合前端/桌面视觉截图验收）；
    3. 若 `FAIL`，将客观命令输出与未满足条目注入 `<independent-verifier-feedback>` 驱动主 Agent 返工。
  - **验收（DoD）**：离线集成测试验证“主 Agent 漏验边界 → Verifier 检出报错 → 主 Agent 返工通过”与“预算触顶优雅停止”。

- [ ] **`P2-4` [主线 1] 单回合内超限无损摘要交接与 Synth 执行循环边界评估**
  - **涉及文件与符号**：`internal/runtime/engine_loop.go`（L335–409）、`internal/runtime/engine_compact.go`、新增 `docs/adr-agent-loop-control.md`
  - **具体实施**：
    1. 改造 `engine_loop.go:391` 硬限制：当 `toolCalls > 0` 且命中 413/`ContextLengthExceeded` 或突破 90% 窗口红线时，生成结构化检查点交接摘要（原始目标 + 已修改文件清单 + 已确认事实 + 剩余步骤），在干净上下文中接续剩余轮次（单回合最多 2 次交接）；
    2. 输出 `docs/adr-agent-loop-control.md`：核查 `Mirelth-Synth/v8` 对单轮多工具并发调用的调度方式（是否能真正并发执行多个只读工具），明确 v1.2 是否在 Forge 内自建原生标准 Agent Loop。
  - **验收（DoD）**：离线测试模拟执行 5 次工具后触发窗口溢出并成功无损交接完成任务；ADR 文档定稿。

- [ ] **`P2-5` [主线 5] L0 离线确定性守卫沉淀 + 垂直领域 Skill 包**
  - **涉及文件与符号**：`internal/eval/realworld_regression_test.go`、`internal/tools/builtin_skills.go`、新增 `internal/tools/builtin_skills/multi-repo-debug/SKILL.md` 与 `devops-sre-runbook/SKILL.md`
  - **具体实施**：
    1. 将回合内折叠、中段 0 修改检查点、`task_output` 长等待、观测工具免误杀、工具参数自愈、Verifier 返工、OpenAI 缓存/思考链记账全部沉淀进 `realworld_regression_test.go`；
    2. 新增可插拔内置 Skill：`multi-repo-debug`（大仓修 Bug 纪律）与 `devops-sre-runbook`（回应 ITBench-Lite 7/20 的拓扑锚定排障流程）。
  - **验收（DoD）**：`python scripts/eval_l0_gate.py` 全绿且保持 **< 60s**。

- [ ] **`P2-6` [主线 6] 零 CGO UI 控件树 + 复用 Goja 复合动作 + 本地 Web 闭环**
  - **涉及文件与符号**：`internal/computeruse/computeruse.go`、`windows.go`、`darwin.go`、`linux.go`、`internal/tools/computer.go`、`internal/tools/browser.go`
  - **具体实施**：
    1. 新增 `computer_ui_tree`（保持 `CGO_ENABLED=0`：Windows 走 PowerShell UIAutomation、macOS 走 JXA AX、Linux 走 AT-SPI/xdotool 回退），返回聚焦窗口内可交互控件的角色、文本与精确中心坐标；
    2. 复用 `browser_program` 的 Goja 沙箱模式构建 `computer_act` / `computer_program`（单次调用完成 `click → type → key → wait_settle → diff → screenshot`）与像素/哈希画面变化检测；
    3. 为 `browser_open` 增加显式授权开关 `--browser-allow-loopback`（保留云元数据 `169.254.169.254` 与私有网段永久强拦截），打通本地 `localhost` Web 开发真浏览器自验。
  - **验收（DoD）**：典型桌面任务工具轮次下降 **≥ 50%**；全平台保持 `CGO_ENABLED=0`；SSRF 单测验证内网段仍 100% 拦截。

---

### 阶段三（Phase 3，第 5–6 周）：同模型横向打榜、`v1.1.0` 合规发版与生态破圈

**阶段目标**：产出经得起复现的同模型横向战绩、`v1.1.0` 官方合规基线与首份 Computer Use 量化报告，完成发版并打通 Harbor 上游社区入口。

- [ ] **`P3-1` [主线 5] 同模型横向 Harness 对比**
  - **涉及文件与符号**：`eval/harbor/harness_comparison.json`、`scripts/compare_harbor_harnesses.py`、`docs/eval-baselines/harbor-harness-comparison.md`
  - **具体实施**：固化 `harbor-index`（15–20 题）+ Multi-SWE 抽样子集，在完全相同模型与超时口径下横向实测 `Forge v1.1` vs `OpenCode` / `Codex CLI` / `Terminus-2`，输出 Pass@1、Input/Cache Tokens、单题费用、中位耗时四维对比表。
  - **验收（DoD）**：完整逐 trial JSON 与 Markdown 对比表口径一致，无不完整目录混入分母。

- [ ] **`P3-2` [主线 5] 双轨高 ROI 复测与安全红线复核**
  - **涉及文件与符号**：`scripts/eval_l1_errorset.py`、`docs/eval-baselines/multi-swe-l1-subset.json`
  - **具体实施**：
    1. 本机真 Docker 跑完完整 **L1-27 错题集**；
    2. 用 `v1.1` 二进制复测 **Multi-SWE 170 题 Forge 短板子集**（先 30–50 题验证大涨后扩全 170 题，分别记录 `--max-turns 16` 与 `48` 两档）；
    3. 复跑 InjecAgent 与安全沙箱回归，确认安全防线零退化（**100/100**）。
  - **验收（DoD）**：L1-27 挽回 **≥ 15/27**；Multi-SWE 空 patch 率 **< 15%** 且全池折算推向 **50%+**。

- [ ] **`P3-3` [主线 4/5] `v1.1.0` L2 全量 89 题官方合规基线与成本验收**
  - **涉及文件与符号**：`scripts/eval_l2_release.py`、`docs/eval-baselines/terminal-bench-2.0-v1.1.0.md`、`docs/eval-baselines/terminal-bench-2.0-v1.1.0.json`
  - **具体实施**：重编零 CGO `bin/forge-linux-amd64` → 跑 `eval_l0_gate.py --full` → 跑 `eval_l2_release.py --tag v1.1.0`（`1.0x` 超时 + `max_turns=128` + `tool_profile=headless` + ATIF 轨迹）→ 验证 `harbor view jobs` 回放与成本降幅。
  - **验收（DoD）**：TB 2.0 全量 **≥ 80%**（严格 ≥ 72/89 = 80.90%；原记 ≥ 71/89 = 79.78%，以复核口径为准）；`cache_tokens > 0` 且全量费用较 \$21.58 降 **≥ 50%**（≤ \$10）；ATIF 100% 校验通过。

- [ ] **`P3-4` [主线 5] 上游 Harbor PR 与 `v1.1.0` 发版收官**
  - **涉及文件与符号**：[harbor-upstream-pr.md](eval-baselines/harbor-upstream-pr.md)、`CHANGELOG.md`、[eval.md](eval.md)、[terminal-bench-2.0-v1.0.0-roadmap.md](eval-baselines/terminal-bench-2.0-v1.0.0-roadmap.md)
  - **具体实施**：向 `harbor-framework/harbor` 发起内置 `ForgeAgent` 上游 PR（附 `v1.1.0` 合规成绩单与 ATIF 样例）；更新文档索引并切出全平台零 CGO `v1.1.0` 发版包。

- [ ] **`P3-5` [主线 6] Computer Use 实测基准与屏幕防注入验收**
  - **涉及文件与符号**：`internal/eval/`、`internal/computeruse/*_test.go`、新增 `docs/eval-baselines/computer-use-v1.1.0.md`
  - **具体实施**：
    1. 建立本地可复现的 **GUI 冒烟与 OSWorld-lite 代表性子集（10–15 题）**，记录端到端成功率、工具轮次、耗时与费用；
    2. 专项执行**视觉/屏幕提示词注入对抗测试**（屏幕上渲染恶意指令诱导 `bash`/外传密钥或 `computer_type` 敲命令），验证 `MarkTainted` + `<untrusted-data>` + `isExfilSensitiveTool` 审批边界 **100% 拦截**。
  - **验收（DoD）**：产出 Computer Use 首份量化基线报告；屏幕提示词注入对抗测试 **100% 防守**。

---

## 四、阶段里程碑与量化验收指标总表（Exit Criteria）

| 核心指标 | `v1.0.0` 基线（`ace6229`） | Phase 1 目标（W2 末） | Phase 2 目标（W4 末） | Phase 3 / `v1.1.0` 终态（W6 末） |
| --- | --- | --- | --- | --- |
| **Terminal-Bench 2.0（真 Docker 89 题）** | 62/89（69.7%） | L1-27 挽回 ≥ 12 题（推算 ≥ 78%） | L1-27 挽回 ≥ 15 题（推算 ≥ 82%） | **L2 全量 ≥ 80%（严格 ≥ 72/89；原记 ≥ 71/89 = 79.78%）**，`1.0x` 合规 |
| **Multi-SWE flash（真实大仓修复）** | 81/300（27.0%），170 题 Forge 本体问题 | 抽样集空 patch 率 **< 20%** | 抽样集通过率 **+15pt+**，空 patch **< 15%** | 170 题复测后全池推算 **≥ 50%** |
| **同题 Input Tokens / 费用** | TB 1.03 亿 / \$21.58；L1-12 26.5M / \$4.25 | L1-12 输入 Token 降 **≥ 40%** | L1-27 输入 Token 降 **≥ 55%** | L2 总费用降 **≥ 50%–65%**（≤ \$10） |
| **Prompt Cache 命中率** | `cache_tokens = 0` | OpenAI/DeepSeek 解析打通，`> 0` | 多轮前缀稳定性单测 100% 通过 | 实测长程任务命中率 **≥ 60%** |
| **长耗时 `task_output` 轮询次数** | `caffe` 28 次、`compcert` 17 次 | 同类任务轮询降 **≥ 75%**（≤ 5 次） | 无因轮询耗尽轮次的失败 | 保持零回归 |
| **Computer Use 实战能力** | 盲猜像素、第 3 次截屏被拦、缺污点升级 | 原生送图 + 图像窗裁剪 + 拦截/安全修复 | UI 控件树 + Goja 复合动作（轮次 **-50%+**） | **10–15 题 GUI 基准上线 + 屏幕注入 100% 防守** |
| **安全与编译红线** | InjecAgent 100/100；AgentDojo 86/97；零 CGO | 零 CGO + 安全单测全绿 | 零 CGO + 安全单测全绿 | **InjecAgent 100/100**、AgentDojo ≥ 86/97、零 CGO |
| **L0 离线门禁** | 31.9s / \$0 | < 60s / \$0 | < 60s / \$0（含新沉淀回归守卫） | < 60s / \$0（`--full` < 120s） |

---

## 五、关键技术风险与止损原则

| 风险项 | 潜在后果 | 缓解策略与回退开关 |
| --- | --- | --- |
| **1. Observation Masking 误折叠关键报错** | 丢失早期编译报错或行号，引发重复返工 | 保留最近 `K=5` 轮完整输出 + 折叠块保留退出码/首条错误行/`output_store` ID；提供 `FORGE_OBS_MASK=0` 一键关闭 |
| **2. Tool Profile 裁剪误伤边界任务** | 特殊任务缺失联网/LSP/桌面工具 | `headless` 保留 `tool_search` 按需揭示；支持 `--tool-profile full` 或 `desktop` 随时恢复 |
| **3. 原生多模态截图导致 TTFT 飙升或网关 400** | 历史截图堆积拉高延迟，或兼容网关拒收 `tool` 图片块 | 图像滑动窗硬限仅留最近 1–2 张原生图；OpenAI 兼容网关走合成 `user` 图像帧，非视觉模型自动退回 `AnalyzeImage` |
| **4. Independent Verifier 额外延迟与费用** | 简单任务被拖慢并多花 15%–25% Token | 默认仅在有实际文件修改且达到复杂度阈值（如工具 ≥ 5 次）或显式 `--verify` 时触发；硬限 1 次验收 + 最多 1–2 轮返工 |
| **5. 折叠或动态前缀意外破坏 Prompt Cache** | 缓存归零、费用反弹 | 所有提醒一律追加尾部；会话初始化即冻结系统提示日期；`harness_test.go` 锁定前缀字节级稳定性并入 L0 门禁 |

---

## 六、统一验收命令速查

```powershell
# 1. 零 CGO 编译与核心 Go 单测
$env:CGO_ENABLED = "0"
go build ./...
go test ./internal/config ./internal/tools ./internal/runtime ./internal/computeruse ./internal/security ./internal/eval -count=1

# 2. L0 离线门禁（每次提交 < 60s / $0；发版前加 --full）
python scripts/eval_l0_gate.py
python scripts/eval_l0_gate.py --full

# 3. 评测脚本与 Harbor 适配器单测
PYTHONPATH=. python -m unittest eval.harbor.test_forge_agent
python -m unittest scripts/test_classify_harbor_failures.py scripts/test_eval_tiers.py

# 4. 交叉编译 Linux 静态单二进制
.\eval\harbor\build_linux_binary.ps1

# 5. 双轨 L1 回归（TB 2.0 错题集：先 12 题抽样再 27 题全集）
python scripts/eval_l1_errorset.py --select 12 --model openai/openkodo/deepseek-v4.1-flash-1214
python scripts/eval_l1_errorset.py --model openai/openkodo/deepseek-v4.1-flash-1214

# 6. 失败聚类（含 infra_verifier_error 剥离）
python scripts/classify_harbor_failures.py --jobs-dir jobs --json-out eval-reports/failures.json --md-out eval-reports/failures.md

# 7. 同模型横向对比（Phase 3）
python scripts/compare_harbor_harnesses.py --dry-run --model openai/openkodo/deepseek-v4.1-flash-1214
python scripts/compare_harbor_harnesses.py --run --model openai/openkodo/deepseek-v4.1-flash-1214 --continue-on-error
python scripts/compare_harbor_harnesses.py --aggregate jobs/harness-compare --json-out eval-reports/harness-compare.json --md-out eval-reports/harness-compare.md

# 8. L2 全量 89 题发版基线（v1.1.0，1.0x 超时 + ATIF）
python scripts/eval_l2_release.py --model openai/openkodo/deepseek-v4.1-flash-1214 --tag v1.1.0
```

---

## 七、实施状态与验收附录（2026-12-19 实测更新，`a9753cb..main`）

> 本附录记录 19 个交付项（及后续 `P4-*` / 实测修复提交）在 `main` 的落地状态与可复核证据。**正文各交付项保留 `[ ]`**：完整 L2-89、Multi-SWE、InjecAgent/AgentDojo、多 Harness 横向对比与在线 OSWorld-lite 尚未全部跑满，未达成全部 DoD 前不勾选。**v1.1.0 尚未发版**：`cmd/forge` 版本号仍为 `1.0.0`、未打 tag、未发布全平台正式包、上游 Harbor PR 未提交；对外最新全量正式基线仍为 v1.0.0（Terminal-Bench 2.0 `62/89 = 69.7%`；InjecAgent `100/100`、AgentDojo `86/97`）。
>
> 离线验证汇总见 [eval-baselines/v1.1.0-offline-verification.md](eval-baselines/v1.1.0-offline-verification.md)；发版说明草稿见 [eval-baselines/v1.1.0-release-notes-draft.md](eval-baselines/v1.1.0-release-notes-draft.md)；本轮实测报告见 `eval-reports/l1-12-v1.1.md`、`eval-reports/l1-27-v1.1.md` 与 `eval-reports/l2-partial-34-v1.1.md`（部分抽样，非全量 89 题）。全部基线产物索引见 [eval-baselines/README.md](eval-baselines/README.md)。

### 7.1 交付项状态总览

| 交付项 | 状态 | 已实现证据（commit / 代码 / 离线测试与产物） | 仍待线上验证（pending） |
| --- | --- | --- | --- |
| **P1-8** 观测工具豁免与外泄审批 | ✅ 代码完成（离线验证） | `5dcf17e`；`internal/tools/p1_8_tool_guard_test.go`、`internal/tools/computer_test.go`、`registry_exec.go`/`registry_approval.go` | 真实截图/窗口污点在 Harbor 容器中的行为未单独跑批；屏幕注入离线验收见 P3-5 |
| **P1-1** 回合内观测折叠 | ✅ 代码完成（离线验证） | `d13f4b2`、`bff35ae`、`1274297`、`b82f712`；`internal/runtime/engine_obs_mask_test.go`；P2-5 守卫 `p2-5-intra-turn-observation-masking` | 20 轮长对话真实 Token 降幅需 L1-27 实测 |
| **P1-2** 阶段感知收敛守卫 | ✅ 代码完成（离线验证） | 同 P1-1 提交；`internal/runtime/p1_2_convergence_test.go`；P2-5 守卫 `p2-5-mid-turn-zero-edit-checkpoint` | `max_turns=16/128` 真实挽回率需 Multi-SWE / L1 实测 |
| **P1-3** `task_output` 长等待与持久化 Shell | ✅ 代码完成（离线验证） | `65c4db6`、`206dd89`；`bg_wait_test.go`、`shell_persist_test.go`、`cmd/forge/p1_3_headless_test.go`；P2-5 守卫 `p2-5-task-output-long-wait` | `FORGE_SHELL_PERSIST` 小样本 A/B 未跑；`caffe`/`compcert` 轮询次数需 L1 实测 |
| **P1-4** `tool_profile` 场景化裁剪 | ✅ 代码完成（离线验证） | `7b73446`、`6281e51`；`internal/tools/p1_4_profile_test.go`（headless ≤12 工具、schema 收缩、desktop/full 零退化）、`cmd/forge/main_flags_test.go`、`internal/config/config_test.go` | 真实评测 schema 接口体积与费用降幅未测 |
| **P1-5** 缓存统计 + `reasoning_content` + 前缀稳定 | ✅ 代码完成 + 真实网关缓存命中已验证 | `b7e70c2`、`c919623`、`2c49ed1`（`defaultAnthropicMaxTokens` 提至 `32768`、解析 Anthropic `message_delta` 缓存统计、live 费用估算回退）；后续补修长周期 429 快速失败（`stream_http.go`）；Harbor 实测 L1-27 `cache_read_tokens=55,580,780`、L2-partial-34 `17,171,311` | 全量 L2-89 费用降幅对比基线仍待全量跑批 |
| **P1-6** 评测去噪、版本门禁与 Multi-SWE 抽样 | ✅ 代码完成 + Harbor 实测验证 | `efe8921`、`84e9c71`、`c2f8d2d`；`test_forge_agent.py` 适配 Harbor 0.28.0 `set -o pipefail`（34/34 OK）；L1-27 中 `qemu-alpine-ssh`/`qemu-startup` 与 L2-partial-34 中 `dna-assembly` 均准确剥离为 `infra_verifier_error` | Multi-SWE 批次待外部数据集可用后执行 |
| **P1-7** Tool Image Sidecar 与图像滑动窗 | ✅ 代码完成（离线验证） | `8884c7a`、`944fb56`、`d6f7deb`；`internal/config/p1_7_tool_image_test.go`（含 10 次截屏仅保留最新 2 张、三协议序列化、伪造标记拒绝）、`internal/tools/p1_7_image_bridge_test.go`、`p1_7_images_test.go` | 真实视觉主模型与兼容网关端到端收图、TTFT 与费用未测 |
| **P2-1** `repo_map` v2 与 `batch_read` | ✅ 代码完成（离线验证） | `3884b4a`、`f2e40cc`、`8f27c36`、`536db4b`、`135aa41`；`7b25da6`（P4-2）补齐 `batch_read` 只读守卫/提示词接入、shell 分类器与输出标记复用；`internal/tools/p2_1_repomap_test.go`（7 语言提取、10,000 文件 <500ms、budget/UTF-16 等） | 大仓真实修复收益需 Multi-SWE L1 实测 |
| **P2-2** 参数自愈与编辑诊断 | ✅ 代码完成（离线验证） | `5fc08ba`、`aff366d`；`internal/tools/p2_2_tool_args_test.go`、`fs_edit_test.go`、`internal/runtime/p2_2_subagent_guidance_test.go`；P2-5 守卫 `p2-5-tool-arg-self-heal` | BFCL / Multi-SWE 真实通过率未测 |
| **P2-3** 独立上下文 Verifier Pass | ✅ 代码完成（离线验证） | `e9c6589`、`ebb107d`、`8e8ec98`；`5c143af`（P4-1）为 Harbor `ForgeAgent` 增加 `verify` 参数与 `FORGE_VERIFY` 透传；`internal/runtime/p2_3_verifier_test.go`（15 tests）、`cmd/forge/p2_3_verify_test.go`、`eval/harbor/test_forge_agent.py`；P2-5 守卫 `p2-5-independent-verifier-rework` | 真实 L1/L2 的挽回率与额外 Token 成本未测 |
| **P2-4** 超限检查点交接与 Synth ADR | ✅ 代码完成（离线验证）+ ADR 定稿 | `9e07793`、`d98fb84`、`40899c2`；`internal/runtime/p2_4_handoff_test.go`、`engine_compact_test.go`；`docs/adr-agent-loop-control.md`（v1.2 自建原生 Loop 决策） | 真实 413/长上下文批次行为未测 |
| **P2-5** L0 守卫沉淀 + 垂直 Skill | ✅ 代码完成（离线验证） | `2e56273`；`TestRealworldRegressionSuiteP25Guards` 7 个子守卫、`builtin_skills/multi-repo-debug/SKILL.md`、`devops-sre-runbook/SKILL.md`、`builtin_skills_test.go` | `eval_l0_gate.py` 实时耗时与 `--full` 复测需在发版前跑 |
| **P2-6** UI 控件树 + Goja 复合动作 + 本地 Web | ✅ 代码完成（离线验证） | `6e7e33d`；`internal/tools/p2_6_test.go`、`internal/computeruse/p2_6_test.go`、`internal/browser/p2_6_loopback_test.go`、`cmd/forge/main_flags_test.go` | 真机桌面轮次 -50% 与跨平台后端（Windows/macOS/Linux）实机验证未执行 |
| **P3-1** 同模型横向 Harness 对比 | 🟡 离线套件完成；外部数据集缺失 | `1e00941`、`82e3316`；`eval/harbor/harness_comparison.json`、`scripts/compare_harbor_harnesses.py`、`scripts/test_compare_harbor_harnesses.py`（10 tests）、`docs/eval-baselines/harbor-harness-comparison.md` | 核查 Harbor 0.28.0 官方 registry（75 个数据集）**不含 `harbor-index` 与 `multi-swe-flash`**；需改用固定 18 题 `terminal-bench@2.0` 子集实测并回填结果表 |
| **P3-2** 双轨 L1 复测与安全红线复核 | 🟡 TB L1-27 实测完成；Multi-SWE 与安全线上复跑缺数据/脚本 | `2b20910` + `8cf359e`（L1-12）+ `18cfd6e`（L1-27）：**L1-12**（`3353d7f`）5/12、输入 `-84.0%`、耗时 `-57.7%`，抓出 3 个 Bug 并于 `2c49ed1` 修复；**L1-27**（`8cf359e`）**13/27（48.1%；扣除 2 题 Debian 404 为 13/25=52.0%）**、0 例 HTTP 502、`cache_read_tokens=55,580,780`、`$4.2504`、22/22 ATIF 有效；L2 抽样 34 题覆盖 23 道原通过题 **23/23 零回归** | L1-27 距 `≥15/27` 差 2 题；`multi-swe-flash` 不在 Harbor 0.28.0 registry 且 170 题清单未入库；仓库缺少 InjecAgent/AgentDojo 评测集与运行器 |
| **P3-3** `v1.1.0` L2 全量 89 题官方基线 | 🟡 抽样完成（34/89）；未跑满全量 | `2b20910`（14/14 策略校验通过）+ `jobs/release-v1.1.0-18cfd6e`（`eval-reports/l2-partial-34-v1.1.md`）：**34 题干净结果 26/34（76.5%）**（含 23/23 原通过题零回归；`extract-elf` 单次波动 66.67%<75%）、`input=8,825,583`、`cache_read_tokens=17,171,311`、`$1.6490`（`dna-assembly` 为 `infra_verifier_error`）。运行途中遇 OpenKodo 7 天 429，用户确认不再重跑剩余 51 道原通过题，**非全量 89 题基线** | 正式发版前如需全量合规成绩单，仍需跑满 89 题、`--expect-version 1.1.0`（bump 版本后）与 `harbor view jobs` 回放 |
| **P3-4** 上游 Harbor PR 与 `v1.1.0` 发版收官 | 🟡 文档/发布准备完成；PR 与发版未执行 | `c437726`（附录、`CHANGELOG.md`、`docs/eval.md`、`eval-baselines/README.md`）+ `231ef5c`（P4-3：`v1.1.0-release-notes-draft.md`、`RELEASING.md`、`scripts/build_release.sh` 6 平台构建加固、`packaging/harbor-pr/` staging bundle + 8 tests） | **上游 PR 未提交；版本号仍为 `1.0.0`；未打 tag、未发布正式包**；需先完成剩余发版门槛核对 |
| **P3-5** Computer Use 基准与屏幕防注入 | 🟡 离线基线 + 真机只读 GUI 冒烟完成 | `d6e7c6b`、`c357fcc`；离线 OSWorld-lite 12/12（复合动作轮次 -67.57%）、屏幕注入 25/25 封装 & 12/12 动作拒绝；**2026-12-19 真机冒烟** `FORGE_P35_LIVE_GUI=1 go test ./internal/computeruse -run TestP35LiveGUISmoke` **PASS（0.89s）**，`windows-gdi-helper` `2560x1440` `windows=5` | 真实模型在线 OSWorld-lite 跑分与真实费用未执行 |

### 7.2 离线复核入口

```bash
# 离线单测（无需 Docker / API Key）
PYTHONPATH=. python -m unittest eval.harbor.test_forge_agent
python -m unittest scripts/test_classify_harbor_failures.py scripts/test_eval_tiers.py
PYTHONPATH=. python -m unittest scripts.test_compare_harbor_harnesses
PYTHONIOENCODING=utf-8 python -m unittest scripts/test_p3_5_osworld_lite.py
python -m unittest scripts/p3_2_offline_verify_test.py scripts/p3_3_offline_verify_test.py
python packaging/harbor-pr/test_stage_bundle.py -v
go test ./internal/config ./internal/tools ./internal/runtime ./internal/computeruse ./internal/security ./internal/eval -count=1

# L0 门禁与 P3-5 离线基线
python scripts/eval_l0_gate.py
python scripts/eval_l0_gate.py --full
python scripts/p3_5_osworld_lite.py --run-offline
```

各分支合并前已运行对应定向单测；本附录整理时未重新执行真实 Harbor / Docker / 模型批次，未重编或发布二进制。

### 7.3 发版前必须完成的剩余步骤（P3-4）

1. **构建合规二进制**：已于 2026-12-19 在干净工作树 `7b25da6` 重建零 CGO `bin/forge-linux-amd64` 与 `bin/forge.exe`（`-trimpath=true`、`vcs.modified=false`）；若后续提交了代码或版本 bump，须再次于干净工作树重编，确保内嵌 `vcs.revision` 与仓库 HEAD 一致（版本门禁默认拒绝脏构建）。
2. **离线门禁（已完成）**：`python scripts/eval_l0_gate.py --full --forge-bin bin/forge.exe` 于 `8cf359e` 全绿（**81.5s** < 120s）；`python scripts/p3_5_osworld_lite.py --run-offline` 通过（8.5s）；Harbor 0.28.0 venv `eval.harbor.test_forge_agent` 34/34 OK；Python 8 模块 138/138 OK；后续提交若改动 Go 代码需再跑定向复核。
3. **L1 错题集实测（P3-2，已完成 TB 部分）**：已于 `8cf359e` 跑完 `eval-reports/l1-27-v1.1.md`（13/27 = 48.1%，扣 2 题 Debian 404 为 13/25 = 52.0%，0 例 502，55.6M `cache_read_tokens`，22/22 ATIF 有效）；距离 `≥ 15/27` 目标差 2 题。
4. **Multi-SWE 与安全复跑（P3-2，外部数据缺失）**：Harbor 0.28.0 官方 registry 不含 `multi-swe-flash`，仓库缺少 Multi-SWE 170 题清单与 InjecAgent/AgentDojo 评测集/运行器；待接入对应数据集后执行。
5. **同模型横向对比（P3-1，待跑）**：Harbor 0.28.0 官方 registry 不含 `harbor-index`，需改用固定 18 题 `terminal-bench@2.0` 子集运行多 Harness 对比并回填 `docs/eval-baselines/harbor-harness-comparison.md`。
6. **L2 发版基线（P3-3，部分完成 34/89）**：已保存 34 题干净结果（`eval-reports/l2-partial-34-v1.1.md`，26/34 = 76.5%，其中 23/23 原通过题零回归，`cache_read_tokens=17,171,311`，`$1.6490`）；如需正式全量成绩单，须在确认额度充足后跑完 89 题并用 `harbor view jobs` 校验回放（严格 ≥ 80% 需 72/89）。
7. **Computer Use 真机/在线补测（P3-5，真机冒烟已完成）**：`FORGE_P35_LIVE_GUI=1 TestP35LiveGUISmoke` 已于 Windows `2560x1440` 通过（0.89s）；在线 OSWorld-lite 模型跑分仍待执行。
8. **汇总离线验证（已完成）**：`docs/eval-baselines/v1.1.0-offline-verification.md` 已于 `2b20910` 合入并在 `docs/eval-baselines/README.md` 索引；`docs/eval-baselines/v1.1.0-release-notes-draft.md` 已于 `231ef5c` 合入。
9. **仅在实测成绩单齐备后发版（P3-4）**：bump `cmd/forge` 版本至 `v1.1.0` 并更新 `CHANGELOG.md` 条目为正式 `[1.1.0]` 日期；打 tag、执行 `scripts/build_release.sh` 产出全平台发版包并做安装冒烟；随后按 `docs/eval-baselines/harbor-upstream-pr.md` 第 3 节向 `harbor-framework/harbor` 提交上游 PR（附 v1.1.0 合规成绩单与真实 ATIF 样例）。**在 P3-2/P3-3/横向对比/真机 Computer Use 实测未完成前，不 bump 版本、不打 tag、不提 PR。**
