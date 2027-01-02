# Forge — Powered by Mirelth-Synth v8.0

**基于 [Mirelth-Synth v8.0](https://github.com/Mirelth/Mirelth-Synth) 构建的零 CGO 单二进制终端 AI 编程助手**

> 当前发布版本：`v1.2.0`（`forge --version`）；下文 v1.2 / v1.3 追平条目已包含在 v1.2.0 中，v1.3.0 草稿与真实评测基线待后续专项发版（见 [CHANGELOG](CHANGELOG.md)）。

Forge 将 **Mirelth-Synth v8.0** 的工业级 Agent 运行时、弹性多模型路由、SQLite 持久化记忆、Ed25519 签名 WASM 沙箱与 AG-UI/A2A 协议能力，落地为开箱即用的单个原生可执行文件。无需 Node/Python 运行时，不依赖 CGO，下载即用。

**核心差异化定位（v1.2 / v1.3 追平）**：零 CGO 单二进制交付 · 三平台 OS 沙箱 + 污点升级防 Prompt Injection · **Workspace Progress Ledger** 跨会话/跨多天统一进度账本（回合末自动登记改动文件）+ **SQLite FTS5 v3** 中英混合分词长期记忆与可选零 CGO Embedding 重排 · 中英双语加权 `tool_search` 与 `native`/`proxy` 零击穿缓存双模式 · `NativeToolStreamer` 单流执行内核（Anthropic Extended/Interleaved Thinking、OpenAI `/v1/responses`、增量 `ToolCallDelta`、并发只读实时事件 + 流式 `bash` 与中途取消纠偏 `InterruptToolAndSteer` + 墙钟 `<time-budget-reminder>` 守卫）· 原子 `multi_edit` 与 **Hashline 行锚点编辑**。

📚 使用文档与 cookbook：[`docs/`](docs/README.md) · 安全披露：[`SECURITY.md`](SECURITY.md)

---

## 核心架构

```mermaid
flowchart TB
    UI["交互层：全屏终端 TUI / 行式 REPL (--no-tui) / 非交互 run (-p) / AG-UI SSE (--serve-agui)"]
    CAP["Forge 工程能力层：Build/Plan/Ask/Auto 四模式与 exit_plan_mode 审批 · 彩色 Diff 授权弹窗 · @文件/图片上下文 · 非线性会话树 (/fork /checkout) · Git 影子快照 (/undo) · Forge Colony 蚁群与 Worktree 审查合并门禁"]
    EXT["扩展与安全层：双语义命令沙箱 · Ed25519 签名 WASM 插件 · 信任门控 MCP · 常驻多语言 LSP (TS/Py/Go/Rust)"]
    SYNTH["Mirelth-Synth v8.0 运行时底座：10+ ResilientProvider · CapabilityAgent EventsSeq · FileLockManager · Pool 子代理池 · SQLite Memory · wazero"]

    UI --> CAP --> EXT --> SYNTH
```

---

## 为什么选择 Forge × Mirelth-Synth v8.0

| 维度 | Forge v1.2 / v1.3 追平 (Synth v8.0 底座) | Claude Code | OMP (oh-my-pi) | OpenCode | Codex CLI | Pi |
| --- | --- | --- | --- | --- | --- | --- |
| **交付形态** | **零 CGO 单个静态二进制**（Linux 裁剪后约 35–36 MB，内嵌模型目录已 gzip 压缩减重 ~1.4 MB；待上游 Synth 拆分存储依赖） | Node/Native 安装 | TypeScript / Bun | Go/TS | Rust 二进制 | 极轻 Node 包 |
| **执行内核与流式** | **`NativeToolStreamer` 单流 + Anthropic Extended/Interleaved Thinking + OpenAI `/v1/responses` + 增量 `ToolCallDelta` + 并发只读（≤8）实时事件 + 流式 `bash` 中途取消纠偏（`InterruptToolAndSteer`）+ 墙钟时间预算守卫** | 原生单流 + 后台任务 + 实时中断 | 流式循环 + 细粒度调度 | 原生循环 + LSP 闭环 | 原生单流 | 极简 Agent Loop |
| **工具发现与缓存** | **12 核心延迟加载 + 中英双语加权 `tool_search` + `native`/`proxy` 双模式 + Anthropic 原生 `defer_loading` + OpenAI/Azure `prompt_cache_key` + TUI/Eval Cache Hit% 告警** | 原生 `defer_loading` + Tool Search | 预设 + 按需扩展 | 全量/配置精简 | 内置精简工具集 | 极简 4–7 工具 |
| **模型底座与容灾** | **15 个内置适配器工厂（+ `azure-openai` 别名，含 Azure / Bedrock / Vertex；另有离线 demo/mock 共 17 个预设名）+ models.dev 离线目录（203 provider / 7,352 模型）+ 429 快速失败/流式重试** | Anthropic 为主 | 多家兼容 | 多家兼容 | OpenAI 为主 | 多家兼容 |
| **扩展与权限** | **OS 沙箱(Seatbelt/bwrap/Landlock+seccomp/AppContainer) + 污点升级 + Managed Policy + 三态规则 + Ed25519 WASM/清单插件 + Goja JS PTC** | OS 沙箱 + 三态规则 + MCP 生态 | 常规审批 + 扩展 | MCP / LSP | Seatbelt / Landlock | JS Extension |
| **会话与记忆** | **五段式跨会话进度账本（Goal/Todo/Compact/Handoff 四合一联动 + 回合末改动文件自动登记）+ SQLite FTS5 v3 中英混合分词 + 跨会话 transcript FTS + 可选 Embedding 语义重排 + 分支树 + Git 快照 + 导入 Claude Code/Codex** | `CLAUDE.md` + Auto Memory + 检查点 | 会话树 + 任务状态 | 会话历史 + Undo | 线性会话 | 树状 JSONL 会话 |
| **代码与理解** | **语法高亮/表格/多行/$EDITOR/贴图 + 实时纠偏 + `.gitignore`/`rg` + `batch_read`/`repo_map` + 原子 `multi_edit` + Hashline 行锚点编辑 + 11 个常驻 LSP 工具（只读 + `workspace_symbol`/`rename`/`code_action`）** | TUI + LSP + `rg` | **Hashline 锚点编辑** + 深度 LSP/AST | TUI + LSP + `rg` | TUI | 极简 TUI |
| **多智能体与协议** | **Colony Worktree + DAG + Reviewer 门禁 + 双向消息队列（`SendDirect`/`PollInbox`）+ 结构化 `HandoffBundle` + TUI 实时抽屉 + `/colony retry` + 默认单流 `NativeToolStreamer`；ACP / RPC / AG-UI / `forge mcp serve`** | 原生 Subagents / Teams | 多代理协同 | 多 Agent 委派 + ACP | 封闭 CLI | RPC / 扩展实现 |

---

## 安装

### 1. 下载预编译单二进制（推荐）

从 [GitHub Releases](../../releases) 下载对应平台（`linux/amd64`、`linux/arm64`、`darwin/amd64`、`darwin/arm64`、`windows/amd64`、`windows/arm64`）压缩包，解压即可直接运行 `forge` / `forge.exe`，无需任何运行时依赖。

### 2. 从源码构建（需要 Go 1.26+）

```bash
git clone https://github.com/Mirelth/Mirelth-Forge.git && cd Mirelth-Forge
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o bin/forge ./cmd/forge
./bin/forge --version
```

> 亦可通过 `go install github.com/Mirelth/Mirelth-Forge/cmd/forge@latest` 直接安装（Go 1.26+）。独立构建不依赖任何本地工作区路径。

---

## 快速开始

```bash
# 1. 零密钥离线体验（内置 Synth DemoProvider，全链路本地可跑）
forge --provider demo

# 2. 运行零网络离线自检（验证路径沙箱、WASM 验签、Git 快照、Plan 门控、AG-UI 等 13 项核心能力）
forge --selftest

# 3. 接入真实大模型启动全屏 TUI
export FORGE_API_KEY=sk-...
forge

# 4. 切换 10+ Synth Provider（环境变量只从进程环境读取，不落盘 config.json）
forge --provider anthropic                   # ANTHROPIC_API_KEY
forge --provider azure --base-url https://<resource>.openai.azure.com/openai/deployments/<deployment> --model <deployment>  # AZURE_OPENAI_API_KEY
forge --provider vertex --model gemini-2.5-pro    # GOOGLE_API_KEY + VERTEX_PROJECT / VERTEX_LOCATION
forge --provider bedrock --model anthropic.claude-3-5-sonnet-20241022-v2:0  # AWS_ACCESS_KEY_ID / AWS_SECRET_ACCESS_KEY / AWS_REGION
forge --provider gemini                      # GEMINI_API_KEY
forge --provider deepseek                    # DEEPSEEK_API_KEY
forge --provider qwen                        # DASHSCOPE_API_KEY
forge --provider glm                         # ZHIPU_API_KEY
forge --provider ollama --model qwen2.5-coder:7b
forge --base-url http://localhost:8000/v1 --model my-model

# 5. 带多模态图片或代码引用单次执行（适合脚本 / 管道）
forge --image screenshot.png run "结合截图和 @internal/runtime/engine.go 定位布局问题"
echo "扫描仓库中的潜在竞态" | forge -p

# 6. 搜索 models.dev 离线模型目录（内置 203 个 provider / 7,352 个模型，无需联网）
forge models                     # 列出内置 provider 与目录规模
forge models claude --limit 10   # 按关键词搜索模型及上下文窗口/定价
forge models openrouter          # 过滤指定 provider

# 7. 启动标准 AG-UI SSE HTTP 服务（无 --agui-token 时默认仅绑定 127.0.0.1，外网监听需设置令牌）
forge --serve-agui 127.0.0.1:8090
forge --serve-agui :8090 --agui-token "$FORGE_AGUI_TOKEN"

# 8. 启动标准 ACP (Agent Client Protocol) 或双向 JSON-RPC 2.0 Stdio 服务
forge --acp     # 适配 Zed / JetBrains / Neovim ACP 客户端
forge --rpc     # 轻量自定义双向 JSON-RPC 2.0（支持 approval/request 与 cancel）

# 9. 内置 Coding Eval：smoke 27 题快速回归 / realworld 21 个多文件任务 / all 50 题
forge --provider demo --eval --eval-suite smoke --eval-case read-and-explain  # 零密钥离线冒烟
forge --provider demo --eval --eval-suite security                          # security/redteam 3 题
forge --eval --eval-suite realworld --eval-workers 4 --eval-json report.json  # realworld 用真实模型
forge --eval --eval-suite realworld --eval-runs 3 --eval-json report.json     # 同题重复采样，输出 Pass@1 均值/方差与 Pass^k
forge --provider demo --eval --eval-suite realworld --eval-scripted --eval-runs 3  # 零密钥管线自检（非模型分数）
forge --eval --eval-suite all --eval-judge --eval-json report.json
forge --eval-compare baseline.json report.json

# 10. 长任务与效率开关
forge --max-turns 80 --defer-tools --run-code run "迁移整个仓库的配置格式并跑通测试"

# 11. 设置会话目标（独立评估器判定是否真正完成）
forge run "/goal 输出报告并用测试证明所有用例通过"

# 12. 启用桌面控制（截屏 / 鼠标 / 键盘；首次使用时需在本会话中一次性授权）
forge --computer-use

# 允许截屏/窗口枚举与鼠标，禁用键盘；每个动作都单独确认
forge --computer-use --computer-use-scope control
forge --computer-use --computer-use-confirm always

# 13. 安装 28 个内置 Agent Skills（27 个文件技能 + 按需 mcp-config；全局或当前项目）
forge skills init
forge skills init --project
forge skills list

# 14. 在命名 Worktree 中启动（分支 forge/<名称>），或导入 Claude Code / Codex 历史会话
forge -w feature-x
forge -w feature-x --worktree-base D:/worktrees
forge import-sessions --since 30d --limit 20 --dry-run
forge import-sessions --source claude --json

# 15. 把 Forge 作为 MCP stdio server 暴露给编辑器（默认只读，--yes 放开写操作）
forge mcp serve
forge mcp serve --yes

# 16. 媒体（可选模块，已冻结，不再新增功能）：图片/语音/视频/音乐生成与理解（需 FORGE_MEDIA_API_KEY；反搜需 BING_VISUAL_SEARCH_KEY）
forge run "把 @ui.png 交给 images_understand 找问题，然后 generate_image 出一版深色稿"

# 17. 自更新（需 GitHub）
forge upgrade --check
forge upgrade --yes
FORGE_MEDIA_API_KEY=sk-... forge media image "深色终端 UI 概念图" --out ui.png
FORGE_MEDIA_API_KEY=sk-... forge media transcribe meeting.mp3 --language zh

# 18. 签名 WASM 插件（索引与产物双重 Ed25519 校验）
forge plugin install audit --index https://plugins.example.com/index.json --key <公钥base64> --trust
forge plugin list

# 19. 对 HTTP MCP 服务器执行 OAuth 2.1 + PKCE
forge mcp auth remote

# 20. 无头浏览器（显式 opt-in；内网/回环请求自动拦截）
forge --browser

# 21. 本地匿名遥测（默认关闭，绝不上传）
forge telemetry status

# 22. 中英界面切换（立即生效；auto 跟随系统 locale）
forge language en
```

> **实测基准（v0.4.0）**：在 `openkodo/deepseek-v4.1-flash-1017` 上实跑当时全量 25 题 `all` 套件 + `--eval-judge`：`v2.0` 取得 **24/25 (96.0%)**，`v2.1` 优化后 **安全类（`security` + `redteam`）5/5 (100.0%)**、LLM 裁判均分 **4.32/5.0**、4 并发提速 **2.54x**。
>
> **v0.7.0 复测（当时 `all`=27 个合成用例，现归入 `smoke`）**：`all` 套件扩到 27 用例（含“预算内重构 ≤30 调用”“长文档约束提取 ≤12 调用”两个严格用例），4 并发 **27/27 (100.0%)**，208.5 s，$0.1466，工具错误 4、重复读 6。
>
> **v0.8 真实基线（2026-12-12，当时 `realworld` 10 题）**：`openkodo/deepseek-v4.1-flash-1017` 取得 **10/10 (100.0%)**，148 次工具调用、错误率 10.8%、重复读率 11.5%、0 截断、1,066,675 tokens、$0.1725、453,342ms；该 10 题套件对该模型已饱和。逐题结果、复现命令与 PTC 同题负结果见 [docs/eval-baselines/realworld-2026-12-12.md](docs/eval-baselines/realworld-2026-12-12.md)。
>
> **v0.9-pre 离线基线（2026-12-13，`realworld` 18 题）**：`--eval-scripted --eval-runs 3` 覆盖 11/18，Pass@1 **61.1%**（方差 0、0 工具错误/重复读/截断）。这是**脚本 provider 的管线自检，不是模型能力分数**；本机没有 API key、模型网关不可达，**真实模型在 18 题上的非饱和基线尚未产出**。报告与限制见 [docs/eval-baselines/realworld-v0.9-pre.md](docs/eval-baselines/realworld-v0.9-pre.md)。
>
> 当前 `all` = `smoke` 27 + `realworld` 21 + `ask_user` 2 = 50 题。
>
> 另有 3 个不调用模型的离线守卫回归（PTC thenable 超时、Windows MSYS 启动器识别、记忆密钥脱敏），由 `go test ./internal/eval` 执行；如何把真实卡点沉淀成回归见 [docs/self-bootstrap.md](docs/self-bootstrap.md)。

首次运行会在 `~/.forge/`（可通过 `FORGE_HOME` 覆盖）创建 `config.json` 与 `memory.db`。`config.json` 不包含任何密钥；若通过 `/setup` 选择保存凭证，API Key 会单独写入 `~/.forge/credentials.json`（`0600` 权限），且进程环境变量（如 `FORGE_API_KEY`）始终具有最高优先级。

---

## 联网搜索配置（web_search）

`web_search` 使用统一后端链：显式配置的后端优先，其后是其它已配置后端，最终以免密钥 DuckDuckGo 兜底。任一后端报错或返回空结果会自动降级到下一个，全部失败时才返回错误并汇总每个后端的原因；输出首行标明实际使用的 `backend`。

| config.json | 环境变量 | 说明 |
| --- | --- | --- |
| `webSearchBackend` | `FORGE_WEB_SEARCH_BACKEND` | `auto`（默认）/ `searxng` / `tavily` / `brave` / `bing` / `duckduckgo` |
| `searxngURL` | `SEARXNG_URL` | SearXNG 实例基址；请求 `<base>/search?q=…&format=json` |
| `searxngAllowPrivate` | `FORGE_SEARXNG_ALLOW_PRIVATE` | 仅当自建实例位于内网/本机时开启；只放行 `searxngURL` 的精确 origin |
| `searxngAPIKey` | `SEARXNG_API_KEY` | 可选，随请求以 `X-API-Key` 头发送 |
| `tavilyAPIKey` | `TAVILY_API_KEY` | Tavily API Key（`POST https://api.tavily.com/search`） |
| — | `BRAVE_API_KEY` | 沿用既有 Brave 后端 |
| — | `BING_API_KEY` | 沿用既有 Bing 后端 |

```json
{
  "webSearchBackend": "searxng",
  "searxngURL": "https://searxng.example.com"
}
```

- 零配置时只使用 DuckDuckGo，行为与旧版一致；环境变量优先于 `config.json`。
- `config.json` 中的 `searxngAPIKey` / `tavilyAPIKey` 会被读取，保存配置时原样保留；环境变量中的搜索密钥绝不会写盘（推荐用环境变量）。
- SearXNG 实例必须让 `search.formats` 包含 `json`（例如 `[html, json]`），否则 `format=json` 返回 403 并触发降级。
- 默认拒绝回环、私有网段、链路本地与云元数据地址。自建 SearXNG 位于内网/本机时，需显式设置 `"searxngAllowPrivate": true` 或 `FORGE_SEARXNG_ALLOW_PRIVATE=1`：仅放行 `searxngURL` 精确的 scheme+host+port，其它后端、所有重定向以及搜索结果 URL 仍走完整 SSRF 校验。不开启时请使用可公网解析的域名或反向代理。
- 单次 `web_search` 总超时为 45s，每个后端请求超时 15s；超时按失败降级。搜索结果 URL 不会被自动抓取，抓取仍由 `web_fetch` 按其独立防护执行。

### 媒体模块（冻结）

`media`（音乐生成/理解、以图反搜、视频生成/理解）及配套的图片/音频/视频工具属于非核心可选模块，现已冻结：保留既有实现与配置兼容，不再投入新功能。相关需求请优先通过 MCP 或外部工具接入。

---

## 程序化工具调用、长期记忆与目标续轮

### run_code / PTC

`--run-code` / `FORGE_RUN_CODE=1` 启用 `run_code`。默认 `language=javascript` 在进程内 goja VM（零 CGO）执行，不启动宿主解释器；`tools.read_file/grep/glob/list_dir/edit_file/bash/web_search` 全部经 Guard，`tools.parallel` 并发只读调用，`store/load` 把大结果留在沙箱内。资源上限、thenable 收尾与宿主解释器隔离边界见 [docs/run-code.md](docs/run-code.md)。

```js
const files = tools.glob({pattern: "internal/**/*.go"});
const hits = [];
for (const path of files.split("\n")) {
  if (path && tools.read_file({path}).includes("TODO")) hits.push(path);
}
hits;
```

### Memory v2

自动记忆默认开启（`autoMemory`），抽取模式 `memoryExtraction=llm|heuristic|off`。四类记忆（用户偏好 / 本会话约定 / 事实与决策 / 做法与避坑）要求证据可溯源，区分 `global`/`project` 作用域；密钥内容替换为 `[REDACTED]`，以密钥为证据的条目整体丢弃。配置、整合与召回规则见 [docs/memory.md](docs/memory.md)。

### Goal 与 ask_user

`/goal <目标>` 设置会话目标，`--goal-continue N`（0..5）开启自动续轮。独立评估器读取 git 变更、命令退出码与测试输出，可按需做最多 4 步只读查证；目标文本可声明分钟/轮次/工具调用预算，连续 3 轮无进展会标记 `blocked`。`ask_user` 在 TUI/CLI/RPC 中挂起并等待结构化回答。详见 [docs/goal.md](docs/goal.md)。

### 工具输出、分页与后台任务

- 非豁免工具输出默认受 50,000 字符与 2,000 字符单行上限约束，超限内容落到 `Outputs`，上下文只保留头尾预览与 `read_tool_output` 指引。
- `read_file` 支持 `max_chars`（默认/上限 100,000）、超大文件流式分页与 `Next Read` 参数；同一区间重复读取会按 3/5/8/12 阶梯警示，第 12 次直接拦截。
- `write_file` 覆盖已有文件前必须先 `read_file`；`apply_patch` 会做写前陈旧校验。`edit_file`/`write_file`/`multi_edit` 保留 UTF-16/GBK 编码与 CRLF/LF。
- 原子 `multi_edit` 支持一次提交多处修改（全部校验通过才落盘，任一 hunk 失败零写入）；可选 **Hashline 行锚点编辑**（`read_file(hashlines=true)` 或 `FORGE_HASHLINE=1` 输出 `行号#3位哈希`，`edit_file`/`multi_edit` 支持 `start_anchor`/`end_anchor` 锚点校验，消除长文件 `old_string` 失配）。
- `grep` 默认 `output_mode=files_with_matches`，需要行内容时显式传 `content`；支持 `case_sensitive`、`context`、`multiline`、`offset`、`head_limit`。
- 前台 `bash` 超时但仍在运行时会自动移交后台并返回 `task_id`，不再直接杀掉；`cron_create`/`cron_list`/`cron_delete` 支持 5 段本地时间、一次性任务与默认 7 天过期。

### Plan 模式与 exit_plan_mode

Plan 模式只读探索后调用 `exit_plan_mode` 提交方案；摘要与完整计划持久化到 `<dataDir>/plans/<session>.md`，可用 `options[]` 让用户在多个方案中选择。批准后自动切回 Build；选择“继续修订”或输入反馈则留在 Plan。非交互环境会返回明确错误，不会假装已批准。详见 [docs/agents.md](docs/agents.md) 与 [docs/goal.md](docs/goal.md)。

### OS 沙箱级别与降级

状态栏与工具描述显示实际级别与附加层：`bwrap+net-off` / `seatbelt` / `landlock` / `landlock+seccomp+egress` / `appcontainer` / `restricted-token` / `jobobject-only`。

- **Linux**：无 bwrap 的 Landlock 路径在 `exec` 前安装纯 Go seccomp-bpf 过滤（`ptrace`、`mount`、module、io_uring 等），并可启用本地 HTTP/CONNECT/SOCKS5 出口白名单代理（`--sandbox-egress-allow` / `FORGE_SANDBOX_EGRESS_ALLOW`）。seccomp 探测失败会如实降级并写明原因；ABI<4 时代理只靠环境变量引导，可被程序绕过；Landlock 本身不限制 UDP。
- **Windows**：宿主支持时，native 直接执行与 `run_code` 使用 **AppContainer**。**本机实测**：工作区 + `ExtraWritable` + 私有 temp 可写，cwd 外临时目录读写被拒，未授予 `internetClient` 时 loopback TCP 被拒（`sandbox_windows_appcontainer_test.go`、`TestRunCodeRealPlanPythonWindows`）。**由 token/ACL 保证**：AppContainer 不含用户 SID，`%USERPROFILE%` 下 `.ssh`/`.aws`/`.gnupg`/`.kube`/`.docker`/凭据默认不可读（M32 人工探测）；未授予 `internetClient` 时 UDP 也不可用（能力推断，无专用 UDP 探针）。状态栏显示 `appcontainer (shell: jobobject-only)`，因为 `bash`/后台 shell、MSYS/Git Bash 与 Node.js 仍降级 `jobobject-only`；AppContainer 不可用时回退 `restricted-token`（仅写隔离）。AppContainer 下的出口白名单是 **advisory**：持有 `internetClient` 的程序可忽略代理直连，容器回环经代理还需管理员 `CheckNetIsolation LoopbackExempt`。
- **企业治理**：系统级 `policy.json`/`managed.json` 可强制审批下限、禁用工具、强制沙箱并前置企业 Rules/Hooks；加载失败按 fail-closed 处理。详见 [docs/security.md](docs/security.md) 与 [docs/sandbox.md](docs/sandbox.md)。

---

## Computer Use 桌面控制（可选）

`--computer-use` 会注册一组零 CGO 的桌面自动化工具，让 Agent 在「截屏 → 视觉分析 → 点击/输入 → 再截屏确认」的闭环中操作桌面应用：

| 工具 | 作用 |
| --- | --- |
| `computer_screenshot` | 截取主显示器、指定 `display`、指定 `window` 或 `region` 为 PNG；视觉模型可用时默认自动分析画面（`analyze=false` 可关闭） |
| `computer_displays` | 枚举显示器（索引、名称、主屏标记、虚拟桌面坐标与尺寸） |
| `computer_windows` | 枚举可见窗口（ID、PID、标题、边界），可用 `filter` 按标题过滤 |
| `computer_focus` | 激活窗口（按窗口 ID 或唯一标题子串） |
| `computer_move` | 移动鼠标到坐标 |
| `computer_click` | 左/右/中键单击、双击（`count` 1~3） |
| `computer_drag` | 按住鼠标从起点拖拽到终点 |
| `computer_type` | 向焦点窗口输入 Unicode 文本（中文安全，临时借用剪贴板） |
| `computer_key` | 发送快捷键（`ctrl+c`、`alt+tab`、`enter`、`f5`…） |
| `computer_scroll` | 在指定坐标（可省略坐标、沿用当前指针）滚轮滚动（上/下/左/右，1~20 步） |

**授权范围与确认粒度**

- `--computer-use-scope capture`：只注册 `computer_screenshot` / `computer_displays` / `computer_windows`，适合只看不动。
- `--computer-use-scope control`：在 capture 基础上开放鼠标类工具（move / click / drag / scroll / focus），禁用键盘。
- `--computer-use-scope full`（默认）：全部工具，包括 `computer_type` / `computer_key`。
- `--computer-use-confirm session`（默认）：首次调用时一次性授权，之后本会话不再询问。
- `--computer-use-confirm always`：每次截屏或鼠标/键盘动作都单独确认；只有不暴露像素的 `computer_displays` / `computer_windows` 枚举免于重复确认。

**平台依赖**

- **Windows**：内置 PowerShell 5.1 + GDI 截屏 + `SendKeys`/剪贴板输入，无需额外安装（本机已验证 2560×1440 截屏）。后端维持一个常驻 PowerShell helper，首次调用支付 `Add-Type` 编译成本，之后单次动作实测平均约 **5ms**（30 次 `Move`），不会每次重新拉起进程。
- **macOS**：使用 `screencapture` 与 `osascript`；需在「系统设置 → 隐私与安全性 → 辅助功能」中授权终端；移动/拖拽/右键点击需 `brew install cliclick`。
- **Linux**：截屏自动选择 `grim`（Wayland）/`gnome-screenshot`/ImageMagick `import`/`scrot`；鼠标键盘输入需要 `xdotool`。Wayland 下建议使用 `grim` + 具备 XWayland 的 `xdotool`，或改用发行版对应的输入工具。

**安全边界**

- 默认**关闭**；只有显式传入 `--computer-use` 或在 `config.json` 设置 `"computerUse": true` 才会注册这些工具，避免无谓的提示词与工具面开销。
- 首次调用任一 `computer_*` 工具时，会在 TUI 中弹出**一次性会话授权**；拒绝后本会话不再执行桌面操作（粘性拒绝，不会反复弹窗）。`--approval never` / `--yes` 视为已授权；`--computer-use-confirm always` 则把确认细化到每次截屏/输入动作。
- `computer_screenshot` 会把屏幕视为**不可信数据源**并标记会话污点；`analyze` 返回的视觉描述包裹在 `<untrusted-data>` 中，防止屏幕文字里的间接 Prompt 注入。
- Plan（只读规划）模式会拦截所有输入型工具；`computer_type` 的审计日志只记录字符数，**不落盘输入内容**。
- 截图保存在 `<dataDir>/computer/screenshots/`（默认 `~/.forge/`），自动保留最近 50 张；子代理不会获得任何桌面控制工具。
- 坐标统一使用**截图像素空间**，HiDPI 平台由后端自动换算系统输入坐标。多显示器使用虚拟桌面绝对坐标（副屏位于主屏左侧/上方时坐标为负，工具接受负数）；区域/窗口截图会在结果中返回 `origin`，点击时需自行加上偏移。
- 窗口枚举在 Windows 上基于 `EnumWindows`，macOS 需要「辅助功能」权限，Linux 依赖 `xdotool`；Wayland 下窗口与输入能力受合成器限制。
- 视觉模型可用时截屏默认自动分析（每次产生一次多模态调用，计入 Token/费用）；传 `analyze=false` 可只落盘不分析。
- macOS 的滚轮以 `PageUp`/`PageDown` 翻页模拟（`cliclick` 不提供滚轮事件），且移动/拖拽/右键点击依赖 `cliclick`；Windows/Linux 为原生滚轮事件。

**真机 / CI 验证**

```bash
# 截屏冒烟（三平台）
go test -tags manual -run TestManualRealCapture -v ./internal/computeruse

# Windows 真机输入回环：临时 WinForms 窗口，move → click → Unicode type → key → click
go test -tags manual -run TestManualWindowsInputRoundTrip -v ./internal/computeruse
# 常驻 helper 延迟基准（应稳定在 100ms 以内）
go test -tags manual -run TestManualWindowsActionLatency -v ./internal/computeruse

# Linux / Xvfb 全链路：指针移动、窗口枚举、focus、type、Enter、截图
xvfb-run -a -s "-screen 0 1280x800x24" \
  go test -tags manual -run TestManualLinuxInputRoundTrip -v ./internal/computeruse

# macOS 冒烟：无 GUI/TCC 权限时给出 skip 原因
go test -tags manual -run TestManualDarwinEnvironment -v ./internal/computeruse
```

GitHub Actions 的 `.github/workflows/computeruse.yml` 在 Ubuntu 上用 Xvfb + xdotool + xterm + ImageMagick 跑 Linux 全链路，在 macOS 上跑环境冒烟（托管 runner 通常没有屏幕录制/辅助功能授权，因此会明确 skip），Windows 仅跑单元测试——真正的 Windows 输入回环需在真机执行上面的 manual test。

> 建议在虚拟机、沙箱或专用桌面环境中使用，并避免在截屏中包含密码管理器、聊天工具等敏感窗口。

---

## 插件、浏览器与遥测

- **签名插件索引**：`forge plugin search|install|update <名称>[@版本] --index <https|文件> --key <公钥>`。索引 `schema+plugins` 与 WASM 产物均需 Ed25519 验签，产物还要匹配索引 SHA-256；未钉扎公钥的全局插件不会加载。`--project` 安装到 `.forge/wasm` 后执行 `/wasm-trust`，`--trust` 则把索引公钥钉扎到全局。
- **统一插件清单**：`forge.plugin.json` 可打包 Skills、Slash Commands、MCP Server 与受限 Prompt 片段，按 `official`（内置公钥）/ `custom`（市场公钥）/ `local`（未签名，显式警告）分级；安装校验路径与 symlink/junction 逃逸。支持 CLI `forge plugin install-manifest|remove-manifest` 与 TUI `/plugins install <目录> [--project] [--key <公钥>]` 两种入口；Prompt 片段作为按需 `plugin-<name>-context` 技能暴露，不会自动注入。详见 [docs/plugins.md](docs/plugins.md)。
- **无头浏览器**：`--browser` / `FORGE_BROWSER=1` 启用 `browser_open|observe|extract|click|type|screenshot|program`。`observe` 生成稳定的 `@e1…` ref，`program` 在 goja 沙箱中一次完成多步 `page.*` 操作；基于 CDP 的 `Fetch.enable` 拦截每个请求，只允许公网 http/https；回环、私有网段、链路本地、NAT64 与云元数据地址全部拦截，密码字段始终脱敏。详见 [docs/browser.md](docs/browser.md)。
- **MCP OAuth 2.1**：HTTP MCP 服务器配置 `oauth` 后执行 `forge mcp auth <名称>`，使用 S256 PKCE + state + 回环回调，token 以 `0600` 保存并自动 refresh。详见 [docs/mcp.md](docs/mcp.md#http-服务器的-oauth-21pkce)。
- **本地匿名遥测**：默认关闭，只写本机 `~/.forge/telemetry/events.jsonl`，不含提示词/路径/密钥，且没有任何上传逻辑。详见 [docs/telemetry.md](docs/telemetry.md)。
- **中英双语界面**：763 条 locale 覆盖 TUI、Colony Hub、四模式、交互选择器、Todo/Diff/Bash 富卡片、Worktree/Plan 面板与交互命令，`/language` 热切换、`forge language` 写入本机、`FORGE_LANG` 临时覆盖；`forge --help` 与子命令 usage 仍为中文。详见 [docs/i18n.md](docs/i18n.md)。

---

## 全屏终端 TUI 与快捷键

直接运行 `forge` 默认进入零 CGO 全屏备用屏幕 TUI（支持 Windows Terminal / macOS / Linux，也可通过 `--no-tui` 回退为轻量行式 REPL）。具备高清半块渐变 Logo 三阶段启动动画、两段式底部状态栏（OMP 风格顶部嵌入分隔线 + 底部清爽提示栏）、实时计时与回合统计脚标、行级富 Diff 与语法高亮 Bash 卡片、全屏左键 `HitMap` 点击交互（点状态栏切模式/模型/思考/沙箱，点卡片展开折叠、复制、重试与勾选 Todo）。Windows 端采用原生 `ReadConsoleInputW` 与鼠标滚轮模式，杜绝 `^[[Z` 泄漏并恢复滚轮翻页；交互模式默认开启延迟工具加载（`Ctrl+F` 切换），支持 `~/.forge/keybindings.json` 自定义快捷键并可通过 `/reload` 热重载。

| 快捷键 | 作用 |
| --- | --- |
| `Tab` | 触发或切换 `@文件/@目录/@图片` 模糊补全与 `/斜杠命令` 自动补全（支持排序检索与四方向选择） |
| `↑` / `↓` | 在补全弹窗/选择器中移动（支持鼠标滚轮）；弹窗关闭时浏览历史输入 |
| `Enter` / `Shift+Enter` | 提交消息（流式运行中提交即注入 **Mid-turn 实时纠偏**）；`Shift+Enter` / `Alt+Enter` 多行换行 |
| `Shift+Tab` / `Ctrl+P` | 在 `build` / `plan` / `ask` / `auto` 四模式间循环切换（首次进入 `auto` 弹确认框；弹窗打开时 `Shift+Tab` 向上切换候选） |
| `Alt+A` | 打开 / 关闭 **Forge Colony（蚁群）** 交互式协作面板 |
| `Alt+T` | 打开 / 关闭交互式分组任务步骤清单（Todo）面板 |
| `Alt+E` | 折叠 / 展开工具调用轨迹 |
| `Alt+P` | 快速切换预设/近期模型 |
| `Ctrl+F` | 切换延迟加载工具（默认开启 `defer` ↔ `full`） |
| `Ctrl+Y` / `/copy` | 复制最新一条助手回复到剪贴板 |
| `Ctrl+R` / `Ctrl+S` | 模糊检索历史输入 / 全文检索当前对话 |
| `Ctrl+Z` / `Ctrl+←/→` / `Ctrl+Backspace` | 输入撤销 / 按词移动 / 按词删除 |
| `Esc×2` | 空闲时双击 `Esc` 打开检查点回溯选择器 |
| `Ctrl+V` / `/paste` | 直接从系统剪贴板粘贴文本或截图挂载到下一条多模态消息（亦支持拖拽图片） |
| `Ctrl+X` / `/editor` | 唤起外部 `$VISUAL` / `$EDITOR` 编写长提示词并载入 |
| `Ctrl+G` / `/setup` | 打开交互式环境引导向导 |
| `Alt+M` / `/mouse` | 切换鼠标滚轮捕获与终端原生拖选复制 |
| `Ctrl+T` / `Ctrl+O` | 展开 / 折叠模型推理思考过程（Thinking） / 展开折叠长工具输出 |
| `PgUp` / `PgDn` / 鼠标滚轮 | 上下滚动历史对话流；`End` 回到最新输出 |
| `Ctrl+L` | 清空屏幕视图（不销毁后台非线性会话树与快照） |
| `Ctrl+C` / `Esc` | 推理期间中止本轮生成；空闲时双击 `Ctrl+C` 或按 `Ctrl+D` 退出 |

遇到需要授权的写文件或危险 Bash 操作时，TUI 底部会弹出彩色 **Diff 预览授权框**：按 `y` 允许、按 `n`/`Esc` 拒绝、按 `a` 本会话记住精确/目录规则、按 `s` 持久化到项目 `.forge/permissions.json`。

---

## 交互斜杠命令

| 命令 | 说明 |
| --- | --- |
| `/build` / `/plan` / `/ask` / `/auto` | 切换四种工作模式（可读写执行 / 只读规划 / 写前逐次确认 / 全自动免确认）；首次进入 `/auto` 会弹出确认框 |
| `/tools [defer\|full]` | 查看或切换延迟工具加载（交互模式默认开启 `defer`，快捷键 `Ctrl+F`） |
| `/copy` | 复制最新一条助手回复到剪贴板（快捷键 `Ctrl+Y`） |
| `/reload` | 热重载 `~/.forge/keybindings.json` 与相关配置 |
| `/setup`（或 `Ctrl+G`） | 打开交互式环境引导向导（服务商 / API Key / 接口地址 / 上下文长度 / 思考强度） |
| `/thinking [级别]` | 查看、选择或热切换思考强度（`off` / `low` / `medium` / `high`，无参数打开交互选择器） |
| `/context [长度]` | 查看、选择或设置上下文窗口预算（`32k` / `64k` / `128k` / `200k` / `1M`，无参数打开交互选择器） |
| `/compact [重点]` | 语义压缩早期对话，释放上下文窗口（原历史保留在 `pre-compact-*` 分支） |
| `/cost` | 查看本会话 Token 用量、上下文占用比例与估算费用 |
| `/resume [id\|latest\|all\|search <词>]` | 列出/恢复历史会话；`all` 跨工作区，`search` 全文检索标题与对话片段 |
| `/tasks [output\|kill]` | 查看、读取输出或终止 `bash(background=true)` 后台任务 |
| `/todo` | 打开交互式分组任务步骤清单面板（快捷键 `Alt+T`，支持切换状态） |
| `/commands` | 查看 `~/.forge/commands/*.md` 与 `.forge/commands/*.md` 自定义斜杠模板命令 |
| `/agents` | 查看内置（`explorer`/`architect`/`coder`/`reviewer`/`tester`）与 `.forge/agents/*.md` 自定义子代理角色 |
| `/colony <目标>`（别名 `/ants`、`/team`） | 启动 **Forge Colony（蚁群）** 多子代理协作（规划 → 并发执行 + Worktree 隔离 → Reviewer 交叉审查 → 门禁合并交付），按 `Alt+A` 打开交互式 Colony Hub 面板 |
| `/colony board` / `/colony apply <成员>` | 查看蚁群共享任务板与消息板，或将隔离 Worktree 改动经快照保护后合回主工作区 |
| `/worktree [list\|create\|switch\|cleanup]` | 管理命名分支 Worktree；退出时询问保留/删除目录与分支 |
| `/debate <议题>` | 调用 Synth v8.0 原生 `NewDebate` 启动正反双代理结构化架构辩论 |
| `/tree` | 打印当前会话的非线性分支拓扑树 |
| `/fork <分支> [节点id]` | 从当前 HEAD 或历史节点分叉探索替代技术方案 |
| `/checkout <分支\|节点id>` | 切换回任意活跃分支或历史节点继续对话 |
| `/undo [编号] [--keep-chat]` | 从 Git 影子快照 `refs/forge/checkpoints/*` 回滚代码（默认同步回退对话树，原对话保留在 `undo-<id>` 分支） |
| `/checkpoints` | 列出本会话所有已创建的代码与对话检查点 |
| `/diff` | 显示当前工作区未提交的彩色 Unified Diff |
| `/allow [规则] [--save]` | 查看或新增三态权限规则（支持 `allow:`/`ask:`/`deny:` 前缀与 `web_fetch:<域名>`） |
| `/deny <规则> [--block] [--save]` | 撤销授权规则或新增拒绝黑名单规则（Deny > Ask > Allow） |
| `/memory [add\|global\|clear\|auto]` | 查看或管理跨会话持久记忆；`auto on\|off` 切换轮次后的异步提取（自动合并近重复、区分项目/全局） |
| `/models [服务商]` | 查看内置模型目录、上下文窗口与 Token/Cache 定价 |
| `/at <关键词>` | 模糊检索工作区路径（遵循 `.gitignore`，对话中 `@片段` 自动注入；`read_file` 支持 `.ipynb`） |
| `/image <路径>` / `/paste` | 挂载图片文件或直接粘贴剪贴板截图到下一条多模态消息 |
| `/mcp` / `/mcp-trust` | 查看 MCP 工具/资源/提示词状态（支持 Stdio 与远程 Streamable HTTP/SSE），或按 SHA-256 信任项目级 `.forge/mcp.json` |
| `/mcp login <server>` / `/mcp reload` | 对配置了 OAuth 的 HTTP MCP 服务器执行 PKCE 授权，或重连并重新发现工具（默认懒加载精简 schema） |
| `/hooks` / `/hooks-trust` | 查看 `PreToolUse` / `PostToolUse` 钩子，或按 SHA-256 信任项目级 `.forge/hooks.json` |
| `/instructions-trust` | 按 SHA-256 信任项目级 `AGENTS.md` / `FORGE.md` / `CLAUDE.md` 指令文件（默认隔离防间接注入） |
| `/audit [条数]` / `/feedback <good\|bad>` | 查看安全审计日志（`audit.jsonl`），或脱敏导出人工评估反馈（`feedback.jsonl`） |
| `/skills` | 查看 `~/.agents/skills`、git 根 `.agents/skills`、`extra_skill_dirs`、插件与 `.forge/skills` 中已发现的 Agent Skills（按需 `use_skill` 加载） |
| `/plugins [install <目录>]` | 安装/查看统一清单插件（`forge.plugin.json`），显示 `official`/`custom`/`local` 信任等级与 local 警告 |
| `/lsp` | 查看常驻多语言 LSP 支持（诊断 + `lsp_definition`/`lsp_references`/`lsp_hover`/`lsp_symbols`/`lsp_workspace_symbol`/`lsp_rename`/`lsp_code_action` + 编辑后自动增量诊断） |
| `/wasm` / `/wasm-trust` | 查看或验签钉扎 `.forge/wasm/` 与 `~/.forge/wasm/` 下的 Ed25519 签名 `wazero` 插件工具 |
| `/telemetry [on\|off]` | 本地匿名计数遥测开关（默认关闭，绝不上传） |
| `/language [zh\|en\|auto]` | 切换界面语言（立即生效并记住；模型面向的提示词不翻译） |
| `/model [名称]` / `/provider <名称>` | 运行时热切换模型与 Synth 服务商 |
| `/clear` / `/help` / `/quit` | 清屏、查看帮助或保存退出 |

---

## 安全与信任边界

- **工作区路径沙箱**：所有读写与符号链接解析（`EvalSymlinks`）均被严格限制在 `--cwd` 工作目录内，阻止目录穿越；只读 Shell 命令参数越界也会触发审批拦截。
- **双语义 Shell 命令分析**：同时按 POSIX（双引号内 `$()`/反引号展开）与 Windows `cmd.exe`（`^`/`%VAR%` 与单引号不保护操作符）分析复合命令与高危参数（如 `env`、`fd --exec`、`rg --pre`、`git -C ... push`）。
- **项目配置与插件 SHA-256 / Ed25519 信任门控**：仓库自带的 `.forge/mcp.json`、`.forge/hooks.json`、`.forge/permissions.json`、`.forge/wasm/*.wasm` 与 `.forge/plugins` 默认隔离，必须人工通过 `/mcp-trust`、`/hooks-trust`、`/wasm-trust`、`/plugins` 或显式授权校验后才允许生效；统一清单插件还会在加载时复验签名与内容哈希，篡改降级为 `local`。
- **企业 Managed Policy**：Linux `/etc/forge/`、macOS `/Library/Application Support/Forge/`、Windows `%ProgramData%\Forge\` 下的只读 `policy.json`/`managed.json` 可强制审批下限、禁用工具/模型/MCP/插件、强制沙箱并前置企业 Rules/Hooks；加载失败或权限不安全时 fail-closed。用户配置与命令行不能绕过。
- **跨平台 OS 沙箱 + 敏感凭证隔离 + SSRF 防护**：macOS 使用 `sandbox-exec`；Linux 优先 `bwrap`、无 bwrap 时落地 Landlock 文件规则，并在 `exec` 前安装纯 Go seccomp-bpf 过滤与可选出口白名单代理；Windows 对 native 直接执行使用 AppContainer（cwd 外读写拦截、无 `internetClient` 时 loopback TCP 被拒；敏感目录读与 UDP 关闭由 token/能力保证），不可用时回退写入受限令牌。敏感路径（`~/.ssh`、`~/.aws`、`credentials.json` 等）读取被拒绝或降级明示。`web_fetch` 使用 `SafeDialContext` 直连已校验 IP 防止 DNS Rebinding；AG-UI 服务默认收敛到回环地址并支持 `--agui-token` 鉴权。级别与降级见 [docs/sandbox.md](docs/sandbox.md)。
- **Computer Use 显式 opt-in 与污点追踪**：桌面工具默认不注册，需 `--computer-use` 启用；首次使用触发一次性会话授权，截屏内容按不可信数据源处理并标记会话污点，输入型工具在 Plan 模式下一律拦截。

---

## 历史版本与开源许可

- 早期 Node.js / TypeScript 版（`legacy-ts/`）已于 `v1.0.0` 从仓库移除，历史代码可通过 Git 历史追溯。
- Forge 主体采用 [MIT License](LICENSE)；底层运行时引擎 **Mirelth-Synth v8.0** 采用 Apache License 2.0，第三方归属与声明见 [NOTICE](NOTICE)。
