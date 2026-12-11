# 安全模型

Forge 的安全默认值是 fail-closed。理解这四层能解释绝大多数“为什么被拒绝”。

## 1. 路径沙箱

`read_file`、`write_file`、`edit_file`、`apply_patch` 等文件工具只允许访问工作目录内的路径。`..` 与符号链接会在解析后检查，越界直接拒绝。

## 2. 审批策略

`--approval writes`（默认）对写入类操作询问；`--approval all` 全部询问；`--approval never` 不询问（仅建议在隔离环境使用）。非交互模式默认拒绝需要审批的调用，除非传入 `--yes`。

会话内可用 `/allow`、`/deny` 管理规则；`--save` 持久化到项目 `permissions.json`。

## 3. 项目配置信任（SHA-256）

以下项目级文件默认不生效，必须显式信任；文件内容变化后信任自动失效：

- `AGENTS.md` / `FORGE.md` / `CLAUDE.md`：`/instructions-trust`
- `.forge/mcp.json`：`/mcp-trust`
- `.forge/hooks.json`：`/hooks-trust`
- `.forge/wasm/*`：`/wasm-trust`

## 4. 污点追踪与脱敏

读取网页或外部 MCP 数据后，会话被标记为 tainted；后续写文件、联网或非只读命令会从 Allow 升级为 Ask。工具输出与导出内容会脱敏 API Key、Token、私钥与 `.env` 密钥。

## 审计

所有工具决策、脱敏命中与耗时追加到 `~/.forge/audit.jsonl`（0600）。查看：

```text
/audit 30
/trace 20
```

## 桌面控制

`computer_*` 工具默认不注册，需 `--computer-use`。首次使用需要本会话授权；`--computer-use-scope` 控制截屏/鼠标/键盘范围，`--computer-use-confirm always` 要求每个动作确认。截屏会发送给模型，可能包含其他窗口的敏感信息。
