# realworld v0.9-pre 离线基线（scripted provider，非真实模型）

本文件是 P0-6 的 **离线管线基线**，不是模型能力基线。原始报告为同目录
`realworld-v0.9-pre.json`，格式与 `forge --eval-json` 输出一致，可直接用于
`--eval-compare`。

## 结论先行（务必按此引用）

- **本机没有可用 API key，本地 OpenAI 兼容网关（`127.0.0.1:3425`）不可达**，
  因此本轮基线使用内置 **`--eval-scripted` 确定性脚本 provider**，全程离线、零密钥。
- 脚本覆盖 **11/18**，离线 Pass@1 = **61.1%**；该数值**只反映脚本覆盖面**，
  **不能**用来声称真实模型已非饱和，也**没有**用真实模型验证过饱和性。
- 脚本 provider 是确定性的，所以 Pass@1 方差 = 0、Pass@3 = Pass^3 = 61.1%；
  这是管线自检结果，不是采样波动结论。
- 新增 8 题（多包重构 ×2、并发竞态、跨轮 Goal + 外部日志回放、超长规格约束、
  2600 行分页精确编辑、依赖倒置重构、panic 栈回溯、生成器契约漂移）已全部
  进入套件；套件从 10 题扩到 **18 题**。
- 真实模型基线（同 18 题、`--eval-runs N≥3`）是**明确未完成项**；在拿到
  API key / 可达网关前，下文所有数字都不代表模型能力。

## 环境

| 项 | 值 |
| --- | --- |
| 日期 | 2026-12-13 |
| Provider | `demo`（`--provider demo --eval-scripted`） |
| 模型标签 | `synth-demo`（报告字段 `model`，实际为 `ScriptedProvider`） |
| 套件 | `realworld`（18 题） |
| 采样 | `--eval-runs 3`（同题重复 3 次） |
| 并发 | `--eval-workers 4` |
| 审批 | 评测引擎固定 `approval=never` |
| 网络 / 密钥 | 无网络、无 API key、零 CGO |
| 提示词版本 | `runtime.PromptVersion`（随报告 `promptVersion` 输出） |

## 复现命令

```bash
# 离线、零密钥：脚本 provider + 3 次重复采样
forge --provider demo --model synth-demo \
  --eval --eval-suite realworld --eval-scripted \
  --eval-runs 3 --eval-workers 4 \
  --eval-json docs/eval-baselines/realworld-v0.9-pre.json

# 真实模型基线（未完成）：把 --eval-scripted 换成真实 provider/model 并保持
# --eval-runs 一致，否则 Token/费用/耗时不可比
forge --provider openai --model <model> \
  --eval --eval-suite realworld --eval-runs 3 \
  --eval-json docs/eval-baselines/realworld-v0.9-real.json
```

## 汇总指标（N=3）

| 指标 | 值 |
| --- | ---: |
| Pass@1（严格口径：3 次全过） | 11 / 18（61.1%） |
| Pass@1 均值 / 方差 / 标准差 | 61.1% / 0.00 / 0.00 |
| Pass@1 区间 | 61.1% – 61.1% |
| Pass@3（3 次内至少通过一次） | 61.1% |
| Pass^3（3 次全部通过） | 61.1% |
| 平均轮次（每次采样 / 全局） | 1.06 / 3.17 |
| 工具调用（3 次合计） | 57 |
| 工具错误率 | 0.0% |
| 重复读率 | 0.0% |
| 截断率 | 0.0% |
| Tokens（合计 / 每次采样均值） | 113,634（入 113,292 / 出 342）/ 37,878 |
| 费用（合计 / 每次采样均值） | $0.0000 / $0.0000（脚本 provider 不计费） |
| 总耗时 | 26,871ms |

> 多轮汇总中用例状态采用严格口径（3 次采样全部通过才记 PASS）；Token、费用、
> 耗时与工具调用是 3 次采样之和，与单次采样基线对比时需先除以 `runs`。

## 分类通过率

| 类别 | 通过 / 总数 | 通过率 |
| --- | ---: | ---: |
| refactor | 3 / 4 | 75.0% |
| bugfix | 3 / 4 | 75.0% |
| long-context | 2 / 3 | 66.7% |
| long-horizon | 1 / 1 | 100.0% |
| ci | 1 / 3 | 33.3% |
| concurrency | 1 / 3 | 33.3% |

## 逐题结果

| 用例 | 类别 | 结果 | 3 次通过 | 脚本 | 平均轮次 |
| --- | --- | :---: | ---: | :---: | ---: |
| realworld-cross-package-rename | refactor | PASS | 3/3 | 有 | 1 |
| realworld-multipkg-signature-migration | refactor | PASS | 3/3 | 有 | 1 |
| realworld-ports-dependency-inversion | refactor | PASS | 3/3 | 有 | 1 |
| realworld-failure-log-replay | bugfix | PASS | 3/3 | 有 | 1 |
| realworld-transaction-rollback | bugfix | PASS | 3/3 | 有 | 1 |
| realworld-nil-config-stack-replay | bugfix | PASS | 3/3 | 有 | 1 |
| realworld-pipeline-lost-results-race | concurrency | PASS | 3/3 | 有 | 1 |
| realworld-oversized-spec-duration | long-context | PASS | 3/3 | 有 | 1 |
| realworld-paginated-precise-edit | long-context | PASS | 3/3 | 有 | 1 |
| realworld-goal-handoff-multiturn | long-horizon | PASS | 3/3 | 有 | 2 |
| realworld-codegen-schema-drift | ci | PASS | 3/3 | 有 | 1 |
| realworld-concurrency-worker-pool | concurrency | FAIL | 0/3 | 无 | 1 |
| realworld-ci-timezone-repair | ci | FAIL | 0/3 | 无 | 1 |
| realworld-long-context-sku | long-context | FAIL | 0/3 | 无 | 1 |
| realworld-interface-extraction | refactor | FAIL | 0/3 | 无 | 1 |
| realworld-config-migration | bugfix | FAIL | 0/3 | 无 | 1 |
| realworld-global-registry-flake | concurrency | FAIL | 0/3 | 无 | 1 |
| realworld-stale-generated-file | ci | FAIL | 0/3 | 无 | 1 |

"脚本 = 无" 的 7 题没有脚本化修复，因此在离线基线里必然 FAIL。它们仍会真实
编译种子、执行 `go test ./...` 并记录失败原因，用于验证失败路径与指标管线；
补齐脚本后即可把离线基线推到更高覆盖，但**不应**把那时的数字当成模型分数。

## 新增高难度用例（P0-6）

| 用例 | 覆盖点 |
| --- | --- |
| `realworld-multipkg-signature-migration` | 5 包 + main 的 `context.Context` 贯穿迁移，漏一个调用点就编译失败 |
| `realworld-pipeline-lost-results-race` | 并发管道丢结果、计数器竞态、取消不生效三条证据同时给 |
| `realworld-goal-handoff-multiturn` | 两轮 Goal 续轮：第 1 轮写入令牌桶主体（容量/按秒补充），第 2 轮读取外部网关日志后补充 `Reset` 与时钟回退保护；后续轮真的执行工具 |
| `realworld-oversized-spec-duration` | 20 万字符（约 400 KB）规格，文末 `Normative rules` 才有效，工具预算 18 次 |
| `realworld-paginated-precise-edit` | 2600 行规则表，两处深埋错配必须分页定位后精确修改；Verify 逐行 diff，除 E1042/F2087 外任何行变化（含等量整体重写）都 FAIL |
| `realworld-ports-dependency-inversion` | 抽 `ports.Repository` 接口、`service.New(repo)`、store 适配器与 app 装配 |
| `realworld-nil-config-stack-replay` | 按 panic 栈（report → gateway → limiter）回溯可选配置 nil 根因 |
| `realworld-codegen-schema-drift` | 生成器丢失 snake_case wire 契约，必须修生成器再 `go generate` |

## 限制与已知问题

1. **不是真实模型基线**：`--eval-scripted` 直接回放固定工具调用，不经过模型推理，
   因此 Pass@1、方差、Token 费用都不能外推为模型能力。
2. **工具参数复用缺陷（provider 无关）**：非流式 `CallTools` 路径下，同一运行内
   第二次调用同名工具会复用第一次调用的参数（工具名新、参数旧）。该缺陷位于共享
   的 `CallTools` 契约路径，**与 provider 类型无关**：脚本 provider 会触发，真实
   provider 走同一契约也不能假定免疫。历史真实模型基线（148 次调用）不足以证明
   该路径没有此问题，**真实模型基线必须在本缺陷修复后重跑**；本轮不宣称真实模型
   不受影响。脚本因此让每个后续轮使用与之前轮不同的工具名（goal 用例：第 1 轮
   `write_file`，第 2 轮 `edit_file`），且多文件改动只用一个 `apply_patch` 或一次
   shell heredoc。
3. **P0-3 适配（准确口径）**：只有 `write_file` / `edit_file` 在覆盖已存在文件前
   有同路径 `read_file`。`apply_patch` 与 shell 重写（`sed -i`、`cat > heredoc`）
   不在该守卫覆盖范围内，多文件用例（signature migration、ports、rules）正是用
   这两种方式，因此不存在“每个 fixture 覆盖前都先读”的说法。
4. **真实模型饱和性未验证**：本机无 API key、网关不可达；18 题真实模型基线、
   以及"新基线不再 100% 饱和"的结论都尚未取得。这是 P0-6 的明确未完成项。
5. 脚本 provider 的费用恒为 0，Token 为引擎估算；这些字段只有在真实 provider
   下才具备比较意义。
6. 跨轮工具执行已由 `TestMultiTurnFollowUpsDriveSameSession` 锁定：3 轮各执行
   `read_file` + 写操作（共 5 次调用），最终文件内容按第 3 轮命令更新。

## 后续如何使用

- 任何 P0/P1 改动（Prompt、工具输出截断、PTC、Memory）都应对**同一 provider、
  同一 model、同一 `--eval-runs`** 跑改动前后两份 JSON，再用 `--eval-compare`
  对比；跨题量（10 题 vs 18 题）的对比只对交集用例给出回归信号。
- `--eval-compare` 对旧 JSON 向后兼容：旧报告缺失的 `runs`/`multiRun` 字段按 0
  处理，`passRate` 会回填为 `passAt1`。

```bash
forge --eval-compare docs/eval-baselines/realworld-2026-12-12.json \
  docs/eval-baselines/realworld-v0.9-pre.json
```
