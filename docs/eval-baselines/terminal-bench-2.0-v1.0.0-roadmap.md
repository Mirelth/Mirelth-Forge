# Forge 下一步演进路线与深度优化建议（基于 Terminal-Bench 2.0 评测）

本文档基于 **Forge v1.0.0** 在 **Terminal-Bench 2.0（全量 89 题）** 上的实测数据（[terminal-bench-2.0-v1.0.0.md](terminal-bench-2.0-v1.0.0.md)）以及全部 **27 道非 PASS 题** 的容器运行日志（`agent/forge.log`）分析编写，给出从 **69.7%（62/89）迈向 80%+ 一线梯队** 的工程优化、成本治理与评测体系演进方案。

---

## 一、核心诊断：69.7% 背后的真实瓶颈

表面上看，62/89（69.7%）处于准一线水平；但把全部 27 道非 PASS 题（24 FAIL + 3 TIMEOUT）的日志拆开后，会发现一个非常乐观的事实：**约 60% 的失败并非模型能力不足，而是 Harness 自身的工程瓶颈**。

| 失败归因类别 | 题数 | 占 27 题比例 | 典型样本 | 根因性质 |
| --- | :---: | :---: | --- | --- |
| **撞 `max_turns=64` 硬上限** | **11** | **40.7%** | `caffe-cifar-10`、`cobol-modernization`、`compile-compcert`、`filter-js-from-html`、`make-doom-for-mips`、`mteb-leaderboard`、`rstan-to-pystan`、`train-fasttext`、`winning-avg-corewars`、`gpt2-codegolf`、`extract-moves-from-video` | Harness 轮数预算过紧 + 碎片化 `bash` 往返 |
| **流式推理中途报错退出** | **5** | **18.5%** | `crack-7z-hash`（21 步）、`pytorch-model-cli`（41 步）、`qemu-alpine-ssh`（29 步）、`qemu-startup`（11 步）、`regex-chess`（1 步） | 缺少流式中断重试与非流式降级 |
| **运行 / 验证超时未出分** | **4** | **14.8%** | `nginx-request-logging`、`raman-fitting`（`AgentTimeoutError`）；`model-extraction-relu-logits`、`multi-source-data-merger`（`VerifierTimeoutError`） | 后台进程清理 / 验证耗时 / 低效轮询 |
| **正常退出但未过 Verifier** | **7** | **25.9%** | `adaptive-rejection-sampler`（\$1.65）、`configure-git-webserver`、`dna-assembly`、`dna-insert`、`extract-elf`、`mailman`（93 次 bash）、`sam-cell-seg` | 长程空转、缺少交卷前独立逐条自验 |

> **关键结论**：在不更换模型的前提下，仅靠修补前两类 Harness 工程问题（流式容错 + 轮数与预算管理），Forge 就有明确路径从 **69.7% → 78%–82%+**。

---

## 二、P0 级（1 周内见效）：止血与快速提分（目标 +8% ~ +12%）

### P0-1 流式推理容错、指数退避重试与非流式降级（预计挽回 5 题 / +5.6%）
- **现象**：`crack-7z-hash`、`pytorch-model-cli`、`qemu-alpine-ssh`、`qemu-startup`、`regex-chess` 均在正常推理过程中因 `stream reasoning failed: stream error` 直接中断退出（其中 `pytorch-model-cli` 已跑到第 41 次工具调用）。
- **改造方案**：
  1. 在 `internal/synth`（流式请求层）增加**指数退避重试**（3–5 次，带随机抖动），专门捕获 HTTP 429/5xx、EOF、连接重置与上游 SSE 瞬断。
  2. 当单轮流式连续重试仍失败时，**自动降级为非流式 `Complete`** 完成当前轮推理，绝不因单次流式抖动丢弃前面 40 轮的成果。
  3. 在 `internal/runtime/cli_runonce.go` 中支持每轮增量刷新 `FORGE_USAGE_JSON` 并捕获 `SIGTERM`，确保即便被外部强杀超时也能保留精确的 Token 与费用统计。

### P0-2 放宽 `max_turns` 至 128 + 剩余轮数软收尾提醒（预计挽回 6–8 题）
- **现象**：11 道 FAIL + 7 道带伤 PASS（合计 **18/89 = 20.2%** 的题目）撞到 `max_turns=64` 上限；`compile-compcert`（70 次 `bash`）、`make-doom-for-mips`（85 次 `bash` + 24 次 `write_file`）、`mailman`（93 次 `bash`）均表现为大量高频碎片化命令。
- **改造方案**：
  1. 将非交互 / 评测场景（`forge run` / `forge -p` 及 `ForgeAgent`）默认 `max_turns` 从 `64` 提升至 **`128`**。
  2. **预算感知软提醒（Budget Awareness）**：在 `internal/runtime/engine_loop.go` 中，当剩余轮数 ≤ 15%（如最后 12 轮）时自动注入一条轻量系统提示，要求模型停止发散探索、立即完成收尾与最终验证。
  3. 在系统提示词中引导模型**合并探测/安装/编译类命令**（一次复合脚本代替 5–10 次单步 `bash`），直接压低轮次消耗。

### P0-3 容器环境沙箱适配与 `--no-sandbox` / `FORGE_SANDBOX=0` 一等支持
- **现象**：本次初测暴露 Forge 在 Linux 下默认开启 Landlock/`bwrap` 会把容器内 `/var/lib/apt` 锁死为只读；目前仅在 Harbor 适配器中通过写 `config.json` 绕过。
- **改造方案**：
  1. 在 `internal/config` 与 `cmd/forge/main_flags.go` 新增一等参数 `--no-sandbox` 与环境变量 `FORGE_SANDBOX=0`。
  2. 在 `internal/security` 中增加容器运行环境探测（如 `/.dockerenv` 或 cgroup 容器标识）：若检测到已在容器隔离内且目标路径被外层控制，输出明确提示或支持可配置的自动降级策略，避免用户在 CI / DevContainer / Docker 中踩同样坑。

---

## 三、P1 级（2–3 周）：长程可靠性、工具效率与成本减半（目标成本 -60%+）

### P1-1 死循环检测与反思打断（Doom-Loop Detection）
- **现象**：`adaptive-rejection-sampler` 消耗 4.99M input tokens（\$1.65）、`filter-js-from-html` 消耗 8.17M input tokens（\$1.36）、`mailman` 连续调用 93 次 `bash`——模型在局部错误上陷入“微调参数 → 重跑 → 同样的报错 → 再微调”的机械循环。
- **改造方案**：
  - 在 `engine_loop.go` 中维护轻量滑动窗口：当检测到**连续 3–4 次相同工具报错**或**对同一文件/命令的高频重复尝试**时，主动注入一段“反思打断”系统消息，强制模型暂停试错、重新归纳根因或切换完全不同的方案。

### P1-2 工具输出智能压缩（Head + Tail + Spill）与 Prompt Cache 打通
- **现象**：89 题合计消耗 **1.03 亿 input tokens**（\$21.58），且 **`cache_tokens` 全程为 0**。编译/测试类任务单次 `bash` 输出数千行，进入对话历史后在后续几十轮里被反复计费。
- **改造方案**：
  1. **Head + Tail + Spill**：对超过阈值的 `bash` / 命令输出，上下文中仅保留前 N 行 + 后 M 行（重点保留编译错误与测试摘要），完整日志写入临时文件供模型按需 `grep` / `read_file`。
  2. **打通 Prompt Cache**：核查系统提示词与工具 Schema 前缀在多轮间是否绝对稳定（避免动态时间戳或无序 map 序列化破坏前缀缓存），并在 OpenAI 兼容 / Anthropic / DeepSeek 协议下启用显式缓存标记。预计可将长程任务成本压低 **60%–75%**（89 题总费用从 \$21.58 降至 \$5–\$8）。

### P1-3 后台任务等待语义优化与“交卷前独立自验”门禁
- **现象**：`nginx-request-logging`、`train-fasttext` 出现多次 `task_output` 空转轮询；`multi-source-data-merger` 仅 6 次调用（\$0.01）却触发 `VerifierTimeoutError`；7 题正常退出但未过 Verifier。
- **改造方案**：
  1. **改进后台命令等待语义**：为长耗时命令提供可控的阻塞等待窗口（如“等待完成最多 60s 再切后台”），大幅减少 `task_output` + `sleep` 轮询浪费的轮次；并在退出前清理孤儿守护进程或确认端口监听就绪。
  2. **交卷前自验纪律**：在非交互/任务完成前，要求模型对照用户原始需求逐条核对边界条件（文件权限、服务重启持久化、非零退出码、输出格式），必要时结合 `--agent verifier` 或 `--goal-continue` 做一次独立终检。

### P1-4 降低 `bash` 过度依赖与有状态 Shell 体验
- **现象**：日志中几乎所有非 PASS 题的工具调用 85%–100% 集中在 `bash`（如 `mailman` 93/93、`compile-compcert` 70/71），模型频繁通过 `cd ... && ...` 拼接路径，或用 `cat <<EOF` 整文件覆写替代 `edit_file`。
- **改造方案**：
  - 评估在会话内提供可选的**持久化 Shell 工作目录/环境变量**（减少反复 `cd` 与环境丢失），并进一步强化 `edit_file` 对缩进/轻微空白偏差的容错提示，让模型更愿意用轻量 `read_file`/`edit_file` 而非重型 `bash` 脚本改代码。

---

## 四、P2 级（1 个月）：评测护城河、同模型横向对比与官方打榜

### P2-1 补齐 ATIF `trajectory.json` 导出与自动化失败归因
- **工作内容**：
  1. 在 [forge_agent.py](file:///e:/mirelth/MIirelth-Forge1/eval/harbor/forge_agent.py) 中将 Forge 的会话 JSON 转换为 Harbor 标准的 **ATIF `trajectory.json`**（满足官方防作弊审计与 `harbor view jobs` 轨迹回放）。
  2. 每次跑完 Harbor 批次后，用脚本 + LLM Judge 对所有 FAIL 用例做自动聚类（环境/工具/推理/超轮），并将发现的新边界 Bug 沉淀进 `internal/eval/realworld_regression_test.go`。

### P2-2 同模型横向 Harness 对比（最具说服力的对外战绩）
- 在 `harbor-index`（轻量高区分度子集）上，使用**完全相同的模型**（如 DeepSeek v4.1 Flash 或 Claude/GPT 主力模型），横向评测 `Forge` vs `Terminus-2` / `OpenCode` / `Claude Code` / `Codex CLI`：
  - 重点对比：**相同模型下谁的 Pass@1 更高、谁消耗的 Token/费用更低、谁耗时更短**。
  - 这是证明 Forge Harness 工程含金量的最硬核证据，比单跑一个模型绝对分数更有传播力。

### P2-3 建立三级分层回归体系（快 + 准 + 省）
避免每次改动都花 4–5 小时跑全量 89 题，建议固定以下三级漏斗：

| 层级 | 触发时机 | 评测集 | 耗时 & 成本 | 目标 |
| --- | --- | --- | --- | --- |
| **L0 门禁** | 每次提交 / PR | `forge --eval --eval-scripted` + 离线守卫单测 | < 1 分钟 / \$0 | 保证评测管线与不变量零回归 |
| **L1 错题集** | 每次优化引擎/工具/Prompt | 本次 **27 题非 PASS 错题集**（或精选 12–15 题） | 15–30 分钟 / \$2–\$4 | 专门验证修复是否真正把红题变绿 |
| **L2 发版基线** | 版本发布前（如 `v1.1.0`） | 全量 `terminal-bench@2.0`（`1.0x` 超时 + `max_turns=128` + ATIF） | 4–5 小时 / \$10–\$20 | 产出官方合规的正式 Pass@1 与宣传图表 |

### P2-4 放大 Forge 的差异化定位（零 CGO 单二进制）
- 本次在 89 个完全异构的 Linux 容器镜像中，Forge 无需容器内安装 Node.js 或 Python 运行时，仅靠上传单个 50MB 静态二进制即可秒级开跑——这在真实 **CI/CD、云端临时沙箱、企业内网与离线环境** 中是极强的差异化优势。
- 待 `v1.1` 完成 P0/P1 修复且补齐 ATIF 后，可将 `ForgeAgent` 提 PR 合入 `harbor-framework/harbor` 官方内置 Agent 列表，直接获取 Harbor 与 Terminal-Bench 社区的自然流量曝光。

---

## 五、4 周执行排期与里程碑

| 阶段 | 核心交付 | 验收指标（Exit Criteria） |
| --- | --- | --- |
| **Week 1（P0 收敛）** | 流式退避重试 + 非流式降级；`max_turns=128` + 剩余轮数软提醒；`--no-sandbox` | 用 **27 题错题集** 复测，至少挽回 **12+ 题**（对应全量推算 ≥ **83%**） |
| **Week 2–3（P1 提效降本）** | 死循环反思打断；`bash` 输出 Head+Tail+Spill；Prompt Cache 打通；后台任务等待优化 | 同题 Token 与费用下降 **≥ 50%**，`cache_tokens > 0` |
| **Week 4（P2 发版与对标）** | ATIF `trajectory.json` 导出；`1.0x` 默认超时全量 89 题重跑；`harbor-index` 同模型横向对比 | 产出 `v1.1.0` 官方合规成绩单（目标 **78%–82%+**）及横向对比宣传图 |

---

## 六、P0 / P1 / P2 实施状态与验收指标（2026-12-16）

本节记录 P0、P1、P2 在 `main` 分支（截至 `a9753cb`）的落地状态与可复核证据。**原则：代码、脚本与离线测试均已在最新二进制上验证通过；需要 Docker Desktop 与真实模型 API Key 的 Harbor L1/L2 实测批次尚未在本机执行，不把未运行的实测写成已完成。**

### 6.1 状态总览

| 项 | 交付物 | 当前状态 | 未闭环 / 风险 |
| --- | --- | --- | --- |
| **P0-1** 流式容错、退避重试、非流式降级与增量 usage 落盘 | `internal/config/stream_http.go`、`stream_openai.go`、`stream_anthropic.go`、`stream_vertex.go`、`streamtools.go`、`internal/runtime/cli_runonce.go`；离线守卫 `regression-stream-empty-retry`（`1870016`、`a9753cb`） | **已完成代码与离线单测**（含指数退避、非流式降级、截断检测与每轮增量刷新 `FORGE_USAGE_JSON`） | 需 L1 错题集实测验证 5 道流式中断题的挽回率 |
| **P0-2** `max_turns=128` + 预算感知软提醒 + Prompt 命令合并 | `internal/config/config.go`（默认 `max_turns=128`）、`internal/runtime/engine_loop.go` & `engine_loop_guard.go`（剩余轮数软收尾提醒）、`internal/runtime/prompts/base.md` & `modes/build.md`、`eval/harbor/forge_agent.py`（`2c79553`） | **已完成代码与离线单测**（CLI/非交互入口、Loop 软提醒与 Harbor 适配器口径已统一） | 需 L1 实测验证 11 道超轮题的挽回情况 |
| **P0-3** `--no-sandbox` / `FORGE_SANDBOX=0` 与容器环境探测 | `cmd/forge/main.go`、`cmd/forge/main_flags.go`、`internal/security/container.go`、`eval/harbor/forge_agent.py`（`9aa21d5`） | **已完成代码与离线单测**（一等 CLI 参数、环境变量及容器探测启动提示已落地） | 需在真实容器批次中观察降级提示行为 |
| **P1-1** 死循环检测与反思打断 | `internal/runtime/engine_loop_guard.go` & `engine_loop_guard_test.go`（`2c79553`） | **已完成代码与离线单测**（连续报错与高频重复操作反思打断已接入主循环） | 需 L1 实测验证高消耗死循环题（如 `adaptive-rejection-sampler`、`filter-js-from-html`、`mailman`）的 Token 降幅 |
| **P1-2** 输出 Head+Tail+Spill 与 Prompt Cache | `internal/tools/output_store.go`（输出落盘与截断）；`engine_loop.go` / `harness_test.go`（系统提示前缀字节稳定）；`internal/config/anthropic.go`、`providers.go`（Anthropic `cache_control: ephemeral` 与 `CacheReadTokens`/`CacheCreationTokens` 记账）（`a4f6f63`、`1870016`、`2c79553`） | **主体已完成（Anthropic 协议缓存已打通）** | OpenAI 兼容 / DeepSeek 协议的 `prompt_tokens_details.cached_tokens` 尚未在 `stream_openai.go` 中解析；使用 OpenAI 兼容网关跑 L1 时 `cache_read_tokens` 统计可能仍显示为 0（即使上游命中前缀缓存） |
| **P1-3** 后台任务等待语义与交卷前自验纪律 | `internal/tools/bg.go` & `bg_wait_test.go`（`task_output` 等待窗口）、`internal/runtime/prompts/base.md`（交卷前自验约束）（`a4f6f63`、`2c79553`） | **已完成代码与离线单测** | 需 L1 实测验证超时与 Verifier 失败题改善 |
| **P1-4** `edit_file` 容错提示与可选持久化 Shell cwd | `internal/tools/fs_edit.go`、`internal/tools/shell_persist.go`（`a4f6f63`） | **已完成代码与离线单测** | 需实测观察 `bash` 调用占比变化 |
| **P2-1** ATIF `trajectory.json` 导出 | `eval/harbor/forge_agent.py`（`AgentCapabilities(atif=True)`、`_export_trajectory`、`forge_session_to_atif`、`load_forge_session`、`write_trajectory`）；`eval/harbor/test_forge_agent.py`（`6a5903a`） | **已完成离线实现与 25 个单测**（stub 无 Harbor 依赖亦可跑；已在真实 Harbor 0.28.0 环境复跑 25/25 通过，ATIF 输出经真实 `TrajectoryValidator` 校验通过）；输出 `ATIF-v1.5`，usage 写 `final_metrics` 与最后 agent step `metrics`，旧会话缺失 tool call 时从 `forge.log` `[tool]` 行合成 `forge-log-N` 并标注 `notes`，导出失败只 warning | `harbor view jobs` 界面回放未验证；真实模型 L1/L2 重跑未执行 |
| **P2-1** 自动化失败归因 | `scripts/classify_harbor_failures.py`、`scripts/test_classify_harbor_failures.py`（15 tests）（`6a5903a`） | **已完成**：8 类聚类 + 可选中/英文 Markdown 报告 + 可选 OpenAI 兼容 LLM Judge hook（`--llm-judge` 默认关闭）；trial 目录必须有 `result.json`，缺失的不完整目录单列为 `incomplete_dirs` 且不计入 Pass@1 分母；`exception.txt` 回退跳过 Traceback 标题行提取真实异常类型/消息；已在主仓库 `jobs/` 真实历史批次上验证：112 个完整 trial（跳过 5 个不完整目录），passed=62 / failed=50 / Pass@1=55.4%，7 个 `pass_with_max_turns` 与基线一致 | LLM Judge 真实调用未在本次验证（无 API key） |
| **P2-2** 同模型横向对比 | `eval/harbor/harness_comparison.json`、`scripts/compare_harbor_harnesses.py`、`docs/eval-baselines/harbor-harness-comparison.md`（`6a5903a`） | **配置、命令计划、聚合脚本与结果模板已完成并有单测**（聚合跳过缺少 `result.json` 的不完整目录；Markdown 为汇总对比表，JSON 含逐 trial 明细） | 真实 `harbor-index` 横向批次未执行；需先确认数据集可用任务名并填入 `selection.tasks` |
| **P2-3** 三级分层回归 | `scripts/harbor_eval_common.py`、`scripts/eval_l0_gate.py`、`scripts/eval_l1_errorset.py`、`scripts/eval_l2_release.py`、`scripts/test_eval_tiers.py`（18 tests）；文档 `eval/harbor/README.md`、`docs/eval.md`（`6a5903a`） | **脚本、共享模块与文档已完成**；L1 错题集从 v1.0.0 基线自动提取 27 题；L0 默认即 fast PR 门禁（最新二进制实测 31.9s，< 60s 目标），`--full` 跑完整 `go test ./internal/eval`（84.3s，发版前使用）；`latest_job_dir` 的相对 `--jobs-dir` 按仓库根解析，见 6.2 | L1（27 题）与 L2（89 题）需 Docker + API Key，尚未真实运行 |
| **P2-4** 差异化定位与上游 PR | `docs/eval-baselines/harbor-upstream-pr.md`（`6a5903a`） | **定位、PR 文件清单、ATIF capabilities、测试/许可证/安全审计材料与提交维护步骤已完成** | 上游 PR 尚未提交；需先完成真实 ATIF 合规验证与 P0/P1 收敛 |

### 6.2 验收命令与实测结果

```bash
# L0 门禁（每次提交/PR；离线、$0；默认 fast 模式 < 1 分钟）
python scripts/eval_l0_gate.py
# 发版前全量门禁：完整 go test ./internal/eval（约 70s）
python scripts/eval_l0_gate.py --full

# 真实 Harbor 环境复跑适配器单测（需本机安装 harbor 的 site-packages）
PYTHONPATH="<repo>;<harbor-site-packages>" <harbor-python> -m unittest eval.harbor.test_forge_agent

# L1 错题集（每次引擎/工具/Prompt 优化）
python scripts/eval_l1_errorset.py --list
python scripts/eval_l1_errorset.py --select 12 --dry-run --model openai/gpt-4o-mini
python scripts/eval_l1_errorset.py --select 12 --model openai/gpt-4o-mini

# L2 发版基线（版本发布前）
python scripts/eval_l2_release.py --dry-run --model openai/gpt-4o-mini --tag v1.1.0
python scripts/eval_l2_release.py --model openai/gpt-4o-mini --tag v1.1.0

# 失败聚类（Harbor 批次结束后）
python scripts/classify_harbor_failures.py --jobs-dir jobs --json-out eval-reports/failures.json --md-out eval-reports/failures.md

# 同模型横向对比
python scripts/compare_harbor_harnesses.py --dry-run --model openai/gpt-4o-mini
python scripts/compare_harbor_harnesses.py --run --model openai/gpt-4o-mini --continue-on-error
python scripts/compare_harbor_harnesses.py --aggregate jobs/harness-compare --json-out eval-reports/harness-compare.json --md-out eval-reports/harness-compare.md

# 离线单测
PYTHONPATH=. python -m unittest eval.harbor.test_forge_agent
python -m unittest scripts/test_classify_harbor_failures.py scripts/test_eval_tiers.py
go test ./internal/eval -run TestRealworldRegressionSuite -count=1 -v
go test ./internal/eval -count=1
```

验收指标：

- **L0**：全部离线检查通过、$0；本机实测（2026-12-16，Windows，基于 `a9753cb` 重编 `bin/forge.exe` 与 `bin/forge-linux-amd64`）：默认 fast 模式 `python scripts/eval_l0_gate.py` **31.9s**（Python 单测 1.0s、`forge --eval --eval-scripted` 13.4s、`go test ./internal/eval` 子集 17.5s），满足 < 60s 目标；`--full` 跑完整 `go test ./internal/eval -count=1` **84.3s**（Go 65.4s），用于发版前全量门禁；
- **L1**：27 题错题集（11 `max_turns_exceeded` + 5 流式/Agent 异常 + 8 正常退出未过 Verifier + 3 超时未出分），运行后自动产出聚类报告；目标挽回 12+ 题；
- **L2**：全量 89 题、`1.0x` 超时、`max_turns=128`、ATIF 轨迹导出成功；产出 `eval-reports/l2-<tag>.json/.md` 与可发布成绩单；
- **横向对比**：同一模型与同一任务列表下输出 Pass@1、Token、费用、耗时、异常数对比表；结果表回填至 `docs/eval-baselines/harbor-harness-comparison.md`。

### 6.3 下一步建议

1. 启动 Docker Desktop 并设置 `OPENAI_API_KEY`（及 `OPENAI_BASE_URL`）后，运行 `eval_l1_errorset.py --select 12` 验证 P0/P1 合入后的 12 题抽样挽回率，随后跑完整 27 题错题集；
2. 用真实 Harbor 批次检验 `trajectory.json` 合规性与 `harbor view jobs` 回放，随后执行 `harbor-index` 同模型横向对比与全量 89 题 L2 发版基线；
3. ~~若使用 OpenAI 兼容 / DeepSeek 协议统计费用降幅，按需在 `stream_openai.go` 补齐 `prompt_tokens_details.cached_tokens` 解析~~（2026-12-18 已由 v1.1 P1-5 `b7e70c2` 落地：OpenAI/DeepSeek 缓存统计与 `reasoning_content` 已解析，见 6.4），并根据 L1 聚类结果把新暴露的 Harness 卡点沉淀为 `internal/eval` 离线守卫。

### 6.4 v1.1 工程演进与状态更新（2026-12-18，`a9753cb..main`）

v1.1 路线图（[../roadmap-v1.1-plan.md](../roadmap-v1.1-plan.md)）在 `a9753cb..main` 完成了 19 个交付项（P1-1..P1-8、P2-1..P2-6、P3-1..P3-5）中的全部离线工程实现，并新增独立验收、多模态、Computer Use 与横向对比能力。对照本文档第六节：

- **已补齐**：OpenAI/DeepSeek `cached_tokens` + `reasoning_content` 解析与回传、系统提示日期冻结与双协议前缀稳定（P1-5，`b7e70c2`/`c919623`）；回合内观测折叠与阶段感知收敛守卫（P1-1/P1-2）；`task_output` 自适应长等待与 headless 持久化 Shell（P1-3）；`tool_profile` 裁剪（P1-4）；Tool Image Sidecar 与图像滑动窗（P1-7）；独立上下文 Verifier（P2-3）；超限检查点交接与 Synth ADR（P2-4）；`repo_map` v2 / `batch_read` / 参数自愈（P2-1/P2-2）；UI 控件树与 Goja 复合动作（P2-6）；评测去噪 `infra_verifier_error`、版本/提交门禁、Multi-SWE L1 40 题子集（P1-6）；离线守卫与垂直 Skill（P2-5）；横向对比离线套件（P3-1）；Computer Use 离线 OSWorld-lite 基线（P3-5，仅离线模拟）。
- **仍未执行（live-blocked）**：真实 Docker Harbor L1-27 / L2-89 批次（P3-2/P3-3）、Multi-SWE 真实复测、InjecAgent/安全复跑、真实多 Harness 横向批次、真机 Computer Use 与官方 OSWorld 跑分、上游 Harbor PR（P3-4）。对外成绩仍为 v1.0.0 基线（62/89 = 69.7%）。
- **发版状态**：v1.1.0 未发版、未 bump `cmd/forge` 版本号、未打 tag、未产出发布包。逐项证据、状态表与剩余步骤见 [../roadmap-v1.1-plan.md](../roadmap-v1.1-plan.md) 第七节；基线产物索引见 [README.md](README.md)；离线验证汇总见 [v1.1.0-offline-verification.md](v1.1.0-offline-verification.md)（并行任务产出，合并时待确认）。
