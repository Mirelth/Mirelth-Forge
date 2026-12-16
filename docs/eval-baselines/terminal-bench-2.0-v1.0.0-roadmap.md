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
