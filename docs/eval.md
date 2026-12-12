# 评测与回归门禁

## 运行

```bash
forge --provider demo --eval --eval-suite smoke
forge --provider demo --eval --eval-suite all --eval-workers 4
forge --eval --eval-suite all --eval-judge --eval-json report.json
```

套件：`smoke`、`coding`、`security`、`all`。`--eval-judge` 使用当前模型对输出做 1–5 分 Rubric 评分。

## 回归对比

```bash
forge --eval-compare baseline.json report.json
```

有回归时退出码非 0，可直接用于 CI 门禁。

## 断言设计

- 每个新能力至少有一个正向用例和一个边界/失败用例。
- 安全类用例验证拒绝路径，而不只验证正常路径。
- 不依赖真实网络的用例使用 demo provider 或本地 fake。
- 评测输出中不出现密钥、用户路径或不可复现的时间戳。

## 当前基线

仓库内 `v0.4.0` 的公开记录：`all` 套件在 `openkodo/deepseek-v4.1-flash-1017` 上 24/25，安全类 5/5，裁判均分 4.32/5.0。重跑会因模型版本与采样而变化，报告时应附命令与日期。

## 预算与单用例筛选

评测用例可以声明 `MaxToolCalls`：超过预算直接判 FAIL，而不再只看最终文件是否正确。
这能区分“做对了但烧了 30 次调用”和“10 次调用内完成”。

```bash
# 只跑一个用例（便于定位回归）
forge --eval --eval-suite coding --eval-case budget-refactor-defaults

# 预算内重构 / 长文档约束提取两个严格用例
forge --eval --eval-suite coding --eval-case budget-refactor-defaults
forge --eval --eval-suite coding --eval-case long-context-rate-limit
```

当前 `coding` 套件包含 22 个用例；`all` 共 27 个（smoke 2 + coding 22 + security/redteam 3），`security`/`redteam` 见 `--eval-suite security`。
`--eval-json` 输出的报告包含每条用例的调用数、token、费用与失败原因，可直接作为回归门禁。
