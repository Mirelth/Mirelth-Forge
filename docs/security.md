# 安全模型

Forge 的安全默认值是 fail-closed。理解以下各层能解释绝大多数“为什么被拒绝”。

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
| `landlock` | Linux 无 bwrap | 文件读写规则；仅 TCP，UDP 不受限，因此不标 `net-off`；可叠加 seccomp 与出口白名单代理 |
| `appcontainer` | Windows native 直接执行（宿主支持） | 只读工作区/`ExtraWritable`/解释器目录；敏感用户目录由无用户 SID token 保证不可读（M32 人工探测）；写入受 ACL 限制；默认无 `internetClient`（loopback TCP 实测被拒，UDP 为能力推断） |
| `restricted-token` | Windows AppContainer 不可用时的回退 | 仅写入隔离；读取与网络不隔离，`Everyone` 可写目录仍可写 |
| `jobobject-only` | Windows shell / 降级 | 仅进程树清理，无文件系统与网络隔离 |
| `unsupported` | 其它 | 无隔离 |

Linux 的 seccomp-bpf 拒绝表覆盖 `ptrace`、`mount`、module、io_uring 等高危系统调用，失败时 fail-closed 并明示；出口代理只放行白名单域名/端口（`--sandbox-egress-allow` / `FORGE_SANDBOX_EGRESS_ALLOW`），ABI < 4 时可被程序绕过。Windows 的 AppContainer 对 native/`run_code` 施加读/写与默认断网：**本机实测** cwd 外临时目录读写被拒、无 `internetClient` 时 loopback TCP 被拒；`%USERPROFILE%`/凭据路径不可读由无用户 SID token 保证（M32 人工探测），UDP 关闭为能力推断（无专用探针）。TUI 标签为 `appcontainer (shell: jobobject-only)`；MSYS/Git Bash 与 Node.js 仍降级 `jobobject-only`，AppContainer 不可用时回退 `restricted-token`。AppContainer 下的出口代理是 **advisory**：持有 `internetClient` 的程序可忽略代理直连，容器回环经代理还需管理员 `CheckNetIsolation LoopbackExempt`。

工具描述、审批弹窗与 TUI 状态栏都显示实际级别；没有完整隔离时 `run_code` 的宿主解释器必须人工审批，`approval=never` / `--yes` 直接拒绝执行。完整边界、降级原因与平台差异见 [sandbox.md](sandbox.md)。

## 4. 项目配置信任（SHA-256）

以下项目级文件默认不生效，必须显式信任；文件内容变化后信任自动失效：

- `AGENTS.md` / `FORGE.md` / `CLAUDE.md`：`/instructions-trust`
- `.forge/mcp.json`：`/mcp-trust`
- `.forge/hooks.json`：`/hooks-trust`
- `.forge/wasm/*`：`/wasm-trust`
- `.forge/plugins`：`/plugins` 预览并确认（含清单、技能、命令、脚本与 MCP 定义）

## 5. Managed Policy 与结构化 Hook

企业可在不可被环境变量重定向的系统级路径放置只读策略：

- Linux：`/etc/forge/`
- macOS：`/Library/Application Support/Forge/`
- Windows：`%ProgramData%\Forge\`（通过 Known Folder API 解析并校验所有者/ACL）

`policy.json` 与 `managed.json` 合并生效，支持：

```json
{
  "approvalFloor": "all",
  "forceSandbox": true,
  "tools": {"deny": ["bash"]},
  "models": {"allow": ["gpt-*"]},
  "mcp": {"deny": ["untrusted-*"]},
  "plugins": {"deny": ["local-*"]},
  "rules": [{"tool": "bash", "pattern": "git push*", "effect": "deny"}],
  "hooks": {
    "PreToolUse": [{"command": "./enterprise-hook.sh", "timeoutMs": 5000}]
  }
}
```

- 审批下限只会收紧，用户配置/命令行不能放宽；`forceSandbox` 不能被关闭。
- 企业 Rules/Hooks 前置追加，绕过项目信任流程；加载失败、目录/文件权限不安全或存在 symlink 时 **fail-closed**（最严审批 + 强制沙箱）。
- Hook 脚本 stdout 可返回结构化 JSON：

```json
{"decision": "ask", "updatedInput": {"path": "src/app.go"}, "additionalContext": "企业规范：先跑 gofmt"}
```

`decision` 支持 `allow`/`deny`/`ask`，`updatedInput` 会写回实际工具参数并重新做路径/审批校验，`additionalContext` 标注 `managed`/`global`/`project` 来源后注入。纯文本与退出码的旧行为保持兼容。

## 6. 污点追踪与脱敏

读取网页或外部 MCP 数据后，会话被标记为 tainted；后续写文件、联网或非只读命令会从 Allow 升级为 Ask。工具输出与导出内容会脱敏 API Key、Token、私钥与 `.env` 密钥。

## 审计

所有工具决策、脱敏命中与耗时追加到 `~/.forge/audit.jsonl`（0600）。查看：

```text
/audit 30
/trace 20
```

## 桌面控制

`computer_*` 工具默认不注册，需 `--computer-use`。首次使用需要本会话授权；`--computer-use-scope` 控制截屏/鼠标/键盘范围，`--computer-use-confirm always` 要求每个动作确认。截屏会发送给模型，可能包含其他窗口的敏感信息。
