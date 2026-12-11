---
layout: default
title: Forge 文档
---

# Forge 文档

零 CGO 单二进制终端 AI 编程助手：TUI、Plan/Build、快照回滚、多语言 LSP、MCP 客户端与 server、Ed25519 签名 WASM 插件、无头浏览器沙箱、本地匿名遥测（默认关闭）。

## 快速入口

| 目标 | 文档 |
| --- | --- |
| 10 分钟跑通 | [getting-started](getting-started.md) |
| 接入模型 / 自定义端点 | [providers](providers.md) |
| 权限、沙箱与信任 | [security](security.md) |
| 技能 | [skills](skills.md) |
| 子代理与团队 | [agents](agents.md) |
| MCP | [mcp](mcp.md) |
| 评测与回归门禁 | [eval](eval.md) |
| 发版与自更新 | [release](release.md) |
| 常见错误 | [troubleshooting](troubleshooting.md) |
| 插件编写 / 安装 | [plugin-authoring](plugin-authoring.md) · [plugins](plugins.md) |
| 浏览器工具 | [browser](browser.md) |
| 本地遥测 | [telemetry](telemetry.md) |
| 中英界面 | [i18n](i18n.md) |
| 十个端到端流程 | [cookbook](cookbook/README.md) |

## 约定

- 所有示例不含真实密钥；凭证只从进程环境读取。
- 文件工具被限制在工作目录内，写操作默认需要审批。
- 文档描述当前仓库行为，未实现或被外部条件阻塞的能力会明确标注。
