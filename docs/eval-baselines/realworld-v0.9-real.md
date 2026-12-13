# realworld v0.9 真实模型基线与 PTC A/B 对照（2026-12-14）

本报告记录 Forge v0.9 在 **18 题版 `realworld` 套件 × 3 次重复采样（`--eval-runs 3`）** 上的真实模型基线，以及同条件开启 PTC（`--run-code`）的全量 A/B 对照结果。原始 JSON 报告位于同目录：

- 基线：`realworld-v0.9-real.json`
- PTC A/B：`realworld-v0.9-ptc.json`

## 结论先行

- **通过率与饱和度**：`openkodo/deepseek-v4.1-flash-1017` 在扩题后的 18 题上取得 **18/18（Pass@1 100.0%、Pass@3 = Pass^3 = 100.0%、方差 0.00）**，0 截断、0 回归。尽管新增了 8 道高难度长程/并发/分页/多包迁移用例，该模型在本套件上**仍处于 100% 饱和状态**（未落入原计划 50%–85% 的非饱和区间）。
- **效率改善（对比 v0.8 2026-12-12 基线）**：重复读率从 **11.5%** 大幅下降至 **1.2%**（6/503），工具错误率从 **10.8%** 降至 **10.1%**（51/503）。
- **PTC（`--run-code`）全量 A/B 结论**：
  - 工具调用数 **−2.0%**（503 → 493）、工具错误率 **−0.4 个百分点**（10.1% → 9.7%）、重复读率持平（**1.2%**）；在 `realworld-multipkg-signature-migration`、`realworld-oversized-spec-duration`、`realworld-global-registry-flake` 等批量/大文件题上有明显减量，不再像 v0.8 单题对照那样导致错误率与重复读率翻倍。
  - 但主要受 `realworld-goal-handoff-multiturn`（529k → 1,070k tokens，717s → 922s）与 `realworld-paginated-precise-edit`（171k → 312k tokens）拖累，整体 **Tokens +21.6%**（3,589,082 → 4,362,909）、**费用 +21.6%**（\$0.6016 → \$0.7317）、**耗时 +20.4%**（1,032,971ms → 1,243,451ms）。
  - **决策**：`--run-code` 继续保持 **opt-in 默认关闭**，不设为默认启用。

## 环境

| 项 | 值 |
| --- | --- |
| 日期 | 2026-12-14 |
| Provider | `openai`（OpenAI 兼容协议） |
| 模型 | `openkodo/deepseek-v4.1-flash-1017` |
| 接口地址 | `http://127.0.0.1:3425/v1`（本地网关） |
| 提示词版本 | `v2.1` |
| 套件 | `realworld`（18 题） |
| 采样 | `--eval-runs 3`（同题重复 3 次，共 54 次运行） |
| 并发 | `--eval-workers 4` |
| 审批策略 | 评测引擎固定 `approval=never` |

密钥仅从进程环境变量读取（`OPENAI_API_KEY`），不写入仓库或本文档。

## 复现命令

```bash
export OPENAI_BASE_URL="http://127.0.0.1:3425/v1"
export OPENAI_API_KEY="<local-gateway-key>"

# 1. 基线（关闭 PTC）
forge --provider openai \
  --base-url http://127.0.0.1:3425/v1 \
  --model openkodo/deepseek-v4.1-flash-1017 \
  --eval --eval-suite realworld --eval-runs 3 --eval-workers 4 \
  --eval-json docs/eval-baselines/realworld-v0.9-real.json

# 2. PTC A/B 对照（启用 --run-code）
forge --run-code --provider openai \
  --base-url http://127.0.0.1:3425/v1 \
  --model openkodo/deepseek-v4.1-flash-1017 \
  --eval --eval-suite realworld --eval-runs 3 --eval-workers 4 \
  --eval-json docs/eval-baselines/realworld-v0.9-ptc.json

# 3. 回归与 A/B 对比
forge --eval-compare docs/eval-baselines/realworld-2026-12-12.json docs/eval-baselines/realworld-v0.9-real.json
forge --eval-compare docs/eval-baselines/realworld-v0.9-real.json docs/eval-baselines/realworld-v0.9-ptc.json
```

## 基线汇总指标（N=3）

| 指标 | 值 |
| --- | ---: |
| Pass@1（严格口径：3 次全过） | **18 / 18（100.0%）** |
| Pass@1 均值 / 方差 / 标准差 | 100.0% / 0.00 / 0.00 |
| Pass@1 区间 | 100.0% – 100.0% |
| Pass@3 / Pass^3 | 100.0% / 100.0% |
| 平均轮次（每次采样 / 全局） | 1.06 / 3.17 |
| 工具调用（3 次合计） | 503 |
| 工具错误率 | **10.1%**（51） |
| 重复读率 | **1.2%**（6） |
| 超轮 / 截断率 | **0.0%**（0） |
| Tokens（合计 / 每次采样均值） | **3,589,082**（入 3,448,498 / 出 140,584）/ 1,196,361 |
| 费用（合计 / 每次采样均值） | **\$0.6016** / \$0.2005（单任务 \$0.0111） |
| 总耗时 | **1,032,971ms**（约 17 分 13 秒） |

分类通过率：`bugfix` 4/4、`ci` 3/3、`concurrency` 3/3、`long-context` 3/3、`long-horizon` 1/1、`refactor` 4/4，全部 100.0%。

## 基线逐题结果（3 次采样聚合）

| 用例 | 类别 | 状态 | 工具调用 | 错误率 | 重复读率 | Tokens（入/出） | 费用(\$) | 耗时(ms) |
| --- | --- | :---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `realworld-cross-package-rename` | refactor | PASS | 24 | 12.5% | 0.0% | 157837/2816 | 0.0254 | 94660 |
| `realworld-concurrency-worker-pool` | concurrency | PASS | 19 | 21.1% | 5.3% | 149800/6947 | 0.0266 | 172724 |
| `realworld-ci-timezone-repair` | ci | PASS | 20 | 0.0% | 0.0% | 103998/2243 | 0.0169 | 66050 |
| `realworld-long-context-sku` | long-context | PASS | 14 | 0.0% | 0.0% | 104140/4569 | 0.0184 | 90750 |
| `realworld-failure-log-replay` | bugfix | PASS | 18 | 5.6% | 0.0% | 99956/2605 | 0.0166 | 80831 |
| `realworld-interface-extraction` | refactor | PASS | 22 | 13.6% | 0.0% | 151584/5192 | 0.0259 | 94511 |
| `realworld-config-migration` | bugfix | PASS | 13 | 7.7% | 0.0% | 94464/3612 | 0.0163 | 68015 |
| `realworld-global-registry-flake` | concurrency | PASS | 47 | 12.8% | 0.0% | 194150/8186 | 0.0340 | 155344 |
| `realworld-stale-generated-file` | ci | PASS | 19 | 10.5% | 0.0% | 114000/2540 | 0.0186 | 76692 |
| `realworld-transaction-rollback` | bugfix | PASS | 35 | 2.9% | 2.9% | 204018/4425 | 0.0333 | 131632 |
| `realworld-multipkg-signature-migration` | refactor | PASS | 63 | 22.2% | 0.0% | 293917/7234 | 0.0484 | 499862 |
| `realworld-pipeline-lost-results-race` | concurrency | PASS | 16 | 18.8% | 0.0% | 136727/4995 | 0.0235 | 107122 |
| `realworld-goal-handoff-multiturn` | long-horizon | PASS | 55 | 9.1% | 7.3% | 528862/58695 | 0.1145 | 716854 |
| `realworld-oversized-spec-duration` | long-context | PASS | 26 | 3.8% | 0.0% | 568142/10054 | 0.0913 | 169616 |
| `realworld-paginated-precise-edit` | long-context | PASS | 25 | 0.0% | 0.0% | 171463/4445 | 0.0284 | 148231 |
| `realworld-ports-dependency-inversion` | refactor | PASS | 38 | 15.8% | 0.0% | 173224/5428 | 0.0292 | 229055 |
| `realworld-nil-config-stack-replay` | bugfix | PASS | 36 | 2.8% | 0.0% | 110821/4383 | 0.0193 | 75213 |
| `realworld-codegen-schema-drift` | ci | PASS | 13 | 0.0% | 0.0% | 91395/2215 | 0.0150 | 66390 |

## PTC（`--run-code`）全量 A/B 对照（18 题 × N=3）

| 指标 | 未启用 PTC（基线） | 启用 PTC（`--run-code`） | 变化 |
| --- | ---: | ---: | --- |
| Pass@1 / Pass@3 / Pass^3 | 18/18（100.0%） | 18/18（100.0%） | 持平（0 回归） |
| 工具调用（3 次合计） | 503 | 493 | −10（−2.0%） |
| 工具错误率 | 10.1%（51） | 9.7%（48） | −0.4 个百分点 |
| 重复读率 | 1.2%（6） | 1.2%（6） | 持平 |
| 超轮 / 截断率 | 0.0%（0） | 0.0%（0） | 持平 |
| Tokens（合计 / 均值） | 3,589,082 / 1,196,361 | 4,362,909 / 1,454,303 | +773,827（+21.6%） |
| 费用（合计 / 均值） | \$0.6016 / \$0.2005 | \$0.7317 / \$0.2439 | +\$0.1301（+21.6%） |
| 总耗时 | 1,032,971ms | 1,243,451ms | +210,480ms（+20.4%） |

关键单题分化：

- **显著减量题**：
  - `realworld-multipkg-signature-migration`：调用 63 → 51，错误率 22.2% → 11.8%，tokens 301k → 189k，耗时 500s → 137s；
  - `realworld-oversized-spec-duration`：调用 26 → 21，tokens 578k → 432k，耗时 170s → 132s；
  - `realworld-global-registry-flake`：调用 47 → 43，错误率 12.8% → 11.6%，tokens 202k → 181k，耗时 155s → 109s。
- **Token / 耗时显著上升题**：
  - `realworld-goal-handoff-multiturn`：调用 55 → 65，tokens 588k → 1,161k，费用 \$0.1145 → \$0.2150，耗时 717s → 922s；
  - `realworld-paginated-precise-edit`：调用 25 → 33，tokens 176k → 318k，重复读 0.0% → 9.1%。
