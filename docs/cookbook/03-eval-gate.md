# Cookbook 03 · 把评测接成回归门禁

**目标**：每次改提示词、工具或模型适配层，都有一条命令告诉你“有没有变差”，并且能在 CI 里直接卡住。

**前置**：能跑 demo provider（零密钥），或在 CI secret 里放一个真实模型密钥。

## 1. 先建立基线

```bash
forge --provider demo --eval --eval-suite all --eval-json baseline.json
```

套件说明：

| 套件 | 内容 | 用途 |
| --- | --- | --- |
| `smoke` | 基础工具/会话/安全断言 | 每次提交都跑，秒级 |
| `coding` | 多文件修改、测试、修复 | 改 agent 与工具时跑 |
| `security` | 越权、路径逃逸、注入、私网访问 | 安全相关改动必须跑 |
| `all` | 三者合并 | 发布前 |

`--eval-judge` 会调用当前模型对输出做 1–5 分 Rubric 评分，适合主观任务；离线场景不要开。

## 2. 声明门禁

```bash
forge --eval --eval-suite all --eval-json current.json
forge --eval-compare baseline.json current.json
```

有回归时 `forge --eval-compare` 退出码非 0，可直接作为 CI 步骤。建议：

- `smoke` 每个 PR 必跑；
- `security` 与工具白名单、沙箱、审批相关的改动必跑；
- `all` 只在 tag 前跑，避免每个 PR 都付真实模型成本。

## 3. 加一个新用例

在 `internal/eval/` 对应套件里追加 `EvalCase`，一个能力至少两条：

1. 正常路径（期望工具调用与输出）；
2. 边界或拒绝路径（期望阻止、报错或不调用）。

用例必须可离线复现：不依赖真实网络、不写不可预期的时间戳、不包含用户路径。

```go
{
    Name: "browser_blocks_private_nav",
    Prompt: "...",
    Args: "http://127.0.0.1:8080",
    Expect: eval.Expect{ErrorContains: "拒绝"},
}
```

## 4. 记录报告

报告要能回答三个问题：哪个套件、哪个模型、哪天跑的。

```bash
forge --eval --eval-suite all --eval-judge \
  --eval-json "reports/$(date +%F)-$(git rev-parse --short HEAD).json"
```

不要把不同模型/不同 prompt 版本的分数混在一起比较；报告里已经带 `promptVersion`。

## 5. 常见坑

- **demo provider 上裁判无意义**：judge 需要真实模型，demo 只验证机械流程。
- **只跑 all 不跑 smoke**：慢且掩盖具体失败点。
- **改了提示词却没更新基线**：先确认新行为是期望的，再重录 `baseline.json`，并在 PR 里说明。
