# 安全模型

Forge 的安全默认值是 fail-closed。理解这五层能解释绝大多数“为什么被拒绝”。

## 1. 路径沙箱

`read_file`、`write_file`、`edit_file`、`apply_patch` 等文件工具只允许访问工作目录内的路径。`..` 与符号链接会在解析后检查，越界直接拒绝。

## 2. 审批策略

`--approval writes`（默认）对写入类操作询问；`--approval all` 全部询问；`--approval never` 不询问（仅建议在隔离环境使用）。非交互模式默认拒绝需要审批的调用，除非传入 `--yes`。

会话内可用 `/allow`、`/deny` 管理规则；`--save` 持久化到项目 `permissions.json`。

## 3. OS 沙箱级别

沙箱不是“有/没有”二值，Forge 只声明当前平台实际能落地的边界：

| 级别 | 平台 | 隔离范围 |
| --- | --- | --- |
| `seatbelt` | macOS | 文件读（敏感目录拒绝）、写（工作目录+临时目录）、网络（默认拒绝） |
| `bwrap+net-off` | Linux 有 bubblewrap | 只读根文件系统、工作目录可写、独立网络命名空间 |
| `landlock` | Linux 无 bwrap | 文件读写规则；仅 TCP，UDP 不受限，因此不标 `net-off` |
| `restricted-token` | Windows native 直接执行 | 仅写入隔离；读取与网络不隔离，`Everyone` 可写目录仍可写 |
| `jobobject-only` | Windows shell / 降级 | 仅进程树清理，无文件系统与网络隔离 |
| `unsupported` | 其它 | 无隔离 |

工具描述、审批弹窗与 TUI 状态栏都显示实际级别；没有完整隔离时 `run_code` 的宿主解释器必须人工审批，`approval=never` / `--yes` 直接拒绝执行。完整边界、降级原因与平台差异见 [sandbox.md](sandbox.md)。

## 4. 项目配置信任（SHA-256）

以下项目级文件默认不生效，必须显式信任；文件内容变化后信任自动失效：

- `AGENTS.md` / `FORGE.md` / `CLAUDE.md`：`/instructions-trust`
- `.forge/mcp.json`：`/mcp-trust`
- `.forge/hooks.json`：`/hooks-trust`
- `.forge/wasm/*`：`/wasm-trust`

## 5. 污点追踪与脱敏

读取网页或外部 MCP 数据后，会话被标记为 tainted；后续写文件、联网或非只读命令会从 Allow 升级为 Ask。工具输出与导出内容会脱敏 API Key、Token、私钥与 `.env` 密钥。

## 审计

所有工具决策、脱敏命中与耗时追加到 `~/.forge/audit.jsonl`（0600）。查看：

```text
/audit 30
/trace 20
```

## 桌面控制

`computer_*` 工具默认不注册，需 `--computer-use`。首次使用需要本会话授权；`--computer-use-scope` 控制截屏/鼠标/键盘范围，`--computer-use-confirm always` 要求每个动作确认。截屏会发送给模型，可能包含其他窗口的敏感信息。
