# Agent Skills

技能是可按需加载的 Markdown 指令包。模型在系统提示词里只看到名称与描述，匹配任务时调用 `use_skill` 读取完整正文。

## 安装内置技能

```bash
forge skills init            # 安装到 ~/.forge/skills
forge skills init --project  # 安装到 <cwd>/.forge/skills
forge skills init --force    # 覆盖同名技能
forge skills list
forge skills show code-review
```

TUI / REPL 中同样可用：`/skills init --project`、`/skills`、`/skills show code-review`。

内置 28 个技能（27 个文件技能 + `mcp-config`），覆盖代码审查、测试生成、缺陷定位、重构、迁移、API 设计、发布说明、文档、安全审计、性能分析、Git 规范、Go 并发、TypeScript、Python 打包、SQL 迁移、依赖升级、事故复盘，以及对话式 MCP 配置（`mcp-config`）。

## 查找顺序与配置

技能按以下顺序合并，同名技能后者覆盖前者：

1. `<dataDir>/skills`（默认 `~/.forge/skills`）
2. `~/.agents/skills`（可用 `FORGE_AGENTS_HOME` 覆盖用户级根）
3. `extra_skill_dirs`（`config.json`，支持绝对路径与相对 cwd 的路径）
4. 已加载的统一清单插件技能
5. 从 git 根目录向下到 cwd 的每一级 `.agents/skills`（越靠近 cwd 越优先）
6. `<cwd>/.forge/skills`

`disabled_skills` 在全部合并后按名称隐藏技能。模型面向的插件 `systemPrompt` 片段以 `plugin-<name>-context` 技能形式按需加载，不会自动注入。

```json
{
  "extra_skill_dirs": ["D:/shared/skills"],
  "disabled_skills": ["release-notes"]
}
```

## 自定义技能

目录形式（可附带引用资源）：

```text
.forge/skills/my-skill/
├── SKILL.md
└── refs/checklist.md
```

`SKILL.md`：

```markdown
---
name: my-skill
description: One line describing when to use this skill.
---
# My Skill

Steps the model should follow...
```

单文件形式也支持：`.forge/skills/my-skill.md`。技能名只允许 `[a-z0-9_-]`，项目技能覆盖同名全局技能。

## 设计建议

- 描述要写“何时使用”，不要写营销文案。
- 正文给可执行步骤和验收标准，避免泛泛而谈。
- 大段参考资料放 `refs/`，用 `use_skill` 的 `resource` 参数按需读取。
