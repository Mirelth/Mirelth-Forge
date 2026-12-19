# 用 Forge 开发 Forge：自举工作流

自举不是“顺便用一下自己”，而是把日常开发中真实踩到的坑，变成下一次可重复执行的回归。Forge 的 PTC、记忆、沙箱和评测能力都应在开发 Forge 自身时被真实使用；一旦某条路径让 Agent 或用户卡住，就按本文把它沉淀为 `realworld` 回归。

## 准备

```bash
# 在仓库根目录构建一次，并先跑零网络自检
go build -o bin/forge ./cmd/forge
./bin/forge --selftest

# 每个改动独立 worktree/分支，避免主工作区被实验污染
git worktree add .colony/worktrees/wt-01 -b feat/my-change
cd .colony/worktrees/wt-01
```

推荐把 Forge 直接跑在目标 worktree 上。worktree 位于 `<repo>/.colony/worktrees/<name>`，向上三级才是主仓库根：

```bash
# 可复制执行：从当前 worktree 指回主仓库的 bin/forge
../../../bin/forge --cwd "$(pwd)" --run-code --browser

# 若 worktree 深度不同，用 git 公共目录显式定位主仓库
FORGE_BIN="$(git rev-parse --path-format=absolute --git-common-dir)/../bin/forge"
"$FORGE_BIN" --cwd "$(pwd)" --run-code --browser
```

- Plan/Build 切换：`Ctrl+P` 或 `/plan` / `/build`；只读调研可交给 `--agent explore` 或 `spawn_agent` 的 `explorer`。
- 分支探索：`/tree`、`/fork <分支>`、`/checkout <节点>`；代码回退用 `/undo`（Git 影子快照，不丢对话）。
- 批量阅读/改写优先用 `run_code` 的 JavaScript PTC，把中间结果留在沙箱内（见 [run-code.md](run-code.md)）。
- 改提示词、工具裁剪、PTC 或记忆注入后，必须附 `--eval-compare` 前后对比（见 [eval.md](eval.md)）。

## 日常闭环

1. **复现**：用一条最小命令、脚本或评测用例稳定复现问题，记录实际错误文本与耗时。
2. **定位**：`grep`/`read_file`/LSP 定位代码；`/trace` 看工具轨迹，`/audit` 看审批与脱敏记录。
3. **先写失败回归**：在修复前把现象写成测试，确认它在当前代码上失败、失败原因与用户看到的一致。
4. **修复**：小步提交；涉及写操作时走正常审批与快照，不绕过 Guard。
5. **验证**：至少运行 `go test ./internal/eval -count=1`、`go vet ./internal/eval`、`go build ./...`；涉及其他包时再跑对应包测试。
6. **记录**：更新 `docs/roadmap-v0.8-plan.md` 的勾选与实测说明、`CHANGELOG.md`，并在 PR/提交信息里写清命令与结果。

## 选择回归形态

| 现象 | 用例形态 | 位置 |
| --- | --- | --- |
| 运行时/安全/协议不变量（看门狗、脱敏、启动器识别、审批门控） | `RealworldRegression`，离线直接调用生产代码 | `internal/eval/realworld.go` + `realworld_regression_test.go` |
| 多文件仓库任务，需要模型规划与编辑 | `EvalCase`，进入 `realworld` 套件，用真实 provider 跑 | `internal/eval/realworld.go` 的 `RealworldSuite()` |
| 依赖真实网络、浏览器或第三方 API | 不进入默认门禁；标记 manual 或用 fake/httptest | 对应包测试 |
| 小型合成语言任务 | `smoke` 套件 | `internal/eval/eval.go` |

离线守卫用例的硬性要求：

- 不读网络、不需要 API Key、不依赖当前时间或用户目录；
- 单次运行有上限（用例本身有超时保护，回归时不能让 CI 永久挂起）；
- 断言“失败方式”而不只是“失败”：例如必须命中 `timeout` limit，而不是任意报错；
- 修复前必须红，修复后必须绿；不能靠改测试或放宽断言过关。

## 本次沉淀的四个回归

四个用例都在 `RealworldRegressionSuite()` 中，`go test ./internal/eval` 可直接离线运行。

### `regression-ptc-thenable-timeout`

- **真实卡点**：脚本最后返回自定义 thenable，`.then` 内部死循环。最终值渲染会重新进入用户 JavaScript；历史实现先停看门狗再渲染，于是 VM 永不返回，墙钟超时形同虚设。
- **回归断言**：`ptc.Run` 执行 `({ then() { for (;;) {} } })`，必须在短墙钟上限内返回 `LimitTimeout`；用例自带 5s 兜底，若回归重现将明确失败而不是挂住测试进程。
- **对应实现**：`internal/ptc/ptc.go` 的 `renderFinal` 在看门狗仍启用时执行。

### `regression-windows-msys-launcher`

- **真实卡点**：Git for Windows 的 `bin/bash.exe` 是小启动器，PE 导入表只有 native DLL，真正的 MSYS 运行时在安装根的 `usr/bin/msys-2.0.dll`。只按导入表判断会把它当 native，套用 Windows 写入受限令牌后以 `0xC0000142` 启动失败。
- **回归断言**：在临时目录构造 `bin/bash.exe`（native PE）+ `usr/bin/msys-2.0.dll`，`security.PlanSandbox` 必须返回 `jobobject-only` 且说明提到 MSYS/Git Bash；只有 Windows 运行，其它平台跳过。
- **对应实现**：`internal/security/sandbox_windows.go` 的 `windowsIsMSYSLauncher` / `windowsHasMSYSRuntimeRoot`。

### `regression-memory-secret-redaction`

- **真实卡点**：模型抽取记忆时可能把 API Key 原样写进 `content` 或把它当作 `evidence`。若不做准入控制，密钥会进入长期记忆并被 `<recalled-memory>` 反复注入上下文。
- **回归断言**：`session.ExtractMemoriesLLM` 收到含 `sk-live-…` 的载荷后，内容条目必须变成含 `[REDACTED]` 的文本，且不得残留 `sk-live`；以密钥本身为证据的条目必须整体丢弃。
- **对应实现**：`internal/session/memory_llm.go` 的 `redactMemorySecrets` 与 `finalizeLLMItem`。

### `regression-stream-empty-retry`

- **真实卡点**：provider 返回 HTTP 200 `text/event-stream`，但响应体为空（没有内容、工具调用或 `[DONE]`）。历史实现把这种空流当成空成功响应，或不再重试，导致 Agent 在没有答案也没有错误的情况下结束这一轮。
- **回归断言**：本地 `httptest` 服务器对每个请求返回空 200 SSE。走 `config.BuildProvider` + `SetToolDefinitions` 的单请求流式工具路径后，服务端按请求体形状分类统计：带 `"stream": true` 的流式请求必须恰好 2 次（受 `FORGE_STREAM_RETRIES=2` 约束），耗尽后必须出现至少 1 次非流式回退请求（`CallTools`），总 HTTP 请求数因此会超过流式预算；`Stream` 返回的 channel 必须收到包含 `without content` 的错误 chunk，`Stream` 本身不返回 error。
- **对应实现**：`internal/config/stream_http.go` 的 `streamWithRetry` / `errEmptyStream` / `streamBackoff`，流式入口在 `internal/config/stream_openai.go` 的 `streamOpenAITools`，失败后的非流式回退在 `internal/config/streamtools.go` 的 `resilientToolStream` / `fallbackStream`（经 `ResilientProvider` 重试）。

## 验证命令

```bash
# 四个离线守卫
go test ./internal/eval -run TestRealworldRegressionSuite -count=1 -v

# 评测包全量（含 realworld 种子结构与脚本化基线）
go test ./internal/eval -count=1
go vet ./internal/eval
go build ./...

# 需要真实模型或本地 OpenAI 兼容网关；已产出基线见 docs/eval-baselines/
forge --eval --eval-suite realworld --eval-json baseline.json
```

守卫回归不计入 `smoke`/`realworld` 的 45 个模型用例，也不产生模型分数；它验证的是 Harness 不变量。

## 沉淀检查清单

- [ ] 失败现象能用一条命令稳定复现，并记录在用例标题/注释里。
- [ ] 用例在修复前失败、修复后通过；失败信息能指向具体守卫。
- [ ] 用例离线、确定性、有超时上限，不把环境差异写成断言。
- [ ] 同时覆盖拒绝/降级路径，而不只覆盖正常路径。
- [ ] 在本文、`docs/eval.md` 与 `CHANGELOG.md` 中留下入口。
