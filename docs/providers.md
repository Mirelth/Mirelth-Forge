# 模型与服务商

## 内置预设

`forge --provider <名称>` 支持 15 个内置适配器工厂（其中 `azure-openai` 是 `azure` 的别名）与离线 `demo`/`mock`，共 17 个预设名：

`openai`、`anthropic`、`gemini`、`deepseek`、`qwen`、`glm`、`ollama`、`mistral`、`cohere`、`openrouter`、`siliconflow`，企业协议 `azure`（Azure OpenAI）、`vertex`（Vertex AI `generateContent`）、`bedrock`（Bedrock Converse + SigV4），以及离线的 `demo` / `mock`。

每个预设的默认环境变量在 `internal/config/config.go` 的 `Presets` 中；进程环境变量优先级最高。

## 查询模型目录

内置 models.dev 离线快照（203 providers / 7,352 models）：

```bash
forge models                       # 概览 + 前 50 条
forge models claude --limit 10     # 关键词过滤
forge models --provider openrouter # 按 provider 过滤
forge models list --limit 0        # 列出全部
```

目录只用于查询模型元数据（上下文窗口、价格、能力）；实际请求仍由 Synth provider 发出。

## 企业协议

```bash
# Azure OpenAI：deployment 在 URL 里，鉴权用 api-key 头
forge --provider azure \
  --base-url https://<resource>.openai.azure.com/openai/deployments/<deployment> \
  --model <deployment>            # AZURE_OPENAI_API_KEY / FORGE_AZURE_API_VERSION

# Vertex AI：API key（express）+ project/location
forge --provider vertex --model gemini-2.5-pro   # GOOGLE_API_KEY, VERTEX_PROJECT, VERTEX_LOCATION

# AWS Bedrock：Converse + SigV4
forge --provider bedrock --model anthropic.claude-3-5-sonnet-20241022-v2:0   # AWS_* 环境变量
```

三者都是单次非流式请求，`Stream` 由一次完成回放；工具调用使用各自的
`functionCall` / `toolUse` 形状，仍受审批、污点与审计保护。

## 自定义 OpenAI 兼容端点

```bash
forge --provider openai \
  --base-url http://127.0.0.1:8000/v1 \
  --model my-local-model
```

未知 provider 名会按 OpenAI 兼容协议构造，因此只需 `--base-url` 与 `--model`。密钥可用 `FORGE_API_KEY` 或 `--provider` 对应环境变量。

## 运行时切换

```text
/model <名称>
/provider <名称>
/context 128k
/thinking high
```

这些命令会持久化非敏感配置到 `~/.forge/config.json`；密钥不会写入该文件。

## 故障排查

- 401/403：检查 provider 对应的环境变量名，而不是只设 `FORGE_API_KEY`。
- 404：`--base-url` 通常需要包含 `/v1`。
- 模型不存在：先用 `forge models <关键词>` 确认模型 ID。

## 单请求工具调用

工具开启的回合不再需要「先流式、再非流式取 tool calls」两次请求：

- Anthropic 走 Messages SSE，OpenAI 兼容端点走 chat completions SSE，两者在同一个流式请求里直接携带工具 schema 与 tool_call 增量。
- Gemini / Cohere / Ollama 使用一次非流式 `CallTools`，把内容重新切块成流；功能一致，只是首个 token 的等待时间等于完整响应时间。
- 其余 OpenAI 兼容服务（含自定义 `--base-url`）默认按 OpenAI SSE 处理。

```bash
FORGE_STREAM_TOOLS=0 forge   # 退回旧的两次请求路径（排查兼容性问题时用）
```

回退是安全的：流式工具调用只在模型声明支持工具、且请求成功建立时启用；任何协议层错误都会落到单次 `CallTools`，不会静默丢工具调用。
