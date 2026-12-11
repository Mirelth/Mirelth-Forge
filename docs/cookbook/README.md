# Cookbook

十个可照做的端到端流程。每篇都给出前置条件、命令、验收标准和常见坑；命令与当前 `forge --help` 对齐。

| # | 场景 | 文档 |
| --- | --- | --- |
| 01 | 接入一个新服务商 | [01-add-a-provider.md](01-add-a-provider.md) |
| 02 | 编写并签名 WASM 插件 | [02-sign-a-wasm-plugin.md](02-sign-a-wasm-plugin.md) |
| 03 | 把评测接成回归门禁 | [03-eval-gate.md](03-eval-gate.md) |
| 04 | 用 Forge 做安全审计 | [04-security-audit.md](04-security-audit.md) |
| 05 | 从 legacy TypeScript 版迁移 | [05-migrate-from-legacy-ts.md](05-migrate-from-legacy-ts.md) |
| 06 | 用 `/team` 并行交付 | [06-team-parallel-delivery.md](06-team-parallel-delivery.md) |
| 07 | 浏览器公开资料调研 | [07-browser-research.md](07-browser-research.md) |
| 08 | 用技能库固化团队规范 | [08-skill-library.md](08-skill-library.md) |
| 09 | 记忆与上下文调优 | [09-memory-and-context.md](09-memory-and-context.md) |
| 10 | 发布与自更新 | [10-release-and-upgrade.md](10-release-and-upgrade.md) |

## 约定

- 所有示例默认单二进制、零外部运行时；需要网络的地方会显式说明。
- 示例中不出现真实密钥、内网地址或用户路径。
- 未实现或被外部条件阻塞的能力会直接标注，不写成“已支持”。
