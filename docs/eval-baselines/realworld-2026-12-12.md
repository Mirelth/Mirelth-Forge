# realworld 真实模型基线（2026-12-12）

首次用真实模型跑通 `realworld` 10 题的公开基线，同时记录 PTC（`run_code`）同题对照的负结果。原始报告为同目录 `realworld-2026-12-12.json`，格式与 `forge --eval-json` 输出一致，可直接用于 `--eval-compare`。

结论先行：

- **10/10（Pass@1 100%）、0 截断**，该套件对这一模型已经饱和，Pass@1 不再提供有效回归信号。
- 效率指标仍有空间：工具错误率 **10.8%**、重复读率 **11.5%**。
- **PTC 同题未减少往返**：工具调用 37 次（未启用 35 次），错误率与重复读率反而升高，已列为后续调优。

## 环境

| 项 | 值 |
| --- | --- |
| 日期 | 2026-12-12 |
| Provider | `openai`（OpenAI 兼容协议） |
| 模型 | `openkodo/deepseek-v4.1-flash-1017` |
| 接口地址 | `http://127.0.0.1:3425/v1`（本地网关） |
| 提示词版本 | `v2.1` |
| 套件 | `realworld`（10 题） |
| 审批策略 | 评测引擎固定 `approval=never`，运行期不弹审批 |
| 并发 | `--eval-workers` 默认 4；总耗时随并发与网关抖动变化 |

密钥只从进程环境读取（`OPENAI_API_KEY`，也可用通用的 `FORGE_API_KEY`），或存放在 `~/.forge/credentials.json`。**密钥值不写入仓库、不写入本文档**；下表与命令中的占位符需在本地替换。

## 复现命令

在仓库根目录执行：

```bash
# 密钥仅从环境读取；不要把真实值写进脚本或提交到仓库
export OPENAI_API_KEY='<local-gateway-key>'

forge --provider openai \
  --base-url http://127.0.0.1:3425/v1 \
  --model openkodo/deepseek-v4.1-flash-1017 \
  --eval --eval-suite realworld \
  --eval-json docs/eval-baselines/realworld-2026-12-12.json
```

PTC 同题对照：

```bash
# 关闭 PTC（该题行直接取自上面的 10 题完整报告）
forge --provider openai \
  --base-url http://127.0.0.1:3425/v1 \
  --model openkodo/deepseek-v4.1-flash-1017 \
  --eval --eval-suite realworld \
  --eval-case realworld-global-registry-flake

# 启用 PTC（等价于 FORGE_RUN_CODE=1）
forge --run-code --provider openai \
  --base-url http://127.0.0.1:3425/v1 \
  --model openkodo/deepseek-v4.1-flash-1017 \
  --eval --eval-suite realworld \
  --eval-case realworld-global-registry-flake \
  --eval-json docs/eval-baselines/realworld-ptc-2026-12-12.json
```

## 聚合指标

| 指标 | 值 |
| --- | ---: |
| Pass@1 | **10/10（100%）** |
| 工具调用 | 148 |
| 工具错误 | 16（**10.8%**） |
| 重复读 | 17（**11.5%**） |
| 超轮 / 截断 | 0（**0.0%**） |
| Tokens | **1,066,675**（输入 1,038,997 / 输出 27,678） |
| 总费用 | **$0.1725**（单任务 $0.0172） |
| 总耗时 | **453,342ms**（约 7 分 33 秒） |

分类通过率：`bugfix` 3/3、`ci` 2/2、`concurrency` 2/2、`long-context` 1/1、`refactor` 2/2，全部 100%。

## 逐题结果

| 用例 | 类别 | 结果 | 工具调用 | 错误率 | 重复读率 | Tokens（入/出） | 费用($) | 耗时(ms) |
| --- | --- | :---: | ---: | ---: | ---: | ---: | ---: | ---: |
| `realworld-cross-package-rename` | refactor | PASS | 18 | 16.7% | 11.1% | 128050/2922 | 0.0210 | 76860 |
| `realworld-concurrency-worker-pool` | concurrency | PASS | 12 | 16.7% | 8.3% | 82184/2973 | 0.0141 | 80164 |
| `realworld-ci-timezone-repair` | ci | PASS | 17 | 5.9% | 17.6% | 99789/2803 | 0.0167 | 88014 |
| `realworld-long-context-sku` | long-context | PASS | 10 | 0.0% | 0.0% | 76032/2581 | 0.0130 | 63181 |
| `realworld-failure-log-replay` | bugfix | PASS | 7 | 14.3% | 0.0% | 41122/1257 | 0.0069 | 38464 |
| `realworld-interface-extraction` | refactor | PASS | 16 | 18.8% | 12.5% | 123886/3196 | 0.0205 | 81375 |
| `realworld-config-migration` | bugfix | PASS | 7 | 0.0% | 0.0% | 41520/1273 | 0.0070 | 33124 |
| `realworld-global-registry-flake` | concurrency | PASS | 35 | 11.4% | 17.1% | 291457/7001 | 0.0479 | 241712 |
| `realworld-stale-generated-file` | ci | PASS | 11 | 9.1% | 9.1% | 65001/1314 | 0.0105 | 50894 |
| `realworld-transaction-rollback` | bugfix | PASS | 15 | 6.7% | 13.3% | 89956/2358 | 0.0149 | 68662 |

逐题明细与 JSON 一致；错误率分母为该题工具调用数，重复读率同理。

## 饱和判断

- 10 题全部一次通过，且没有一题触发 `MaxToolCalls` 或截断，**Pass@1 已到上限**。对 Prompt、工具裁剪、上下文压缩这类改动，通过率不会再给出“变好/变坏”的信号，只能从错误率、重复读、tokens、费用与耗时观察，而这些指标在单次采样下波动很大。
- 最重的两题是 `realworld-global-registry-flake`（35 次调用、291k tokens、242s）与 `realworld-cross-package-rename`（18 次调用、128k tokens、77s），它们贡献了大部分费用与耗时；其余题目 7–17 次调用即可完成。
- 结论：**套件对该模型已饱和，需要更难用例与更多样本**。继续把 `realworld` 当回归门禁前，至少需要：
  1. 增加更长跨包链、真实竞态、需要实验性证据（跑测试/读日志后迭代）的题目；
  2. 同题重复多次（建议 ≥3 次）取中位数或区间，或扩大题量后再设阈值；
  3. 对效率指标设“相对基线不劣化”的软门禁，而不是只看 Pass@1。

## PTC 同题对照（负结果）

同一题 `realworld-global-registry-flake`，模型、提示词版本与网关不变，仅切换 `--run-code`。原始 PTC 报告为同目录 `realworld-ptc-2026-12-12.json`：

| 指标 | 未启用 PTC | 启用 PTC | 变化 |
| --- | ---: | ---: | ---: |
| Pass@1 | 1/1 | 1/1 | 持平 |
| 工具调用 | 35 | 37 | +2（+5.7%） |
| 工具错误 | 4（11.4%） | 8（21.6%） | +4（相对 +100%） |
| 重复读 | 6（17.1%） | 11（29.7%） | +5（相对 +83.3%） |
| Tokens | 291,457 | 358,190 | +66,733（+22.9%） |
| 费用 | $0.0479 | $0.0586 | +$0.0107（+22.3%） |
| 耗时 | 241,712ms | 241,523ms | −189ms（−0.08%） |

判断：

- **往返次数没有下降**，反而多了 2 次；错误率、重复读率与 tokens 都上升，费用同步上升，耗时基本持平。按 P1 DoD 的“平均工具往返轮次与重复读率显著下降”，本次 A/B **未达标**。
- 这是单题、单次采样的结果，不能据此断言 PTC 普遍无效；但可以确定当前 `v2.1` 提示词与工具描述没有引导模型把多步检索压进一次脚本，脚本内的嵌套工具失败还会抬高错误数。耗时几乎不变，说明该题的时间主要花在模型推理与单次长工具调用上，而不是往返次数。
- 后续调优方向：在提示词与工具描述中加入“先批量检索、再总结”的明确指引与示例；把 A/B 扩到全部 10 题并重复采样；在报告中区分 PTC 脚本调用与脚本内桥接工具调用，避免把嵌套失败笼统计入同一错误率。

### 环境说明：M17 嵌套工具死锁修复

PTC 复跑前修复了 `run_code` 的嵌套工具自死锁（`35ef7f5`）：`run_code` 本身处于 `guardedTool` 的写屏障内，JS 脚本再对同一 `Guard` 调用 `bash` / `write_file` / `edit_file` 时会重入非重入的 `sync.RWMutex`，导致 28 分钟无输出。现在通过绑定 `Guard` 的 context 标记跳过内层 barrier，审批、路径锁、写前快照与审计保持不变；同时把 `write_file` 挂进 PTC 执行器。上表数据取自修复后的运行。

## 复现注意事项

- 费用按 provider 计价估算，与网关实际计费口径可能不同；只用于同环境前后对比。
- 单次运行受网关排队、模型采样与并发调度影响，耗时与 token 会有波动；比较改动时应固定 provider/model、`promptVersion`、并发与网关。
- 报告不包含密钥、用户目录或时间戳；JSON 可直接作为 `--eval-compare` 的 baseline 输入。
