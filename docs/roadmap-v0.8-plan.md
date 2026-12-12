# Forge v0.8 演进与对齐实施计划

> **文档目的**：基于对 `MIirelth-Forge`（v0.7.0）与 `mcode`（`@minimax-ai/code` v0.8.5）的源码级对照与实测，梳理 **7 个核心深水区差距**、**当前工程隐患** 与 **三阶段（P0 / P1 / P2）可落地实施路线**，作为后续开发与验收的唯一基线。

---

## 定位与边界

### 目标定位
将 Forge 打造为**可靠、安全、零 CGO 单二进制的开源 Coding Agent CLI**——保留并强化自身开源工程优势，同时在 Agent 核心深水区对齐 `mcode`（v0.8.5）的工程深度，具备开箱即用的联网搜索与长程编程自治能力。

### 明确不做（Non-Goals）
不复制商业产品生态，以下方向不纳入本计划：
- **不做** Desktop / Electron 桌面端或 Web/H5 商业界面；
- **不做** 飞书 / Lark 等 IM 商业办公集成；
- **不做** 音乐生成、图像反搜、视频生成等泛媒体商业能力扩展（既有媒体工具保持边缘化/不投入增量维护）；
- **不做** 云端账号、Token Plan、订阅、积分或闭源计费体系。

### 保留并强化的核心优势
- **零 CGO 静态单二进制**：无 Node/Python 运行时依赖，适配内网、跳板机与容器；
- **开放协议面**：原生 `--acp`、`--rpc`、`--serve-agui`、`forge mcp serve`、MCP OAuth 2.1 + PKCE、Ed25519 签名 WASM 插件；
- **非线性会话树 + Git 影子快照**：`/tree`、`/fork`、`/checkout`、`/undo` 同步回退；
- **纯 BYOK 多厂商路由 + 离线模型目录**：15 个内置适配器 + 单请求流式工具调用缓存；
- **联网搜索能力**：内置 `web_search` / `web_fetch`，加强多搜索源容灾与结果可用性。

---

## 一、与 mcode（v0.8.5）的 7 个深水区对比

Forge v0.7.0 在“功能清单”层面已覆盖大部分条目，但在以下 **7 个决定真实编程体验与安全性的深水区**，与 `mcode` 存在实现深度与工程范式的真实差距：

| 维度 | mcode (`@minimax-ai/code` v0.8.5) | Forge (`v0.7.0`) | 真实差距定性 |
| --- | --- | --- | --- |
| **1. PTC（程序化工具调用）** | 内置 `quickjs-worker.js` + `emscripten-module.wasm` 沙箱，将 `tools.read/grep/glob/edit/bash` 桥接进 JS 运行时，支持 `Promise.all` 并发、`store`/`load` 大结果缓存与计算预算控制 | `internal/tools/run_code.go` 仅裸跑宿主机 `python/node/bash`，**无法调用 Forge 内部工具**；工具描述声称“只能访问工作目录，禁止联网”，实际未套用任何 OS 沙箱 | **代差 + 安全失实** |
| **2. OS 级沙箱** | 随包分发跨平台原生隔离二进制：Windows `vendor/srt-win/{x64,arm64}/srt-win.exe`、Linux `vendor/seccomp/{x64,arm64}/apply-seccomp`、JVM `srt-proxy-agent.jar` | `internal/security/sandbox.go` 的 macOS Seatbelt 与 Linux `bwrap` 扎实；但 **Windows `SandboxJobObject` 仅做进程树清理，无 FS/网络/敏感目录读隔离**；Linux 无 `bwrap` 时 Landlock 仅探测 ABI 未实际封装 | **Windows / 无 bwrap 场景差距大** |
| **3. 记忆系统** | 两阶段 LLM 管线（`memory-v2-extraction.md` + `memory-v2-consolidation.md`）：严格区分“用户偏好 / 本会话约定 / 做法与避坑”，要求逐字原话溯源，支持跨会话合并与冲突消解 | `internal/session/memory_extract.go` 基于关键词子串触发（`"记住"`/`"必须"` 等）+ 标点切句 + Jaccard 去重 + FTS5/bigram 召回，易误存噪声且无法抽取隐性避坑经验 | **范式代差** |
| **4. 浏览器自动化** | `browser-program-worker.js` + Playwright 风格 `Page`/`Locator`/`getByRole`/`observe()`/`ref()`，支持单次程序完成多步操作、自动密码脱敏与 500 ops 断点 `state` 续跑 | `internal/browser/browser.go` 零依赖手写 CDP，SSRF 防护干净，但仅 5 个单步 CSS 选择器原语（`open`/`extract`/`click`/`type`/`screenshot`），SPA/分页/等待态极脆 | **可用性代差** |
| **5. 长程 Goal 与对齐工作流** | `workflow/goal/continuation.md`：预算解析、防缩水保真（Fidelity）、**基于工作区实时证据的完成审计**、三连阻塞退出、`ask_user` 同步/异步对齐问卷 | `internal/runtime/engine.go`（`autoContinueGoal`/`judgeGoal`）仅约 75 行：截断最近 8 条消息交给无工具 LLM 判 `DONE/NOT_DONE`，**无法查证真实文件与测试结果**；缺结构化 `ask_user` | **可靠性差距大** |
| **6. 评测与数据驱动迭代** | 基于真实会话前缀离线回放（160+ prefix replay）+ 统计显著性验证 Prompt 与 Harness 改动 | `internal/eval/eval.go` 27 题主要是小型合成题（LRU、CSV 转义、URL 解析等），已饱和跑满 **27/27 (100%)**，无法暴露真实多文件仓库与长程任务退化 | **最隐蔽也最致命的差距** |
| **7. 联网搜索与终端交互体验** | 原生终端控制（`win32-console-mode.node`/`darwin-modifiers.node`）、高效上下文管理、稳定的工具与搜索协同 | 纯 Go TUI（`internal/tui/` 4.8k 行）基础可用但细节打磨不足；`internal/tools/web_search.go` 依赖 DuckDuckGo HTML 正则抓取，易受反爬或页面改版影响 | **稳定性与日常手感差距** |

### 逐项拆解要点

> 上表记录的是 v0.7.0 的基线差距；各项在 v0.8 的落地状态与限制见第三节的“实施记录”与第五节的收尾核对。

1. **PTC 的本质不是“跑段本地脚本”**：而是让模型在沙箱内编排多步只读检索、循环过滤与聚合，把中间海量数据留在沙箱内（`store`/`load`），只把精炼结论返还对话上下文，从而把几十轮工具往返压缩成 1–2 轮。
2. **记忆系统的关键在于“准入纪律”**：关键词匹配会把用户的临时指令或讨论误存为长期偏好；必须由异步 LLM 抽取管线结合原话证据与作用域（`global` vs `project`）做准入控制，并通过整合阶段消除陈旧或矛盾记忆。
3. **Goal 续轮不能靠“盲人摸象式”复述**：`judgeGoal` 看不到最新工作区文件状态、Git 变更与测试退出码，极易产生幻觉放行或无效续轮；必须引入客观证据输入或只读查证工具。
4. **合成基准饱和后的盲区**：27/27 满分后，任何 Prompt、延迟工具或流式改造都没有可靠的回归信号，必须用真实多文件仓库任务与失败会话回放替代。

---

## 二、当前已实测的工程隐患清单

以下隐患均在当前代码库（`e:\mirelth\MIirelth-Forge1`）中直接核实：

| 编号 | 风险等级 | 现象与问题 | 代码/文件位置 | 影响 |
| --- | --- | --- | --- | --- |
| **H1** | **高危（安全失实）** | `run_code` 工具描述宣称“只能访问工作目录，禁止联网”，但实现层直接通过 `exec.CommandContext` 在宿主机裸跑 `python`/`node`/`bash`，未套用 `security.PlanSandbox` 或网络隔离 | `internal/tools/run_code.go`（L27, L99-L106） | 误导模型与用户安全预期，存在宿主机越权读写与外联风险 |
| **H2** | **高（测试红灯）** | `go test ./...` 未全绿：`TestIdleStreamTimesOut` 在 Windows 并发测试下失败（`idle watchdog too slow: 4.4381243s > 2.5s`） | `internal/config/stream_http_test.go`（L191-L193）、`internal/config/stream_http.go` | CI/本地测试基线不可信，掩盖流式传输超时真实回归 |
| **H3** | **中（工具效率）** | 延迟工具模式（`--defer-tools`）下，`tool_search` 揭示的新工具仅标记为“下一回合起可用”，模型无法在同回合立即调用 | `internal/tools/tool_search.go`（L79-L85） | 每次发现工具强制多浪费 1 轮完整 LLM 往返与首字延迟 |
| **H4** | **中（架构膨胀）** | 核心文件上帝化：单文件体量过大、职责高度耦合，后续叠加 PTC / Memory v2 / Goal 审计将显著放大改动风险 | v0.7 基线：`internal/runtime/engine.go`、`cli.go`、`internal/tools/registry.go`、`internal/tui/app.go`；v0.8 已完成编排文件拆分 | 可读性下降，单元测试难以隔离，并行开发易冲突 |
| **H5** | **低–中（仓库卫生）** | 根目录存在疑似命令误建的 `-p/` 目录、39MB 未清理编译产物 `forge.exe`，以及 `.tmp/`、`dist-docs/`、`dist-release/` 等混合产物 | 仓库根目录 | 易误提交大文件或污染源码检索与发布打包 |
| **H6** | **中（搜索脆弱）** | 联网搜索 `web_search` 仅依赖 DuckDuckGo HTML 正则抓取，无多源回退、无结构化搜索 API 可选配置 | `internal/tools/web_search.go`（L33-L78） | 网络波动、验证码或 DDG 页面改版时联网能力直接不可用 |

**隐患闭环状态（2026-12-12）**：

- **H1 已闭环**：JS PTC 主路径无宿主能力；宿主解释器按真实沙箱级别描述并在无隔离时强制审批。
- **H2 已闭环**：空闲超时改为终止性错误，单测 3 次稳定通过。
- **H3 已闭环**：`tool_search` 揭示的工具在同一回合的动态工具 schema 中生效。
- **H4 已闭环（编排文件）**：`engine.go` 2323→499、`engine_loop.go` 535、`engine_goal.go` 500、`engine_compact.go` 460、`engine_subagent.go` 395（`c1caf02`）；`registry.go` 1507→252，`registry_exec.go` 448 为拆分后最大（`064dad1`）；`cli.go` 1644→153、`cmd/forge/main.go` 1413→125，`cli_*` 最大 389、`main_flags.go` 468（`1d1dd97`、`b9376fc`）。`tui/app.go` 仍为 UI 聚合文件（1539 行），TUI 手感由 `de215bd`（M14，合并 `f960490`）独立打磨。
- **H5 已闭环**：`-p/` 已移除，根目录产物被 `.gitignore` 屏蔽；本地仍可能存在未入库的 `forge.exe`。
- **H6 已闭环**：`web_search` 已有多后端链与自动降级，SearXNG 支持内网 opt-in。

---

## 三、三阶段实施计划

### 阶段一（P0，1 周内）：止血、修绿与边界收敛

**阶段目标**：消除安全失实与测试红灯，清理仓库并稳固联网搜索基础，为后续深水区改造提供干净、可信的工程基线。

- [x] **P0-1：修复 `run_code` 安全失实与权限边界**
  - **涉及文件**：`internal/tools/run_code.go`、`internal/security/sandbox.go`、`internal/tools/registry.go`
  - **实施动作**：
    1. 在 P1 真 PTC 落地前，若当前平台支持 `PlanSandbox`（macOS Seatbelt / Linux `bwrap`），强制将 `run_code` 包装进无网络沙箱执行；
    2. 在 Windows 等无完整 FS/网络隔离的平台，**如实修改工具描述**（移除“只能访问工作目录，禁止联网”的虚假承诺），将其标记为高风险写操作强制走人工审批，且默认保持 opt-in 关闭；
    3. 补充 `run_code` 审批门控与沙箱包装的单元测试。
  - **实施记录**：`language=javascript` 已切到进程内 goja PTC 主路径（VM 无宿主能力，副作用全部经 Guard）；`python/node/bash` 仍走宿主解释器，但按 `PlanSandbox` 实际级别生成描述，并在无真实隔离时强制人工确认。`run_code` 默认关闭（`--run-code` / `FORGE_RUN_CODE=1`），`approval=never` / `--yes` 无人工通道时直接拒绝。Windows 上受限令牌只隔离写入，描述与审批预览会明确读取/网络未隔离以及 `Everyone` 可写目录边界；MSYS/Git Bash 与 Node.js 会被识别并降级，而不是崩溃。单测覆盖沙箱包装、审批拒绝与命令降级（`internal/tools/run_code_test.go`、`shell_sandbox_test.go`）。

- [x] **P0-2：修复 `TestIdleStreamTimesOut` 稳定性，实现全量测试绿灯**
  - **涉及文件**：`internal/config/stream_http.go`、`internal/config/stream_http_test.go`
  - **实施动作**：
    1. 排查空闲读看门狗（idle watchdog）在触发超时后 `resp.Body.Close()` 与重试逻辑之间的阻塞耗时原因（为何 1s 超时实际耗时 4.4s）；
    2. 确保取消/超时信号能立即中断阻塞读取且单测中合理隔离重试次数与并发调度抖动；
    3. 连续执行 `go test ./... -count=1` 多次验证稳定全绿。
  - **实施记录**：空闲看门狗超时现在是终止性错误，不再当作“空流”触发第二次请求与退避；测试断言只发生 1 次尝试且耗时 < 2.5s。实测 `go test ./internal/config -run TestIdleStreamTimesOut -count=3` 通过（3.157s）。全仓 `go test ./... -count=1` 在本机仍受外部命令/网络用例影响，门禁以 CI 与分包含集为准。

- [x] **P0-3：消除 `tool_search` 延迟一轮的无效往返**
  - **涉及文件**：`internal/tools/tool_search.go`、`internal/runtime/engine.go`
  - **实施动作**：
    1. 在单次对话回合内的工具调用循环中，允许 `advertisedRegistry` 动态感知 `guard.RevealTool()` 的变更；
    2. 同一 Turn 内下一次模型请求即可携带新揭示的工具 Schema，无需等到用户/模型开启下一轮，或直接提供轻量动态调用路由。
  - **实施记录**：`currentToolDefinitions` 在延迟工具模式下每次请求都从 `Guard.RevealedTools()` 重新派生 advertised registry，并把新揭示的工具注册进现有 registry；`dynamicToolProvider` 在每次 `Stream`/`CallTools` 前重新发布 schema，因此 `tool_search` 揭示后可同回合调用。覆盖用例见 `internal/runtime/engine_tool_search_test.go`。

- [x] **P0-4：仓库卫生清理与联网搜索加固**
  - **涉及文件**：`.gitignore`、根目录清理、`internal/tools/web_search.go`、`internal/config/`
  - **实施动作**：
    1. 清理根目录误建的 `-p/` 目录与残留编译产物 `forge.exe`，在 `.gitignore` 中规范屏蔽 `.tmp/`、`dist-docs/`、`dist-release/` 及根目录二进制；
    2. 明确将 `media`（音乐/反搜/视频等）冻结为非核心可选模块，不再投入新功能；
    3. 升级 `web_search`：在保留零配置 DuckDuckGo 兜底的同时，支持通过环境变量/配置接入主流搜索后端（如 SearXNG 自建实例、Brave Search API、Tavily API），并在失败时自动降级回退，保证联网搜索稳定可用。
  - **实施记录**：`-p/` 目录已移除，根目录二进制与 `dist-docs/`、`dist-release/`、`.tmp/` 等已在 `.gitignore` 屏蔽（`forge.exe` 仍可能存在于本地工作区，但不入库）。`web_search` 已实现 SearXNG / Tavily / Brave / Bing + DuckDuckGo 后端链：显式后端优先、失败或空结果自动降级、全部失败汇总原因，输出标明实际 `backend`；SearXNG 支持 `format=json`、可选 `X-API-Key` 与显式内网 opt-in（只放行精确 origin）。配置与边界见 [web-search.md](web-search.md)。

**P0 验收标准（DoD）**：
- `go test ./... -count=1` 与 `go vet ./...` 100% 通过，无超时抖动；
- `run_code` 的安全声明与实际隔离能力完全一致；
- `web_search` 支持至少 1 种结构化搜索 API + DDG 兜底且有 mock 单测覆盖。

**当前状态**：前两项按分包含集验证（config 空闲超时、eval、PTC 均在 CI/本机通过；全仓 `go test ./...` 仍可能受外部命令与环境限制）；`run_code` 描述按 Seatbelt/bwrap/Landlock/受限令牌/无隔离分支生成；`web_search` 已有 mock 单测覆盖多后端降级。

---

### 阶段二（P1，2–4 周）：核心 Agent 能力代差补齐

**阶段目标**：打通评测、沙箱 PTC、Memory v2、可查证 Goal 与 `ask_user` 四大关键杠杆，在真实复杂编码任务上缩小与 `mcode` 的核心代差。

- [x] **P1-1：重建非饱和真实评测基准（最高优先级）**
  - **涉及文件**：`internal/eval/eval.go`、`internal/eval/` 新增真实套件与指标统计
  - **实施动作**：
    1. 将现有 27 题归档为 `smoke` 快速回归套件；
    2. 新增 `realworld` 套件（8–12 个真实多文件仓库任务：跨文件重构、并发 Bug 修复、CI/单测修复、长上下文约束遵循、基于真实失败日志构建的回放用例）；
    3. 输出结构化评测指标：**Pass@1、每任务 Token 与费用、工具调用报错率、重复读率、超轮/截断率**；
    4. 确立工程纪律：后续所有 Prompt、工具裁剪、PTC 与 Memory 改动必须附带 `eval-compare` 前后对比数据。
  - **实施记录**：27 题已归档为 `smoke`；新增 `realworld` 10 题（跨包重命名、并发通道、CI/时区、长上下文 ADR、失败日志回放、接口抽取、配置迁移、全局注册表、代码生成、事务回滚），每题在临时目录生成嵌套包、`_test.go`、CI 配置与失败日志，验证时跑仓库自己的 `go test ./...`，关键种子做 SHA-256 防篡改。报告输出 Pass@1、Token、费用、工具错误率、重复读率、截断率与分类通过率，并支持 baseline JSON 往返与 `--eval-compare` 回归门禁。另有 3 个离线 Harness 守卫回归（PTC thenable、Windows MSYS、记忆脱敏），见 [eval.md](eval.md) 与 [self-bootstrap.md](self-bootstrap.md)。
  - **真实基线（2026-12-12）**：`openai / openkodo/deepseek-v4.1-flash-1017`（`promptVersion v2.1`，本地 OpenAI 兼容网关）在 10 题上 **10/10**、148 次工具调用、错误率 10.8%、重复读率 11.5%、0 截断、1,066,675 tokens、$0.1725、453,342ms；逐题结果与复现命令见 [eval-baselines/realworld-2026-12-12.md](eval-baselines/realworld-2026-12-12.md)。
  - **未闭环**：套件对该模型已饱和（10/10、零截断），Pass@1 不再提供回归信号；需补充更难的多文件/长程用例，并对同题重复采样或扩大题量后再设门禁阈值。

- [x] **P1-2：基于纯 Go 沙箱引擎实现真正的 PTC（Programmatic Tool Calling）**
  - **涉及文件**：`go.mod`、`internal/tools/run_code.go`（重构为沙箱 PTC）、`internal/runtime/`
  - **实施动作**：
    1. 引入零 CGO 纯 Go JS 引擎（如 `github.com/dop251/goja`）或基于现有 `wazero` 封装受控脚本运行时，彻底摆脱对宿主机 `python/node` 的依赖并保持单二进制特性；
    2. 在沙箱内安全桥接核心工具：`tools.read_file`、`tools.grep`、`tools.glob`、`tools.list_dir`、`tools.edit_file`、`tools.bash`、`tools.web_search`（所有写/执行操作依然受 Forge `Guard` 路径沙箱与审批策略约束）；
    3. 实现并发批处理调度器（支持 JS 侧并行发起多路只读工具调用）与进程内 `store`/`load` 键值缓存，避免大文件内容污染主对话上下文；
    4. 施加硬性资源上限：最大执行步数/指令配额、内存上限、单程序墙钟超时与输出字节截断。
  - **实施记录**：新增 `internal/ptc`，基于 `github.com/dop251/goja`（零 CGO）实现进程内 JS VM；桥接 `read_file`/`grep`/`glob`/`list_dir`/`edit_file`/`bash`/`web_search`，每次调用都走原 `guardedTool`（路径沙箱、审批、快照、审计不变）；`tools.parallel` 只并发只读工具（写/执行串行，`approval=all` 下整体拒绝），`store`/`load` 提供单程序 JSON 缓存。上限：墙钟 60s（最大 300s）、CPU 时间片 60s、采样内存 128MiB、工具调用 200、并行 8、单结果 4MiB、输出 16KiB、源码 256KiB、缓存 64MiB；超限以不可捕获的 limit 终止 VM。最终值渲染（thenable/getter）在 watchdog 仍启用时执行，修复了 thenable 死循环绕过超时的问题；`regression-ptc-thenable-timeout` 锁定该回归。使用文档见 [run-code.md](run-code.md)。
  - **M17 嵌套工具死锁修复（`35ef7f5`）**：`run_code` 本身在 `guardedTool` 写屏障内，JS 脚本再对同一 `Guard` 调用 `bash` / `write_file` / `edit_file` 会重入非重入的 `sync.RWMutex`，曾自死锁 28 分钟无输出。现在用绑定 `Guard` 的 context 标记跳过内层 barrier，审批、路径锁、写前快照与审计不变；同时把 `write_file` 挂进 PTC 执行器，并新增带 deadline 的真实 `Guard` 回归（嵌套 bash、write_file/edit_file、并行读、标记作用域）。
  - **真实模型 A/B（2026-12-12，同题 `realworld-global-registry-flake`）**：启用 PTC 为 37 次调用、错误率 21.6%、重复读率 29.7%、358,190 tokens、241,523ms；未启用为 35 次、11.4%、17.1%、291,457 tokens、241,712ms。**往返次数未下降，错误率、重复读率与 tokens 反而上升**，未达 DoD 的“显著下降”；列为后续调优（prompt/工具描述引导批量检索、扩到多题并重复采样、区分脚本调用与桥接工具调用）。

- [x] **P1-3：升级 Memory v2（两阶段异步 LLM 抽取 + 整合）**
  - **涉及文件**：`internal/session/memory_extract.go`、`internal/session/fts_memory.go`、`internal/runtime/engine.go`
  - **实施动作**：
    1. 保留现有零成本启发式抽取作为离线/低成本回退模式（`demo` 或关闭 LLM 抽取时启用）；
    2. 新增默认开启的后台异步 LLM **抽取管线**：对话结束或达到阈值时提取结构化记忆，严格分类为 `用户偏好`、`本会话约定`、`事实与决策`、`做法与避坑`；
    3. 强制**准入与溯源规则**：偏好必须附带用户原话片段，区分 `global` 与 `project` 作用域，自动脱敏并过滤密钥/一次性指令；
    4. 新增定期/增量**整合管线**：合并同义条目、用新决策淘汰过期或冲突的旧记忆，提升 `<recalled-memory>` 注入信噪比。
  - **实施记录**：新增 `memoryExtraction: llm|heuristic|off`（默认 `llm`，`autoMemory` 为总开关，支持 `FORGE_MEMORY_EXTRACTION` / `FORGE_AUTO_MEMORY`）。结构化抽取严格分为 `user_preference`、`session_convention`、`fact_decision`、`practice_pitfall` 四类；偏好必须有用户原话证据且与内容有实质 token 重叠；作用域区分 `global`/`project`，约定强制 `project`；单次最多 8 条、内容 300 rune。密钥在内容中替换为 `[REDACTED]`，以密钥为证据的条目整条丢弃，私钥块直接丢弃，一次性指令过滤。批次内按 Jaccard 0.65 合并；每批候选写入后做一次增量整合，无候选的安静回合最多每 30 分钟整理一次；支持 `supersedes` 淘汰旧条目；后台每 engine 最多 2 并发、单次 20s、用量计入 `/cost`，provider 不可用或上下文不足时自动回退启发式。检索最多注入 4 条，project 层优先，`<recalled-memory>` 标记为不可信参考。文档见 [memory.md](memory.md)，回归见 `regression-memory-secret-redaction`。

- [x] **P1-4：可查证的 Goal 续轮审计 + `ask_user` 对齐机制**
  - **涉及文件**：`internal/runtime/engine.go`、`internal/tools/goal.go`、新增 `internal/tools/ask_user.go`
  - **实施动作**：
    1. 升级 `judgeGoal`：评估器不再仅看截断聊天记录，自动注入工作区客观证据摘要（`git status`、`git diff --stat`、最近命令退出码与构建/测试输出），并允许评估器按需发起受限只读查证（`read_file`/`grep`）以确认“文件确实已改且测试确实通过”；
    2. 完善防失控与保真规则：支持从目标解析显式预算上限、禁止擅自缩水目标范围、实现**连续 3 轮无实质进展/同源阻塞自动标记 `blocked` 退出**；
    3. 新增结构化 `ask_user` 工具：当遇到需求歧义、多方案路线选择或高风险操作确认时，在 TUI/CLI/RPC 层挂起并向用户展示结构化选项或澄清问题，收到回复后无缝恢复执行。
  - **实施记录**：
    - 证据包上限 8KB，按 `git status --porcelain` / `git diff --stat` / 变更文件列表 / 最近 4 条命令（退出码 + 输出尾部）分节；命令观测由 `guardedTool` 自动记录，密钥先脱敏；预算紧张时优先保留命令退出码与测试输出，8KB 截断后仍补回闭合标签；
    - 评估器最多发起 4 步 `VERIFY read_file|grep|list_dir`（经 `ReadOnlyTools` 执行），写文件、执行命令或查证失败一律按 `NOT_DONE` 处理；
    - `goal(action=set)` 的文本会解析 `N 分钟` / `N 轮` / `N 次工具调用` 预算（分钟需 `内/以内` 或“最多/预算/within”等提示词，避免把“从 30 分钟改成 5 分钟”误判为预算）；续轮 prompt 固化 Fidelity 规则；连续 3 轮无进展或同一 blocker 重复 3 轮时写入 `blocked` 原因并停止续轮；未启用续轮时不采集 git 进度基线；
    - `ask_user` 支持 `options[]`（label/description）与 `allow_free_text`，非交互环境返回明确错误；TUI 复用选择器弹窗并支持直接输入（自由输入显示为“回答”而非筛选），CLI 使用编号选择，RPC 通过 `ask_user/request` + 结构化响应恢复执行，并在 `initialize` 声明 `capabilities.askUser` 后才允许挂起；超时/cancel/shutdown/断连都会解除挂起。

**P1 验收标准（DoD）**：
- `realworld` 评测集可稳定运行并生成基线报告；
- 启用真 PTC 后，复杂多文件检索/重构任务的平均工具往返轮次与重复读率显著下降，且全流程零 CGO 编译通过；
- Memory v2 能准确区分“本会话临时要求”与“持久化全局偏好”，不误存代码片段或密钥；
- Goal 续轮能在工作区真实变更未达标时准确拦截，并在连续阻塞 3 次后可靠退出。

**当前状态**：`realworld` 管线、脚本化 3/3 基线与 baseline JSON 往返已通过；真实模型基线已于 2026-12-12 产出（10/10、148 次调用、错误率 10.8%、重复读率 11.5%、0 截断、$0.1725、453,342ms），但**套件对该模型已饱和**，Pass@1 不再提供回归信号，需更难用例与更多样本。PTC 零 CGO 编译与离线测试通过；同题真实 A/B 显示往返次数未下降（37 vs 35）、错误率与重复读率上升，**未达 DoD**，列为后续调优；M17 嵌套工具死锁已由 `35ef7f5` 修复并有带 deadline 的回归测试。Memory v2 的四类、作用域、证据与脱敏由单测锁定；Goal 证据包、预算、三连阻塞与 `ask_user` 由 `internal/runtime/engine_goal_test.go` 锁定。

---

### 阶段三（P2，1–2 个月）：OS 沙箱加固、浏览器程序化与架构/TUI 精进

**阶段目标**：补齐跨平台底层隔离与浏览器可用性短板，重构臃肿核心文件并打磨开发者高频 TUI 体验。

- [x] **P2-1：跨平台真实 OS 沙箱补齐**
  - **涉及文件**：`internal/security/sandbox_linux.go`、`internal/security/sandbox.go`、`internal/tui/render.go`
  - **实施动作**：
    1. **Linux**：当宿主机未安装 `bwrap` 但内核支持 Landlock（ABI >= 1）时，在子进程 `PreExec`/封装层实际落地文件系统只读/可写规则限制，不再仅做 ABI 检测提示；
    2. **Windows**：调研并落地基于受限令牌（Restricted Token）/ AppContainer 或低权限子进程包装的目录写隔离方案，弥补 `JobObject` 仅管进程树不管文件/网络的缺陷；
    3. **透明展示**：在 TUI 启动与状态栏明确显示当前生效的实际沙箱级别（如 `bwrap+net-off` / `seatbelt` / `jobobject-only`），不隐藏安全边界。
  - **实施记录**：Linux 无 bwrap 时通过 `internal/security/sandbox_linux.go` 的包装层在 `exec` 前落地 Landlock 文件规则（允许列表排除敏感路径、工作目录可写），ABI ≥ 4 时限制 TCP bind/connect；ABI 探测或规则构造失败会如实降级。Windows 新增写入受限令牌 + 能力 SID ACL：只隔离写入，读取与网络未隔离，`Everyone` 可写目录仍可写；MSYS/Git Bash 与 Node.js 无法在受限令牌下启动，会识别并降级为 `jobobject-only`（`windowsIsMSYSLauncher` / `windowsHasMSYSRuntimeRoot`）。TUI 状态栏与工具描述显示实际级别，Landlock 因 UDP 不受限绝不标 `net-off`。完整边界见 [sandbox.md](sandbox.md)。
  - **未闭环**：Windows 无真实读隔离与网络隔离；Landlock 不限制 UDP/raw socket，断网请求仍需人工审批。这些是平台能力边界，已在描述与状态栏中明示。

- [x] **P2-2：浏览器自动化程序化升级（Browser Programs）**
  - **涉及文件**：`internal/browser/browser.go`、`internal/tools/browser.go`
  - **实施动作**：
    1. 保持零外部依赖与 `Fetch.enable` 严格 SSRF/内网拦截机制不变；
    2. 新增 `observe` 能力：通过 CDP DOM/Accessibility 树提取页面可交互元素并分配稳定短编号 `ref`（如 `@e1`, `@e2`），支持按 `ref`/文本/角色定位，摆脱脆弱的纯 CSS 选择器；
    3. 支持**单次多步浏览器脚本执行**（复用 P1-2 的纯 Go JS 运行时桥接 `page.goto/click/fill/waitFor/extract`），单次调用完成“导航→等待→操作→提取”；
    4. 增加敏感输入字段（`type="password"`）读取自动 `[REDACTED]` 脱敏与单程序操作次数上限保护。
  - **实施记录**：`browser_observe` 合并 DOM 与 Accessibility 树，生成文档生命周期内稳定的 `@e1…` ref，定位优先级 ref → selector → role/name → text；`browser_program` 复用 PTC 的 goja 运行时执行 `page.goto/observe/click/fill/press/waitFor/extract/screenshot`，单次调用完成“导航→等待→操作→提取”。每程序默认 200 次操作（可调，最大 2000），墙钟默认 120s（最大 300s）；密码字段的 value 在 observe/extract/程序返回值中始终 `[REDACTED]`，输入不回显，且不提供 `evaluate`。网络仍走 CDP `Fetch.enable` 逐请求 SSRF 拦截。文档见 [browser.md](browser.md)。

- [x] **P2-3：上帝文件拆分与 TUI 日常手感打磨**
  - **涉及文件**：`internal/runtime/engine.go`、`cli.go`、`internal/tools/registry.go`、`cmd/forge/main.go`、`internal/tui/`
  - **实施动作**：
    1. **模块化拆分（已完成）**：
       - `engine.go` 2323 → **499 行**，拆出 `engine_loop.go`（535）、`engine_goal.go`（500）、`engine_compact.go`（460）、`engine_subagent.go`（395），提交 `c1caf02`。
       - `registry.go` 1507 → **252 行**，拆出 `registry_exec.go`（448）、`registry_approval.go`（373）、`registry_register.go`（250）、`registry_spawn.go`（233），提交 `064dad1`。
       - `cli.go` 1644 → **153 行**、`cmd/forge/main.go` 1413 → **125 行**，按职责拆为 `cli_*.go` 与 `main_*.go`；`cli_*` 最大 `cli_slash_session.go` 389 行、`cmd/forge` 最大 `main_flags.go` 468 行，提交 `1d1dd97`、`b9376fc`。
       - `tui/app.go` 不在编排文件拆分范围，仍为 UI 聚合文件（1539 行）。
    2. **TUI 核心手感打磨（已完成）**：提交 `de215bd`（M14，合并 `f960490`）实现长工具输出折叠/展开（`Ctrl+O`，默认保留首尾各 4 行，展开上限 400 行）、彩色 Diff 审阅视图（窄终端去掉背景色）、流式 token 合帧与相同帧去重、Windows/macOS/Linux 文本剪贴板回退与粘贴归一化（CRLF/NUL/括号标记）、多行输入 Home/End 行感知、窄终端 20 列下限与紧凑团队面板。
    3. **自举验证（已完成）**：建立“日常使用 Forge 开发与重构 Forge 自身”的工作流，把真实卡点沉淀为离线守卫回归与 `realworld` 用例；见 [self-bootstrap.md](self-bootstrap.md)。
  - **实施记录（P2-3e）**：基于合并 `main`（`a314ab7`）重新测量行数；新增自举工作流文档；在 `internal/eval/realworld.go` 增加 3 个离线回归：`regression-ptc-thenable-timeout`（thenable 死循环必须被超时中断）、`regression-windows-msys-launcher`（Git Bash 启动器必须按 MSYS 识别并降级）、`regression-memory-secret-redaction`（记忆内容脱敏、密钥证据条目丢弃），`go test ./internal/eval` 可离线运行。roadmap/README/CHANGELOG 与 PTC、Memory v2、Goal/ask_user、沙箱、浏览器、搜索文档一并统一。


**P2 验收标准（DoD）**：
- Linux 无 `bwrap` 环境具备真实 Landlock 文件隔离；
- 浏览器工具可在单次调用内完成登录前页面交互、等待异步渲染并提取结构化数据；
- 核心单文件代码行数回归合理区间（核心编排文件均控制在 400–600 行以内），TUI 日常自举编码流畅稳定。

**当前状态**：Landlock 文件隔离已落地（UDP 边界见上）；浏览器程序化与密码脱敏已完成；编排文件拆分完成，按合并后 `main` 实测：`engine.go` 499、`engine_loop.go` 535、`engine_goal.go` 500、`engine_compact.go` 460、`engine_subagent.go` 395，`registry.go` 252、`registry_exec.go` 448 为 registry 族最大，`cli.go` 153、`cli_slash_session.go` 389 为 cli 族最大，`cmd/forge/main.go` 125、`main_flags.go` 468 为 cmd 族最大，均在 400–600 行目标内或以下；TUI 手感打磨见 `de215bd`（M14）。因此 P2-3 三项全部勾选。

---

## 四、里程碑总览检查表

| 阶段 | 状态 | 周期建议 | 核心交付物 | 关键验收指标 |
| --- | --- | --- | --- | --- |
| **P0 止血收敛** | 已完成（4/4） | 第 1 周 | `run_code` 安全对齐、流式单测修绿、`tool_search` 同回合生效、多源 `web_search`、仓库清理 | `go test ./... -count=1` 全绿；无虚假安全声明 |
| **P1 能力跃升** | 已完成（4/4；真实基线已产出，套件饱和；PTC 效果待调优） | 第 2–4 周 | `realworld` 评测套件、纯 Go 真 PTC 沙箱、Memory v2 异步抽取整合、证据驱动 Goal + `ask_user` | 真实仓库基准上线且指标可对比（10/10 已饱和）；PTC 零 CGO 跑通 |
| **P2 加固精进** | 已完成（3/3） | 第 5–8 周 | Landlock/Windows 隔离补齐、Browser `observe`/`ref`/多步脚本、核心代码拆分与 TUI 手感优化 | 跨平台沙箱状态透明；核心文件解耦；自举开发流畅 |

---

## 五、v0.8 收尾核对（2026-12-12）

### 已勾选项与证据

| 项 | 状态 | 证据 |
| --- | --- | --- |
| P0-1 `run_code` 安全边界 | 完成 | `internal/tools/run_code.go` 按 `SandboxPlan` 分支生成描述；`run_code_test.go` / `shell_sandbox_test.go` |
| P0-2 流式超时 | 完成 | `go test ./internal/config -run TestIdleStreamTimesOut -count=3` 通过 |
| P0-3 `tool_search` 同回合 | 完成 | `internal/runtime/engine.go` 动态 schema 重新发布；`engine_tool_search_test.go` |
| P0-4 仓库卫生 + 多源搜索 | 完成 | `.gitignore` 屏蔽根产物；`internal/tools/web_search.go` 后端链 + 降级单测 |
| P1-1 `realworld` 评测 | 完成（基线已产出，套件饱和） | 10 个多文件用例 + 指标 + `--eval-compare`；真实基线 10/10（2026-12-12），见 [eval-baselines/realworld-2026-12-12.md](eval-baselines/realworld-2026-12-12.md) |
| P1-2 纯 Go PTC | 完成（效果待调优） | `internal/ptc`（goja、零 CGO）、`run_code.go` JS 主路径；`go test ./internal/ptc` 通过；M17 死锁修复 `35ef7f5`；同题 A/B 往返未下降（37 vs 35） |
| P1-3 Memory v2 | 完成 | `internal/session/memory_llm.go` 四类/证据/作用域/脱敏/整合；`memory_v2_test.go` |
| P1-4 Goal + `ask_user` | 完成 | `internal/runtime/engine.go` 证据审计、预算、三连阻塞；TUI/CLI/RPC 对齐 |
| P2-1 跨平台沙箱 | 完成（有边界） | Landlock 包装层、Windows 受限令牌与 MSYS 降级、TUI 状态标签 |
| P2-2 浏览器程序化 | 完成 | `internal/browser/observe.go` / `program.go`，`observe_test.go` / `program_test.go` |
| P2-3 模块化拆分 | 完成 | `c1caf02`（engine 2323→499）、`064dad1`（registry 1507→252）、`1d1dd97`/`b9376fc`（cli 1644→153、main 1413→125）；行数见上 |
| P2-3 TUI 手感 | 完成 | TUI 打磨提交 `de215bd`（M14，合并 `f960490`）：折叠、Diff 审阅、合帧、粘贴归一化 |
| P2-3 自举验证 | 完成 | `docs/self-bootstrap.md` + 3 个 `RealworldRegression` |

### 本次验证命令

```bash
go test ./internal/eval ./internal/i18n -count=1
go test ./internal/eval -run TestRealworldRegressionSuite -count=1 -v
go test ./internal/ptc ./internal/session -count=1
go test ./internal/config -run TestIdleStreamTimesOut -count=3
go vet ./...
go build ./...
```

### 未闭环风险

| 风险 | 影响 | 处理 |
| --- | --- | --- |
| `realworld` 套件对当前模型饱和 | 10/10、零截断后 Pass@1 不再提供回归信号 | 补充更难用例与更多样本；暂以错误率/重复读/tokens 观察，见 [eval.md](eval.md) |
| PTC 同题未减少往返 | 37 vs 35 次调用，错误率、重复读率与 tokens 上升，P1 DoD 未达标 | prompt/工具描述引导批量检索，扩到多题并重复采样，区分脚本调用与桥接工具调用 |
| Windows 无读隔离与网络隔离 | `run_code` 宿主解释器可读工作区外文件、可联网；受限令牌只隔离写入 | 每次调用强制人工审批；`approval=never`/`--yes` 直接拒绝；边界写入 [sandbox.md](sandbox.md) |
| Windows `Everyone` 可写目录 | 写入受限令牌无法撤销 Everyone 写权限 | 作为平台 ACL 边界明示，不作为完整写隔离宣传 |
| Landlock 无 UDP 限制 | 断网承诺不完整，DNS/QUIC 仍可用 | 不标 `net-off`；断网请求保留人工审批 |
| `tui/app.go` 仍为 1539 行 | TUI 聚合层未被拆分，但与编排逻辑解耦；手感打磨已完成 | 若后续继续膨胀，再按 screen/state 拆分 |
| 全仓 `go test ./...` 受外部条件影响 | 不能作为本机唯一绿灯判据 | 以 CI、分包含集与 `--eval` 门禁组合验证 |

### 文档一致性

本次同步的入口：`docs/README.md`、`docs/index.md`、`docs/security.md`、`docs/eval.md`、`docs/roadmap-v0.8-plan.md`，以及新增的 `docs/run-code.md`、`docs/memory.md`、`docs/goal.md`、`docs/sandbox.md`、`docs/web-search.md`、`docs/self-bootstrap.md`、`docs/eval-baselines/`（真实模型基线 JSON 与 Markdown）。`docs/browser.md` 的 observe/ref/program 内容来自 main `315bff8`，本次仅核对未改动。文档中的默认值、限制与降级条件均以当前实现为准。
