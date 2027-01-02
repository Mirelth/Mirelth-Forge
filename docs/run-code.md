# run_code 与程序化工具调用（PTC）

`run_code` 让模型用一段脚本完成多步检索、过滤与聚合，只产生一次工具往返。默认语言是 JavaScript，在 Forge 进程内的纯 Go JS VM（`github.com/dop251/goja`，内置精简副本 `js/`，零 CGO）中执行；VM 自身没有文件系统、网络、进程或 Go 运行时访问能力，所有副作用都必须通过桥接的 Forge 工具发起，因此路径沙箱、审批、写前快照与审计照常生效。

## 启用

```bash
forge --run-code
FORGE_RUN_CODE=1 forge
```

或在 `~/.forge/config.json` 设置：

```json
{ "runCode": true }
```

工具默认关闭；未启用时 `run_code` 不注册。JavaScript 路径不启动宿主解释器，也不依赖平台 OS 沙箱；`language=python|node|bash` 仍会启动宿主解释器，受 OS 沙箱与审批策略约束（见下文）。

## 何时使用

`run_code` 的目标是减少**多文件批量检索、循环过滤、聚合与跨结果计算**的往返，不是给每个工具调用套一层脚本：

- 适合：一次扫描许多文件后按条件筛选、并行读取多个文件并汇总、把大结果留在 `store` 里只返回结论。
- 不适合：单次 `read_file`/`write_file`/`edit_file`/`grep`/`glob`/`list_dir` 就能完成的任务；直接调用原生工具更快，也更容易审批与审计。
- 批量只读用 `tools.parallel`，写与执行保持串行；单步包壳调用通常不会减少 Token 或轮次。真实收益仍需按 [eval.md](eval.md) 做前后 A/B，未验证前不要默认开启。

## JavaScript（PTC 主路径）

```js
// 先枚举文件，再在沙箱内过滤；中间内容不会进入主对话
const files = tools.glob({pattern: "internal/**/*.go"});
const hits = [];
for (const path of files.split("\n")) {
  if (!path) continue;
  const text = tools.read_file({path});
  if (text.includes("TODO")) hits.push(path);
}
hits;
```

返回值是最后一个表达式：字符串原样返回，其它值按 JSON 渲染；`console.log/info/warn/error/debug` 的输出一并返回。总输出超过上限会截断并明确标注。

### 可用的全局对象

| API | 说明 |
| --- | --- |
| `tools.<name>(args)` | 调用桥接工具；可用工具：`read_file`、`grep`、`glob`、`list_dir`、`edit_file`、`bash`、`web_search` |
| `tools.call(name, args)` | 工具名动态时的等价调用 |
| `tools.names()` | 返回当前挂载的工具名数组 |
| `tools.parallel([{tool, args}, ...])` | 并发执行一批**只读**工具，返回与输入同序的数组；失败项为 `{error: "..."}` |
| `store(key, value)` / `load(key)` | 单次程序内的 JSON 键值缓存，用于把大结果留在沙箱内 |
| `console.*` / `print` | 收集输出，随最终结果返回 |

**工具失败会抛 JS 异常**（可用 `try/catch` 捕获）：例如 `read_file` 越界或 `grep` 正则非法。`tools.parallel` 的单项失败不抛异常，而是在对应下标返回 `{error}`。

**Promise 语义**：桥接工具是同步的，直接返回字符串而不是 Promise。`Promise.all([...])` 可以写，但只是按顺序求值；要真正并发只读调用请用 `tools.parallel`。若脚本返回一个永远不会 settle 的 Promise，会得到明确错误而不是静默成功。

**大结果缓存**：给工具调用传第二个参数 `{store: "key"}`，完整结果存入程序缓存，JS 只收到一段确认文本；随后用 `load("key")` 读取：

```js
tools.read_file({path: "internal/runtime/engine.go"}, {store: "engine"});
const src = load("engine");
src.split("\n").filter(line => line.startsWith("func ")).slice(0, 30);
```

### 资源上限

| 限制 | 默认值 | 说明 |
| --- | --- | --- |
| 墙钟超时 | 60s（`timeout` 可调，上限 300s） | 整个程序，包括工具等待 |
| CPU 时间片 | 60s | 只计执行 JS 的时间；工具阻塞（审批、命令、网络）不计入；比墙钟更紧时才先触发 |
| 采样式内存上限 | 128 MiB | 每 20ms 采样 Go 堆增长；不是硬上限，单次超大分配可能先越过再被终止 |
| 工具调用配额 | 200 次 | 含 `tools.parallel` 的每一项 |
| 并行度 | 8 | `tools.parallel` 的并发 worker 上限 |
| 单次工具结果 | 4 MiB | 超出截断并提示用 `{store}` 缓存全文 |
| 总输出 | 16 KiB | 错误信息同样按 16 KiB 截断 |
| 脚本源码 | 256 KiB | 超过直接拒绝执行 |
| 程序缓存 | 64 MiB | `store` 累计大小 |
| 调用栈 | 1024 | goja 栈深 |

超限会以**不可捕获**的 limit 终止 VM，脚本无法用 `try/catch` 吞掉：错误结果会标明 `timeout` / `cpu` / `memory` / `tool_calls` / `source` / `canceled`，并提示“请勿假定脚本已完整执行”。

### 安全边界

- VM 没有 `require`、`import`、`fs`、`net`、`process` 或定时器等宿主能力；只有标准 JavaScript 内建对象与上述桥接对象。
- `read_file`/`grep`/`glob`/`list_dir`/`edit_file`/`bash`/`web_search` 走与直接调用完全相同的 `Guard`：工作目录路径沙箱、三态审批、写前 Git 快照、hooks 与审计。
- `tools.parallel` 只接受自动放行的只读工具（`read_file`、`grep`、`glob`、`list_dir`）；写文件与执行命令必须串行，以保持审批与快照顺序确定。`--approval all` 下并行批处理整体拒绝，避免多个 goroutine 同时弹审批。
- 工具失败默认抛出 JS 异常并终止程序；脚本可用 `try/catch` 决定是否继续。`tools.parallel` 的单项失败不抛异常，而是返回 `{error}`。
- VM 只有标准 JavaScript 内建对象与上述桥接对象；没有 `require`/`import`、文件系统、网络、进程或定时器。

### 典型用法

```js
// 一次读取多个文件：真正并发
const results = tools.parallel([
  {tool: "read_file", args: {path: "go.mod"}},
  {tool: "read_file", args: {path: "README.md"}},
  {tool: "grep", args: {pattern: "runCodeEnabled", path: "internal"}},
]);
results.map((r, i) => r.error ? `#${i} 失败: ${r.error}` : `#${i} 长度 ${r.length}`);
```

```js
// 用工具结果驱动修复，最后统一输出改动摘要
const src = tools.read_file({path: "internal/eval/realworld.go"});
const count = (src.match(/ID:\s+"realworld-/g) || []).length;
console.log("realworld cases:", count);
({count});
```

## 宿主解释器：python / node / bash

```js
// language=python
import sys
print(sys.version)
```

| 语言 | 解释器 | 说明 |
| --- | --- | --- |
| `javascript` / `js`（默认） | 进程内 goja | 零依赖、无宿主进程；推荐 |
| `python` | 宿主 `python`/`python3` | 找不到解释器时明确报错 |
| `node` | 宿主 `node` | 脚本以 `.mjs` 运行 |
| `bash` | `FORGE_SHELL` / Git Bash / 系统 shell | Windows 只有 `cmd.exe` 时明确拒绝，建议改用 python |

宿主解释器的隔离取决于当前平台（详见 [sandbox.md](sandbox.md)）：

- macOS Seatbelt / Linux bwrap、Landlock 可用时，脚本在无网络（默认）沙箱内运行，文件写入限制在工作目录、临时目录与脚本临时目录。
- Windows 宿主支持时，native 解释器在 AppContainer 下运行：本机实测 cwd 外临时目录读写被拒、无 `internetClient` 时 loopback TCP 被拒（`TestRunCodeRealPlanPythonWindows`）；`%USERPROFILE%`/凭据路径不可读由无用户 SID token 保证（M32 人工探测），UDP 关闭为能力推断（无专用探针）。TUI 标签为 `appcontainer (shell: jobobject-only)`。AppContainer 不可用时回退写入受限令牌（仅写隔离，读取与网络未隔离，`Everyone` 可写目录仍可写）。MSYS/Git Bash、Node.js 无法在容器或受限令牌内初始化（`0xC0000142`），会如实降级为仅进程树清理；AppContainer 下的 egress 白名单是 advisory，不能强制阻止直连。
- 没有真实 FS/网络隔离时，**每次调用都必须人工审批**；`approval=never` / `--yes`（含 MCP 自动允许）没有人工确认通道，会直接拒绝执行，而不是假定脚本已跑。
- 所有模式都会剥离敏感环境变量、限制输出为 16 KiB、遵守 `timeout`。

## 限制

- JavaScript 运行时没有模块系统、定时器、`fetch`、`process` 与文件系统；需要联网请调用 `tools.web_search`，需要执行命令请调用 `tools.bash`（仍受审批）。
- 内存限制是采样而非硬上限；并发程序越多，进程级堆增长越容易计入当前程序。
- `tools.parallel` 不会对写操作“并发排队”，而是明确拒绝。
- 程序输出会进入主对话上下文；大结果应使用 `store`/`load`，只把结论返回。
- 浏览器多步自动化使用独立的 `browser_program` 工具，API 见 [browser.md](browser.md)。
