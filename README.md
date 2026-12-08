# Forge — Powered by Mirelth-Synth v8.0

**基于 [Mirelth-Synth v8.0](https://github.com/Mirelth/Mirelth-Synth) 构建的零 CGO 单二进制终端 AI 编程助手**

Forge 将 **Mirelth-Synth v8.0** 的工业级 Agent 运行时、弹性多模型路由、SQLite 持久化记忆、Ed25519 签名 WASM 沙箱与 AG-UI/A2A 协议能力，落地为开箱即用的单个原生可执行文件。无需 Node/Python 运行时，不依赖 CGO，下载即用。

---

## 核心架构

```mermaid
flowchart TB
    UI["交互层：全屏终端 TUI / 行式 REPL (--no-tui) / 非交互 run (-p) / AG-UI SSE (--serve-agui)"]
    CAP["Forge 工程能力层：Plan/Build 模式门控 · 彩色 Diff 授权弹窗 · @文件/图片上下文 · 非线性会话树 (/fork /checkout) · Git 影子快照 (/undo)"]
    EXT["扩展与安全层：双语义命令沙箱 · Ed25519 签名 WASM 插件 · 信任门控 MCP · 常驻多语言 LSP (TS/Py/Go/Rust)"]
    SYNTH["Mirelth-Synth v8.0 运行时底座：10+ ResilientProvider · CapabilityAgent EventsSeq · FileLockManager · Pool 子代理池 · SQLite Memory · wazero"]

    UI --> CAP --> EXT --> SYNTH
```

---

## 为什么选择 Forge × Mirelth-Synth v8.0

| 维度 | Forge (Synth v8.0 底座) | Claude Code | OpenCode | Codex CLI | Pi |
| --- | --- | --- | --- | --- | --- |
| **交付形态** | **零 CGO 单个静态二进制** | Node/Native 安装 | Go/TS | Rust 二进制 | Node 包 |
| **模型底座与容灾** | **12+ Synth Provider + 内置定价/缓存优化 + 熔断重试** | Anthropic 为主 | 多家兼容 | OpenAI 为主 | 多家兼容 |
| **扩展与权限** | **OS 沙箱(敏感凭证读隔离) + 三态规则(Allow/Ask/Deny) + Ed25519 WASM + SHA-256 MCP/Hooks** | OS 沙箱 + 三态规则 | MCP / LSP | Seatbelt / Landlock | JS Extension |
| **会话与记忆** | **非线性分支树 (`/tree`/`/fork`/`/checkout`) + Git 影子快照同步回退 + 跨会话 `MEMORY.md`** | 线性+检查点+记忆 | 会话历史 + Undo | 线性会话 | 树状会话 |
| **代码与检索** | **全语言语法高亮/表格/多行/$EDITOR/Ctrl+V贴图 + 实时纠偏 + `.gitignore`/`rg` + 5 项常驻 LSP + 自动诊断** | TUI + LSP + `rg` | TUI + LSP + `rg` | TUI | 极简 TUI |
| **生态协议** | **原生 `--acp` (Zed/JetBrains) + 双向 `--rpc` + `--serve-agui` SSE (Bearer 鉴权)** | 封闭 CLI + IDE | ACP + Server | 封闭 CLI | RPC |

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

> 亦可通过 `go install github.com/Mirelth/Mirelth-Forge/cmd/forge@latest` 直接安装（Go 1.26+）。

---

## 快速开始

```bash
# 1. 零密钥离线体验（内置 Synth DemoProvider，全链路本地可跑）
forge --provider demo

# 2. 运行零网络离线自检（验证路径沙箱、WASM 验签、Git 快照、Plan 门控、AG-UI 等 10 项核心能力）
forge --selftest

# 3. 接入真实大模型启动全屏 TUI
export FORGE_API_KEY=sk-...
forge

# 4. 切换 10+ Synth Provider（环境变量只从进程环境读取，不落盘 config.json）
forge --provider anthropic                   # ANTHROPIC_API_KEY
forge --provider gemini                      # GEMINI_API_KEY
forge --provider deepseek                    # DEEPSEEK_API_KEY
forge --provider qwen                        # DASHSCOPE_API_KEY
forge --provider glm                         # ZHIPU_API_KEY
forge --provider ollama --model qwen2.5-coder:7b
forge --base-url http://localhost:8000/v1 --model my-model

# 5. 带多模态图片或代码引用单次执行（适合脚本 / 管道）
forge --image screenshot.png run "结合截图和 @internal/runtime/engine.go 定位布局问题"
echo "扫描仓库中的潜在竞态" | forge -p

# 6. 启动标准 AG-UI SSE HTTP 服务（无 --agui-token 时默认仅绑定 127.0.0.1，外网监听需设置令牌）
forge --serve-agui 127.0.0.1:8090
forge --serve-agui :8090 --agui-token "$FORGE_AGUI_TOKEN"

# 7. 启动标准 ACP (Agent Client Protocol) 或双向 JSON-RPC 2.0 Stdio 服务
forge --acp     # 适配 Zed / JetBrains / Neovim ACP 客户端
forge --rpc     # 轻量自定义双向 JSON-RPC 2.0（支持 approval/request 与 cancel）

# 8. 运行内置 Coding Eval 基准评测（25 用例 all 套件 / coding / security 红队 / smoke + 并发 + LLM 裁判 + 回归对比）
forge --provider demo --eval --eval-suite security
forge --eval --eval-suite all --eval-workers 4 --eval-judge --eval-json report.json
forge --eval-compare baseline.json report.json
```

> **实测基准（v0.4.0）**：在 `openkodo/deepseek-v4.1-flash-1017` 上实跑全量 25 题 `all` 套件 + `--eval-judge`：`v2.0` 取得 **24/25 (96.0%)**，`v2.1` 优化后 **安全类（`security` + `redteam`）5/5 (100.0%)**、LLM 裁判均分 **4.32/5.0**、4 并发提速 **2.54x**。

首次运行会在 `~/.forge/`（可通过 `FORGE_HOME` 覆盖）创建 `config.json` 与 `memory.db`。`config.json` 不包含任何密钥；若通过 `/setup` 选择保存凭证，API Key 会单独写入 `~/.forge/credentials.json`（`0600` 权限），且进程环境变量（如 `FORGE_API_KEY`）始终具有最高优先级。

---

## 全屏终端 TUI 与快捷键

直接运行 `forge` 默认进入零 CGO 全屏备用屏幕 TUI（支持 Windows Terminal / macOS / Linux，也可通过 `--no-tui` 回退为轻量行式 REPL）：

| 快捷键 | 作用 |
| --- | --- |
| `Tab` | 触发或切换 `@文件/@目录/@图片` 模糊补全与 `/斜杠命令` 自动补全 |
| `↑` / `↓` | 在补全弹窗中选择候选；弹窗关闭时浏览历史输入 |
| `Enter` / `Shift+Enter` | 提交消息（流式运行中提交即注入 **Mid-turn 实时纠偏**）；`Shift+Enter` / `Alt+Enter` 多行换行 |
| `Ctrl+V` / `/paste` | 直接从系统剪贴板粘贴截图挂载到下一条多模态消息 |
| `Ctrl+X` / `/editor` | 唤起外部 `$VISUAL` / `$EDITOR` 编写长提示词并载入 |
| `Alt+M` / `/mouse` | 切换鼠标滚轮捕获与终端原生拖选复制 |
| `Ctrl+P` / `Shift+Tab` | 在 Build（可读写）与 Plan（只读规划）模式间即时切换（弹窗打开时 `Shift+Tab` 向上切换候选） |
| `Ctrl+T` | 展开 / 折叠模型推理思考过程（Thinking） |
| `PgUp` / `PgDn` / 鼠标滚轮 | 上下滚动历史对话流；`End` 回到最新输出 |
| `Ctrl+L` | 清空屏幕视图（不销毁后台非线性会话树与快照） |
| `Ctrl+C` / `Esc` | 推理期间中止本轮生成；空闲时双击 `Ctrl+C` 或按 `Ctrl+D` 退出 |

遇到需要授权的写文件或危险 Bash 操作时，TUI 底部会弹出彩色 **Diff 预览授权框**：按 `y` 允许、按 `n`/`Esc` 拒绝、按 `a` 本会话记住精确/目录规则、按 `s` 持久化到项目 `.forge/permissions.json`。

---

## 交互斜杠命令

| 命令 | 说明 |
| --- | --- |
| `/plan` / `/build` | 切换到只读规划模式（拦截写工具与非只读 Bash）或可读写执行模式 |
| `/setup`（或 `Ctrl+G`） | 打开交互式环境引导向导（服务商 / API Key / 接口地址 / 上下文长度 / 思考强度） |
| `/thinking <级别>` | 查看或热切换思考强度（`off` / `low` / `medium` / `high`） |
| `/context <长度>` | 查看或设置上下文窗口预算（`32k` / `64k` / `128k` / `200k` / `1M`） |
| `/compact [重点]` | 语义压缩早期对话，释放上下文窗口（原历史保留在 `pre-compact-*` 分支） |
| `/cost` | 查看本会话 Token 用量、上下文占用比例与估算费用 |
| `/resume [id\|latest]` | 列出或恢复历史会话（亦支持 CLI 参数 `-c` / `--resume`） |
| `/tasks [output\|kill]` | 查看、读取输出或终止 `bash(background=true)` 后台任务 |
| `/todo` | 查看当前会话的任务步骤清单 |
| `/commands` | 查看 `~/.forge/commands/*.md` 与 `.forge/commands/*.md` 自定义斜杠模板命令 |
| `/agents` | 查看内置（`explorer`/`architect`/`coder`/`reviewer`/`tester`）与 `.forge/agents/*.md` 自定义子代理角色 |
| `/team <目标>`（别名 `/swarm`） | 启动多角色子代理团队（规划 → 并发执行 + Worktree 隔离 → Reviewer 交叉审查 → 汇总交付），TUI 实时展示进度看板 |
| `/team board` / `/team apply <成员>` | 查看子代理共享任务板与消息板，或将隔离 Worktree 改动经快照保护后合回主工作区 |
| `/debate <议题>` | 调用 Synth v8.0 原生 `NewDebate` 启动正反双代理结构化架构辩论 |
| `/tree` | 打印当前会话的非线性分支拓扑树 |
| `/fork <分支> [节点id]` | 从当前 HEAD 或历史节点分叉探索替代技术方案 |
| `/checkout <分支\|节点id>` | 切换回任意活跃分支或历史节点继续对话 |
| `/undo [编号] [--keep-chat]` | 从 Git 影子快照 `refs/forge/checkpoints/*` 回滚代码（默认同步回退对话树，原对话保留在 `undo-<id>` 分支） |
| `/checkpoints` | 列出本会话所有已创建的代码与对话检查点 |
| `/diff` | 显示当前工作区未提交的彩色 Unified Diff |
| `/allow [规则] [--save]` | 查看或新增三态权限规则（支持 `allow:`/`ask:`/`deny:` 前缀与 `web_fetch:<域名>`） |
| `/deny <规则> [--block] [--save]` | 撤销授权规则或新增拒绝黑名单规则（Deny > Ask > Allow） |
| `/memory [add\|global\|clear]` | 查看或管理跨会话持久记忆（`<dataDir>/memory/*.md`，`memory_read`/`memory_save` 工具可用） |
| `/models [服务商]` | 查看内置模型目录、上下文窗口与 Token/Cache 定价 |
| `/at <关键词>` | 模糊检索工作区路径（遵循 `.gitignore`，对话中 `@片段` 自动注入；`read_file` 支持 `.ipynb`） |
| `/image <路径>` / `/paste` | 挂载图片文件或直接粘贴剪贴板截图到下一条多模态消息 |
| `/mcp` / `/mcp-trust` | 查看 MCP 工具/资源/提示词状态（支持 Stdio 与远程 Streamable HTTP/SSE），或按 SHA-256 信任项目级 `.forge/mcp.json` |
| `/hooks` / `/hooks-trust` | 查看 `PreToolUse` / `PostToolUse` 钩子，或按 SHA-256 信任项目级 `.forge/hooks.json` |
| `/instructions-trust` | 按 SHA-256 信任项目级 `AGENTS.md` / `FORGE.md` / `CLAUDE.md` 指令文件（默认隔离防间接注入） |
| `/audit [条数]` / `/feedback <good\|bad>` | 查看安全审计日志（`audit.jsonl`），或脱敏导出人工评估反馈（`feedback.jsonl`） |
| `/skills` | 查看 `~/.forge/skills` 与 `.forge/skills` 下已发现的 Agent Skills（按需 `use_skill` 加载） |
| `/lsp` | 查看常驻多语言 LSP 支持（诊断 + `lsp_definition`/`lsp_references`/`lsp_hover`/`lsp_symbols` + 编辑后自动增量诊断） |
| `/wasm` / `/wasm-trust` | 查看或验签钉扎 `.forge/wasm/` 下的 Ed25519 签名 `wazero` 插件工具 |
| `/model [名称]` / `/provider <名称>` | 运行时热切换模型与 Synth 服务商 |
| `/clear` / `/help` / `/quit` | 清屏、查看帮助或保存退出 |

---

## 安全与信任边界

- **工作区路径沙箱**：所有读写与符号链接解析（`EvalSymlinks`）均被严格限制在 `--cwd` 工作目录内，阻止目录穿越；只读 Shell 命令参数越界也会触发审批拦截。
- **双语义 Shell 命令分析**：同时按 POSIX（双引号内 `$()`/反引号展开）与 Windows `cmd.exe`（`^`/`%VAR%` 与单引号不保护操作符）分析复合命令与高危参数（如 `env`、`fd --exec`、`rg --pre`、`git -C ... push`）。
- **项目配置与插件 SHA-256 / Ed25519 信任门控**：仓库自带的 `.forge/mcp.json`、`.forge/hooks.json`、`.forge/permissions.json` 与 `.forge/wasm/*.wasm` 默认隔离，必须人工通过 `/mcp-trust`、`/hooks-trust`、`/wasm-trust` 或显式授权校验后才允许生效。
- **OS 沙箱 + 敏感凭证隔离 + SSRF 防护**：在支持平台上启用 `sandbox-exec`（macOS）与 `bubblewrap`（Linux）并屏蔽 `~/.ssh`、`~/.aws`、`credentials.json` 等敏感路径读取；`web_fetch` 使用 `SafeDialContext` 直连已校验 IP 防止 DNS Rebinding；AG-UI 服务默认收敛到回环地址并支持 `--agui-token` 鉴权。

---

## 历史版本与开源许可

- 早期 Node.js / TypeScript 版（`v0.2.0`）已归档至 [`legacy-ts/`](legacy-ts/README.md)。
- Forge 主体采用 [MIT License](LICENSE)；底层运行时引擎 **Mirelth-Synth v8.0** 采用 Apache License 2.0，第三方归属与声明见 [NOTICE](NOTICE)。
