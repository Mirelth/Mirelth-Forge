# Forge v1.3 全面追平旗舰实施计划（6 大维度 × 5 波落地）

> **文档元信息**
> - **基线时间**：2026-12-27
> - **代码基线**：`v1.2` 代码态（已完成 `roadmap-v1.2-splus-plan.md` `S1-1`～`S4-1`，Colony 子代理已默认接入 `config.NativeToolStreamer`，`<workspace-progress-resume>` 已在 `native` 模式下自动 reveal `progress_note`；`CGO_ENABLED=0 go vet ./...`、`go build ./...` 与 `python scripts/eval_l0_gate.py` 全绿）
> - **对标对象**：Claude Code、OMP（oh-my-pi）、OpenCode、Pi（pi-coding-agent）
> - **文档目标**：针对「执行内核与流式控制、工具发现与缓存策略、编辑与代码理解、记忆与跨会话续接、多智能体与交接、公开基准与社区背书」6 大维度，精确到源码文件与验收标准，按 **5 个波次（14 个交付包）** 推进落地。

---

## 一、现状与差距总览

| 维度 | v1.2 基线状态 | 对标核心差距 | v1.3 交付包 |
| :--- | :--- | :--- | :--- |
| **二进制与发版卫生** | Windows 裁剪后 37.13 MB；Linux 构建脚本未加 `-ldflags "-s -w"`（51.27 MB）；`go list -deps` 553 包（`grpc` 64 / `Mirelth-Synth` 60 / `wazero` 31 / `pgx` 12） | Harbor 容器镜像拉取体积偏大；上游 Synth 存储依赖待拆 | `V13-1`、`V13-14` |
| **执行内核与流式控制** | 单流 `NativeToolStreamer` + 并发只读实时事件 + Steering 独立 `user` 帧 + 墙钟时间预算 | Anthropic 未透传原生 `thinking`/`interleaved-thinking`；OpenAI 未接 `/v1/responses`；无增量 `ToolCallDelta` 与 `bash` 实时输出流 | `V13-2`、`V13-7`、`V13-8`、`V13-9` |
| **工具发现与缓存策略** | 12 核心延迟加载 + 中英双语加权 `tool_search` + `native`/`proxy` 双模式 | OpenAI/Azure 未传 `prompt_cache_key`；Anthropic 未透传 `defer_loading`；TUI/Eval 缺实时 Cache Hit% 告警 | `V13-3`、`V13-7`、`V13-10` |
| **编辑与代码理解** | `edit_file` + `apply_patch` + `batch_read` + `repo_map` + 4 项只读常驻 LSP | 缺原子 `multi_edit`；缺 Hashline 行锚点编辑（OMP 核心优势）；LSP 缺 `workspace_symbol`/`rename`/`code_action` | `V13-4`、`V13-5`、`V13-6` |
| **记忆与跨会话续接** | Workspace Progress Ledger 五段式 SSOT + SQLite FTS5 v3 中英混合分词 | 纯词法匹配无语义重排；普通回合改文件未自动轻量登记账本；缺跨会话全文 transcript 搜索 | `V13-11`、`V13-12` |
| **多智能体与交接** | Colony Worktree + DAG + Reviewer 门禁 + `/colony retry` + 默认单流 | fire-and-wait 无双向消息队列；TUI 无并发子代理实时抽屉；交接为单向 8 KiB Markdown 而非结构化 Bundle | `V13-13` |
| **公开基准与社区背书** | `tb2-18` 离线套件与 `harness-plan.json` 就绪；`v1.0.0` TB 2.0 为 69.7%（0 cache） | 缺少同模型多 Harness 实测表、v1.2 全量 `L2-89` 成绩单与对比图表/GIF | `V13-14` |

---

## 二、5 波实施计划

### Wave 1（P0 — 协议、缓存、原子多处编辑与产物瘦身）

| ID | 交付包 | 核心文件 | 验收标准 |
| :--- | :--- | :--- | :--- |
| `V13-1` | **Harbor Linux 静态二进制裁剪（`-ldflags "-s -w"`）** | `eval/harbor/build_linux_binary.ps1`、`eval/harbor/build_linux_binary.sh` | `bin/forge-linux-amd64` 从 51.27 MB 降至 ~37 MB |
| `V13-2` | **Anthropic Extended Thinking 与 Interleaved Thinking** | `internal/config/stream_anthropic.go`、`internal/config/stream_turn_test.go` | 开启思考时发送 `thinking.budget_tokens`、省略 `temperature`、有工具时带 `anthropic-beta: interleaved-thinking-2025-05-14`；关闭时不发且保留 `temperature` |
| `V13-3` | **OpenAI / Azure `prompt_cache_key`** | `internal/config/stream_openai.go`、`internal/config/stream_openai_test.go` | `openai`/`azure` 默认发送稳定 `forge-<hash16>`；第三方兼容端点默认不发；`FORGE_PROMPT_CACHE_KEY` 支持 `off` 与自定义覆盖 |
| `V13-4` | **原子 `multi_edit` 工具与全管道接线** | `internal/tools/fs_edit.go`、`registry_register.go`、`registry_approval.go`、`registry_exec.go`、`tool_search.go`、`internal/snapshot/snapshot.go`、`fs_edit_test.go` | 多处编辑全成才落盘；任一 hunk 失败零写入并标明 1-based 序号；支持审批 diff、快照、LSP 自动诊断、熔断提示与 `tool_search` 同义词命中（保持 12 核心工具不变） |

### Wave 2（P0 — 编辑精度与协议前沿）

| ID | 交付包 | 核心文件 | 验收标准 |
| :--- | :--- | :--- | :--- |
| `V13-5` | **Hashline 行锚点编辑模式（对齐 OMP）** | `internal/tools/fs.go`、`internal/tools/fs_edit.go` | 可选模式返回 `行号:短哈希`；按锚点替换消除长文件 `old_string` 失配与缩进漂移 |
| `V13-6` | **LSP 写/全局检索扩展** | `internal/tools/lsp_tools.go`、`internal/lsp/` | 新增 `lsp_workspace_symbol`、`lsp_rename`、`lsp_code_action`（写操作走完整审批与快照） |
| `V13-7` | **OpenAI Responses API + Anthropic 原生 `defer_loading`** | `internal/config/stream_responses.go`（新增）、`internal/config/stream_anthropic.go` | `/v1/responses` 流式与加密推理往返；Anthropic 端点支持原生 `defer_loading: true` 透传 |

### Wave 3（P0/P1 — 流式体验与缓存可观测）

| ID | 交付包 | 核心文件 | 验收标准 |
| :--- | :--- | :--- | :--- |
| `V13-8` | **增量 `ToolCallDelta` 预览** | `internal/config/stream_turn.go`、`internal/runtime/native_loop.go`、`internal/tui/` | 大 patch/文件写入期间 TUI 实时预览工具参数增量 |
| `V13-9` | **流式 `bash` 输出与命令中途取消纠偏** | `internal/tools/shell.go`、`internal/runtime/native_loop.go` | 长耗时命令实时吐出 stdout/stderr，取消后可立即接收下一条 Steering |
| `V13-10` | **TUI 状态栏与 Eval Cache Hit% 告警** | `internal/tui/`、`internal/eval/` | 显示实时缓存命中率与低于阈值告警 |

### Wave 4（P1 — 记忆增强与多智能体协同）

| ID | 交付包 | 核心文件 | 验收标准 |
| :--- | :--- | :--- | :--- |
| `V13-11` | **回合末改动文件自动登记账本 + 跨会话 transcript FTS 检索** | `internal/runtime/engine_progress.go`、`internal/session/` | 活跃账本存在时零 LLM 成本登记修改文件；可检索历史 `events.jsonl` |
| `V13-12` | **可选 Embedding 混合语义重排（opt-in，零 CGO）** | `internal/session/fts_memory.go` | 在 `FTS5 v3` 之上支持 API/本地向量重排，默认关闭不强绑依赖 |
| `V13-13` | **Colony 双向消息队列 + 结构化 Handoff Bundle + TUI 实时抽屉** | `internal/team/board.go`、`internal/runtime/handoff.go`、`internal/tui/` | 子代理与协调者双向收发消息；交接带 `diffStat`/`verifiedChecks`/`unresolved` |

### Wave 5（外部环境 — 公开实测与上游瘦身）

| ID | 交付包 | 核心产物 | 验收标准 |
| :--- | :--- | :--- | :--- |
| `V13-14` | **Harbor `tb2-18` 横向对比 + 全量 `L2-89` + 图表/GIF + 上游 Synth 依赖拆分** | `eval-reports/`、`docs/eval-baselines/`、`Mirelth-Synth` | 产出 Forge vs OpenCode/Codex/Terminus-2/Claude Code 实测对比表；二进制压降至 ~25–30 MB |

---

## 三、实施状态与验收清单

| ID | 状态 | 实测 / 单测证据 | 备注 |
| :--- | :---: | :--- | :--- |
| `V13-1` Harbor Linux 二进制裁剪 | `[x]` | `bin/forge-linux-amd64` 从 51.27 MB → **36.28 MB**（`-29.2%`） | `-ldflags "-s -w"` 已同步 `.ps1`/`.sh` |
| `V13-2` Anthropic Extended / Interleaved Thinking | `[x]` | `go test ./internal/config` 通过（`TestStreamTurnAnthropicExtendedAndInterleavedThinking`） | 含 `budget_tokens` clamping、省略 `temperature`、interleaved beta header |
| `V13-3` OpenAI / Azure `prompt_cache_key` | `[x]` | `go test ./internal/config` 通过（`TestOpenAIPromptCacheKey`） | 仅 `openai`/`azure` 默认启用；支持 `FORGE_PROMPT_CACHE_KEY` 开关/覆盖 |
| `V13-4` 原子 `multi_edit` 与全管道接线 | `[x]` | `go test ./internal/tools ./internal/snapshot` 通过（`TestMultiEditAtomicSuccessAndRollbackOnFailure`） | 含 diff/快照/LSP/熔断/同义词检索（保持 12 核心工具不变） |
| `V13-5` Hashline 行锚点编辑 | `[x]` | `go test ./internal/tools` 通过（`TestHashlineReadAndAnchoredEditAndMultiEdit` / `TestHashlineMultiEditRejectsOverlapAndMismatchAtomically`） | `read_file(hashlines=true)` + `edit_file`/`multi_edit` `start_anchor`/`end_anchor` |
| `V13-6` LSP `workspace_symbol`/`rename`/`code_action` | `[x]` | `go test ./internal/lsp ./internal/tools ./internal/snapshot` 通过（`TestApplyWorkspaceEditMultiFileAndReverseOrderAndCRLF` / `TestApplyWorkspaceEditRejectsOutOfWorkspacePath`） | 工作区越界 fail-closed + CRLF/编码保留 + 快照接线 |
| `V13-7` OpenAI Responses API + `defer_loading` | `[x]` | `go test ./internal/config` 通过（`TestOpenAIResponsesStreamTurnParsingAndCache` / `TestStreamTurnAnthropicDeferredToolsAndMergedBetas`） | `/v1/responses` 流式 + Anthropic beta header 合并 |
| `V13-8` 增量 `ToolCallDelta` 预览 | `[x]` | `go test ./internal/config ./internal/runtime` 通过（`TestLiveTurnStreamEmitsToolCallDeltaBeforeDone`） | `WithToolCallDeltas` opt-in，零破坏既有事件顺序 |
| `V13-9` 流式 `bash` 输出 + 中途取消纠偏 | `[x]` | `go test ./internal/runtime` 通过（`TestNativeLoopInterruptBashAndSteer`） | `InterruptToolAndSteer` + 串行 `bash` 可中断 |
| `V13-10` TUI / Eval Cache Hit% 告警 | `[x]` | `go test ./internal/tui` 通过（`TestFormatCacheBadge`） | 大提示词（≥8k）低于 30% 显示 `⚠` |
| `V13-11` 回合末自动登记 + transcript FTS | `[x]` | `go test ./internal/runtime ./internal/session` 通过（`TestProgressTurnEndAutoCheckpointsTouchedFiles` / `TestSearchSessionsBilingualTokenMatching`） | 活跃账本零 LLM 成本登记改动文件；中英混合 2-gram + 标识符完整保留 |
| `V13-12` 可选 Embedding 语义重排 | `[x]` | `go test ./internal/session` 通过（`TestCosineSimilarityAndHybridRerank` / `TestOpenAIMemoryEmbedderHTTP`） | 零 CGO，opt-in，失败自动无感回退 |
| `V13-13` Colony 双向消息 + 结构化 Handoff + TUI 抽屉 | `[x]` | `go test ./internal/team ./internal/runtime ./internal/tui` 通过（`TestBoardBidirectionalInbox` / `TestBuildTurnHandoffBundleAndRenderMarkdown` / `TestRenderColonyDrawer`） | 双向 `SendDirect`/`PollInbox` + `HandoffBundle` + `RenderColonyDrawer` |
| `V13-14` `tb2-18` / `L2-89` 实测 + Synth 依赖拆分 | `[ ]` | — | Wave 5（需 API Key / 上游仓） |
