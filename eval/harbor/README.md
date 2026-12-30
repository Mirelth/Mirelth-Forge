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
  --ak max_turns=128 `
  --ak thinking=medium `
  --ak sandbox=false

# 开启 run_code 对照
harbor run `
  --dataset harbor-index `
  --agent eval.harbor.forge_agent:ForgeAgent `
  --model openai/gpt-4o-mini `
  --n-concurrent 4 `
  --ak max_turns=128 `
  --ak sandbox=false `
  --ak run_code=true `
  --ak defer_tools=true
```

`--ak sandbox=false` 是默认值；ForgeAgent 现在始终显式向容器注入 `FORGE_SANDBOX=0` 或 `FORGE_SANDBOX=1`，同时仍写 `/tmp/forge-home/config.json` 兼容旧版二进制。Harbor Docker 容器已提供隔离，内层 Linux 沙箱保持关闭，避免 `/var/lib/apt` 等系统目录被锁为只读。

## 支持的 `--ak` 参数

| 参数 | 默认值 | 说明 |
| --- | --- | --- |
| `binary_path` | `bin/forge-linux-<arch>`（或 `FORGE_LINUX_BIN`） | 自定义 Linux 二进制路径；未显式传入时优先读取 `FORGE_LINUX_BIN` |
| `provider` | 自动从 `model` 前缀或 `FORGE_PROVIDER` 推断 | 显式指定 Forge provider |
| `base_url` | 自动读取 `FORGE_BASE_URL` / `OPENAI_BASE_URL` 等 | 显式覆盖接口地址 |
| `rewrite_localhost` | `true` | 自动将 `127.0.0.1` / `localhost` 改写为 `host.docker.internal` 供容器访问宿主机网关 |
| `max_turns` | `128` | 透传给 `--max-turns`（与 L1/L2 发版口径一致） |
| `thinking` | `medium` | 透传给 `--thinking`（`off`/`low`/`medium`/`high`） |
| `run_code` | `false` | 是否启用 `--run-code` |
| `defer_tools` | `false` | 是否启用 `--defer-tools` |
| `sandbox` | `false` | 是否启用 Forge 内层 Linux 沙箱（默认关闭，避免与 Harbor Docker 容器叠加导致 `/var/lib/apt` 等系统目录只读）；始终注入 `FORGE_SANDBOX=0/1` 并同步写容器内 `config.json` |
| `sandbox_network` | `true` | 若启用内层沙箱，是否允许沙箱内联网 |
| `expected_version` | 读 `FORGE_EXPECTED_VERSION`（默认空） | 版本强校验：容器 `forge --version` 必须匹配该版本（空值仅校验语义格式） |
| `expected_commit` | 读 `FORGE_EXPECTED_COMMIT`（默认空） | 提交强校验：本地上传二进制的内嵌 `vcs.revision` 必须匹配该 commit/短 SHA；L1/L2 入口默认校验为仓库 HEAD |
| `allow_dirty_binary` | 读 `FORGE_ALLOW_DIRTY_BINARY`（默认 `false`） | 是否允许 `vcs.modified=true` 的脏构建二进制；默认拒绝，仅用于显式对照实验 |
| `verify` | 空（读 `FORGE_VERIFY`，未设置则不注入） | 独立上下文 Verifier Pass：`off` / `auto` / `always`；显式传入优先于宿主机 `FORGE_VERIFY`，并通过容器环境变量 `FORGE_VERIFY` 注入。留空时容器内沿用 Forge 默认 `auto`（仅在有实际文件修改且工具调用 ≥5 次时触发）；非法值会直接报 `ValueError` |

评测入口（`scripts/eval_l1_errorset.py` / `scripts/eval_l2_release.py`）在真正调用 Harbor 前会执行版本/提交门禁：校验二进制内嵌 `vcs.revision` 与仓库 HEAD 一致、拒绝脏构建，并在宿主机可执行时校验 `forge --version` 格式与 `--expect-version`。可用 `--forge-bin` / `FORGE_LINUX_BIN` 指定二进制，`--expect-version` / `FORGE_EXPECTED_VERSION` 与 `--expect-commit` / `FORGE_EXPECTED_COMMIT` 覆盖期望值，`--allow-dirty-binary` 或 `FORGE_ALLOW_DIRTY_BINARY=1` 显式放行脏构建（`--no-allow-dirty-binary` 可覆盖环境变量）。

## Token 与费用统计

容器内 Forge 运行时会自动设置 `FORGE_USAGE_JSON=/logs/agent/forge-usage.json`，结束后由 `ForgeAgent.populate_context_post_run` 回填到 Harbor 的 `AgentContext`（包含输入/输出/缓存 Token 与 USD 费用），完整执行日志保存在各 trial 目录的 `agent/forge.log`。

## ATIF 轨迹导出

`ForgeAgent.capabilities` 声明 `AgentCapabilities(atif=True)`。每次 trial 结束后，适配器会：

1. 将容器内 `FORGE_HOME=/tmp/forge-home` 会话目录下载到宿主机临时目录；
2. 用 `find_latest_forge_session` 选出 mtime 最新的会话（优先 `<home>/sessions/<id>/` 目录，兼容旧版 `*.json`）；
3. `load_forge_session` 读取 `snapshot.json` 并回放 `events.jsonl`（容忍末尾半行，还原节点、分支、head、标题与 usage）；
4. `forge_session_to_atif` 按 `ATIF-v1.5` 转换为 `agent/steps`：user / agent 步骤、`reasoning_content`、`tool_calls` 与 `observation.results`，`step_id` 连续重排；usage 写入根 `final_metrics`（tokens / cost / steps，缓存创建 token 放 `extra.cache_creation_tokens`）并同步到最后一个 agent step 的 `metrics`；
5. 原子写入宿主机 trial 目录的 `logs/agent/trajectory.json`。

轨迹中的 tool call / 观测结果 / 单轮用量与模型参数直接取自会话节点持久化的结构化字段 `toolCalls`（`id`/`name`/`arguments`/`startedAt`）、`toolResults`（`call_id`/`content`/`outputRef`/`truncated`/`isError`/`errorCode`/`durationMs`）、`usage`（`inputTokens`/`outputTokens`/`cacheReadTokens`/`cacheCreationTokens`/`costUsd`）、`model` 与 `modelParams`；`events.jsonl` 回放后同样保留这些字段。旧会话缺少结构化工具调用时不再从 `forge.log` 拼 `arguments: {}` 假步骤（轨迹中如实缺失）。导出过程整体包在 `except Exception` 中，失败只记录 warning，不影响 trial 的 reward 与 `forge-usage.json`。导出逻辑有离线单测：`PYTHONPATH=. python -m unittest eval.harbor.test_forge_agent`（无 Harbor 时用内置 stub 运行）。

## 失败聚类与三级回归

Harbor 跑完后可用离线聚类脚本把 trial 归类（`passed` / `max_turns_exceeded` / `stream_interrupted` / `runtime_timeout` / `verifier_timeout` / `infra_verifier_error` / `verifier_failed` / `environment_error` / `other`）。其中 `infra_verifier_error` 读取 `verifier/test-stdout.txt`，将上游 apt-get 404 / `Failed to fetch` / verifier `curl`·`uvx` 缺失等基建故障从 `verifier_failed` 中剥离；`verifier_failed` 再结合 `H0-18` 真 ATIF `agent/trajectory.json` 细分为 `missed_edge` / `wrong_tool` / `wrong_approach` / `empty_change` / `unknown`。多采样批次自动计算 `Pass@k` 与严格 `Pass^k`；`--llm-judge` 会把 `verifier/test-stdout.txt` 尾部与轨迹摘要注入裁判 prompt，并在 Markdown 渲染裁判结论（失败也显式列出）：

```bash
python scripts/classify_harbor_failures.py --jobs-dir jobs --json-out eval-reports/failures.json --md-out eval-reports/failures.md
python scripts/classify_harbor_failures.py --jobs-dir jobs --latest --llm-judge --judge-model gpt-4o-mini
```

三级分层回归脚本（共享模块 `scripts/harbor_eval_common.py`，默认数据集 `terminal-bench@2.0`，基线 `docs/eval-baselines/terminal-bench-2.0-v1.0.0.json`）：

| 层级 | 脚本 | 触发时机 | 内容 | 目标 |
| --- | --- | --- | --- | --- |
| L0 门禁 | `python scripts/eval_l0_gate.py` | 每次提交/PR | Harbor 适配器与脚本单测（含 failure classifier / tier / harness comparison / osworld / p3.2 / p3.3）、`forge --eval --eval-suite realworld --eval-scripted`（校验 21 题 / 11 通过 / 0 截断 / 0 工具错误）、`go test ./internal/eval`（默认只跑离线守卫与 scripted 基线） | 离线、$0；全量 `--full` 本机实测约 38s（目标 < 1 分钟） |
| L1 错题集 | `python scripts/eval_l1_errorset.py` | 每次优化引擎/工具/Prompt | 从 v1.0.0 基线提取 27 道非 PASS 错题，按类别轮询采样或显式任务运行 Harbor，结束后自动聚类 | 15–30 分钟；`--list` 查看题目，`--select 12 --dry-run --model openai/x` 预览命令 |
| L2 发版基线 | `python scripts/eval_l2_release.py --tag v1.1.0` | 版本发布前 | 全量 `terminal-bench@2.0`（89 题，`max_turns=128`、`1.0x` 超时、ATIF），运行后输出 `eval-reports/l2-<tag>.json/.md` | 4–5 小时；产出发版 Pass@1 |

```bash
# L0：默认 fast 模式（PR 门禁）；默认复用 bin/forge[.exe]，缺失时临时 go build
python scripts/eval_l0_gate.py
# 发版前全量门禁（完整 go test ./internal/eval）
python scripts/eval_l0_gate.py --full
# L1：列出 / 预览 / 用显式任务子集运行
python scripts/eval_l1_errorset.py --list
python scripts/eval_l1_errorset.py --select 12 --dry-run --model openai/gpt-4o-mini --agent-timeout-multiplier 1.5
python scripts/eval_l1_errorset.py --tasks caffe-cifar-10,compile-compcert --model openai/gpt-4o-mini --manifest-out eval-reports/l1.json
# L2：只打印命令或真实运行
python scripts/eval_l2_release.py --dry-run --model openai/gpt-4o-mini --tag v1.1.0
```

同模型横向 Harness 对比（Forge / Terminus-2 / OpenCode / Claude Code / Codex CLI，配置见 `eval/harbor/harness_comparison.json`，每个 Harness 写入独立 `--jobs-dir <jobs-root>/<id>`）：

```bash
python scripts/compare_harbor_harnesses.py --dry-run --model openai/gpt-4o-mini
python scripts/compare_harbor_harnesses.py --run --model openai/gpt-4o-mini --continue-on-error
python scripts/compare_harbor_harnesses.py --aggregate jobs/harness-compare --json-out eval-reports/harness-compare.json --md-out eval-reports/harness-compare.md
```

设计、指标口径、真实结果表模板与限制见 [docs/eval-baselines/harbor-harness-comparison.md](../../docs/eval-baselines/harbor-harness-comparison.md)；上游 PR 差异定位与提交流程见 [docs/eval-baselines/harbor-upstream-pr.md](../../docs/eval-baselines/harbor-upstream-pr.md)。截至 2026-12-16，这些脚本与离线测试已落地，但真实 Harbor L1/L2 与横向对比尚未在本机执行（需要 Docker 与可用模型 API Key）。
