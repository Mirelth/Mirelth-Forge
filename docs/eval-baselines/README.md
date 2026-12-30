# 评测基线与 v1.1 产物索引

本目录收录 `docs/eval.md` 引用的离线评测套件、真实模型基线与 v1.1 计划产物。**引用分数前请先确认其类型与版本**：截至 2026-12-19，可对外引用的最新**全量**真实基线仍是 **v1.0.0**（Terminal-Bench 2.0 62/89 = 69.7%；InjecAgent 100/100、AgentDojo 86/97）。v1.1 已完成真实 Harbor **L1-12**（5/12，`eval-reports/l1-12-v1.1.md`）、**L1-27**（13/27，扣 2 题 Debian 404 为 13/25；`cache_read_tokens=55.6M`；`eval-reports/l1-27-v1.1.md`）、**L2 抽样 34 题**（26/34，含 23/23 原通过题零回归；`eval-reports/l2-partial-34-v1.1.md`，非全量 89 题）及 **P3-5 真机只读 GUI 冒烟**（PASS 0.89s）；Multi-SWE、安全红线线上复跑、横向对比与全量 L2-89 仍未执行，v1.1.0 未发版、未打 tag。

## 图例

| 标记 | 含义 |
| --- | --- |
| **实测** | 真实模型/真实环境运行产出的成绩单 |
| **离线** | 离线确定性单测/脚本化/模拟环境验证，不代表模型能力或线上指标 |
| **模板** | 方案、口径或待回填的空表，无实测数值 |
| **待补** | 并行任务计划产出或发版前需补，当前尚未落地 |

## 计划与状态

| 文件 | 类型 | 说明 |
| --- | --- | --- |
| [../roadmap-v1.1-plan.md](../roadmap-v1.1-plan.md) | 计划 + 状态 | v1.1 深度演进路线图（6 主线 × 3 阶段 19 项）；第七节为 2026-12-18 实施状态与验收附录（离线完成项、live-blocked 项与发版前剩余步骤） |
| [v1.1.0-offline-verification.md](v1.1.0-offline-verification.md) | 离线（P3-2 / P3-3） | P3-2/P3-3 离线可验证项验收报告：零 CGO 构建与 6 个 Go 包测试全绿、129 项 Python 单测通过、L0 门禁 fast 28.4s / full 65.8s、Linux 静态二进制重建与版本/提交门禁、L1-27/12 与 L2-89/compare dry-run 及发版策略 14 项校验均通过；Docker daemon 与模型凭据缺失，真实 L1-27、Multi-SWE 40/170、L2-89 与 InjecAgent/AgentDojo 均未执行，不含任何基准分数 |

## Terminal-Bench 2.0（Harbor）

| 文件 | 类型 | 说明 |
| --- | --- | --- |
| [terminal-bench-2.0-v1.0.0.md](terminal-bench-2.0-v1.0.0.md) | 实测（v1.0.0） | Terminal-Bench 2.0 全量 89 题基线：62/89（69.7%），1.03 亿 input tokens、\$21.58；`cache_tokens = 0` |
| [terminal-bench-2.0-v1.0.0.json](terminal-bench-2.0-v1.0.0.json) | 实测数据 | 上述基线的结构化逐题数据 |
| [terminal-bench-2.0-v1.0.0.png](terminal-bench-2.0-v1.0.0.png) / [.svg](terminal-bench-2.0-v1.0.0.svg) | 图表 | 报告配图；原始长图位于 `promo-images/` |
| [terminal-bench-2.0-v1.0.0-roadmap.md](terminal-bench-2.0-v1.0.0-roadmap.md) | 路线图 + 状态 | 基于 27 道非 PASS 题的优化路线；第六节记录截至 `a9753cb` 的 P0/P1/P2 状态，6.4 记录 v1.1 演进与仍未执行的 live 项 |
| [terminal-bench-2.0-v1.3.0.md](terminal-bench-2.0-v1.3.0.md) / [.json](terminal-bench-2.0-v1.3.0.json) | 模板（待实测，M1-1） | L2-89 官方合规基线模板（Pass@1 ≥ 75%、AgentTimeoutError < 5%、费用 ≤ $10 且降 ≥ 50%、100% 真 ATIF）；由 `scripts/eval_l2_release.py --dry-run --emit-template` 生成，**不含分数**；真实 `--model … --tag v1.3.0` 运行会覆盖为 `status: measured` |
| `promo-images/` | 图表 | v1.0.0 报告配图（overview、summary、逐题、长图） |

## Harbor 横向对比与上游 PR

| 文件 | 类型 | 说明 |
| --- | --- | --- |
| [harbor-harness-comparison.md](harbor-harness-comparison.md) | 模板（离线套件完成） | P3-1 同模型横向对比方案：harbor-index（15–20 题）+ Multi-SWE 14 题切片，Forge vs Terminus-2 / OpenCode / Codex CLI（Claude Code 可选）；指标口径、命令与**待回填结果表**（真实批次未运行） |
| [harbor-upstream-pr.md](harbor-upstream-pr.md) | 清单（待提交，M5-5 更新） | 零 CGO 单二进制定位、上游 Harbor PR 文件/能力/测试/许可证/安全审计清单与提交维护步骤；补充 v1.3 适配器（`verify`/消融开关/结构化真 ATIF）、L2-89 合规脚本、横向对比与安全红线、体积测量脚本（实测 36.77 MB，≤28 MB 目标待上游依赖瘦身）；**上游 PR 尚未提交** |
| [multi-swe-l1-subset.json](multi-swe-l1-subset.json) | 固定抽样集（离线） | P1-6 Multi-SWE flash 代表性 L1 子集：40 题覆盖 8 个高失败率仓库，含 `harness_comparison.tasks` 14 题对比切片；基线来自 v1.0.0 全池测试报告 |

## Computer Use

| 文件 | 类型 | 说明 |
| --- | --- | --- |
| [computer-use-v1.1.0.md](computer-use-v1.1.0.md) | 离线基线 + 真机冒烟 | P3-5 报告：OSWorld-lite 离线 12 题 12/12（复合动作轮次 -67.57%）、Smoke 4/4、屏幕提示词注入 25/25 安全封装 / 12/12 动作被拒；2026-12-19 补测真机只读 `TestP35LiveGUISmoke` PASS（0.89s，`2560x1440`）；**尚未执行真实模型在线 OSWorld** |
| [computer-use-osworld-lite.json](computer-use-osworld-lite.json) | 任务定义（离线） | OSWorld-lite 12 题定义（与 `internal/eval/p3_5_osworld_lite.json` 逐字节一致），由 `scripts/p3_5_osworld_lite.py` 校验与运行 |

## `realworld` 评测基线

| 文件 | 类型 | 说明 |
| --- | --- | --- |
| [realworld-2026-12-12.md](realworld-2026-12-12.md) / [.json](realworld-2026-12-12.json) | 实测（v0.8，10 题版） | `deepseek-v4.1-flash-1017` 在 10 题版 `realworld` 10/10；早于 v0.9 扩题，不反映当前 18 题饱和性 |
| [realworld-ptc-2026-12-12.json](realworld-ptc-2026-12-12.json) | 实测（v0.8，单题 PTC 对照） | `realworld-global-registry-flake` 单题开启 `--run-code` 的原始报告（37 次工具调用、错误率 21.6%、358,190 tokens）；与未启用 PTC 的 35 次 / 11.4% / 291,457 tokens 对比见 `realworld-2026-12-12.md`，PTC 未减少往返 |
| [realworld-v0.9-pre.md](realworld-v0.9-pre.md) / [.json](realworld-v0.9-pre.json) | 离线（v0.9-pre） | `--eval-scripted --eval-runs 3` 管线自检：11/18、Pass@1 61.1%、0 错误/重复读/截断；**非模型能力分数** |
| [realworld-v0.9-real.md](realworld-v0.9-real.md) / [.json](realworld-v0.9-real.json) | 实测（v0.9，18 题） | `deepseek-v4.1-flash-1017` 18/18（N=3）、错误率 10.1%、重复读率 1.2%、\$0.6016；套件对该模型已饱和 |
| [realworld-v0.9-ptc.json](realworld-v0.9-ptc.json) | 实测（v0.9 PTC A/B） | 同 18 题开启 `--run-code`：Pass@1 无回归，但 Tokens/费用/耗时 +21.6%，`--run-code` 保持 opt-in 默认关闭 |

## 相关入口

- 评测运行、门禁与指标说明：[../eval.md](../eval.md)
- Harbor 适配器接入指南：`eval/harbor/README.md`
- L0 离线门禁：`python scripts/eval_l0_gate.py`（`--full` 发版前全量）
