# 联网搜索（web_search）

`web_search` 默认零配置可用：先走已配置的结构化后端，最后由免密钥的 DuckDuckGo 兜底。任一后端报错或返回空结果都会自动降级，全部失败才返回错误并汇总每个后端的原因；结果首行标明实际使用的 `backend`。

## 后端链

| 优先级 | 后端 | 触发条件 | 凭据 |
| --- | --- | --- | --- |
| 1 | `webSearchBackend` 指定的后端 | 显式设置 | 取决于后端 |
| 2 | SearXNG | 设置了 `searxngURL` | 可选 `X-API-Key` |
| 3 | Tavily | 设置了 `tavilyAPIKey` | `TAVILY_API_KEY` |
| 4 | Brave | 设置了 `BRAVE_API_KEY` | 仅环境变量 |
| 5 | Bing | 设置了 `BING_API_KEY` | 仅环境变量 |
| 6 | DuckDuckGo HTML | 始终存在 | 无 |

- `auto`（默认）：跳过未配置的后端，按上表顺序尝试。
- 指定具体后端：该后端即使未配置也会先尝试（随后仍按顺序回退），便于快速验证配置。
- `duckduckgo`：只用 DDG，不尝试结构化后端。

```bash
# 显式选择后端
FORGE_WEB_SEARCH_BACKEND=searxng forge

# 自建 SearXNG
SEARXNG_URL=https://searxng.example.com forge
```

`config.json`：

```json
{
  "webSearchBackend": "searxng",
  "searxngURL": "https://searxng.example.com",
  "searxngAllowPrivate": false
}
```

## 配置项

| config.json | 环境变量 | 说明 |
| --- | --- | --- |
| `webSearchBackend` | `FORGE_WEB_SEARCH_BACKEND` | `auto` / `searxng` / `tavily` / `brave` / `bing` / `duckduckgo` |
| `searxngURL` | `SEARXNG_URL` | 基址；请求 `<base>/search?q=…&format=json` |
| `searxngAPIKey` | `SEARXNG_API_KEY` | 可选，随请求发送 `X-API-Key` |
| `searxngAllowPrivate` | `FORGE_SEARXNG_ALLOW_PRIVATE` | 自建实例位于内网/本机时开启 |
| `tavilyAPIKey` | `TAVILY_API_KEY` | Tavily Key |
| — | `BRAVE_API_KEY` | Brave Search API Key |
| — | `BING_API_KEY` | Bing Web Search API Key |

环境变量优先于 `config.json`。搜索密钥不会在保存配置时写盘；`WEB_SEARCH_*` 之外的模型/媒体密钥也遵循同一规则。

## SearXNG opt-in

SearXNG 是唯一支持内网自建实例的后端，但默认仍拒绝内网地址：

- 实例必须让 `search.formats` 包含 `json`（例如 `[html, json]`），否则 `format=json` 返回 403 并触发降级。
- 实例位于回环、私有网段或本机时，必须显式设置 `searxngAllowPrivate: true` 或 `FORGE_SEARXNG_ALLOW_PRIVATE=1`。
- 该开关**只放行 `searxngURL` 精确的 scheme+host+port**：其它后端、所有重定向以及搜索结果 URL 仍走完整 SSRF 校验。
- 不开启时请使用可公网解析的域名或反向代理。

## SSRF 与超时

- 只允许 `http/https`；默认拒绝回环、私有网段、链路本地、NAT64 与云元数据地址。
- 请求前解析主机名；任一解析结果为非公网地址即拒绝，结果按会话缓存，降低 DNS 重绑定风险。
- 单次 `web_search` 总超时 45s，每个后端 15s；超时按失败降级。
- 搜索结果 URL 不会被自动抓取；需要正文时用 `web_fetch`，它有自己的防护与审批。

## 输出

```text
# Web Search (searxng): goja 性能

1. ...
   https://...
   摘要...

> 已跳过：tavily（未配置 API Key）；brave（未返回结果）
```

`limit` 默认 8，最大 12。降级原因只在发生跳过时出现，便于判断是“真的没有结果”还是“后端不可用”。

## 故障排查

| 现象 | 检查 |
| --- | --- |
| 总是 `duckduckgo` | 结构化后端未配置，或 `webSearchBackend` 指向了不可用后端 |
| SearXNG 403 | 实例没启用 `json` 格式，或 `searxngAllowPrivate` 未开启 |
| 返回“拒绝访问内网地址” | 自建实例是内网地址但没开 opt-in；或搜索结果 URL 指向内网 |
| 全部后端失败 | 看错误里汇总的每个后端原因；网络/代理与 Key 是否有效 |
| 结果为空但没报错 | 后端成功返回 0 条；输出里的 `backend` 与“已跳过”会说明链路 |

搜索不需要额外工具开关；`web_search` 默认注册。若使用 `--defer-tools`，它可能属于延迟工具，需要通过 `tool_search` 揭示后才出现在当前回合的工具列表中。
