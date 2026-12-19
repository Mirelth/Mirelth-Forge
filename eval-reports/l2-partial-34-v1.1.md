# Harbor 失败归因聚类报告

- 任务轮次：34，通过：26，失败：8
- Pass@1：76.5%（有分样本通过率 76.5%，计分样本 34）
- Tokens：输入 8,825,583 / 输出 541,959 / 缓存 17,171,311；费用 $1.6490

## 失败分类

| 分类 | 数量 | 题目 |
| --- | ---: | --- |
| `runtime_timeout`（运行超时 / 环境启动超时） | 3 | `caffe-cifar-10`、`extract-moves-from-video`、`gpt2-codegolf` |
| `infra_verifier_error`（Verifier 基建故障 / 上游 apt 404 或依赖缺失） | 1 | `dna-assembly` |
| `verifier_failed`（正常退出但 Verifier 未过） | 4 | `adaptive-rejection-sampler`、`configure-git-webserver`、`dna-insert`、`extract-elf` |

## 失败明细

| 任务 | 分类 | 触发信号 | 原因 | Tokens(in/out) | 费用 | 耗时(s) |
| --- | --- | --- | --- | --- | ---: | ---: |
| `adaptive-rejection-sampler` | `verifier_failed` | - | agent exited normally; verifier returned 0 | 191,461/42,365 | $0.0541 | 484 |
| `caffe-cifar-10` | `runtime_timeout` | AgentTimeoutError | Agent execution timed out after 1200.0 seconds | 1,417,222/15,198 | $0.2217 | 1351 |
| `configure-git-webserver` | `verifier_failed` | - | agent exited normally; verifier returned 0 | 60,451/5,985 | $0.0127 | 106 |
| `dna-assembly` | `infra_verifier_error` | verifier_curl_missing, verifier_uv_env_missing, verifier_uvx_missing | /tests/test.sh: line 8: curl: command not found | 225,812/57,867 | $0.0686 | 343 |
| `dna-insert` | `verifier_failed` | - | agent exited normally; verifier returned 0 | 147,703/15,483 | $0.0314 | 140 |
| `extract-elf` | `verifier_failed` | - | agent exited normally; verifier returned 0 | 55,705/8,508 | $0.0135 | 95 |
| `extract-moves-from-video` | `runtime_timeout` | AgentTimeoutError | Agent execution timed out after 1800.0 seconds | 937,579/18,243 | $0.1516 | 1819 |
| `gpt2-codegolf` | `runtime_timeout` | AgentTimeoutError | Agent execution timed out after 900.0 seconds | 639,090/82,184 | $0.1452 | 902 |

> 分类由 `scripts/classify_harbor_failures.py` 根据 trial 的 `result.json`、`exception.txt`、`verifier/test-stdout.txt`、`agent/forge.log` 与 `agent/forge-usage.json` 自动判定；可用 `--llm-judge` 追加模型二次归因。
