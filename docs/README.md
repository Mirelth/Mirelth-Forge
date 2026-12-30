# Forge 文档

面向使用者的实用指南。所有命令都以仓库根目录为工作目录，并与 `forge --help` 保持一致。

## 快速入口

| 目标 | 文档 |
| --- | --- |
| 10 分钟跑通 | [getting-started.md](getting-started.md) |
| 接入模型 / 自定义端点 | [providers.md](providers.md) |
| 理解权限、沙箱与信任 | [security.md](security.md) |
| 安装与编写技能 | [skills.md](skills.md) |
| 使用子代理与团队编排 | [agents.md](agents.md) |
| 把 Forge 作为 MCP server | [mcp.md](mcp.md) |
| 跑评测与回归门禁 | [eval.md](eval.md) |
| 真实模型评测基线 | [eval-baselines/realworld-2026-12-12.md](eval-baselines/realworld-2026-12-12.md) |
| v0.9 离线管线基线（非模型分数） | [eval-baselines/realworld-v0.9-pre.md](eval-baselines/realworld-v0.9-pre.md) |
| v1.3–v1.4 全量加固、实测发版与闭环演进计划 | [roadmap-v1.4-hardening-and-closure-plan.md](roadmap-v1.4-hardening-and-closure-plan.md) |
| v1.3 全面追平旗舰实施计划 | [roadmap-v1.3-parity-plan.md](roadmap-v1.3-parity-plan.md) |
| v1.2 S+ 旗舰演进实施方案 | [roadmap-v1.2-splus-plan.md](roadmap-v1.2-splus-plan.md) |
| v1.1 路线图与验收附录 | [roadmap-v1.1-plan.md](roadmap-v1.1-plan.md) |
| 评测基线总索引 | [eval-baselines/README.md](eval-baselines/README.md) |
| v0.9 实施计划与收尾风险 | [roadmap-v0.9-plan.md](roadmap-v0.9-plan.md) |
| 发版与自更新 | [release.md](release.md) |
| 常见错误 | [troubleshooting.md](troubleshooting.md) |
| 编写 WASM 插件 | [plugin-authoring.md](plugin-authoring.md) |
| 安装签名插件 | [plugins.md](plugins.md) |
| 无头浏览器工具 | [browser.md](browser.md) |
| 程序化工具调用 / run_code | [run-code.md](run-code.md) |
| 长期记忆 v2 | [memory.md](memory.md) |
| 目标续轮与 ask_user | [goal.md](goal.md) |
| OS 沙箱级别与降级 | [sandbox.md](sandbox.md) |
| 联网搜索与 SearXNG | [web-search.md](web-search.md) |
| 用 Forge 开发 Forge | [self-bootstrap.md](self-bootstrap.md) |
| 媒体生成与理解 | [media.md](media.md) |
| 本地匿名遥测 | [telemetry.md](telemetry.md) |
| 中英界面与语言切换 | [i18n.md](i18n.md) |
| 十个端到端流程 | [cookbook/](cookbook/README.md) |

## 站点

站点由零依赖的 Go 生成器 `scripts/docs_site` 从 `docs/**/*.md` 构建：

```bash
go run ./scripts/docs_site -src docs -out dist-docs
```

推送 `docs/**` 或生成器改动后，`.github/workflows/docs.yml` 会构建并部署到 GitHub Pages（Settings → Pages → Source 选择 "GitHub Actions"）。

## 约定

- 所有示例都不含真实密钥；凭证只从进程环境或 `~/.forge/credentials.json` 读取。
- 文件工具被限制在工作目录内；涉及写操作的示例默认需要审批。
- 文档描述的是当前仓库行为，未实现的能力会明确标注。
