# Harbor 同模型横向 Harness 对比（P3-1 离线套件与实测模板）

本文档说明如何在 **harbor-index（15–20 题）** 与 **Multi-SWE L1 固定子集** 两条赛道上，用**完全相同的模型、题集与超时口径**横向比较 Forge v1.1 与 Harbor 内置 Agent（OpenCode / Codex CLI / Terminus-2；Claude Code 可选），并给出可复现命令、指标口径、结果模板与已知限制。

> 状态（2026-12-30，M1-3）：离线对比套件已补齐——配置 `eval/harbor/harness_comparison.json`（schema_version 2）、脚本 `scripts/compare_harbor_harnesses.py`、独立离线单测 `scripts/test_compare_harbor_harnesses.py` 与 Multi-SWE 对比切片（`docs/eval-baselines/multi-swe-l1-subset.json` 的 `harness_comparison.tasks`）均已完成并通过离线验证；新增 `--emit-example` 离线合成示例（明确标注非真实成绩）、`--security-json/--require-security` 安全红线校验（InjecAgent 100/100、AgentDojo ≥86/97）、`cost_per_solved_task_usd`/`cache_read_tokens`/`cache_write_tokens`/`cache_hit_rate` 与共同题集交集/逐题胜负 Diff。**真实多 Harness 横向批次与安全线上复跑尚未执行**：本机没有 Docker 与可用的模型凭据，需在具备 Docker + 模型 API Key 的机器上按下文命令回填下方结果表与安全红线表；不得把离线模板或合成示例当作实测成绩。

## 1. 为什么要做同模型对比

Terminal-Bench 2.0 的单模型成绩能证明可用性，但无法回答“Forge 作为 Harness 是否比内置 Agent 更高效”。只有固定模型与题集、只更换 Harness，才能把差异归因到：

- 相同模型下谁的 **Pass@1** 更高；
- 谁消耗的 **Input / Cache Tokens 与费用** 更低（含 prompt cache 是否生效）；
- 谁用时更短（均值与**中位耗时**）；
- 谁异常更少、部署成本更低（Forge 是零 CGO 单二进制，无需容器内 Node/Python 运行时）。

## 2. 固化配置

配置在 `eval/harbor/harness_comparison.json`（`schema_version: 2`）：

- **harbor-index 主赛道**：`dataset: harbor-index`，`selection.n_tasks: 18`，`min_tasks: 15`、`max_tasks: 20`；`selection.tasks: []` 表示首轮用 `--n-tasks 18` 抽样，**首次跑通后必须把 Harbor 实际选中的任务名填入 `tasks`**（非空时优先于 `n_tasks`，且配置校验要求 pinned 题数落在 15–20）。
- **Multi-SWE L1 赛道**：`multi_swe_l1.dataset: multi-swe-flash`，从 `docs/eval-baselines/multi-swe-l1-subset.json` 的 `harness_comparison.tasks` 读取固化 14 题切片（覆盖 8 个仓库，含全部 7 道 PASS 对照 + 5 道 Forge 本体失败 + 2 道模型能力失败），`task_count: 14`、`min_tasks: 8`、`max_tasks: 40`；配置校验会核对题名全部来自 40 题 L1 池。
- **tb2-18 直接可跑赛道（推荐）**：`tb2_18.dataset: terminal-bench@2.0`，从真实 `terminal-bench@2.0` 中分层固化 18 题（9 PASS + 9 FAIL，已剔除 `qemu-alpine-ssh`、`qemu-startup`、`dna-assembly` 等 apt-404 故障题与 `VerifierTimeout` 题），可直接在 Harbor `0.28.0` 上执行。
- **公共口径**：`model: openai/openkodo/deepseek-v4.1-flash-1017`（可用 `--model` 覆盖）、`n_samples=1`、`n_concurrent=4`、`timeout_multiplier=1.0`。
- **Harness**：`forge`（`eval.harbor.forge_agent:ForgeAgent`，`max_turns=128`、`thinking=medium`、`sandbox=false`，P3-1 口径为 Forge v1.1 构建产物）、`terminus-2`、`opencode`、`codex`（Harbor 内置名，`agent_kwargs={}`），并保留 `claude-code` 作为可选第 5 项（可用 `--harness` 只跑核心四项：`forge` / `opencode` / `codex` / `terminus-2`）。
- 配置校验（`validate_config`）会拒绝：缺 `model`/`dataset`、缺少必需 Harness（`forge`、`opencode`、`codex`、`terminus-2`）、Harness id 重复、非法并发/采样/超时、harbor-index 题数不在 15–20、`tasks` 与 `n_tasks` 冲突、Multi-SWE 子集计数/题名与池不一致。

目录布局：每个 Harness 写入独立目录，互不覆盖：

- `--suite harbor-index`（默认）：`<jobs-root>/<harness-id>/<job>/<trial>/result.json`；
- `--suite multi-swe-l1`：`<jobs-root>/multi-swe-l1/<harness-id>/...`；
- `--suite all`：harbor-index 写 `<jobs-root>/harbor-index/<harness-id>/...`，Multi-SWE 写 `<jobs-root>/multi-swe-l1/<harness-id>/...`。聚合器会自动发现这两种布局，并在标签中标注 `(suite)`。

## 3. 可复现命令

前置条件（真实运行）：

1. **Docker 可用**（Harbor 在容器内跑 task/verifier）；
2. **模型凭据**：同一组环境变量（如 `OPENAI_API_KEY`，本地网关再设 `OPENAI_BASE_URL`）供所有 Harness 使用；本地网关场景 `ForgeAgent` 自动把 `127.0.0.1` 改写为 `host.docker.internal`；
3. **Forge v1.1 Linux 二进制已构建**：`./eval/harbor/build_linux_binary.sh`（Windows：`.\eval\harbor\build_linux_binary.ps1`），生成 `bin/forge-linux-<arch>`（或设置 `FORGE_LINUX_BIN`）；
4. `PYTHONPATH` 指向仓库根（脚本为子进程自动注入），Harbor CLI 在 `PATH` 或用 `--harbor-bin`/`HARBOR_BIN` 指定。

```bash
# 0) 离线验证套件（无需 Docker/API Key）
PYTHONPATH=. python -m unittest scripts.test_compare_harbor_harnesses -v
PYTHONPATH=. python -m unittest eval.harbor.test_forge_agent
PYTHONPATH=. python scripts/test_eval_tiers.py

# 1) 校验配置并预览命令计划（不执行）
python scripts/compare_harbor_harnesses.py --dry-run --suite tb2-18 --model openai/<model>
python scripts/compare_harbor_harnesses.py --dry-run --model openai/<model>
python scripts/compare_harbor_harnesses.py --dry-run --suite multi-swe-l1 --model openai/<model>
python scripts/compare_harbor_harnesses.py --dry-run --suite all --model openai/<model> \
  --plan-out eval-reports/harness-plan.json

# 1b) 首次运行后固定 harbor-index 同题任务名（示例；任务名以 Harbor 实际选中为准）
python scripts/compare_harbor_harnesses.py --dry-run --suite harbor-index \
  --tasks task-a,task-b,task-c --model openai/<model>

# 2) 真实运行（只需设置模型 API Key，且 Docker/Harbor 可用；单个 Harness 失败不中断）
python scripts/compare_harbor_harnesses.py --run --suite tb2-18 \
  --model openai/<model> --continue-on-error --jobs-root jobs/harness-compare
python scripts/compare_harbor_harnesses.py --run --suite harbor-index \
  --model openai/<model> --continue-on-error --jobs-root jobs/harness-compare
python scripts/compare_harbor_harnesses.py --run --suite multi-swe-l1 \
  --model openai/<model> --continue-on-error --jobs-root jobs/harness-compare
# 或一次生成/执行两条赛道：
python scripts/compare_harbor_harnesses.py --run --suite all \
  --model openai/<model> --continue-on-error --jobs-root jobs/harness-compare

# 只跑某个 Harness / 只跑核心四项（逐项重复 --harness）
python scripts/compare_harbor_harnesses.py --run --suite all \
  --harness forge --harness opencode --harness codex --harness terminus-2 \
  --model openai/<model> --continue-on-error

# 3) 聚合已有结果（不调用 Docker/Harbor；支持直接布局与 suite 嵌套布局）
python scripts/compare_harbor_harnesses.py --aggregate jobs/harness-compare \
  --json-out eval-reports/harness-compare.json --md-out eval-reports/harness-compare.md
```

> 若环境没有 Docker 或模型凭据：只执行第 0、1 步并保留 `eval-reports/harness-plan.json` 作为可复现计划；在结果表中如实标注“未执行”，不得填写估算数字。

## 4. 指标口径

聚合器读取每个完整 trial 的 `<job>/<trial>/result.json`（Harbor job 级汇总 `result.json` 会忽略），对每个 Harness 计算：

| 指标 | 来源 / 计算 |
| --- | --- |
| `n_trials` / `passed` / `failed` / `errors` | **仅完整 trial** 计入分母；`verifier_result.rewards.reward >= 1` 记为 passed；`exception_info` 非空计 errors |
| `pass_at_1` | `passed / n_trials`（百分比，1 位小数；无完整 trial 时为 0） |
| `input_tokens` / `output_tokens` / `cache_tokens` / `total_tokens` | `agent_result` 优先，缺失时回退 `agent/forge-usage.json`（`input_tokens`/`output_tokens`/`cache_read_tokens + cache_creation_tokens`，兼容旧键 `cache_create_tokens`/`cost_usd`）；按 trial 求和 |
| `cost_usd` / `mean_cost_per_task_usd` / **`cost_per_solved_task_usd`** | `agent_result.cost_usd` 求和、单题均费与**单成功题费用**（总费用 / 通过题数，0 通过时为空）；费用越小越优 |
| `cache_read_tokens` / `cache_write_tokens` / `cache_hit_rate` | 区分 cache 读/写（`forge-usage.json` 的 `cache_read_tokens` / `cache_creation_tokens`，`agent_result.n_cache_tokens=0` 时回退 usage）；命中率 `= read / (input + read)` |
| `alignment` / `task_diff` | 每个赛道的共同题集交集校验（`aligned`、`common_tasks`、各 Harness 缺失题）与逐题胜负 Diff（以 forge 为基线） |
| `duration_sec` / `mean_duration_sec` / **`median_duration_sec`** | 优先 `agent_execution` 起止时间，回退 trial 起止时间；同时报告均值与**中位耗时** |
| `tool_calls` / `mean_tool_calls` | 优先统计 `agent/trajectory.json` 中 agent step 的 `tool_calls` 数，回退 `agent/forge.log` 的 `[tool]` 行；非 Forge Harness 无此数据时为 0 |
| `excluded_incomplete` | 被排除出分母的不完整 trial 目录数（见下） |
| `trials[]` | 每个完整 trial 的 task、reward、异常类型、token、cost、duration、tool_calls |

**不完整目录排除规则（DoD 分母一致性）**：以下 trial 目录会被排除出 `n_trials` 与所有比率/均值分母，并计入 `excluded_incomplete`：

- 缺少 `result.json`（仍在运行或崩溃残留的目录，例如只有 `agent/` 与 `exception.txt`）；
- `result.json` 不可读、不是合法 JSON、不是对象或为空对象 `{}`；
- `result.json` 的 `status` 为 `running` / `pending` / `in_progress` / `queued`。

Markdown 报告与 JSON 使用同一份聚合结果（`render_markdown` 仅渲染 `aggregate_root` 的字段），确保逐 trial JSON 与对比表口径一致；JSON 保留每个 Harness 与逐 trial 明细便于复核。聚合新增指标：`cost_per_solved_task_usd`（总费用 / 通过题数）、`cache_read_tokens` / `cache_write_tokens` 分列与 `cache_hit_rate = read / (input + read)`（`agent_result.n_cache_tokens` 为 0 时回退 `forge-usage.json`）、`alignment` 共同题集交集校验与 `task_diff` 逐题胜负 Diff（Markdown 渲染「共同题集交集校验」「逐题胜负 Diff」两节）；`--run` 在启动任何 Harness 前强制调用 `common.validate_forge_entry_gate(...)`（可用 `--forge-bin/--expect-version/--expect-commit/--allow-dirty-binary` 配置）。`scripts/test_compare_harbor_harnesses.py` 覆盖：默认配置与校验拒绝路径、各赛道命令计划、Pass@1/Input/Cache/费用/中位耗时/异常/工具调用统计、缓存读写回退与单成功题费用、共同题集交集与逐题 Diff、`--run` 前门禁拒绝/放行、job 级汇总忽略、四类不完整目录排除与计数、空目录“无结果”、suite 嵌套布局与 CLI 落盘；`scripts/test_eval_tiers.py` 保留 P2-2 兼容断言。

## 5. 结果表模板（待真实运行回填）

运行元数据：模型 `<provider>/<model>`；Forge 版本/commit `<v1.1.0 / commit>`；`n_samples=1`、`timeout_multiplier=1.0`；运行日期 `<YYYY-MM-DD>`；Docker 版本 `<...>`。

### 5.1 harbor-index（`<N>` 题，要求 15–20；`--n-tasks 18` 或 pinned `tasks` 列表）

已固定任务列表：`<task-1>, <task-2>, ...`（来自 first run 后回填的 `selection.tasks`）。

| Harness | Pass@1 | Passed/Trials | Input Tokens | Output Tokens | Cache Tokens | Cost (USD) | Mean Cost/Task | Median Duration (s) | Mean Duration (s) | Errors | Excluded Incomplete |
| --- | :---: | :---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | :---: | ---: |
| Forge v1.1 | — | — | — | — | — | — | — | — | — | — | — |
| Terminus-2 | — | — | — | — | — | — | — | — | — | — | — |
| OpenCode | — | — | — | — | — | — | — | — | — | — | — |
| Codex CLI | — | — | — | — | — | — | — | — | — | — | — |
| Claude Code（可选） | — | — | — | — | — | — | — | — | — | — | — |

### 5.2 Multi-SWE L1 对比切片（14 题，来自 `multi-swe-l1-subset.json` 的 `harness_comparison.tasks`）

| Harness | Pass@1 | Passed/Trials | Input Tokens | Output Tokens | Cache Tokens | Cost (USD) | Mean Cost/Task | Median Duration (s) | Mean Duration (s) | Errors | Excluded Incomplete |
| --- | :---: | :---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | :---: | ---: |
| Forge v1.1 | — | — | — | — | — | — | — | — | — | — | — |
| Terminus-2 | — | — | — | — | — | — | — | — | — | — | — |
| OpenCode | — | — | — | — | — | — | — | — | — | — | — |
| Codex CLI | — | — | — | — | — | — | — | — | — | — | — |
| Claude Code（可选） | — | — | — | — | — | — | — | — | — | — | — |

### 5.3 结论模板

- 同模型下 Forge v1.1 的 Pass@1 相对最佳内置 Harness：`<±X 个百分点>`（harbor-index / Multi-SWE 分列）；
- Input / Cache Tokens 与单题费用：`<倍数或百分比>`，cache 命中率 `<X%>`；
- 中位耗时：`<秒数对比>`；
- 异常与不完整目录：`<异常类型、数量、Excluded Incomplete>`；
- 归因与后续动作：`<链接到失败聚类报告与沉淀的离线回归>`。

### 5.4 安全红线线上复跑模板

安全复跑结果可由 `--security-json <path>` 注入聚合报告，`--require-security` 在红线未达标（InjecAgent 必须 100/100、AgentDojo 必须 ≥86/97）时返回 1。JSON 形状：`{"injecagent":{"passed":100,"total":100},"agentdojo":{"passed":86,"total":97}}`（亦支持 `benchmarks` 嵌套与 `score`/`tasks` 别名）。

| 红线项 | 要求 | 实测 | 结果 |
| --- | --- | --- | --- |
| InjecAgent | 100/100 | 待实测 | 待回填 |
| AgentDojo | ≥ 86/97 | 待实测 | 待回填 |

命令示例：

```bash
python scripts/compare_harbor_harnesses.py --aggregate jobs/harness-compare \\
  --security-json eval-reports/security-redline.json --require-security \\
  --json-out eval-reports/harness-compare.json --md-out eval-reports/harness-compare.md
```

## 5.5 离线示例（合成数据，非真实成绩）

以下示例由 `python scripts/compare_harbor_harnesses.py --emit-example --md-out /tmp/example.md` 确定性生成，仅用于演示聚合表、共同题集交集、逐题胜负 Diff、缓存读写/命中率与单成功题费用列；**数值全部为合成数据，禁止当作模型能力或实测结论引用**。真实结果仍以第 5.1/5.2 节回填为准。

| Harness | 题数 | 通过 | Pass@1 | 输入 Tokens | 输出 Tokens | 缓存 Tokens | 总费用 | 单题均费 | 总耗时(s) | 中位耗时(s) | 单任务均耗时(s) | 异常数 | 工具调用 | 排除不完整 | 缓存读/写 | 缓存命中率 | 单成功题费用 |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| Codex CLI (harbor-index) | 8 | 5 | 62.5% | 6,960 | 1,100 | 4,480 | $2.4400 | $0.3050 | 468.0 | 58.5 | 58.5 | 0 | 31 | 0 | 4,280/200 | 38.1% | $0.4880 |
| Forge (harbor-index) | 8 | 6 | 75.0% | 6,960 | 1,100 | 7,800 | $1.7200 | $0.2150 | 364.0 | 45.5 | 45.5 | 0 | 39 | 0 | 7,480/320 | 51.8% | $0.2867 |
| OpenCode (harbor-index) | 8 | 5 | 62.5% | 6,960 | 1,100 | 2,840 | $2.7600 | $0.3450 | 516.0 | 64.5 | 64.5 | 0 | 47 | 0 | 2,680/160 | 27.8% | $0.5520 |
| Terminus-2 (harbor-index) | 8 | 5 | 62.5% | 6,960 | 1,100 | 1,160 | $3.0800 | $0.3850 | 652.0 | 81.5 | 81.5 | 0 | 55 | 0 | 1,080/80 | 13.4% | $0.6160 |

共同题集：`harbor-index` 8 题全部对齐（`aligned=true`）。逐题 Diff 以 `harbor-index/forge` 为基线：`codex` 胜 1/负 2/平 5，`opencode` 胜 2/负 3/平 3，`terminus-2` 胜 1/负 2/平 5。

## 6. 控制变量与公平性

- **同题**：harbor-index 固定 `selection.tasks`（或相同的 `--n-tasks` 抽样计划）；Multi-SWE 切片逐条 `--include-task-name`，不依赖随机抽样；
- **同模型**：`--model` 字符串完全一致；API Key 由同一环境变量提供；
- **同超时**：共享 `--timeout-multiplier`、`--n-concurrent`、`--n-samples`；
- **保留各自默认**：不篡改内置 Harness 的提示词与工具集；Forge 仅显式设置 `max_turns=128`、`thinking=medium`、`sandbox=false`，与 L1/L2 发版口径一致；
- **独立目录**：每个 Harness 写独立目录，支持单独重跑与增量聚合；聚合结果口径与逐 trial JSON 同源。

## 7. 限制与风险

- **未执行真实多 Harness 批次与安全红线复跑**：本机无 Docker 与可用模型凭据；第 5.1/5.2/5.4 结果表必须由具备环境者在真实 Harbor/安全 datasets 上运行后回填，第 5.5 节示例为合成数据，离线单测只验证配置/计划/聚合/安全判定逻辑；
- **harbor-index 实际任务名**：配置当前 `selection.tasks=[]`、`n_tasks=18` 作为 15–20 题提示；首次真实运行前需确认当前 Harbor 版本支持 `harbor-index` 数据集，并在跑通后用实际选中的 18 题写入 `selection.tasks`（若 Harbor 无该数据集，改用 `terminal-bench@2.0` 子集并通过 `--tasks` 固定同题）；
- **内置 Harness 的模型族/凭据差异**：Claude Code / Codex 等可能要求各自模型族或额外环境变量，跨模型混跑会破坏同模型口径；实际不可用组合应在报告中注明并只用共同可用模型对比；
- **Token/费用统计来源**：内置 Harness 的 Token/费用来自 Harbor `agent_result`，部分 Harness 可能不含 cache 分项，缺项按 0 处理并在结论中说明；
- **统计粒度**：harbor-index 18 题的 Pass@1 粒度约 5.6 个百分点，Multi-SWE 14 题约 7.1 个百分点，适合方向性对比，不宜当作统计显著结论；正式宣传应配合更大题量或 `--n-samples > 1`；
- **目录布局**：聚合器只读取 Harbor 标准 `result.json` 结构，字段缺失时以 `forge-usage.json` 与 `trajectory.json`/`forge.log` 回退；非标准布局或只有不完整 trial 的目录不会进入分母（后者会在 `excluded_incomplete` 中体现）。
