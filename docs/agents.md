# 子代理、团队与 Agent 预设

## 顶层 Agent 预设

```bash
forge --agent explore    # 只读调研；强制 Plan 模式
forge --agent worker     # 执行实现
forge --agent verifier   # 独立验证
forge --agent default
```

运行中切换：

```text
/agent explore
/agent worker
```

预设绑定 `internal/runtime/prompts/agents/*.md` 的提示词包。`explore` 同时把模式切到 Plan，由工具守卫真正阻止写操作，而不只是提示词约束。

## 子代理角色

`spawn_agent` 可并发派发 1–6 个子代理。内置角色：

- `explorer`：只读检索与调用链追踪
- `architect`：只读方案设计
- `coder`：可写，默认 Worktree 隔离
- `reviewer`：只读审查
- `tester`：可写，测试与验证

查看：

```text
/agents
```

自定义角色放 `.forge/agents/<name>.md` 或 `~/.forge/agents/<name>.md`，支持 frontmatter：`name`、`description`、`readonly`、`worktree`、`provider`、`model`、`thinking`、`max_turns`。

## 团队与辩论

```text
/team <目标>         规划 → 并行执行 → 交叉审查 → 交付
/team board          查看成员状态
/team apply <成员>   合并 Worktree 子代理改动（经快照保护）
/debate <议题>       多代理正反论证
```

## 输出契约

子代理需要报告：改动的文件、运行的验证命令、未完成事项。`verifier` 不应信任实现者的结论，必须自己运行测试或检查。
