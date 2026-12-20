# 10 分钟跑通 Forge

## 1. 只验证二进制

```bash
forge --version        # 应输出 forge 1.1.1 ...
forge --selftest       # 离线 10/10，通过后再接模型
```

## 2. 零密钥体验

```bash
forge --provider demo
```

Demo provider 不调用网络，适合验证 TUI、工具审批、快照与 `/undo`。

## 3. 接真实模型

```bash
export FORGE_API_KEY=sk-...          # 或对应 provider 的环境变量
forge --provider anthropic --model claude-sonnet-4-5
```

也可以用一次性向导：

```bash
forge --setup
```

## 4. 第一次有效对话

```text
总结这个仓库的入口和测试方式，不要修改文件。
```

计划类任务先按 `Shift+Tab` / `Ctrl+P` 在 `build` / `plan` / `ask` / `auto` 四模式间切换到 Plan（只读；首次切 `auto` 会弹确认框），确认方案后再切回 Build。输入 `/` 可实时检索所有斜杠命令与交互式选择器（如 `/thinking`、`/skills`、`/context`、`/model`、`/colony`）。

## 5. 验证改动

```text
为 internal/config 增加一个测试并运行 go test ./internal/config
```

工具调用会显示在时间线上；写操作按审批策略询问。改动后可用 `/diff` 查看，`/undo` 回滚快照。

## 6. 常用斜杠命令

`/help`、`/build`、`/plan`、`/ask`、`/auto`、`/colony`、`/agent explore`、`/skills init`、`/cost`、`/tree`、`/export md`、`/quit`。

## 下一步

- [providers.md](providers.md)：切换模型与自定义 OpenAI 兼容端点。
- [security.md](security.md)：理解为什么某些写操作会被拒绝。
