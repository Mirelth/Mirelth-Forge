# 常见问题

## 启动即退出 / 提示未配置 API Key

交互 TUI 会用 `/setup` 引导；非交互模式必须设置对应 provider 的环境变量。先跑 `forge --selftest` 排除二进制问题。

## 工具调用被拒绝

按顺序检查：

1. 是否处于 Plan 模式（`/plan` 或 `--agent explore`）？
2. 路径是否在工作目录内？
3. 是否触发了会话污点（读过网页/MCP 数据）后的审批升级？
4. 项目配置是否尚未信任（`/instructions-trust`、`/mcp-trust`、`/hooks-trust`、`/wasm-trust`）？
5. 非交互模式是否缺少 `--yes`？

## Windows 上路径判断异常

Go 的 `filepath.IsAbs("/etc/passwd")` 在 Windows 返回 false。Forge 的路径沙箱按平台语义解析；不要用 Unix 绝对路径测试 Windows 行为。

## `forge upgrade` 失败

- 需要能访问 GitHub API 与 release 资产。
- 校验和不匹配会拒绝更新，这是预期行为。
- Windows 上替换失败通常是有其他 forge 进程占用可执行文件。
- 公司代理环境可设置 `HTTPS_PROXY`。

## MCP server 调用写工具返回错误

`forge mcp serve` 默认拒绝需要审批的工具。确认工作区可控后再加 `--yes`。

## 记忆检索为空

`memory_save` 写入 `MEMORY.md` 并同步 SQLite 索引；首次检索需要索引已建立。用 `memory_search` 留空查询返回最近条目。过期条目会被过滤，长期未用条目会降权。

## 评测结果波动

模型版本、采样温度与并发都会影响结果。对比时固定 provider/model、记录日期，并使用 `--eval-compare` 而不是目测。
