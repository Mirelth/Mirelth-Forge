# Cookbook 02 · 编写并签名一个 WASM 插件

**目标**：给团队做一个只读的 `repo_audit` 工具，跑在 wazero 沙箱里，未签名或篡改即拒绝加载。

**前置**：读过 [plugin-authoring.md](../plugin-authoring.md)，有任意能导出 `tool_execute` 的 WASM 工具链（TinyGo、Rust、Zig 均可）。

## 1. 生成密钥对

签名是 Ed25519，公钥以 base64 存进 `.meta.json`，私钥不要进仓库：

```bash
go run ./.tmp/keygen   # 或任意 Ed25519 keygen，输出 base64 公私钥
```

把私钥放进发布机的密钥库，公钥记下来。

## 2. 写元数据

目录布局固定：

```text
.forge/wasm/
├── repo_audit.wasm
├── repo_audit.meta.json
└── repo_audit.sig
```

```json
{
  "name": "repo_audit",
  "description": "只读检查仓库约定",
  "version": "1.0.0",
  "executeFunc": "tool_execute",
  "parameters": { "type": "object", "properties": { "path": { "type": "string" } } },
  "publicKey": "<base64 Ed25519 公钥>"
}
```

`name` 必须与文件名一致，`executeFunc` 指向 WASM 导出函数。

## 3. 签名

`.sig` 是对 **WASM 字节**的分离签名（base64 或原始字节均可，加载器会兼容读取）：

```bash
openssl pkeyutl -sign -inkey ed25519.pem -rawin -in repo_audit.wasm | base64 > repo_audit.sig
```

## 4. 信任并验证

```bash
forge --cwd /path/to/project
```

会话内：

```text
/wasm                 # 应列出 repo_audit，并显示未信任
/wasm-trust           # 钉扎当前 .forge/wasm 的公钥
```

首次钉扎后，换密钥必须重新信任；这是有意的，不能静默升级。

## 5. 分场景验收

- Plan 模式下调用：应被工具守卫拦截。
- Build 模式：正常返回结果，输出不包含绝对路径与密钥。
- 篡改 `.wasm` 一个字节：加载失败。
- 删除 `.meta.json`：加载失败并给出缺文件错误。

```bash
go test ./internal/security/ -run WASM -count=1
```

## 发布到索引

团队内部走签名索引：

```bash
forge plugin index --index https://plugins.internal/index.json --key $PUB
forge plugin install repo_audit --index https://plugins.internal/index.json --key $PUB --project
forge plugin list
```

索引本身也验签；`sha256` 与签名任一不匹配都会拒绝安装。
