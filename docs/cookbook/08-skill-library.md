# Cookbook 08 · 用技能库固化团队规范

**目标**：把团队反复口头交代的规则（提交规范、审查清单、迁移步骤）变成模型可按需加载的技能，而不是每次都塞进提示词。

**前置**：了解 `SKILL.md` 的 frontmatter 格式。

## 1. 安装内置技能作为起点

```bash
forge skills list
forge skills init --project     # 装到 <cwd>/.forge/skills
forge skills show code-review
```

内置 28 个技能（27 个文件技能 + `mcp-config`），覆盖代码审查、测试生成、缺陷定位、重构、迁移、API 设计、发布说明、文档、安全审计、性能分析、Git 规范、Go 并发、TypeScript、Python 打包、SQL 迁移、依赖升级、事故复盘，以及对话式 MCP 配置（`mcp-config`）。

会话内同样可用：`/skills init --project`、`/skills show code-review`。

## 2. 写一个团队技能

```text
.forge/skills/our-api-review/
├── SKILL.md
└── refs/checklist.md
```

```markdown
---
name: our-api-review
description: 审查本仓库 API 变更时使用；检查兼容性、错误码与文档。
---
# Our API Review

1. 读取 refs/checklist.md，逐项核对。
2. 任何公开字段变更必须给出兼容性说明。
3. 错误码不得复用；新增错误码要同时更新文档。
4. 输出：问题列表 + 文件:行 + 建议修复。
```

**description 写“何时使用”**，不要写营销文案；模型只看到名称与描述来决定是否加载。

## 3. 让技能真正被触发

- 名称用 `kebab-case`，与任务领域对应（`sql-migration` 比 `helper` 好）；
- 正文写步骤与判定标准，不写背景故事；
- 引用文件放 `refs/`，正文只留索引，避免一次加载过多 token。

在会话里显式验证：

```text
用 our-api-review 技能审查这个 diff
```

## 4. 与提示词、命令的分工

| 资产 | 放哪 | 何时用 |
| --- | --- | --- |
| 团队长期规范 | 技能 | 按需加载，跨任务复用 |
| 固定动作（如“生成周报”） | `.forge/commands/<名>.md` | 用户显式调用 |
| 角色行为（只读/可写） | `.forge/agents/<名>.md` | 切换 agent 时 |
| 一次性要求 | 对话里说 | 不需要固化 |

## 5. 验收

- [ ] `/skills` 能看到新技能，描述准确
- [ ] 触发后模型按步骤执行，而不是泛泛而谈
- [ ] 技能正文不含密钥、内网地址
- [ ] 项目技能覆盖同名全局技能的行为符合预期

## 常见坑

- **技能太长**：一次加载几千 token，挤掉真正上下文；拆成正文 + refs。
- **描述含糊**：`description: 帮助写代码` 永远不会被选中。
- **把审批规则写进技能**：权限由工具守卫与审批策略控制，技能不能绕过。
