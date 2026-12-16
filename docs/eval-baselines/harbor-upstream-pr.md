# Forge 的差异化定位与 Harbor 上游 PR 清单（P2-4）

本文档说明 Forge 与 Harbor 内置 Agent 的差异定位、将 `ForgeAgent` 贡献给上游 Harbor 时需要随附的材料与检查项，以及提交与维护步骤。

> 状态（2026-12-16）：定位与上游 PR 清单已整理；**上游 PR 尚未提交**，需在 v1.1 P0/P1 修复与真实 ATIF 合规验证后执行。

## 1. 差异化定位：零 CGO 单二进制 Agent

- **单文件部署**：`forge` 是零 CGO 的静态 Go 二进制（`bin/forge-linux-amd64` / `arm64` 约 50MB），不依赖容器内 Node.js、Python 或包管理器即可在几十秒内启动，适合真实 CI/CD、云端临时沙箱、企业内网与离线环境。
- **跨平台与自带运行时**：Harbor 内置 Agent 多为 Node/Python 运行时安装脚本；Forge 只需上传已有二进制，规避容器内网络受限或 registry 不可用时的安装失败。
- **内置工程护栏**：审批、沙箱降级、输出截断、会话持久化、PTC（`run_code`）、记忆与评测体系均为 Forge 自身能力，便于在 Harbor 中做 Harness 级 A/B（`--run-code`、`--defer-tools`）。
- **评测友好**：原生输出 `forge-usage.json`（Token/费用）、`forge.log` 与 ATIF `trajectory.json`，支持 `harbor view jobs` 轨迹回放与失败聚类。

## 2. 上游 PR 应包含的内容

### 2.1 文件清单

| 文件 | 说明 |
| --- | --- |
| `eval/harbor/forge_agent.py`（上游路径通常为 `harbor/agents/installed/forge.py` 或对应内置 Agent 目录） | 适配器本体；保留条件导入，使无 Harbor 依赖时仍可在本仓库离线测试 |
| `eval/harbor/test_forge_agent.py` | 25 个离线单测（provider/base_url/CLI 参数/`FORGE_SANDBOX`/usage/ATIF 转换/会话重建/`run()` 导出），不依赖 Docker 与网络 |
| `eval/harbor/README.md`（上游合入时并入 Harbor Agent 文档） | 安装、`--ak` 参数表、token 统计、ATIF 导出与限制说明 |
| `eval/harbor/harness_comparison.json` 与 `scripts/compare_harbor_harnesses.py`（可选，放 Forge 仓库） | 同模型横向对比配置与聚合，供上游复现实验 |

### 2.2 适配器能力声明

- `capabilities = AgentCapabilities(atif=True)`：支持 ATIF `trajectory.json` 导出；若上游要求内置 Agent 同时声明 `base_url=True`，需先确认 `BaseAgent.__init__` 在 `MODEL_CONNECTION is None` 时对 `base_url` 参数的处理，避免构造报错，再决定是否开启；
- `install()` 解析 `forge --version` 填充 `_forge_version`，供轨迹 `agent.version` 使用；
- `build_container_env` 注入 `FORGE_PROVIDER`/`FORGE_BASE_URL`/`FORGE_MODEL`/`FORGE_API_KEY`/`FORGE_HOME=/tmp/forge-home`/`FORGE_USAGE_JSON=/logs/agent/forge-usage.json`/`FORGE_SANDBOX=0|1`；
- `run()` 在 `finally` 中先 `populate_context_post_run(context)` 再 `await _export_trajectory(environment)`；导出失败只 warning，不影响 trial 结果；
- 默认 `max_turns=128`、`thinking=medium`、`sandbox=false`、`sandbox_network=true`。

### 2.3 测试要求

- 上游 CI 环境下运行：`PYTHONPATH=. python -m unittest eval.harbor.test_forge_agent`（需 25 tests 全绿）；本仓库已在真实 Harbor 0.28.0 安装环境（`C:\Users\23803\AppData\Roaming\uv\tools\harbor\Lib\site-packages`）复跑：`PYTHONPATH="<repo>;<harbor-site-packages>" <harbor-python> -m unittest eval.harbor.test_forge_agent` → **25 tests OK**，走真实 `BaseInstalledAgent`（`exec_as_agent` → `_exec` → `environment.exec`），测试 fake 环境同时实现 `exec` 与 `exec_as_agent` 以覆盖 stub 与真实 Harbor；
- 在真实 Harbor 安装依赖的 Python 环境中至少跑通一次条件导入（不落入 stub 分支）与 `harbor run --dataset terminal-bench@2.0 --agent eval.harbor.forge_agent:ForgeAgent --n-tasks 1` 冒烟；ATIF 输出需通过真实 Harbor `TrajectoryValidator`（当前离线样本与合成工具调用会话已验证通过）；
- 生成的 `trajectory.json` 通过 `harbor view jobs` 或 ATIF schema 校验，确认 `final_metrics` 与 step `metrics` 字段位于允许命名空间内；
- 附上 `eval/harbor/README.md` 中的 `--dry-run` 或单题冒烟命令输出。

### 2.4 README 与安全说明

- README 写清二进制获取方式（`eval/harbor/build_linux_binary.sh` 交叉编译，或 release 产物），以及容器内只需上传二进制的部署优势；
- **安全审计**：说明适配器不上传宿主凭据，只透传用户已设置的模型环境变量到 Forge；`rewrite_localhost` 只改写回环地址为 `host.docker.internal`；`sandbox=false` 仅关闭 Forge 内层沙箱，容器隔离仍由 Harbor Docker 提供；`forge.log` 与 trajectory 可能包含任务命令输出，提醒用户区分公开结果与私有日志；
- **许可证**：Forge 仓库为 MIT（见根目录 `LICENSE` / `NOTICE`），需确认上游 `harbor-framework/harbor` 的贡献协议（CLA/DCO）与文件头/版权声明要求，并在 PR 中注明；
- **依赖**：适配器仅使用 Python 标准库与 Harbor 自身接口；无新增第三方依赖。

## 3. 提交与维护步骤

1. **前置验证**（Forge 侧）：`go test ./internal/eval -count=1`、`PYTHONPATH=. python -m unittest eval.harbor.test_forge_agent`、`python -m unittest scripts/test_classify_harbor_failures.py scripts/test_eval_tiers.py` 全绿；真实 L1/L2 与横向对比完成并记录基线；
2. **对齐上游结构**：fork `harbor-framework/harbor`，阅读其 `CONTRIBUTING.md`、内置 Agent 目录与 Agent 注册表，按上游命名放入适配器并补一个最小上游单测（导入真实 `harbor` 依赖）；
3. **运行上游检查**：在隔离环境安装 Harbor 依赖（`uv pip install -e .` 或等价），执行 `pytest` 相关目录与适配器单测；跑 1 题 `terminal-bench` 冒烟并检查 `jobs/<job>/<trial>/agent/trajectory.json`；
4. **准备 PR 描述**：动机（零 CGO 单二进制的部署场景）、与内置 Agent 的差异、`--ak` 参数、ATIF 支持范围、验证命令与结果摘要、许可证与安全声明、已知限制（如 `base_url` capability 暂未开启、旧会话工具调用从 `forge.log` 合成）；
5. **沟通与维护**：先开 issue 或 discussion 说明意图与接口约定（尤其是 `MODEL_CONNECTION`/`base_url` 与 ATIF 版本兼容性），再提 PR；响应 review 时保持适配器与上游 `AgentCapabilities`/`BaseInstalledAgent` 版本同步；上游合入后，本仓库 `eval/harbor/forge_agent.py` 以“离线可测 + 指向上游”方式保留，并在 `CHANGELOG.md` 记录版本对应关系；
6. **后续变更**：每次 Forge CLI 参数或会话 schema 变更（尤其是 `snapshot.json`/`events.jsonl`），同步更新 `forge_session_to_atif`、离线单测与上游内置副本，避免 `harbor-index`/`terminal-bench@2.0` 轨迹解析回归。

## 4. 相关文档

- [Harbor 适配器指南](../../eval/harbor/README.md)
- [Terminal-Bench 2.0 基线与路线图](terminal-bench-2.0-v1.0.0-roadmap.md)
- [同模型横向 Harness 对比](harbor-harness-comparison.md)
