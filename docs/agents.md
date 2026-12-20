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

## Worktree

```bash
forge -w                # 使用默认名称在 <dataDir>/worktrees 下创建/复用 worktree
forge -w feature-x      # 命名分支 forge/feature-x
forge -w feature-x --worktree-base D:/worktrees
```

- 每个 worktree 绑定命名分支 `forge/<id>`，退出后分支保留；再次进入同名 worktree 会安全复用，检测到脏状态或分支已被占用时报错，不会删除目录。
- 仓库根的 `.worktreeinclude` 列出需要复制到新 worktree 的 gitignored 本地文件（每行一个 glob/路径，`#` 开头为注释，支持目录），复制发生在 worktree 创建后，且从不覆盖目标已存在文件。
- 会话内使用 `/worktree [list|create|switch|cleanup]` 管理；切换会重建工具注册；退出时询问保留 worktree 与分支、仅删除目录，或连同分支删除。

## 蚁群（Colony / Ants）、审查门禁与辩论

```text
/colony <目标>         规划 → 并行执行 → Reviewer 审查 → 门禁合并 → 交付（别名 /ants、/team）
/colony board          查看蚁群成员状态、mission 与审查结论
/colony apply <成员>   手动合并隔离 Worktree 子代理改动（经快照保护）
/debate <议题>         多代理正反论证
```

`/colony`（以及别名 `/ants`、`/team`）在全屏 TUI 中可通过 `Alt+A` 打开交互式 **Colony Hub** 面板实时查看成员状态与输出；主循环同时支持原生并发只读工具调用（写操作串行隔离）。其写角色在各自命名分支完成后：

1. 协调器持久化 `MissionRecord`（分支、worktree、状态、审查结论、合并结果）；
2. 自动派发**只读** reviewer，基于该分支 diff、改动文件与测试结果独立审查；
3. 审查通过后按依赖顺序 rebase，运行门禁验证命令，成功才合入主分支；失败保留分支并记录 `MergeError`；
4. 用户可通过共享消息板向运行中的 worker 注入纠偏指令。

门禁配置属于受保护配置，分支内不能覆盖根仓库的验证命令。rebase 冲突或验证失败不会自动合并，需要人工处理。

## 输出契约

子代理需要报告：改动的文件、运行的验证命令、未完成事项。`verifier` 不应信任实现者的结论，必须自己运行测试或检查。
