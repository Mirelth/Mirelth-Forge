# MCP：客户端与 server

## 作为客户端

Forge 读取 `~/.forge/mcp.json` 与项目 `.forge/mcp.json`，支持 stdio 与 HTTP server，工具会以 `mcp__<server>__<tool>` 注册。

项目配置默认不被信任，先执行：

```text
/mcp-trust
```

查看连接状态：`/mcp`。外部工具输出会被包裹为 `<untrusted-data>`，并触发会话污点追踪。

### 对话式配置、登录与懒加载

- 内置 `mcp-config` 技能会在对话中引导收集名称、传输方式、命令/参数或 HTTPS URL 与 OAuth 参数，再通过 `mcp_add_server` 写入 `~/.forge/mcp.json`（global）或 `<cwd>/.forge/mcp.json`（project）。项目配置写入后仍需 `/mcp-trust` 预览并确认。
- 已配置 `oauth` 的 HTTP 服务器可在会话内执行 `/mcp login <server>`，复用授权码 + PKCE（S256）流程；`/mcp reload` 重连并重新发现工具。
- `mcpLazySchemas` 默认开启：连接时只广播精简工具 schema，模型在 `mcp_describe_tool` 或首次调用时才拉取完整 input schema，减少常驻上下文；调用前会校验必填参数，schema 拉取失败会重连一次。可在 `config.json` 设 `"mcpLazySchemas": false` 关闭。

### HTTP 服务器的 OAuth 2.1（PKCE）

远程 MCP 服务器可以要求 OAuth。为该服务器加上 `oauth` 配置（`redirectUrl` 必须是回环地址，端口需与客户端注册值一致）：

```json
{
  "servers": {
    "remote": {
      "url": "https://mcp.example.com/rpc",
      "oauth": {
        "clientId": "forge-public-client",
        "authorizationUrl": "https://auth.example.com/authorize",
        "tokenUrl": "https://auth.example.com/token",
        "redirectUrl": "http://127.0.0.1:8765/callback",
        "scopes": ["mcp.read"],
        "resource": "https://mcp.example.com/rpc"
      }
    }
  }
}
```

执行一次授权：

```bash
forge mcp auth remote
```

Forge 会生成 PKCE `code_verifier/challenge` 与 `state`，打开浏览器并在 `127.0.0.1` 回调监听；授权成功后 token 以 `0600` 保存到 `~/.forge/mcp-oauth-tokens.json`。token 过期时启动会自动用 `refresh_token` 刷新；刷新失败会提示重新执行 `forge mcp auth`。`clientSecret` 可省略（公共客户端），`resource` 会作为 RFC 8707 参数发送。

## 作为 server

```bash
forge mcp serve          # 只读：需要审批的工具会返回错误
forge mcp serve --yes    # 允许写操作（仅建议在受控环境）
```

启动后通过 stdio 使用 MCP 2024-11-05 协议。支持 `initialize`、`ping`、`tools/list`、`tools/call`，以及空的 `resources/list` / `prompts/list`。

编辑器配置示例（通用 stdio 形式）：

```json
{
  "mcpServers": {
    "forge": {
      "command": "forge",
      "args": ["mcp", "serve", "--cwd", "/path/to/project"]
    }
  }
}
```

## 安全边界

- 默认拒绝所有需要审批的工具；客户端会收到 `isError: true` 与原因。
- `--yes` 会放开审批，等同于非交互自动批准，请只在自己可控的工作区使用。
- 工具仍受路径沙箱与 Plan 模式约束。
