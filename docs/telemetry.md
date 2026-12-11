# 本地匿名遥测（opt-in）

Forge **默认关闭**遥测，并且**没有任何上传逻辑**：事件只追加到本机 `~/.forge/telemetry/events.jsonl`，方便用户自行检查、导出或分享。

## 开关

```bash
forge telemetry status
forge telemetry on
forge telemetry off
forge telemetry show
forge telemetry export [输出路径]
forge telemetry clear --yes
```

会话内也可以使用 `/telemetry [on|off]`。环境变量 `FORGE_TELEMETRY=1|0` 优先于配置文件。

首次以交互方式启动（TTY、无初始问题）时会询问一次：默认 `N`，输入 `y` 才开启；无论选择哪项都会写入配置，之后不再打扰。非交互模式（`run` / `-p` / 管道）、`--rpc`、`--acp`、`--serve-agui` 与 MCP server 模式不会提问。也可以在启动前设置 `FORGE_TELEMETRY` 一次性决定。

## 记录内容

每条事件包含：UTC 时间、Forge 版本、OS/架构、事件名，以及白名单字段（如 `durationMs`、`toolCalls`、`toolErrors`、`promptVersion`、`provider`、`model`）。

**不会记录**：提示词、模型回复、文件内容、文件路径、URL、查询词、API Key 或任何含 `prompt/content/message/path/secret/token/key/query` 的字段；字符串字段超过 120 字符也会丢弃。事件文件权限为 `0600`，单文件超过 5 MB 时轮转为 `events.jsonl.1`。

## 隐私边界

- 没有网络发送、没有第三方 SDK、没有远端标识符。
- 收集端不在本项目内；如果未来增加上传，必须是独立、显式且可审计的 opt-in。
- `forge telemetry clear --yes` 会删除本地事件文件。
