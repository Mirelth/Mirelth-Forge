# Cookbook 01 · 接入一个新服务商

**目标**：让团队内网的 OpenAI 兼容服务（或某个尚未内置的云厂商）变成 `forge --provider myteam`，并且能在 `/provider`、`/model` 与 `forge models` 里正常出现。

**前置**：能跑 `go test ./internal/config/`，手上有一个可用的 base URL、模型 ID 和环境变量名。

## 1. 先用自定义端点验证协议

未知 provider 名按 OpenAI 兼容协议构造，所以转换协议前先证明端点可用：

```bash
export FORGE_API_KEY=sk-...
forge --provider openai \
  --base-url https://llm.internal/v1 \
  --model qwen3-coder \
  run "只回复 ok"
```

如果这条命令失败，问题在网关/鉴权/模型名，不要继续改代码。若服务是 Anthropic 或 Gemini 原生协议，则分别用 `--provider anthropic` / `--provider gemini` 验证。

## 2. 注册 provider 预设

在 `internal/config/config.go` 的三处同步增加：

- `Presets`：`BaseURL`、默认 `Model`、密钥环境变量名、协议类型。
- `ProviderOrder`：决定 `/provider` 循环顺序与 setup 向导里的位置。
- 能力位：视觉、工具调用、流式。能力位会真正驱动请求构建（`ModelSupports`），不是 UI 装饰。

```go
"myteam": {
    BaseURL: "https://llm.internal/v1",
    Model:   "qwen3-coder",
    EnvKey:  "MYTEAM_API_KEY",
    Proto:   ProtoOpenAI,
},
```

## 3. 补模型目录（可选）

`models_catalog.json.gz` 是由 `scripts/gen_models_catalog.mjs` 生成的 gzip 压缩版 models.dev 离线快照（运行时在内存中解压）。内网模型不会出现在上游目录里，因此：

- 目录用于查询，不参与请求构造，缺省不会阻塞使用；
- 需要 `/model` 补全时，手工在快照里追加条目，或接受 `--model` 直接指定。

```bash
forge models --provider myteam
forge models qwen3 --provider myteam --limit 10
```

## 4. 固定行为与回归

在 `internal/config/provider_registry_test.go` 增加断言：

- 预设存在且 base URL/模型符合预期；
- `ModelSupports` 对视觉/工具的能力位正确；
- 未知模型保持“全能力”而非意外禁用工具。

```bash
go test ./internal/config/ -run 'Catalog|ProviderRegistry' -count=1
go vet ./...
```

## 验收

- [ ] `forge --provider myteam run "只回复 ok"` 成功
- [ ] `/provider myteam`、`/model` 能看到默认模型
- [ ] `forge models --provider myteam` 不 panic
- [ ] 没有密钥写进 `~/.forge/config.json` 或日志

## 常见坑

- **401 但有 FORGE_API_KEY**：预设优先读自己的环境变量名，确认设置的是哪一个。
- **404**：base URL 通常需要 `/v1`。
- **工具调用失效**：先把能力位改对，再检查协议适配层，不要用提示词绕过。
