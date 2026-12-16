# Harbor 外部基准评测接入指南

本目录提供将 Forge（零 CGO 单二进制）接入 [Harbor](https://github.com/harbor-framework/harbor) 沙箱评测框架的适配器 `eval.harbor.forge_agent:ForgeAgent`，用于在 `terminal-bench@2.0`、`harbor-index` 等外部非饱和基准上跑分与对比实验。

## 前置条件

1. **Docker Desktop** 已启动（支持 Linux 容器）。
2. 已安装 Harbor CLI（`uv tool install harbor`，当前已验证 `0.28.0`）。
3. 已配置待测模型的 API Key（例如 `OPENAI_API_KEY`、`ANTHROPIC_API_KEY`、`DEEPSEEK_API_KEY` 或 `FORGE_API_KEY`）。

## 第一步：交叉编译 Linux 二进制

在仓库根目录执行：

```powershell
.\eval\harbor\build_linux_binary.ps1
```

Linux / macOS 可使用：

```bash
./eval/harbor/build_linux_binary.sh
```

默认生成 `bin/forge-linux-amd64`（若容器为 ARM64 可传 `-Arch arm64`）。

## 第二步：单题冒烟测试（`terminal-bench@2.0`）

在仓库根目录执行（需设置 `PYTHONPATH` 使 `harbor` 能导入 `eval.harbor`）：

```powershell
$env:PYTHONPATH = (Get-Location).Path
$env:OPENAI_API_KEY = "your-api-key"
# 若使用本地网关（如 127.0.0.1:3425），ForgeAgent 会自动改写为 host.docker.internal
$env:OPENAI_BASE_URL = "http://127.0.0.1:3425/v1"

harbor run `
  --dataset terminal-bench@2.0 `
  --agent eval.harbor.forge_agent:ForgeAgent `
  --model openai/openkodo/deepseek-v4.1-flash-1017 `
  --n-tasks 1
```

## 第三步：全量评测与特性 A/B 对比

通过 `--ak` 透传 `ForgeAgent` 参数，例如开启 `--run-code` 或 `--defer-tools` 做对照实验：

```powershell
$env:PYTHONPATH = (Get-Location).Path

# 基线
harbor run `
  --dataset harbor-index `
  --agent eval.harbor.forge_agent:ForgeAgent `
  --model openai/gpt-4o-mini `
  --n-concurrent 4 `
  --ak max_turns=64 `
  --ak thinking=medium

# 开启 run_code 对照
harbor run `
  --dataset harbor-index `
  --agent eval.harbor.forge_agent:ForgeAgent `
  --model openai/gpt-4o-mini `
  --n-concurrent 4 `
  --ak run_code=true `
  --ak defer_tools=true
```

## 支持的 `--ak` 参数

| 参数 | 默认值 | 说明 |
| --- | --- | --- |
| `binary_path` | `bin/forge-linux-<arch>` | 自定义 Linux 二进制路径 |
| `provider` | 自动从 `model` 前缀或 `FORGE_PROVIDER` 推断 | 显式指定 Forge provider |
| `base_url` | 自动读取 `FORGE_BASE_URL` / `OPENAI_BASE_URL` 等 | 显式覆盖接口地址 |
| `rewrite_localhost` | `true` | 自动将 `127.0.0.1` / `localhost` 改写为 `host.docker.internal` 供容器访问宿主机网关 |
| `max_turns` | `64` | 透传给 `--max-turns` |
| `thinking` | `medium` | 透传给 `--thinking`（`off`/`low`/`medium`/`high`） |
| `run_code` | `false` | 是否启用 `--run-code` |
| `defer_tools` | `false` | 是否启用 `--defer-tools` |
| `sandbox` | `false` | 是否启用 Forge 内层 Linux 沙箱（默认关闭，避免与 Harbor Docker 容器叠加导致 `/var/lib/apt` 等系统目录只读） |
| `sandbox_network` | `true` | 若启用内层沙箱，是否允许沙箱内联网 |

## Token 与费用统计

容器内 Forge 运行时会自动设置 `FORGE_USAGE_JSON=/logs/agent/forge-usage.json`，结束后由 `ForgeAgent.populate_context_post_run` 回填到 Harbor 的 `AgentContext`（包含输入/输出/缓存 Token 与 USD 费用），完整执行日志保存在各 trial 目录的 `agent/forge.log`。
