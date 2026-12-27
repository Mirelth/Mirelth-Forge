# 插件：WASM 索引与统一清单

Forge 支持两种插件：

- **签名 WASM 工具**：索引与产物都是 Ed25519 签名，Forge 只安装**索引签名与受信公钥匹配、SHA-256 一致、WASM 签名有效**的产物。
- **统一清单**：`forge.plugin.json` 可打包 Skills、Slash Commands、MCP Server 与受限提示词，按 `official`/`custom`/`local` 分级。

## 安装

```bash
# 首次安装：显式信任索引公钥
forge plugin install audit@1.0.0 \
  --index https://plugins.example.com/index.json \
  --key <32字节Ed25519公钥的base64>

# 全局安装后钉扎公钥（重启 Forge 生效）
forge plugin install audit --index index.json --key <b64> --trust

# 安装到当前项目 .forge/wasm，再在会话中执行 /wasm-trust
forge plugin install audit --index index.json --key <b64> --project

forge plugin list
forge plugin search audit --index https://plugins.example.com/index.json --key <b64>
forge plugin update --index https://plugins.example.com/index.json --key <b64>
forge plugin index --index https://plugins.example.com/index.json --key <b64>
forge plugin remove audit
```

`search` 按名称/描述过滤已验签索引；`update` 对比已安装版本并按语义化版本升级，复验索引、SHA-256 与 WASM 签名后才覆盖文件。公钥也可以预先写入 `~/.forge/trusted-wasm-keys.json`（或通过 `/wasm-trust` 钉扎项目插件），之后安装、搜索和更新均可省略 `--key`。

## 统一清单插件（`forge.plugin.json`）

WASM 之外，插件还可以用清单打包技能、斜杠命令、MCP Server 与受限提示词：

```json
{
  "schema": 1,
  "name": "team-conventions",
  "version": "1.0.0",
  "description": "团队规范与 MCP 预设",
  "skills": ["skills/review"],
  "slashCommands": ["commands/release.md"],
  "mcpServers": {
    "docs": {"command": "docs-mcp", "args": ["--stdio"]}
  },
  "systemPrompt": "回答前先检查团队规范。",
  "bundleSha256": "…",
  "signature": "…base64…",
  "publicKey": "…base64…"
}
```

安装入口同时支持 CLI 与会话内命令：

```bash
# CLI：安装、列出与移除统一清单插件
forge plugin install-manifest <目录或 forge.plugin.json> [--project] [--force] [--key <市场公钥>]
forge plugin remove-manifest <名称> [--project]
forge plugin list   # 统一展示 WASM 与 manifest 两类插件（SCOPE/TYPE/NAME/VERSION/TRUSTLEVEL/FINGERPRINT/PATH）
```

会话内命令：

```text
/plugins install <目录或 forge.plugin.json> [--project] [--force] [--key <市场公钥>]
/plugins
```

信任分级：

| 级别 | 判定 | 行为 |
| --- | --- | --- |
| `official` | 内置公钥签名 | 正常加载 |
| `custom` | 用户通过 `--key` 钉扎的市场公钥签名 | 正常加载；公钥持久化以便复验 |
| `local` | 未签名或未知密钥 | 安装与 `/plugins` 显式警告；项目插件在信任前按 local 处理 |

- 安装会拒绝绝对路径、越界路径与 symlink/junction 逃逸；`bundleSha256` 覆盖技能/命令文件，加载时复验签名与内容哈希，安装后被篡改会降级为 `local`。
- 项目级插件 MCP 定义需要先 `/mcp-trust` 预览命令/参数/URL，再确认钉扎。
- `systemPrompt`（受限长度并脱敏）**不会自动注入**，而是作为按需 `plugin-<name>-context` 技能暴露，模型需要时用 `use_skill` 读取。
- WASM 插件仍走 `forge plugin ...` 的签名索引流程，两种插件可以共存。

## 索引格式

`signature` 覆盖 `schema` + `plugins` 的紧凑 JSON（字段顺序固定为 `schema,plugins`），使用 Ed25519 对 UTF-8 字节签名；`publicKey` 是签名公钥的 base64。

```json
{
  "schema": 1,
  "plugins": [
    {
      "name": "audit",
      "description": "审计工具",
      "versions": [
        {
          "version": "1.0.0",
          "url": "https://plugins.example.com/audit-1.0.0.wasm",
          "metaUrl": "https://plugins.example.com/audit-1.0.0.meta.json",
          "sigUrl": "https://plugins.example.com/audit-1.0.0.sig",
          "sha256": "…64位十六进制…"
        }
      ]
    }
  ],
  "signature": "…base64…",
  "publicKey": "…base64…"
}
```

`.meta.json` 为 Synth 的 `WASMToolMetadata`（`name/description/version/execute_func/parameters`）。签名可放在元数据 `signature` 字段，也可由 `sigUrl` 单独提供；安装时会写入 `<name>.sig`。

## 安全边界

- 索引与产物只允许 HTTPS（`127.0.0.1` 回环 HTTP 便于本地索引）。
- 索引最大 2 MB，WASM/元数据最大 32 MB。
- 插件名只允许字母、数字、`-`、`_`，防止路径穿越。
- 未钉扎的插件不会加载（fail-closed）；`--trust` 是显式信任动作，不会在普通安装时自动发生。
- 全局插件目录为 `~/.forge/wasm`，项目插件目录为 `.forge/wasm`。
