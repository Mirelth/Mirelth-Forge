# Cookbook 05 · 从 legacy TypeScript 版迁移

**目标**：把还在用 `legacy-ts/`（v0.2.0 原型）的团队工作流迁到 Go 单二进制，并保留自定义命令、技能与提示词资产。

**前置**：本机已有旧版配置；知道团队最常用的 3–5 个流程。

## 1. 明确边界

- `legacy-ts/` 是归档：从 v0.3.0 起官方实现是仓库根目录的 Go 版本。
- 两者不要共用同一份会话数据库；旧版的会话不自动迁移。
- 迁移的是**工作流**，不是 Node 运行时。

## 2. 盘点旧版资产

```bash
cd legacy-ts
rg -n "commands|skills|prompt|config" src | head -40
```

重点看：自定义命令、系统提示词、工具白名单、模型默认值。

## 3. 逐项映射

| 旧版 | Go 版 |
| --- | --- |
| 自定义命令脚本 | `.forge/commands/<名称>.md`，支持 `$ARGUMENTS` |
| 技能目录 | `.forge/skills/<名称>/SKILL.md` 或单文件 `.md` |
| 系统提示词拼接 | `internal/runtime/prompts/` 的 packs，组合 base/mode/agent/surface |
| 模型与密钥 | `~/.forge/config.json` + 环境变量，密钥不落盘 |
| 审批与沙箱 | Plan/Build + 审批规则 + 工作区限制，默认更严格 |

先迁命令与技能，再谈提示词；前者是文本，后者要跑评测确认。

## 4. 并行验证

同一任务在两边各跑一次，比较：

- 工具调用序列是否一致（旧版日志 vs `forge /trace`）；
- 写操作范围是否被限制在工作目录；
- 相同输入的 token 消耗与延迟。

```bash
forge --provider demo --selftest   # 先确认二进制健康
forge run "只读总结这个仓库的入口与测试方式"
```

## 5. 建立新基线

迁移完成后：

1. 用 `forge --eval --eval-suite all --eval-json baseline.json` 记录当前水平；
2. 把新增的命令/技能写进团队文档；
3. 在 CI 里跑 `smoke`，防止迁移期间回退。

## 6. 常见坑

- **直接拷贝旧提示词**：旧提示词假设的工具名可能已变，先对照 `/help` 与 agent 预设。
- **把密钥写进配置文件**：Go 版刻意不持久化密钥，用环境变量或 `forge --setup`。
- **继续维护两份实现**：明确截止日期；归档目录只做参考，不再接受功能提交。
