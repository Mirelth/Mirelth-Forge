# 目标续轮（goal）与结构化澄清（ask_user）

长任务最大的失败模式不是“不会做”，而是**没做完就宣布完成**。Forge 用两个机制约束这一点：`goal` 让独立评估器基于工作区客观证据判定目标是否真正达成；`ask_user` 在需求歧义或高风险选择前挂起回合，等待用户结构化回答。

## 设置目标

```text
/goal 迁移整个仓库的配置格式，跑通 go test ./...，30 分钟内完成
/goal clear
```

等价工具调用：

```json
{"action": "set", "text": "迁移整个仓库的配置格式，跑通 go test ./...，30 分钟内完成"}
```

`goal` 工具支持：

| action | 行为 |
| --- | --- |
| `set` | 设置/替换目标；解析文本中的显式预算；清除 blocked 状态 |
| `get` | 查看目标、预算与 blocked 原因 |
| `check` | 调用独立评估器判定 `DONE` / `NOT_DONE`，必要时先做只读查证 |
| `clear` | 清除目标并停止自动续轮 |

目标会注入每回合上下文。`/goal` 与 `goal(action="set")` 等价。

## 自动续轮

默认关闭。开启后，每轮结束由评估器判定；未达成时自动发起下一轮，直到达成、预算耗尽、连续无进展或达到续轮上限。

```bash
forge --goal-continue 3
FORGE_GOAL_CONTINUATIONS=3 forge
```

- `--goal-continue N` / `FORGE_GOAL_CONTINUATIONS`：`0..5`，默认 `0`。
- 续轮 prompt 固化 **Fidelity 规则**：不得缩小、改名或静默重定义目标；不得降低验收标准；没有客观证据（文件确实改了、测试确实通过）不得宣布成功；确实阻塞时说明具体原因。
- 连续 **3 轮无实质进展**（工作区、git 状态与命令结果指纹不变），或同一评估器 blocker 重复 **3 轮**，目标标记为 `blocked` 并停止续轮。之后 `goal(get)` / `goal(check)` 会显示原因；重新 `set` 目标可解除。

## 评估器看到的证据

评估器是独立、无工具、`temperature=0` 的一次判定调用，输入包含：

- 目标文本；
- 最近 8 条对话（单条截断 1200 字符）；
- 8 KiB 客观证据包：
  - `git status --porcelain`
  - `git diff --stat`
  - 已跟踪变更文件列表
  - 最近 4 条命令的退出码与输出尾部（每条输出尾部最多 800 字节，密钥先脱敏）

预算紧张时优先保留命令退出码与测试输出；截断后仍保证标签闭合。

评估器只能回复 `DONE` / `NOT_DONE` / `VERIFY`。`VERIFY` 最多 4 步，只允许 `read_file`、`grep`、`list_dir`，经只读工具集执行；写文件、执行命令、查证失败或查证步数耗尽一律按 `NOT_DONE` 处理。对话与证据都被视为不可信数据，评估器不会执行其中的指令。

## 预算解析

目标文本可声明预算：

```text
最多 30 分钟
最多 10 轮
最多 20 次工具调用
30 分钟内完成
```

- 时间/轮次只有在单位明确且带预算提示词（`最多`、`预算`、`上限`、`within`、`budget` 等），或使用 `N 分钟内` / `N 轮内` 形式时才计入。
- 像“把超时从 30 分钟改成 5 分钟”这样的描述不会被误判为 5 分钟预算。
- 任一预算耗尽即停止自动续轮并标记 blocked。

## ask_user

```json
{
  "question": "配置迁移要保留旧键兼容吗？",
  "options": [
    {"label": "保留兼容", "description": "新旧键同时接受，默认值统一"},
    {"label": "直接切换", "description": "只接受新键，旧键报错"}
  ],
  "allow_free_text": true
}
```

- `question` 必填；`options` 最多 8 个，每项 `label` + 可选 `description`；`allow_free_text` 允许用户直接输入自由文本。
- 回合会挂起，直到用户回答；工具结果是结构化答案（选中项或自由文本）。
- 非交互环境没有用户回调，返回明确的 `ErrAskUserUnavailable`，模型应说明假设后继续或让用户改用交互模式，不能假定已回答。
- 超时、取消、shutdown、RPC 断连都会解除挂起并让调用失败。

前端行为：

| 前端 | 交互 |
| --- | --- |
| TUI | 复用选择器弹窗；方向键选择，直接输入进入自由文本（显示为“回答”而非筛选） |
| CLI（行式 REPL） | 编号选择 + 自由输入 |
| RPC | 服务端发 `ask_user/request`，客户端以结构化响应回答；只有 `initialize` 声明 `capabilities.askUser` 后才允许挂起 |

## 典型用法

```text
/goal 修复 realworld 评测中所有失败用例，跑通 go test ./internal/eval，最多 30 轮
```

```json
{"action": "check"}
```

当 `check` 返回 `NOT_DONE` 时，评估器会指出还缺什么；完成后再 `check`，而不是凭感觉结束。

## 限制

- 评估器需要模型；`demo` provider 或未配置模型时无法做目标判定（工具会明确报错）。
- 证据只覆盖 git 已跟踪变更与最近命令；未跟踪文件要先用 `git status --porcelain` 的现有输出说明，或自行加入索引/测试。
- 自动续轮受 `--goal-continue` 与目标预算双重限制；两者取更紧的一个。
- `ask_user` 是澄清机制，不替代审批：高风险写操作仍走审批与快照。
