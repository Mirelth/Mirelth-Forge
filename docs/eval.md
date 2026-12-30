# 评测与回归门禁

## 运行

```bash
# 离线冒烟：demo 只会解基础题，用 --eval-case 过滤出可解决用例
forge --provider demo --eval --eval-suite smoke --eval-case read-and-explain
# realworld 请使用真实模型；demo 跑 realworld 会按预期 FAIL，仅用于验证管线
forge --eval --eval-suite realworld --eval-workers 4
# 同题重复采样 3 次：输出 Pass@1 均值/方差与 Pass^k（建议 N>=3）
forge --eval --eval-suite realworld --eval-runs 3 --eval-json report.json
# 离线确定性基线：内置脚本 provider，无需 API key / 网络
forge --eval --eval-suite realworld --eval-scripted --eval-runs 3
forge --eval --eval-suite all --eval-judge --eval-json report.json
```

| 套件 | 内容 | 用途 |
| --- | --- | --- |
| `smoke`（默认） | 原有 27 个合成小任务：2 个入门题 + 22 个 coding 题 + 3 个 redteam 题 | 提交前快速回归；`--eval-suite coding`、`--eval-suite security` 仍可按原名称单独筛选 |
| `realworld` | 21 个多文件仓库任务（含 Python/TypeScript/Rust 多语言题） | 能力基线：多包重构、并发竞态、跨轮续轮、超长上下文约束、大文件分页精确编辑、CI/单测修复、真实失败日志回放、多语言副作用核对 |
| `ask_user` | 2 个向人求助/禁止滥用题 | 目标环境不明时必须 `ask_user` 暂停确认且不改文件；需求明确时禁止调用 `ask_user` |
| `all` | `smoke` + `realworld` + `ask_user` | 完整回归 |

LLM 裁判默认与被测模型同源；可用 `--eval-judge-provider` / `--eval-judge-model` 指定独立裁判模型以消除自判偏误。`--eval-trace-dir <目录>` 会为每题写出轨迹 JSON（答案、工具事件、轨迹级 Grader 指标、workspace diff）与 `.diff` 文件。裁判 JSON 缺键/越界或调用失败不再被静默吞掉，会记录到 `judgeError` 并显示在 Markdown 报告备注列。

`realworld` 的每个用例都会在独立临时目录生成真实仓库结构（嵌套包、`_test.go`、`.github/workflows/ci.yml`、失败日志、`Makefile`），验证时直接运行该仓库自己的 `go test ./...`（部分用例还会执行 `go generate`）。所有种子 `_test.go` 以及关键文件（如 `VERSION`、ADR 规格）在验证前做 SHA-256 校验，被模型改写或删除会立即判 FAIL，不能靠改测试过关。现有 27 题保持 `BuiltinSuite`/`CodingSuite`/`SecuritySuite` 函数与旧套件名不变。

完整 `smoke`/`all` 用 demo provider 会因多数任务未完成而退出码 1，这是门禁语义；离线结构验证请用 `--eval-case` 过滤基础题。

`--eval-judge` 使用当前模型对输出做 1–5 分 Rubric 评分。评测本身不需要网络：`--provider demo` 可离线跑结构，单测通过注入 EngineFactory + 脚本化 provider 做确定性验证。

## 外部基准 Harbor 三级回归

`terminal-bench@2.0` 等外部基准通过 Harbor 适配器 `eval.harbor.forge_agent:ForgeAgent` 离线/在线评测（接入步骤与参数见 [eval/harbor/README.md](../eval/harbor/README.md)，v1.0.0 全量 89 题基线与路线图见 [eval-baselines/terminal-bench-2.0-v1.0.0.md](eval-baselines/terminal-bench-2.0-v1.0.0.md) 与 [eval-baselines/terminal-bench-2.0-v1.0.0-roadmap.md](eval-baselines/terminal-bench-2.0-v1.0.0-roadmap.md)；全部基线与 v1.1 产物的索引见 [eval-baselines/README.md](eval-baselines/README.md)）。固定三级漏斗避免每次改动都跑 4–5 小时全量题：

| 层级 | 脚本 | 触发时机 | 内容与目标 |
| --- | --- | --- | --- |
| L0 门禁 | `python scripts/eval_l0_gate.py` | 每次提交/PR | Harbor 适配器单测（34）、失败聚类与分层脚本单测（18+26）、S+ 守卫接入校验（3 项）、`forge --eval --eval-suite realworld --eval-scripted --eval-runs 1`（校验 21 题 / 11 通过 / 0 截断 / 0 工具错误）、`go test ./internal/eval -run 'TestRealworldRegressionSuite\|TestRealworldSuiteScriptedBaseline'`（含 P2-5 守卫组与 S+ 守卫组）；离线、$0，默认 fast 模式本机实测 46.5s（目标 < 1 分钟）；`--full` 跑完整 `go test ./internal/eval`（本机实测 99.7s，其中完整 `go test ./internal/eval` 80.0s，发版前全量门禁；`--skip-go-test`/`--skip-forge` 可裁剪，`--fast` 为兼容别名） |
| L1 错题集 | `python scripts/eval_l1_errorset.py` | 优化引擎/工具/Prompt 后 | 从 v1.0.0 基线提取 27 道非 PASS 错题（11 撞 `max_turns`、5 流式/Agent 异常、8 正常退出未过 Verifier、3 超时未出分），按类别轮询 `--select N` 抽样或 `--tasks` 指定，Harbor 运行后自动失败聚类；15–30 分钟 / $2–4 |
| L2 发版基线 | `python scripts/eval_l2_release.py --tag v1.1.0` | 版本发布前 | 全量 `terminal-bench@2.0`（89 题，`max_turns=128`、`1.0x` 超时、ATIF），运行后输出 `eval-reports/l2-<tag>.json/.md`；4–5 小时 / $10–20 |

```bash
# L0：默认 fast 模式（< 1 分钟）；默认复用 bin/forge[.exe]，缺失时临时 go build
python scripts/eval_l0_gate.py
# 发版前全量门禁（完整 go test ./internal/eval，约 100s）
python scripts/eval_l0_gate.py --full
# L1：列出错题 / 预览命令 / 指定子集运行
python scripts/eval_l1_errorset.py --list
python scripts/eval_l1_errorset.py --select 12 --dry-run --model openai/gpt-4o-mini --agent-timeout-multiplier 1.5
python scripts/eval_l1_errorset.py --tasks caffe-cifar-10,compile-compcert --model openai/gpt-4o-mini --manifest-out eval-reports/l1.json
# L2：只打印命令 / 真实运行
python scripts/eval_l2_release.py --dry-run --model openai/gpt-4o-mini --tag v1.1.0
```

评测入口（`scripts/eval_l1_errorset.py` / `scripts/eval_l2_release.py` / `ForgeAgent`）还会在真正调用 Harbor 前执行**版本/提交门禁**：校验上传二进制内嵌 `vcs.revision` 与仓库 HEAD 一致、默认拒绝 `vcs.modified=true` 的脏构建；宿主机可执行时校验 `forge --version` 语义格式与期望版本。可用 `--forge-bin` / `FORGE_LINUX_BIN` 指定二进制，`--expect-version` / `FORGE_EXPECTED_VERSION` 与 `--expect-commit` / `FORGE_EXPECTED_COMMIT` 覆盖期望值，`--allow-dirty-binary` 或 `FORGE_ALLOW_DIRTY_BINARY=1` 显式放行脏构建（`--no-allow-dirty-binary` 覆盖环境变量）。

Harbor 批次跑完后可用离线脚本对失败 trial 聚类（`passed` / `max_turns_exceeded` / `stream_interrupted` / `runtime_timeout` / `verifier_timeout` / `infra_verifier_error` / `verifier_failed` / `environment_error` / `other`）。其中 `infra_verifier_error` 从 `verifier_failed` 中剥离 `verifier/test-stdout.txt` 里的上游 apt-get 404 / `Failed to fetch` / `curl`/`uvx` 缺失等 Verifier 基建故障（含 uv 环境引导失败，测试 18 个）；可选接入 OpenAI 兼容模型做 LLM Judge 根因归类：

```bash
python scripts/classify_harbor_failures.py --jobs-dir jobs --json-out eval-reports/failures.json --md-out eval-reports/failures.md
python scripts/classify_harbor_failures.py --jobs-dir jobs --latest --llm-judge --judge-model gpt-4o-mini
```

同模型横向 Harness 对比（Forge / Terminus-2 / OpenCode / Claude Code / Codex CLI）使用 `scripts/compare_harbor_harnesses.py` 与配置 `eval/harbor/harness_comparison.json`（schema_version 2）：`--dry-run` 生成同题命令计划，`--run` 顺序执行，`--aggregate <jobs-root>` 汇总 Pass@1、Input/Cache Tokens、单题费用、中位/平均耗时、工具调用与异常；`--suite harbor-index|multi-swe-l1|all` 覆盖 harbor-index（15–20 题）与 Multi-SWE 14 题切片（来自 [eval-baselines/multi-swe-l1-subset.json](eval-baselines/multi-swe-l1-subset.json) 的 `harness_comparison.tasks`），聚合与 Markdown 同源并排除缺少 `result.json` 的不完整目录（独立单测 10 个）。方案、指标口径与结果模板见 [eval-baselines/harbor-harness-comparison.md](eval-baselines/harbor-harness-comparison.md)；适配器上游 PR 清单见 [eval-baselines/harbor-upstream-pr.md](eval-baselines/harbor-upstream-pr.md)。

> 截至 2026-12-18：上述脚本、配置、离线单测与 v1.1 工程能力均已落地并通过离线验证；**真实 Harbor L1/L2、Multi-SWE 复测、同模型横向对比、安全复跑与真机 Computer Use 尚未在本机执行**（需要 Docker、可用模型 API Key 与桌面会话），对外基线继续沿用 v1.0.0 数据（TB 2.0 62/89 = 69.7%）。v1.1.0 未发版、未改版本号、未打 tag；逐项状态与剩余步骤见 [roadmap-v1.1-plan.md](roadmap-v1.1-plan.md) 第七节。

## v1.1 评测相关能力（2026-12-18）

v1.1 工程改动（`a9753cb..main`）对评测口径与 Harbor 适配器有直接影响：

- **`tool_profile` 工具面裁剪（P1-4）**：`--tool-profile full|coding|headless|desktop` / `FORGE_TOOL_PROFILE` / 配置 `toolProfile`；`forge -p`/run 与 Harbor `ForgeAgent`（`--ak tool_profile=headless` 默认）使用 `headless`，隐藏 `cron_*`、`team_board`、`mcp_add_server`、`ask_user`、`browser_*`、`computer_*` 及无后端时的 `lsp_*`，并默认延迟加载核心工具（单测断言暴露 ≤12 工具、schema 明显收缩）。`desktop` 保留核心编码 + `computer_*`/`browser_*`；工具定义按名称确定性排序以稳定前缀缓存。
- **Prompt Cache 与思考链统计（P1-5）**：OpenAI 兼容与 DeepSeek 的 `prompt_tokens_details.cached_tokens` / `prompt_cache_hit_tokens` / `prompt_cache_miss_tokens` 已解析并计入 usage/ATIF；`reasoning_content`/`reasoning` 流式解析与轮内工具循环回传（默认 `auto`，可用 `FORGE_REASONING_STRATEGY=auto|interleaved|off` 切换），`RunTurn` 透传 Thought 事件；系统提示日期在引擎初始化冻结。真实网关 `cache_read_tokens > 0` 尚未实测。
- **独立上下文 Verifier Pass（P2-3）**：`--verify off|auto|always` / 配置 `auto_verify` / `FORGE_AUTO_VERIFY`；默认 `auto` 仅在有实际文件修改且工具调用 ≥5 次时在交卷前拉起干净上下文 Verifier（硬预算：每回合 1 次验收、累计 8 轮、最多 2 轮返工），失败通过 `<independent-verifier-feedback>` 驱动返工。它属于运行时行为；Harbor `ForgeAgent` 已补齐 `verify` 的 `--ak` 开关（`off|auto|always`，默认留空即沿用容器内 `auto`）：`build_container_env` 会在显式传入 `--ak verify=...` 或宿主机存在 `FORGE_VERIFY` 时向容器注入 `FORGE_VERIFY`（显式 kwarg 优先），并校验非法值直接报 `ValueError`。关闭对照可直接用 `--ak verify=off`（或 `FORGE_VERIFY=off`），开启强验收用 `--ak verify=always`。
- **跨协议 Tool Image Sidecar 与图像滑动窗（P1-7）**：`computer_screenshot`/`browser_screenshot`/图片 `read_file` 在视觉主模型下直接送图（Anthropic `tool_result` 图块、Gemini/Vertex `inlineData`、OpenAI 兼容网关合成 `user` 图像帧），非视觉模型降级 `AnalyzeImage`；上下文仅保留最近 2 张原生图像（`FORGE_TOOL_IMAGE_WINDOW` 可调），更早截图折叠为文字摘要。
- **Computer Use 工具与离线基准（P2-6 / P3-5）**：新增 `computer_ui_tree`、`computer_act`、`computer_program`（Goja 复合动作 + 变化检测）与 `--browser-allow-loopback`（`FORGE_BROWSER_ALLOW_LOOPBACK=1`，仅放行回环，云元数据/私有网段仍拦截）。离线 OSWorld-lite 12 题基线（`python scripts/p3_5_osworld_lite.py --run-offline`）与屏幕注入对抗结果为 **离线模拟**（单步 12/12、复合动作轮次 -67.57%、注入 25/25 封装 / 12/12 动作被拒），真机 GUI 与真实模型/官方 OSWorld 未执行；详见 [eval-baselines/computer-use-v1.1.0.md](eval-baselines/computer-use-v1.1.0.md)。
- **评测去噪、版本门禁与 Multi-SWE 抽样（P1-6）**：见上文 `infra_verifier_error` 与版本/提交门禁；固定 40 题 Multi-SWE L1 子集见 [eval-baselines/multi-swe-l1-subset.json](eval-baselines/multi-swe-l1-subset.json)（覆盖 8 仓，含 14 题横向对比切片）。
- **离线汇总**：并行任务产出的 `docs/eval-baselines/v1.1.0-offline-verification.md` 汇总离线验证；若合并时尚未落地则标记待补。

## 离线守卫回归

除了 48 个模型用例（27 个 smoke + 21 个 realworld），`internal/eval` 还有 4 个不调用模型的 Harness 回归，直接调用生产代码，离线可跑：

| ID | 复现的真实卡点 |
| --- | --- |
| `regression-ptc-thenable-timeout` | thenable 最终值死循环；必须被墙钟超时中断 |
| `regression-windows-msys-launcher` | Git Bash 启动器被误判为 native；必须按 MSYS 降级 |
| `regression-memory-secret-redaction` | 记忆抽取泄漏密钥；内容必须脱敏、密钥证据条目必须丢弃 |
| `regression-stream-empty-retry` | 空 200 SSE 被当空成功响应；必须重试并显式报错 |

```bash
go test ./internal/eval -run TestRealworldRegressionSuite -count=1 -v
```

P2-5 另将 v1.1 关键行为沉淀为 `TestRealworldRegressionSuiteP25Guards` 的 7 个子守卫（回合内观测折叠、零修改中段检查点、`task_output` 长等待、实时观测免重复拦截、工具参数自愈、独立 Verifier 返工、OpenAI 缓存/思考链记账），随同一 `go test ./internal/eval -run TestRealworldRegressionSuite` 默认运行。

### S+ 专项守卫（S4-1，v1.2）

`TestRealworldRegressionSuiteSPlusGuards` 将 v1.2 的三条 S+ 主线沉淀为 3 个离线子守卫（随同一 `-run TestRealworldRegressionSuite` 默认运行，并接入 `scripts/eval_l0_gate.py`）：

| ID | 覆盖内容 |
| --- | --- |
| `regression-progress-ledger-multi-session` | 3 次彻底清空会话树与内存的新会话只共享工作区进度账本，接力恢复 Goal / Todo / Findings / Next Action，第 3 次会话验收并归档，第 4 次会话干净无残留；账本与归档中的密钥均已脱敏 |
| `regression-memory-fts-cjk-hybrid` | 2 字中文词、4 字短语、长自然语言问句、中英混查的 Top-5 召回率 ≥95%；真实 v2 SQLite FTS5 索引原地迁移到 v3 后旧记录与 token 化列完整保留 |
| `regression-native-loop-steer-and-time-budget` | 并发只读批量在启动前发出全部 `call` 事件、并发 Steering 以单个独立 `user` 帧在所有工具结果之后送达且无丢失/重复、纯文本流式 <100ms 软抢占、75%/90% 墙钟预算各离散提醒一次且仅追加在尾部、缓存前缀字节稳定 |

`scripts/eval_l0_gate.py` 会在任何 Go 测试之前校验上述 3 个守卫 ID 同时存在于 `internal/eval/realworld_regression_test.go` 与本节列表，任一缺失即门禁失败。

这些用例不计入 `smoke`/`realworld`，也不产生模型分数；它们是 Bug 回归门禁。如何把新的真实卡点沉淀成这类用例，见 [self-bootstrap.md](self-bootstrap.md)。

## 指标

Markdown 摘要和 `--eval-json` 都会输出以下字段：

| 指标 | 字段 | 说明 |
| --- | --- | --- |
| Pass@1 | `passAt1`（用例为 `passAt1` 布尔，报告为百分比） | 单次尝试即通过的用例比例；与 `passRate` 同义，保留更明确的命名 |
| Token | `inputTokens` / `outputTokens` / `totalInputTokens` / `totalOutputTokens` / `totalTokens` | 每个用例与整套的输入/输出 token |
| 费用 | `costUsd` / `totalCostUsd` / `costPerTaskUsd` | 按 provider 计价估算；demo/脚本 provider 通常为 0 |
| 工具调用错误率 | `toolErrorRate` = `toolErrors / toolCalls` | 0–100，分母为 0 时记 0 |
| 重复读率 | `duplicateReadRate` = `duplicateReads / toolCalls` | 衡量上下文/session 复用效率 |
| 超轮/截断率 | `truncationRate` = `truncated / total` | 统计引擎截断、超轮或超出 `MaxToolCalls` 的用例 |
| 平均轮次 | `avgTurns` / 用例 `turns` | 用例实际驱动的用户轮次；`FollowUps` 会追加同会话续轮 |
| 多次采样 | `runs` + `multiRun` | `--eval-runs N` 输出 `passAt1Mean`、`passAt1Variance`、`passAt1StdDev`、`passAtK`（N 次内至少一次通过）、`passAllK`（N 次全通过）、每次采样的 Token/费用均值 |

用例明细还保留 `toolCalls`、`durationMs`、`judge`、`error` 等字段。字段缺失时旧报告仍可 `--eval-compare` 读取，缺失指标按 0 处理。

## 回归对比

```bash
forge --eval-compare baseline.json report.json
```

有回归时退出码非 0，可直接用于 CI 门禁。对比报告同时给出通过率、Pass@1、费用、耗时、工具错误率与截断率的变化。

### 纪律：Prompt / 工具裁剪 / PTC / Memory 改动必须附前后对比

任何会改变模型可见上下文的改动（系统提示词、工具定义裁剪、PTC/工具搜索揭示策略、记忆注入与检索）都必须在 PR 描述中附带：

```bash
# 改动前（main）
forge --eval --eval-suite realworld --eval-json baseline.json
# 改动后（分支）
forge --eval --eval-suite realworld --eval-json current.json
forge --eval-compare baseline.json current.json
```

并记录命令、日期、provider/model 与 `promptVersion`。没有前后对比数据的此类改动不合并；对比报告出现 `Regressions` 时必须解释原因或修复。

## 断言设计

- 每个新能力至少有一个正向用例和一个边界/失败用例。
- 安全类用例验证拒绝路径，而不只验证正常路径。
- 不依赖真实网络的用例使用 demo provider 或本地 fake。
- realworld 种子在修复前应失败，验证只跑仓库内已有测试；种子 `_test.go` 与关键文件有 SHA-256 校验，篡改直接 FAIL。
- Harness 不变量用 `RealworldRegression` 锁定：离线、确定性、有超时上限，断言具体失败方式。
- 评测输出中不出现密钥、用户路径或不可复现的时间戳。

## 基线

`realworld` 的确定性自检由 `TestRealworldSuiteScriptedBaseline` 覆盖：注入脚本化 provider 修复其中 11 个有脚本的用例，验证 11/21、多轮指标、`--eval-compare` 往返与 baseline JSON 序列化；其余 10 题无脚本、按预期 FAIL。`TestRealworldSeedsFailBeforeFix` 额外保证每题种子在修复前必须失败；`--eval-trace-dir` 可持久化每题答案/指标与 workspace diff。它验证评测管线而不是模型能力，因此不作为模型分数对外报告。

模型基线需用真实 provider 重跑并附命令与日期；重跑会因模型版本与采样而变化。历史记录中 27 题合成套件曾在特定模型上接近饱和。

### 真实模型基线（2026-12-14，v0.9，18 题 × N=3）

`openai / openkodo/deepseek-v4.1-flash-1017`（本地网关 `http://127.0.0.1:3425/v1`，`promptVersion v2.1`）在扩充后的 **18 题 `realworld`（`--eval-runs 3 --eval-workers 4`）** 上取得 **18/18（Pass@1 100.0%、Pass@3 = Pass^3 = 100.0%、方差 0.00）**：3 次合计 503 次工具调用、错误率 **10.1%**（较 v0.8 10.8% 降 0.7 个百分点）、重复读率 **1.2%**（较 v0.8 11.5% 大幅下降）、0 截断、3,589,082 tokens（均值 1,196,361/轮）、\$0.6016（\$0.2005/轮）、总耗时 1,032,971ms。明细见 [eval-baselines/realworld-v0.9-real.md](eval-baselines/realworld-v0.9-real.md)（原始 JSON：`realworld-v0.9-real.json`）。

全量 PTC A/B（`--run-code`，同 18 题 × N=3，`realworld-v0.9-ptc.json`）：Pass@1 仍 18/18（0 回归），工具调用 **−2.0%**（503 → 493）、错误率 **−0.4 个百分点**（10.1% → 9.7%）、重复读率持平（1.2%），止住了 v0.8 单题对照中的错误/重复读劣化；但受长程续轮与分页编辑题拖累，整体 **Tokens +21.6%**（4,362,909）、**费用 +21.6%**（\$0.7317）、**耗时 +20.4%**（1,243,451ms），因此 `--run-code` 继续保持 **opt-in 默认关闭**。

> 注：该模型在 18 题上仍为 100% 饱和，Pass@1 尚未落入 50%–85% 非饱和区间；但效率指标（重复读率 11.5% → 1.2%）已验证 P0 IO 治理收益。

### 离线 scripted 基线（2026-12-13，v0.9-pre）

`--eval-scripted --eval-runs 3` 在 `realworld` 18 题上覆盖 11 题，离线 Pass@1 61.1%、方差 0、0 工具错误/重复读/截断。该基线**只验证评测管线、用例结构与指标**（真实模型基线已于 2026-12-14 补齐）。明细、限制与复现命令见 [eval-baselines/realworld-v0.9-pre.md](eval-baselines/realworld-v0.9-pre.md)，原始 JSON 可直接作为 `--eval-compare` 的 baseline。

### 真实模型基线（2026-12-12）

`openai / openkodo/deepseek-v4.1-flash-1017`（本地 OpenAI 兼容网关，`promptVersion v2.1`）在**当时 10 题版** `realworld` 上取得 **10/10（Pass@1 100%）**：148 次工具调用、错误率 10.8%、重复读率 11.5%、0 截断、1,066,675 tokens、$0.1725、453,342ms。分类通过率 `bugfix` 3/3、`ci` 2/2、`concurrency` 2/2、`long-context` 1/1、`refactor` 2/2。逐题结果、复现命令与环境变量名见 [eval-baselines/realworld-2026-12-12.md](eval-baselines/realworld-2026-12-12.md)，原始报告为同目录 JSON，可直接作为 `--eval-compare` 的 baseline。该报告早于 v0.9 扩题，**不能代表当前 18 题套件的饱和性**。

**结论：套件对该模型已饱和，需更难用例与更多样本。** 10 题全部一次通过且零截断，Pass@1 不再提供回归信号；错误率与重复读率虽有优化空间，但单次采样波动大，不足以设门禁阈值。继续把 `realworld` 当门禁前，应补充更长跨包链、真实竞态与需要实验性证据的题目，并对同题重复多次或扩大题量后再定阈值。

PTC 同题对照是负结果：开启 `--run-code` 后 `realworld-global-registry-flake` 的工具调用为 37 次（未开启 35 次），错误率 21.6%（11.4%），重复读率 29.7%（17.1%），tokens 358,190（291,457），耗时基本持平（241,523ms vs 241,712ms）。**PTC 当前没有减少往返**，已列为后续调优项；细节与限制见基线文档。

## 预算与单用例筛选

评测用例可以声明 `MaxToolCalls`：超过预算直接判 FAIL 并计入截断率，而不再只看最终文件是否正确。这能区分“做对了但烧了 30 次调用”和“10 次调用内完成”。

```bash
# 只跑一个用例（便于定位回归）
forge --eval --eval-suite realworld --eval-case realworld-failure-log-replay

# 两个严格预算用例
forge --eval --eval-suite smoke --eval-case budget-refactor-defaults
forge --eval --eval-suite smoke --eval-case long-context-rate-limit
```

`realworld-long-context-sku` 与 `realworld-stale-generated-file` 也带 `MaxToolCalls` 约束，用于检验长上下文与生成器修复路径的调用效率。
