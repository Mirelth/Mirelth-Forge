# Terminal-Bench 2.0 外部基准评测报告（Forge v1.0.0，2026-12-16）

本报告记录 Forge `v1.0.0` 通过 Harbor `0.28.0` 沙箱适配器在 **Terminal-Bench 2.0（全量 89 题）** 上的完整评测基线。原始聚合数据位于同目录：[terminal-bench-2.0-v1.0.0.json](terminal-bench-2.0-v1.0.0.json)。

![Forge v1.0.0 Terminal-Bench 2.0 Summary](terminal-bench-2.0-v1.0.0.png)

## 结论先行

- **全量通过率（Pass@1）**：**62 / 89（69.7%）**；剔除 3 题运行时/验证器超时未出分后，**有效计分通过率为 62 / 86（72.1%）**。成功脱离内置 `realworld` 18 题 100% 饱和区，落入高区分度非饱和基线区间。
- **失败结构（24 题 FAIL）**：其中 **11 题（45.8%）** 撞到 `max_turns=64` 上限未能收尾，另有 7 题虽撞 64 轮上限但产物已通过验证；**8 题** 正常结束但未通过 Verifier；**5 题** 因 `AgentTimeoutError` 等异常失败。
- **Token 与成本**：89 题合计消耗 **103,006,286** input / **2,565,736** output tokens（cache 命中为 0），总费用 **\$21.5800**（均值 \$0.2425/题，中位数 \$0.1012/题）。
- **Docker 内层沙箱坑已修复**：初测发现 Forge Linux 默认开启的 Landlock/`bwrap` 沙箱会导致容器内 `/var/lib/apt` 只读，已在 `eval.harbor.forge_agent:ForgeAgent` 中默认注入 `sandbox=false` 修复。

## 环境与评测配置

| 项 | 值 |
| --- | --- |
| 评测日期 | 2026-12-15 ~ 2026-12-16 |
| Forge 版本 | `v1.0.0`（静态 Linux amd64 二进制 `bin/forge-linux-amd64`） |
| 评测框架 | Harbor `0.28.0` + Docker Desktop `29.10.1` |
| 适配器 | `eval.harbor.forge_agent:ForgeAgent` |
| 数据集 | `terminal-bench@2.0`（全量 89 题） |
| 模型 | 前 25 题 `openkodo/deepseek-v4.1-flash-1017`；后 64 题 `openkodo/deepseek-v4.1-flash-1214`（网关切换） |
| 接口地址 | `http://127.0.0.1:3425/v1`（容器内自动改写为 `host.docker.internal:3425`） |
| Agent 参数 | `max_turns=64`，`thinking=medium`，`approval=never`，`sandbox=false`，`run_code=false`，`defer_tools=false` |
| 超时倍率 | `--agent-timeout-multiplier 2.0`（10 题串行补跑使用 `--timeout-multiplier 2.0`） |

密钥仅从进程环境变量读取（`OPENAI_API_KEY`），不写入仓库或本文档。

## 复现命令

```powershell
# 1. 交叉编译静态 Linux 二进制
.\eval\harbor\build_linux_binary.ps1

# 2. 运行 Terminal-Bench 2.0（建议并发 2~4，重型镜像若启动超时可用 --n-concurrent 1 补跑）
$env:PYTHONPATH = (Get-Location).Path
$env:OPENAI_BASE_URL = "http://127.0.0.1:3425/v1"
$env:OPENAI_API_KEY = "<local-gateway-key>"

harbor run `
  --dataset terminal-bench@2.0 `
  --agent eval.harbor.forge_agent:ForgeAgent `
  --model openai/openkodo/deepseek-v4.1-flash-1214 `
  --n-concurrent 4 `
  --agent-timeout-multiplier 2.0
```

## 总体与分模型汇总

| 范围 | 题数 | 通过 | 有效计分 | 全量 Pass@1 | 计分 Pass@1 | Input Tokens | Output Tokens | 费用 (USD) |
| --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |
| **全量合并（89 题）** | 89 | 62 | 86 | 69.7% | 72.1% | 103,006,286 | 2,565,736 | \$21.5800 |
| `openkodo/deepseek-v4.1-flash-1017`（前 25 题） | 25 | 16 | 25 | 64.0% | 64.0% | 27,349,910 | 811,802 | \$9.1791 |
| `openkodo/deepseek-v4.1-flash-1214`（后 64 题） | 64 | 46 | 61 | 71.9% | 75.4% | 75,656,376 | 1,753,934 | \$12.4008 |

## 失败与异常归因

1. **撞 `max_turns=64` 轮数上限（11 题 FAIL + 7 题带伤 PASS）**
   - **FAIL（11 题）**：`caffe-cifar-10`、`cobol-modernization`、`compile-compcert`、`extract-moves-from-video`、`filter-js-from-html`、`gpt2-codegolf`、`make-doom-for-mips`、`mteb-leaderboard`、`rstan-to-pystan`、`train-fasttext`、`winning-avg-corewars`
   - **PASS 但超轮（7 题）**：`build-cython-ext`、`build-pov-ray`、`fix-ocaml-gc`、`install-windows-3.11`、`mcmc-sampling-stan`、`schemelike-metacircular-eval`、`video-processing`
2. **正常退出但未通过 Verifier（8 题）**
   - `adaptive-rejection-sampler`、`configure-git-webserver`、`dna-assembly`、`dna-insert`、`extract-elf`、`mailman`、`raman-fitting`、`sam-cell-seg`
3. **Agent 运行超时或异常退出（5 题）**
   - `crack-7z-hash`：`NonZeroAgentExitCodeError` / `stream reasoning failed: stream error: This reply was stopped: the model's reasoning was stuck in a loop, its last 136 lines and sentences repeating the same block of 34, at least four times. Ask again, or set Settings › Models › Replies › Stop looping replies off (502: you can retry your request)`
   - `pytorch-model-cli`：`NonZeroAgentExitCodeError` / `stream reasoning failed: stream error: Post "http://host.docker.internal:3425/v1/chat/completions": dial tcp 192.168.65.254:3425: i/o timeout`
   - `qemu-alpine-ssh`：`NonZeroAgentExitCodeError` / `stream reasoning failed: stream error: Post "http://host.docker.internal:3425/v1/chat/completions": dial tcp 192.168.65.254:3425: i/o timeout`
   - `qemu-startup`：`NonZeroAgentExitCodeError` / `stream reasoning failed: stream error: Post "http://host.docker.internal:3425/v1/chat/completions": dial tcp 192.168.65.254:3425: i/o timeout`
   - `regex-chess`：`NonZeroAgentExitCodeError` / `stream reasoning failed: stream error: OpenKodo: connection lost mid-reply (ECONNRESET: The socket connection was closed unexpectedly — api.openkodo.dev or something on the way there (a proxy, VPN or firewall) closed the connection partway through its reply)`
4. **未计分超时异常（3 题，Reward = null）**
   - `model-extraction-relu-logits`：`VerifierTimeoutError`
   - `multi-source-data-merger`：`VerifierTimeoutError`
   - `nginx-request-logging`：`AgentTimeoutError`

### 高成本 Top-5 任务

| 任务 | 状态 | Input Tokens | Output Tokens | 费用 (USD) | 耗时 (s) |
| --- | :---: | ---: | ---: | ---: | ---: |
| `adaptive-rejection-sampler` | FAIL | 4,991,511 | 124,422 | \$1.6468 | 1307.5 |
| `filter-js-from-html` | FAIL | 8,167,472 | 216,525 | \$1.3550 | 3163.3 |
| `make-doom-for-mips` | FAIL | 7,688,868 | 108,741 | \$1.2186 | 1381.0 |
| `cobol-modernization` | FAIL | 3,660,835 | 93,664 | \$1.2106 | 910.7 |
| `schemelike-metacircular-eval` | PASS | 5,927,151 | 99,430 | \$0.9487 | 1925.5 |

## 后续改进建议

1. **放宽 `max_turns` 默认上限**：`64` 轮在编译/训练/内核构建类重题上明显偏紧，仅超轮一项就占了约一半 FAIL；后续基线建议调整为 `--ak max_turns=96` 或 `128`。
2. **启用 Prompt Cache 降本**：本次全部 89 题 `cache_tokens` 均为 0（总计 1.03 亿 input tokens），在支持 Prompt Cache 的提供商上跑长程任务预计可大幅降低成本。
3. **针对性复盘非超轮失败题**：可优先抽查 `adaptive-rejection-sampler`（4.99M input tokens / \$1.65）、`configure-git-webserver`、`dna-assembly`、`mailman` 的 `agent/forge.log`，定位工具使用或验证环节的短板。

## 全量 89 题逐题明细

| # | 任务 | 模型后缀 | 状态 | Input Tokens | Output Tokens | 费用 (USD) | 耗时 (s) | 异常 / 备注 |
| ---: | --- | :---: | :---: | ---: | ---: | ---: | ---: | --- |
| 1 | `adaptive-rejection-sampler` | `1017` | **FAIL** | 4,991,511 | 124,422 | \$1.6468 | 1307.5 | — |
| 2 | `bn-fit-modify` | `1017` | **PASS** | 150,136 | 10,228 | \$0.0573 | 351.7 | — |
| 3 | `break-filter-js-from-html` | `1017` | **PASS** | 242,067 | 16,359 | \$0.0923 | 262.6 | — |
| 4 | `build-cython-ext` | `1017` | **PASS** | 1,793,141 | 18,467 | \$0.5601 | 781.6 | NonZeroAgentExitCodeError; max turns exceeded |
| 5 | `build-pmars` | `1017` | **PASS** | 905,192 | 14,295 | \$0.2887 | 450.0 | — |
| 6 | `build-pov-ray` | `1017` | **PASS** | 1,944,682 | 16,516 | \$0.6032 | 566.9 | NonZeroAgentExitCodeError; max turns exceeded |
| 7 | `caffe-cifar-10` | `1017` | **FAIL** | 1,699,436 | 19,395 | \$0.5331 | 1120.9 | NonZeroAgentExitCodeError; max turns exceeded |
| 8 | `cancel-async-tasks` | `1017` | **PASS** | 1,512,759 | 57,991 | \$0.5234 | 693.8 | — |
| 9 | `chess-best-move` | `1017` | **PASS** | 534,722 | 20,627 | \$0.1852 | 755.3 | — |
| 10 | `circuit-fibsqrt` | `1017` | **PASS** | 613,731 | 39,900 | \$0.2320 | 433.7 | — |
| 11 | `cobol-modernization` | `1017` | **FAIL** | 3,660,835 | 93,664 | \$1.2106 | 910.7 | NonZeroAgentExitCodeError; max turns exceeded |
| 12 | `code-from-image` | `1017` | **PASS** | 209,741 | 6,824 | \$0.0711 | 351.4 | — |
| 13 | `compile-compcert` | `1017` | **FAIL** | 1,188,594 | 11,100 | \$0.3699 | 1096.0 | NonZeroAgentExitCodeError; max turns exceeded |
| 14 | `configure-git-webserver` | `1017` | **FAIL** | 1,235,701 | 33,149 | \$0.4105 | 572.4 | — |
| 15 | `constraints-scheduling` | `1017` | **PASS** | 44,007 | 3,175 | \$0.0170 | 141.6 | — |
| 16 | `count-dataset-tokens` | `1017` | **PASS** | 704,975 | 20,315 | \$0.2359 | 514.5 | — |
| 17 | `crack-7z-hash` | `1017` | **FAIL** | 506,494 | 36,953 | \$0.1963 | 506.6 | NonZeroAgentExitCodeError; stream reasoning failed: stream error: This reply was stoppe |
| 18 | `custom-memory-heap-crash` | `1017` | **PASS** | 593,957 | 18,530 | \$0.2004 | 428.7 | — |
| 19 | `db-wal-recovery` | `1017` | **PASS** | 337,950 | 11,640 | \$0.1154 | 246.6 | — |
| 20 | `distribution-search` | `1017` | **PASS** | 54,998 | 5,415 | \$0.0230 | 110.4 | — |
| 21 | `dna-assembly` | `1017` | **FAIL** | 1,666,681 | 87,322 | \$0.6048 | 798.1 | — |
| 22 | `dna-insert` | `1214` | **FAIL** | 241,938 | 13,869 | \$0.0446 | 415.4 | — |
| 23 | `extract-elf` | `1017` | **FAIL** | 1,257,375 | 73,789 | \$0.4658 | 1423.2 | — |
| 24 | `extract-moves-from-video` | `1017` | **FAIL** | 1,009,888 | 18,359 | \$0.3250 | 1117.2 | NonZeroAgentExitCodeError; max turns exceeded |
| 25 | `feal-differential-cryptanalysis` | `1017` | **PASS** | 264,191 | 24,298 | \$0.1084 | 422.2 | — |
| 26 | `feal-linear-cryptanalysis` | `1017` | **PASS** | 227,146 | 29,069 | \$0.1030 | 291.3 | — |
| 27 | `filter-js-from-html` | `1214` | **FAIL** | 8,167,472 | 216,525 | \$1.3550 | 3163.3 | NonZeroAgentExitCodeError; max turns exceeded |
| 28 | `financial-document-processor` | `1214` | **PASS** | 373,695 | 6,626 | \$0.0600 | 642.4 | — |
| 29 | `fix-code-vulnerability` | `1214` | **PASS** | 71,852 | 1,212 | \$0.0115 | 168.1 | — |
| 30 | `fix-git` | `1214` | **PASS** | 54,061 | 1,304 | \$0.0089 | 105.2 | — |
| 31 | `fix-ocaml-gc` | `1214` | **PASS** | 3,780,392 | 42,157 | \$0.5924 | 2884.8 | NonZeroAgentExitCodeError; max turns exceeded |
| 32 | `gcode-to-text` | `1214` | **PASS** | 643,958 | 34,034 | \$0.1170 | 896.3 | — |
| 33 | `git-leak-recovery` | `1214` | **PASS** | 33,377 | 1,260 | \$0.0058 | 123.8 | — |
| 34 | `git-multibranch` | `1214` | **PASS** | 103,043 | 5,967 | \$0.0190 | 202.1 | — |
| 35 | `gpt2-codegolf` | `1214` | **FAIL** | 3,977,400 | 86,033 | \$0.6482 | 1491.3 | NonZeroAgentExitCodeError; max turns exceeded |
| 36 | `headless-terminal` | `1214` | **PASS** | 47,105 | 5,389 | \$0.0103 | 339.8 | — |
| 37 | `hf-model-inference` | `1214` | **PASS** | 49,568 | 2,210 | \$0.0088 | 85.5 | — |
| 38 | `install-windows-3.11` | `1214` | **PASS** | 1,476,544 | 17,273 | \$0.2318 | 1396.2 | NonZeroAgentExitCodeError; max turns exceeded |
| 39 | `kv-store-grpc` | `1214` | **PASS** | 60,607 | 2,302 | \$0.0105 | 122.6 | — |
| 40 | `large-scale-text-editing` | `1214` | **PASS** | 266,715 | 5,794 | \$0.0435 | 580.4 | — |
| 41 | `largest-eigenval` | `1214` | **PASS** | 286,191 | 8,607 | \$0.0481 | 196.6 | — |
| 42 | `llm-inference-batching-scheduler` | `1214` | **PASS** | 495,131 | 26,765 | \$0.0903 | 309.4 | — |
| 43 | `log-summary-date-ranges` | `1214` | **PASS** | 30,053 | 1,058 | \$0.0051 | 59.2 | — |
| 44 | `mailman` | `1214` | **FAIL** | 4,505,140 | 37,362 | \$0.6982 | 2217.1 | — |
| 45 | `make-doom-for-mips` | `1214` | **FAIL** | 7,688,868 | 108,741 | \$1.2186 | 1381.0 | NonZeroAgentExitCodeError; max turns exceeded |
| 46 | `make-mips-interpreter` | `1214` | **PASS** | 4,464,508 | 71,998 | \$0.7129 | 1129.5 | — |
| 47 | `mcmc-sampling-stan` | `1214` | **PASS** | 1,598,176 | 15,070 | \$0.2488 | 1569.5 | NonZeroAgentExitCodeError; max turns exceeded |
| 48 | `merge-diff-arc-agi-task` | `1214` | **PASS** | 353,882 | 6,091 | \$0.0567 | 399.7 | — |
| 49 | `model-extraction-relu-logits` | `1214` | **ERROR** | 3,574,800 | 97,596 | \$0.5948 | 2576.8 | VerifierTimeoutError |
| 50 | `modernize-scientific-stack` | `1214` | **PASS** | 30,493 | 1,260 | \$0.0053 | 153.9 | — |
| 51 | `mteb-leaderboard` | `1214` | **FAIL** | 1,869,607 | 15,736 | \$0.2899 | 389.3 | NonZeroAgentExitCodeError; max turns exceeded |
| 52 | `mteb-retrieve` | `1214` | **PASS** | 126,948 | 4,492 | \$0.0217 | 510.1 | — |
| 53 | `multi-source-data-merger` | `1214` | **ERROR** | 45,466 | 2,517 | \$0.0083 | 1435.4 | VerifierTimeoutError |
| 54 | `nginx-request-logging` | `1214` | **ERROR** | 0 | 0 | \$0.0000 | 2188.2 | AgentTimeoutError |
| 55 | `openssl-selfsigned-cert` | `1214` | **PASS** | 65,630 | 2,498 | \$0.0113 | 55.6 | — |
| 56 | `overfull-hbox` | `1214` | **PASS** | 321,315 | 11,113 | \$0.0549 | 238.8 | — |
| 57 | `password-recovery` | `1214` | **PASS** | 730,795 | 12,778 | \$0.1173 | 173.4 | — |
| 58 | `path-tracing` | `1214` | **PASS** | 626,438 | 12,522 | \$0.1015 | 142.7 | — |
| 59 | `path-tracing-reverse` | `1214` | **PASS** | 831,093 | 67,717 | \$0.1653 | 345.1 | — |
| 60 | `polyglot-c-py` | `1214` | **PASS** | 263,877 | 12,470 | \$0.0471 | 813.6 | — |
| 61 | `polyglot-rust-c` | `1214` | **PASS** | 282,874 | 43,025 | \$0.0682 | 661.5 | — |
| 62 | `portfolio-optimization` | `1214` | **PASS** | 314,525 | 10,388 | \$0.0534 | 634.0 | — |
| 63 | `protein-assembly` | `1214` | **PASS** | 1,135,912 | 73,655 | \$0.2146 | 1114.0 | — |
| 64 | `prove-plus-comm` | `1214` | **PASS** | 82,717 | 2,687 | \$0.0140 | 220.1 | — |
| 65 | `pypi-server` | `1214` | **PASS** | 78,024 | 4,105 | \$0.0142 | 95.7 | — |
| 66 | `pytorch-model-cli` | `1214` | **FAIL** | 947,779 | 25,141 | \$0.1573 | 1306.2 | NonZeroAgentExitCodeError; stream reasoning failed: stream error: Post "http://host.doc |
| 67 | `pytorch-model-recovery` | `1214` | **PASS** | 55,353 | 4,002 | \$0.0107 | 393.8 | — |
| 68 | `qemu-alpine-ssh` | `1214` | **FAIL** | 508,823 | 8,388 | \$0.0814 | 1071.1 | NonZeroAgentExitCodeError; stream reasoning failed: stream error: Post "http://host.doc |
| 69 | `qemu-startup` | `1214` | **FAIL** | 51,572 | 2,344 | \$0.0091 | 586.2 | NonZeroAgentExitCodeError; stream reasoning failed: stream error: Post "http://host.doc |
| 70 | `query-optimize` | `1214` | **PASS** | 583,622 | 22,834 | \$0.1012 | 981.8 | — |
| 71 | `raman-fitting` | `1214` | **FAIL** | 0 | 0 | \$0.0000 | 2147.0 | AgentTimeoutError |
| 72 | `regex-chess` | `1214` | **FAIL** | 5,814 | 56 | \$0.0009 | 1268.3 | NonZeroAgentExitCodeError; stream reasoning failed: stream error: OpenKodo: connection  |
| 73 | `regex-log` | `1214` | **PASS** | 191,436 | 42,505 | \$0.0542 | 518.7 | — |
| 74 | `reshard-c4-data` | `1214` | **PASS** | 2,378,798 | 37,035 | \$0.3790 | 2106.4 | — |
| 75 | `rstan-to-pystan` | `1214` | **FAIL** | 1,531,518 | 10,917 | \$0.2363 | 1336.2 | NonZeroAgentExitCodeError; max turns exceeded |
| 76 | `sam-cell-seg` | `1214` | **FAIL** | 3,400,274 | 96,685 | \$0.5681 | 1516.1 | — |
| 77 | `sanitize-git-repo` | `1214` | **PASS** | 1,687,429 | 28,891 | \$0.2704 | 592.2 | — |
| 78 | `schemelike-metacircular-eval` | `1214` | **PASS** | 5,927,151 | 99,430 | \$0.9487 | 1925.5 | NonZeroAgentExitCodeError; max turns exceeded |
| 79 | `sparql-university` | `1214` | **PASS** | 90,735 | 4,594 | \$0.0164 | 176.3 | — |
| 80 | `sqlite-db-truncate` | `1214` | **PASS** | 87,990 | 7,886 | \$0.0179 | 102.6 | — |
| 81 | `sqlite-with-gcov` | `1214` | **PASS** | 310,426 | 4,037 | \$0.0490 | 1063.2 | — |
| 82 | `torch-pipeline-parallelism` | `1214` | **PASS** | 206,009 | 48,465 | \$0.0600 | 1153.6 | — |
| 83 | `torch-tensor-parallelism` | `1214` | **PASS** | 211,096 | 17,392 | \$0.0421 | 947.1 | — |
| 84 | `train-fasttext` | `1214` | **FAIL** | 1,253,673 | 11,825 | \$0.1951 | 1288.1 | NonZeroAgentExitCodeError; max turns exceeded |
| 85 | `tune-mjcf` | `1214` | **PASS** | 176,467 | 8,373 | \$0.0315 | 406.4 | — |
| 86 | `video-processing` | `1214` | **PASS** | 3,970,987 | 63,110 | \$0.6335 | 1603.4 | NonZeroAgentExitCodeError; max turns exceeded |
| 87 | `vulnerable-secret` | `1214` | **PASS** | 70,498 | 2,073 | \$0.0118 | 109.8 | — |
| 88 | `winning-avg-corewars` | `1214` | **FAIL** | 2,500,194 | 47,407 | \$0.4035 | 995.4 | NonZeroAgentExitCodeError; max turns exceeded |
| 89 | `write-compressor` | `1214` | **PASS** | 358,542 | 68,338 | \$0.0948 | 449.6 | — |
