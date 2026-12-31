# Terminal-Bench 2.0 外部基准评测报告（Forge v1.3.0，L2-89）

> **模板 / 待实测（非真实成绩）**：本文件由 `scripts/eval_l2_release.py --dry-run --emit-template` 生成，
> 尚未运行真实模型 L2-89，不含任何分数；真实运行会覆盖本文件为 `status: measured`。

## 结论先行

- **Pass@1**：待实测（目标 ≥ 75.0%，v1.0.0 基线 69.7%）
- **AgentTimeoutError**：待实测（目标 < 5.0%）
- **总费用**：待实测（目标 ≤ $10.0 且较 v1.0.0 $21.58 降 ≥ 50%）
- **真 ATIF 轨迹**：待实测（目标 100% 完整 trial 通过结构化 ATIF 校验）

## 合规验收

| 验收项 | 状态 | 实测 | 门槛 | 说明 |
| --- | --- | ---: | ---: | --- |
| Pass@1 ≥ 75.0% | 待实测 | - | 75.0 | 待真实 L2-89 运行 |
| AgentTimeoutError < 5.0% | 待实测 | - | 5.0 | 待真实 L2-89 运行 |
| 总费用 ≤ $10 且较 v1.0.0 降 ≥ 50% | 待实测 | - | 10.0 | 待真实 L2-89 运行 |
| 100% 完整 trial 为真 ATIF 轨迹 | 待实测 | - | 100.0 | 待真实 L2-89 运行 |
| 覆盖全量 89 题 | 待实测 | - | 89 | 待真实 L2-89 运行 |

## 环境与评测配置

- 数据集：`terminal-bench@2.0`（全量 89 题）
- Forge 版本：`v1.3.0`（commit `未记录`）
- 模型：`openai/MODEL`
- 适配器：`eval.harbor.forge_agent:ForgeAgent`
- Agent 参数：`{"max_turns": 128, "thinking": "medium", "tool_profile": "headless", "verify": null, "sandbox": false, "run_code": false, "defer_tools": false}`
- 评测日期：2026-12-30

## 复现命令

```bash
harbor run --dataset terminal-bench@2.0 --agent eval.harbor.forge_agent:ForgeAgent --model openai/MODEL --jobs-dir jobs --n-concurrent 4 --n-samples 1 --job-name release-v1.3.0 --timeout-multiplier 1 --agent-timeout-multiplier 1 --ak max_turns=128 --ak thinking=medium --ak sandbox=false --ak sandbox_network=true --ak tool_profile=headless
```

> 合规与真 ATIF 校验由 `scripts/eval_l2_release.py` 自动计算；失败聚类可另行运行 `scripts/classify_harbor_failures.py`。

