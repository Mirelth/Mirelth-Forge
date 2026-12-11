# WASM 插件编写

Forge 使用 wazero 执行 WASM，插件需要 Ed25519 签名与元数据。插件默认不加载。

## 目录布局

```text
.forge/wasm/
├── my_tool.wasm
├── my_tool.meta.json
└── my_tool.sig
```

`.meta.json` 描述工具名称、描述、参数 schema 与公钥；`.sig` 是对 `.wasm` 的分离签名。首次加载需要 `/wasm-trust` 钉扎公钥；之后每次加载都会验签。

## 最小流程

1. 用任意 WASM 工具链导出插件入口（参考 `internal/security/sandbox.go` 的 host ABI）。
2. 生成 Ed25519 密钥对，对 `.wasm` 字节签名，写 `.sig`。
3. 写 `.meta.json`，确保 `name` 与文件名一致。
4. 在项目内执行 `/wasm-trust`，确认工具出现在 `/wasm` 列表。
5. 在 Plan 模式下确认输入型工具被拦截；在 Build 模式下验证正常调用。

## 安全要求

- 不要依赖网络或宿主环境变量；WASM host 只暴露受限能力。
- 对输入大小、递归深度与输出长度设上限。
- 插件的错误信息不得包含密钥或绝对路径。
- 公钥钉扎后更换密钥需要重新信任，不能静默升级。

## 测试

为签名校验失败、缺失 `.meta.json`、篡改 `.wasm`、Plan 模式拦截分别写测试。未签名或验签失败必须拒绝加载。
