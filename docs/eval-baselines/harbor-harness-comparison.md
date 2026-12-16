# Harbor 同模型横向 Harness 对比（P2-2 方案与结果）

本文档说明如何在 `harbor-index` 上用**完全相同的模型与题集**横向比较 Forge 与 Harbor 内置 Agent（Terminus-2 / OpenCode / Claude Code / Codex CLI），并给出结果模板、指标口径与已知限制。

> 状态（2026-12-16）：配置 `eval/harbor/harness_comparison.json`、脚本 `scripts/compare_harbor_harnesses.py` 与单元测试已完成；真实 Harbor 横向运行尚未执行（本机无 Docker 与可用 API Key）。下方结果表待真实运行后回填。

## 1. 为什么要做同模型对比

Terminal-Bench 2.0 的 69.7%（62/89）单模型成绩能证明可用性，但无法回答“Forge 作为 Harness 是否比内置 Agent 更高效”。只有固定模型与题集、只更换 Harness，才能把差异归因到：

- 相同模型下谁的 **Pass@1** 更高；
- 谁消耗的 **Token / 费用** 更低（包括 prompt cache 是否生效）；
- 谁用时更短、异常更少；
- 单二进制的部署成本（Forge 无需容器内 Node/Python 运行时）。

## 2. 配置与命令

配置在 `eval/harbor/harness_comparison.json`：

- `dataset`: `harbor-index`
- `model`: `openai/openkodo/deepseek-v4.1-flash-1017`（可用 `--model` 覆盖）
- `selection`: `n_tasks=12`，`tasks=[]`；**确定题集后把任务名填入 `tasks`**，非空时优先于 `n_tasks`
- `n_samples=1`、`n_concurrent=4`、`timeout_multiplier=1.0`
- `harnesses`：`forge`（`eval.harbor.forge_agent:ForgeAgent`，`max_turns=128`、`thinking=medium`、`sandbox=false`）、`terminus-2`、`opencode`、`claude-code`、`codex`（后四者为 Harbor 内置名，`agent_kwargs={}`）

每个 Harness 写入独立目录 `<jobs-root>/<harness-id>`，job 名为 `cmp-<harness-id>`；每个 Harness 的 Harbor 命令由同一份 `build_plan` 生成，共享 `--model`/`--dataset`/任务列表/`--n-concurrent`/`--n-samples`/`--timeout-multiplier`。

```bash
# 预览全部命令（默认行为，不执行）
python scripts/compare_harbor_harnesses.py --dry-run --model openai/gpt-4o-mini

# 固定任务名，导出命令计划
python scripts/compare_harbor_harnesses.py --dry-run \
  --tasks task-a,task-b,task-c --plan-out eval-reports/harness-plan.json

# 依次执行（单个 Harness 失败不中断；需已配置 API Key 且 Docker 可用）
python scripts/compare_harbor_harnesses.py --run --continue-on-error --model openai/gpt-4o-mini

# 只跑某个 Harness
python scripts/compare_harbor_harnesses.py --run --harness forge --model openai/gpt-4o-mini

# 聚合已有结果（不调用 Docker/Harbor）
python scripts/compare_harbor_harnesses.py --aggregate jobs/harness-compare \
  --json-out eval-reports/harness-compare.json --md-out eval-reports/harness-compare.md
```

前置条件：

1. Forge 二进制已构建：`./eval/harbor/build_linux_binary.sh`（Windows：`.\eval\harbor\build_linux_binary.ps1`），生成 `bin/forge-linux-<arch>`；
2. `PYTHONPATH` 指向仓库根（脚本会为子进程自动注入）；
3. `OPENAI_API_KEY` 等模型环境变量已设置；本地网关场景 `ForgeAgent` 自动改写 `127.0.0.1` → `host.docker.internal`。

## 3. 指标口径

聚合器读取 `<jobs-root>/<harness-id>/<job>/<trial>/result.json`，对每个试点计算：

| 指标 | 来源 / 计算 |
| --- | --- |
| `n_trials` / `passed` / `failed` / `errors` | trial 数；`reward >= 1` 记为 passed；`exception_info` 非空计 errors |
| `pass_at_1` | `passed / n_trials`（无 trial 时为 0） |
| `input_tokens` / `output_tokens` / `cache_tokens` / `total_tokens` | `agent_result` 优先，缺失时回退 `agent/forge-usage.json`；按 trial 求和 |
| `cost_usd` / `mean_cost_per_task_usd` | `agent_result.cost_usd` 求和与均值；`cost_usd` 越小越优 |
| `duration_sec` / `mean_duration_sec` | 优先 `agent_execution` 起止时间，回退 trial 起止时间 |
| `tool_calls` / `mean_tool_calls` | 优先统计 `agent/trajectory.json` 中 agent step 的 `tool_calls` 数，回退 `agent/forge.log` 的 `[tool]` 行；非 Forge Harness 无此数据时为 0 |
| `trials[]` | 每个 trial 的 task、reward、异常类型、token、cost、duration |

Markdown 报告输出汇总对比表（标题、口径说明与每个 Harness 一行的汇总指标）；原始 JSON 保留每个 Harness 与逐 trial 明细便于复核。缺少 `result.json` 的不完整 trial 目录会被跳过，不计入任何指标。`scripts/test_eval_tiers.py` 覆盖 `aggregate_harness` 的 reward/token/cost/duration/tool-call 统计、异常计数、空目录（输出“无结果”）与不完整目录跳过场景。

## 4. 结果表模板（待真实运行回填）

模型：`<provider>/<model>`；数据集：`harbor-index`（`<N>` 题，首次运行日期 `<YYYY-MM-DD>`）；`n_samples=1`、`timeout_multiplier=1.0`。

| Harness | Pass@1 | Passed/Trials | Input Tokens | Output Tokens | Cache Tokens | Cost (USD) | Mean Cost/Task | Mean Duration (s) | Mean Tool Calls | Errors |
| --- | :---: | :---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: | :---: |
| Forge | — | — | — | — | — | — | — | — | — | — |
| Terminus-2 | — | — | — | — | — | — | — | — | — | — |
| OpenCode | — | — | — | — | — | — | — | — | — | — |
| Claude Code | — | — | — | — | — | — | — | — | — | — |
| Codex CLI | — | — | — | — | — | — | — | — | — | — |

结论模板：

- 同模型下 Forge 的 Pass@1 相对最佳内置 Harness：`<±X 个百分点>`；
- 费用 / Token：`<倍数或百分比>`；
- 耗时：`<均值对比>`；
- 异常：`<异常类型与数量>`；
- 归因与后续动作：`<链接到失败聚类报告与沉淀的离线回归>`。

## 5. 控制变量与公平性

- **同题**：固定 `tasks` 列表后，所有 Harness 使用逐条 `--include-task-name`，不依赖 `--n-tasks` 的随机抽样；
- **同模型**：`--model` 字符串完全一致；API Key 由同一环境变量提供；
- **同超时**：共享 `--timeout-multiplier`、`--n-concurrent`、`--n-samples`；
- **保留各自默认**：不篡改内置 Harness 的提示词与工具集；Forge 仅显式设置 `max_turns=128`、`thinking=medium`、`sandbox=false`，与 L1/L2 发版口径一致；
- **独立目录**：每个 Harness 写 `<jobs-root>/<id>`，互不覆盖，便于单独重跑与增量聚合。

## 6. 限制与风险

- 首次运行前必须确认 `harbor-index` 的真实任务名与题量（配置中 `selection.n_tasks=12` 仅作为 `--n-tasks` 提示）；若 Harbor 版本不支持 `harbor-index` 数据集，需改用 `terminal-bench@2.0` 子集并通过 `--tasks` 固定同题；
- 内置 Harness（Claude Code / Codex 等）可能要求各自模型族或额外环境变量，跨模型混跑会导致口径不一致，应在报告中注明实际可用组合；
- 内置 Harness 的 Token/费用统计来自 Harbor `agent_result`，部分 Harness 可能不含 cache 分项，缺项按 0 处理并在结论中说明；
- 任务数 12 的 Pass@1 粒度约为 8.3 个百分点，适合方向性对比，不宜当作统计显著结论；正式宣传应配合更大的题量或多次采样（`--n-samples`）；
- 聚合器只读取 Harbor 标准 `result.json` 结构，字段缺失时以 `forge-usage.json` 与 `trajectory.json`/`forge.log` 回退；非标准目录布局会被忽略。
