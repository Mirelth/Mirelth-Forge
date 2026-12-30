---
layout: default
title: Forge 文档
---

# Forge 文档

零 CGO 单二进制终端 AI 编程助手：全屏 TUI、Build/Plan/Ask/Auto 四模式、Forge Colony（蚁群）多子代理协作、原生并发只读工具循环、快照回滚、多语言 LSP、MCP 客户端与 server、Ed25519 签名 WASM 插件、无头浏览器沙箱、本地匿名遥测（默认关闭）。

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
| 真实模型评测基线 | [realworld-2026-12-12](eval-baselines/realworld-2026-12-12.md) |
| v0.9 离线管线基线（非模型分数） | [realworld-v0.9-pre](eval-baselines/realworld-v0.9-pre.md) |
| v1.3–v1.4 全量加固、实测发版与闭环演进计划 | [roadmap-v1.4-hardening-and-closure-plan](roadmap-v1.4-hardening-and-closure-plan.md) |
| v1.3 全面追平旗舰实施计划 | [roadmap-v1.3-parity-plan](roadmap-v1.3-parity-plan.md) |
| v1.2 S+ 旗舰演进实施方案 | [roadmap-v1.2-splus-plan](roadmap-v1.2-splus-plan.md) |
| v1.1 路线图与验收附录 | [roadmap-v1.1-plan](roadmap-v1.1-plan.md) |
| 评测基线总索引 | [eval-baselines/README](eval-baselines/README.md) |
| v0.9 实施计划与收尾风险 | [roadmap-v0.9-plan](roadmap-v0.9-plan.md) |
| 发版与自更新 | [release](release.md) |
| 常见错误 | [troubleshooting](troubleshooting.md) |
| 插件编写 / 安装 | [plugin-authoring](plugin-authoring.md) · [plugins](plugins.md) |
| 浏览器工具 | [browser](browser.md) |
| 程序化工具调用 / run_code | [run-code](run-code.md) |
| 长期记忆 v2 | [memory](memory.md) |
| 目标续轮与 ask_user | [goal](goal.md) |
| OS 沙箱级别与降级 | [sandbox](sandbox.md) |
| 联网搜索与 SearXNG | [web-search](web-search.md) |
| 自举开发工作流 | [self-bootstrap](self-bootstrap.md) |
| 本地遥测 | [telemetry](telemetry.md) |
| 中英界面 | [i18n](i18n.md) |
| 十个端到端流程 | [cookbook](cookbook/README.md) |

## 联网搜索（web_search）

`web_search` 使用统一后端链：显式配置的后端优先，其后是其它已配置后端，最终以免密钥 DuckDuckGo 兜底。单个后端失败或返回空结果会自动降级，全部失败时才报错并汇总各后端原因；输出标明实际使用的 `backend`。完整配置、SearXNG opt-in 与 SSRF 边界见 [web-search.md](web-search.md)。

| config.json | 环境变量 | 说明 |
| --- | --- | --- |
| `webSearchBackend` | `FORGE_WEB_SEARCH_BACKEND` | `auto`（默认）/ `searxng` / `tavily` / `brave` / `bing` / `duckduckgo` |
| `searxngURL` | `SEARXNG_URL` | SearXNG 基址，请求 `<base>/search?q=…&format=json` |
| `searxngAllowPrivate` | `FORGE_SEARXNG_ALLOW_PRIVATE` | 自建实例位于内网/本机时开启；仅放行 `searxngURL` 的精确 origin |
| `searxngAPIKey` | `SEARXNG_API_KEY` | 可选，`X-API-Key` 头 |
| `tavilyAPIKey` | `TAVILY_API_KEY` | Tavily API Key |
| — | `BRAVE_API_KEY` / `BING_API_KEY` | 沿用既有结构化后端 |

零配置时只用 DuckDuckGo；环境变量优先于 `config.json`，保存配置不会把环境变量中的搜索密钥写盘。SearXNG 需让 `search.formats` 包含 `json`。默认拒绝内网/回环地址；自建实例仅在显式 opt-in 后放行 `searxngURL` 的精确 origin，其它后端与重定向仍走完整 SSRF 校验。单次调用总超时 45s，每个后端 15s。

## 模块状态

- **核心**：全屏 TUI（两段式状态栏 + HitMap + Win32 原生输入）、Build/Plan/Ask/Auto 四模式（`exit_plan_mode`）、原生并发只读工具循环、默认延迟工具加载、文件与 Shell 工具、LSP、MCP、Append-only 会话、快照回滚、持久记忆、Forge Colony（蚁群）与团队、Worktree 审查合并门禁、Managed Policy。
- **可选（冻结）**：`media` 媒体模块（音乐生成/理解、以图反搜、视频生成/理解）及配套图片/音频/视频工具。保留既有实现与配置兼容，不再投入新功能；相关需求优先通过 MCP 或外部工具接入。

## 约定

- 所有示例不含真实密钥；凭证只从进程环境读取。
- 文件工具被限制在工作目录内，写操作默认需要审批。
- 文档描述当前仓库行为，未实现或被外部条件阻塞的能力会明确标注。
