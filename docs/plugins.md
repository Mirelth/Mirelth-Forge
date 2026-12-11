# 签名 WASM 插件

Forge 的插件是带 Ed25519 签名的 WASM 工具。插件索引本身也必须签名；Forge 只安装**索引签名与受信公钥匹配、SHA-256 一致、WASM 签名有效**的产物。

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
