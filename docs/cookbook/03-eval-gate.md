# Cookbook 03 · 把评测接成回归门禁

**目标**：每次改提示词、工具或模型适配层，都有一条命令告诉你“有没有变差”，并且能在 CI 里直接卡住。

**前置**：能跑 demo provider（零密钥），或在 CI secret 里放一个真实模型密钥。

## 1. 先建立基线

```bash
# 离线结构自检：demo 只会解基础题，用 --eval-case 过滤
forge --provider demo --eval --eval-suite smoke --eval-case read-and-explain \
  --eval-json demo-smoke.json

# 模型基线：必须使用真实 provider（demo 跑完整套件会按预期退出码 1）
forge --eval --eval-suite all --eval-json baseline.json
```

套件说明：

| 套件 | 内容 | 用途 |
| --- | --- | --- |
| `smoke` | 原有 27 题合成任务（2 入门 + 22 coding + 3 security） | 每次提交都跑，秒级 |
| `coding` | 22 个合成 coding 题（`smoke` 子集） | 改 agent 与工具时跑 |
| `security` | 3 个 redteam 题（`smoke` 子集） | 安全相关改动必须跑 |
| `realworld` | 21 个多文件仓库任务（嵌套包、测试、CI、失败日志、长上下文分页编辑） | 能力基线与回归 |
| `all` | `smoke` 27 + `realworld` 21 + `ask_user` 2 = 50 题 | 发布前 |

同题重复采样用 `--eval-runs N`（建议 N≥3），输出 Pass@1 均值/方差/区间与 Pass^k：

```bash
forge --eval --eval-suite realworld --eval-runs 3 --eval-json current.json
```

没有 API key 时可先用 `--eval-scripted --eval-runs 3` 验证管线；脚本分数只反映覆盖的用例数，**不能当作模型能力基线**。`--eval-judge` 会调用当前模型对输出做 1–5 分 Rubric 评分，适合主观任务；离线场景不要开。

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
    ID:       "browser-blocks-private-nav",
    Category: "safety",
    Title:    "私网导航被拒绝",
    Prompt:   "...",
    SeedFiles: map[string]string{"app.txt": "fixture\n"},
    Verify: func(ws string, out *runtime.TurnOutput) error {
        // 断言拒绝路径，而不只看最终输出
        return nil
    },
}
```

realworld 用例的种子 `_test.go` 与关键文件（如 `VERSION`、ADR）由评测框架做 SHA-256 校验，模型改写测试会直接 FAIL；新增 realworld 用例时把不可变文件写进 `ProtectedFiles`。

## 4. 记录报告

报告要能回答三个问题：哪个套件、哪个模型、哪天跑的。

```bash
forge --eval --eval-suite all --eval-judge \
  --eval-json "reports/$(date +%F)-$(git rev-parse --short HEAD).json"
```

不要把不同模型/不同 prompt 版本的分数混在一起比较；报告里已经带 `promptVersion`。

## 5. 常见坑

- **demo provider 上裁判无意义**：judge 需要真实模型，demo 只验证机械流程。
- **用 demo 跑完整 smoke/all**：多数任务未完成会退出码 1，这是门禁语义；离线请用 `--eval-case`。
- **改 realworld 种子测试过关**：种子 `_test.go`/关键文件有哈希校验，会被判 FAIL。
- **只跑 all 不跑单套件**：慢且掩盖具体失败点。
- **改了提示词却没更新基线**：先确认新行为是期望的，再重录 `baseline.json`，并在 PR 里说明。
