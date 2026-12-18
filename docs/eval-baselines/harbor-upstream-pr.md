# Forge 的差异化定位与 Harbor 上游 PR 清单（P2-4）

本文档说明 Forge 与 Harbor 内置 Agent 的差异定位、将 `ForgeAgent` 贡献给上游 Harbor 时需要随附的材料与检查项，以及提交与维护步骤。

> 状态（2026-12-18）：定位、上游 PR 清单与 v1.1 适配器能力（`tool_profile`、版本/提交门禁、ATIF、横向对比套件等）已整理；离线打包辅助脚本 `packaging/harbor-pr/stage_bundle.py` 已就绪（仅在本机 staging 文件、清单与操作说明，不联网、不提交 PR）；**上游 PR 尚未提交**，且 **v1.1.0 尚未发版**（未 bump 版本、未打 tag、未切发布包）。真实 Harbor L1-27 / L2-89 与 Multi-SWE / 横向对比批次未运行，尚无 v1.1.0 合规成绩单与真实 ATIF 样例；需在具备 Docker 与模型凭据的机器上完成 [../roadmap-v1.1-plan.md](../roadmap-v1.1-plan.md) 第 7.3 节步骤后再提交上游 PR。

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
| `eval/harbor/test_forge_agent.py` | 33 个离线单测（provider/base_url/CLI 参数/`tool_profile`/版本与提交门禁/`FORGE_SANDBOX`/`FORGE_SHELL_PERSIST`/usage/ATIF 转换/会话重建/`run()` 导出），不依赖 Docker 与网络 |
| `eval/harbor/README.md`（上游合入时并入 Harbor Agent 文档） | 安装、`--ak` 参数表（当前已含 `expected_version`/`expected_commit`/`allow_dirty_binary`）、token 统计、ATIF 导出与限制说明；`tool_profile`、`FORGE_SHELL_PERSIST` 透传及上游新增参数的说明尚不在当前 README，需在上游合入时补入 |
| `eval/harbor/harness_comparison.json`、`scripts/compare_harbor_harnesses.py`、`scripts/test_compare_harbor_harnesses.py`（可选，放 Forge 仓库） | 同模型横向对比配置（harbor-index + Multi-SWE 14 题切片）、命令计划、聚合（Pass@1 / Input·Cache Tokens / 费用 / 中位耗时 / 异常 / 不完整目录排除）与离线单测，供上游复现实验 |
| `docs/eval-baselines/multi-swe-l1-subset.json`、`docs/eval-baselines/harbor-harness-comparison.md`（可选，放 Forge 仓库） | Multi-SWE L1 固定子集与横向对比方案/结果模板（真实结果待具备 Docker+模型凭据后回填） |
| `packaging/harbor-pr/stage_bundle.py`、`packaging/harbor-pr/test_stage_bundle.py`、`packaging/harbor-pr/PR_BODY.md`（Forge 仓库，离线打包助手） | 把 `eval/harbor/forge_agent.py`、`test_forge_agent.py`、`eval/harbor/README.md` stage 成上游目录结构，自动改写 import/`_REPO_ROOT` 并生成 `manifest.json`/`MANIFEST.txt`/`PATCH_INSTRUCTIONS.md`/`PR_BODY.md`；详见第 2.5 节 |

### 2.2 适配器能力声明

- `capabilities = AgentCapabilities(atif=True)`：支持 ATIF `trajectory.json` 导出；若上游要求内置 Agent 同时声明 `base_url=True`，需先确认 `BaseAgent.__init__` 在 `MODEL_CONNECTION is None` 时对 `base_url` 参数的处理，避免构造报错，再决定是否开启；
- `install()`：把本地上传的 Linux 二进制先过版本/提交门禁——校验内嵌 `vcs.revision` 匹配 `expected_commit`（默认读 `FORGE_EXPECTED_COMMIT`），默认拒绝 `vcs.modified=true` 的脏构建（仅 `allow_dirty_binary` / `FORGE_ALLOW_DIRTY_BINARY` 显式放行）；容器内解析 `forge --version` 填充 `_forge_version` 并校验格式/`expected_version`（默认读 `FORGE_EXPECTED_VERSION`），供轨迹 `agent.version` 使用；
- `build_cli_args()`：`forge -p --yes --approval never --max-turns <N> --thinking <tier> --tool-profile <profile>`，可选追加 `--run-code`、`--defer-tools`；默认 `max_turns=128`、`thinking=medium`、`tool_profile=headless`（P1-4 场景化工具面裁剪）、`run_code=false`、`defer_tools=false`（`headless` 档位下 Forge 自身默认延迟加载，亦可 `--ak defer_tools=true` 显式开启）；
- `build_container_env` 注入 `FORGE_PROVIDER`/`FORGE_BASE_URL`/`FORGE_MODEL`/`FORGE_API_KEY`/`FORGE_HOME=/tmp/forge-home`/`FORGE_USAGE_JSON=/logs/agent/forge-usage.json`/`FORGE_SANDBOX=0|1`，并在宿主设置时透传 `FORGE_SHELL_PERSIST`（P1-3 headless 模式默认启用持久化 Shell cwd，可用 `0` 关闭）；
- 运行时能力随 Forge 二进制生效：P1-5 OpenAI/DeepSeek 缓存统计与 `reasoning_content` 回传、P1-7 跨协议 Tool Image Sidecar 与滑动窗、P2-3 独立 Verifier Pass（Forge 默认 `auto`；`ForgeAgent` 暂无 `verify`/`auto_verify` 的 `--ak` 字段，`build_container_env` 也未转发 `FORGE_VERIFY`，如需关闭做对照须经 Harbor agent/容器环境（如 `config.env` extra_env）注入 `FORGE_VERIFY=off`，或后续补适配器开关）、P2-6 Computer Use 工具（`desktop` 档位或 `--ak tool_profile=desktop`）；
- `run()` 在 `finally` 中先 `populate_context_post_run(context)` 再 `await _export_trajectory(environment)`；导出失败只 warning，不影响 trial 结果；
- 默认 `max_turns=128`、`tool_profile=headless`、`thinking=medium`、`sandbox=false`、`sandbox_network=true`。

### 2.3 测试要求

- 上游 CI 环境下运行：`PYTHONPATH=. python -m unittest eval.harbor.test_forge_agent`（需 33 tests 全绿；覆盖 P1-4 `tool_profile` 传递与非法值拒绝、P1-6 版本/提交/脏二进制门禁、P1-3 `FORGE_SHELL_PERSIST` 透传等）；本仓库已在真实 Harbor 0.28.0 安装环境（`C:\Users\23803\AppData\Roaming\uv\tools\harbor\Lib\site-packages`）复跑当时 25 个单测通过（后续新增的 8 个版本门禁/`tool_profile` 用例未在该真实 Harbor 环境复跑）；运行命令：`PYTHONPATH="<repo>;<harbor-site-packages>" <harbor-python> -m unittest eval.harbor.test_forge_agent`，走真实 `BaseInstalledAgent`（`exec_as_agent` → `_exec` → `environment.exec`），测试 fake 环境同时实现 `exec` 与 `exec_as_agent` 以覆盖 stub 与真实 Harbor；
- 在真实 Harbor 安装依赖的 Python 环境中至少跑通一次条件导入（不落入 stub 分支）与 `harbor run --dataset terminal-bench@2.0 --agent eval.harbor.forge_agent:ForgeAgent --n-tasks 1` 冒烟；ATIF 输出需通过真实 Harbor `TrajectoryValidator`（当前离线样本与合成工具调用会话已验证通过）；
- 生成的 `trajectory.json` 通过 `harbor view jobs` 或 ATIF schema 校验，确认 `final_metrics` 与 step `metrics` 字段位于允许命名空间内；
- 附上 `eval/harbor/README.md` 中的 `--dry-run` 或单题冒烟命令输出。

### 2.4 README 与安全说明

- README 写清二进制获取方式（`eval/harbor/build_linux_binary.sh` 交叉编译，或 release 产物），以及容器内只需上传二进制的部署优势；
- **安全审计**：说明适配器不上传宿主凭据，只透传用户已设置的模型环境变量到 Forge；`rewrite_localhost` 只改写回环地址为 `host.docker.internal`；`sandbox=false` 仅关闭 Forge 内层沙箱，容器隔离仍由 Harbor Docker 提供；`forge.log` 与 trajectory 可能包含任务命令输出，提醒用户区分公开结果与私有日志；
- **许可证**：Forge 仓库为 MIT（见根目录 `LICENSE` / `NOTICE`），需确认上游 `harbor-framework/harbor` 的贡献协议（CLA/DCO）与文件头/版权声明要求，并在 PR 中注明；
- **依赖**：适配器仅使用 Python 标准库与 Harbor 自身接口；无新增第三方依赖。

### 2.5 离线打包上游 PR 材料（`packaging/harbor-pr/`）

```bash
python packaging/harbor-pr/stage_bundle.py --help
python packaging/harbor-pr/stage_bundle.py --dry-run        # 只打印映射/改写/哈希，不写文件
python packaging/harbor-pr/stage_bundle.py                  # 输出到 dist-release/harbor-pr/（已 gitignore）
python packaging/harbor-pr/stage_bundle.py --out /tmp/harbor-pr --agent-dest harbor/agents/installed/forge.py
python packaging/harbor-pr/test_stage_bundle.py             # 8 个离线单测
```

- 产物在 `dist-release/harbor-pr/`（可用 `--out` 改目录，不提交）：`files/harbor/agents/installed/forge.py`、`files/tests/agents/installed/test_forge.py`、`files/docs/agents/forge.md`、`manifest.json`、`MANIFEST.txt`、`PATCH_INSTRUCTIONS.md`、`PR_BODY.md`。目标路径可用 `--agent-dest` / `--test-dest` / `--docs-dest` 覆盖，以匹配 Harbor 上游实际目录结构。
- 自动改写（记录在 manifest 每条文件的 `transformations` 中）：适配器 `_REPO_ROOT = Path(__file__).resolve().parents[2]` → `parents[3]`（上游 `harbor/agents/installed/forge.py` 深度）；测试 `from eval.harbor.forge_agent import ...` 与 mock patch 目标 `"eval.harbor.forge_agent.read_forge_build_info"` → `harbor.agents.installed.forge`（按 `--agent-dest` 推导模块名）；README（staged 为 `docs/agents/forge.md`）把 `eval.harbor.forge_agent` 改为对应上游模块路径、二进制构建段改为 Forge releases / `--ak binary_path` 指引、移除 Forge 仓库的 `PYTHONPATH` 命令（标题与 2 处 PowerShell 环境变量）并把离线单测命令改为 `python -m pytest <test_dest> -q`、把 `eval/harbor/harness_comparison.json` 与 Forge 基线相对链接改为 Forge 仓库引用/GitHub URL。任一步骤匹配数量不符，或 staged 测试/文档仍残留 `eval.harbor`（文档还检查 `eval/harbor` 与 `PYTHONPATH`）时，脚本直接报错而不是产出半成品。
- destination 校验拒绝绝对路径、`..`、Windows 盘符路径（`C:/...`、`C:...`）、UNC 路径（`//server/share/...`）与含冒号的路径段，防止写入 `<out>/files/` 之外。
- `manifest.json` 记录源提交（`git rev-parse HEAD`）、工作树是否 dirty、每个源/目标文件的字节数、SHA-256 与改写说明；`PATCH_INSTRUCTIONS.md` 给出 fork 分支、复制、校验（`compileall`、`unittest`/`pytest`）、提交步骤，并重申 live 门禁未完成前不得提 PR；`PR_BODY.md` 只含带占位符的模板，明确禁止填写未实测分数。
- **离线边界**：`stage_bundle.py` 不访问网络、不执行 `git commit`/`git push`、不提交上游 PR，也不生成或伪造任何成绩单；默认上游二进制路径 `bin/forge-linux-<arch>` 在 Harbor 仓库并不存在，提交与测试时需通过 `--ak binary_path=...` 或 `FORGE_LINUX_BIN` 指定。

## 3. 提交与维护步骤

1. **前置验证**（Forge 侧）：`go test ./internal/eval -count=1`、`PYTHONPATH=. python -m unittest eval.harbor.test_forge_agent`、`python -m unittest scripts/test_classify_harbor_failures.py scripts/test_eval_tiers.py`、`PYTHONPATH=. python -m unittest scripts.test_compare_harbor_harnesses` 全绿；按 [../roadmap-v1.1-plan.md](../roadmap-v1.1-plan.md) 第 7.3 节完成真实 L1/L2、Multi-SWE、安全复跑与横向对比并产出 `v1.1.0` 合规成绩单与真实 ATIF 样例（**当前 pending：上游 PR 与 v1.1.0 发版均未执行**）；
2. **对齐上游结构**：fork `harbor-framework/harbor`，阅读其 `CONTRIBUTING.md`、内置 Agent 目录与 Agent 注册表，按上游命名放入适配器并补一个最小上游单测（导入真实 `harbor` 依赖）；
3. **运行上游检查**：在隔离环境安装 Harbor 依赖（`uv pip install -e .` 或等价），执行 `pytest` 相关目录与适配器单测；跑 1 题 `terminal-bench` 冒烟并检查 `jobs/<job>/<trial>/agent/trajectory.json`；
4. **准备 PR 材料**：先运行 `python packaging/harbor-pr/stage_bundle.py` 生成 `dist-release/harbor-pr/`（`files/`、`manifest.json`、`MANIFEST.txt`、`PATCH_INSTRUCTIONS.md`、`PR_BODY.md`），按 `PATCH_INSTRUCTIONS.md` 把 `files/` 复制进 Harbor fork 并运行改写后的单测；再准备 PR 描述（可在 `PR_BODY.md` 基础上填写）：动机（零 CGO 单二进制的部署场景）、与内置 Agent 的差异、`--ak` 参数、ATIF 支持范围、验证命令与结果摘要、许可证与安全声明、已知限制（如 `base_url` capability 暂未开启、旧会话工具调用从 `forge.log` 合成）；**未实测的 live 项保留 pending 标注，不填写估算分数**；
5. **沟通与维护**：先开 issue 或 discussion 说明意图与接口约定（尤其是 `MODEL_CONNECTION`/`base_url` 与 ATIF 版本兼容性），再提 PR；响应 review 时保持适配器与上游 `AgentCapabilities`/`BaseInstalledAgent` 版本同步；上游合入后，本仓库 `eval/harbor/forge_agent.py` 以“离线可测 + 指向上游”方式保留，并在 `CHANGELOG.md` 记录版本对应关系；
6. **后续变更**：每次 Forge CLI 参数或会话 schema 变更（尤其是 `snapshot.json`/`events.jsonl`），同步更新 `forge_session_to_atif`、离线单测与上游内置副本，避免 `harbor-index`/`terminal-bench@2.0` 轨迹解析回归。

## 4. 相关文档

- [Harbor 适配器指南](../../eval/harbor/README.md)
- [评测基线与 v1.1 产物索引](README.md)
- [v1.1 实施计划与状态附录](../roadmap-v1.1-plan.md)
- [Terminal-Bench 2.0 基线与路线图](terminal-bench-2.0-v1.0.0-roadmap.md)
- [同模型横向 Harness 对比](harbor-harness-comparison.md)
- [Computer Use v1.1.0 基线与屏幕防注入验收报告](computer-use-v1.1.0.md)
- [v1.1.0 离线验证汇总（并行任务产出，合并时待确认）](v1.1.0-offline-verification.md)
- [v1.1.0 发版说明草稿（离线准备，未发版）](v1.1.0-release-notes-draft.md)
