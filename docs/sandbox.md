# 沙箱级别与降级

Forge 不假设“标了沙箱就等于隔离”。每个平台只声明实际能落地的边界，做不到的部分如实降级；`run_code` 与 `bash` 的工具描述、审批弹窗和 TUI 状态栏都以当前真实级别为准。

## 级别总览

| 级别 | 平台 | 文件读 | 文件写 | 网络 | 能否免人工审批 |
| --- | --- | --- | --- | --- | --- |
| `seatbelt` | macOS | 全盘可读，`~/.ssh`、`~/.aws`、`~/.gnupg`、`~/.kube`、`~/.docker`、`credentials.json`、`.netrc` 等敏感路径拒绝 | 工作目录 + 临时目录（+ 调用方 `ExtraWritable`） | 默认拒绝，`network=true` 才放行 | 是（真实隔离） |
| `bwrap+net-off` | Linux（已安装 bubblewrap） | 只读根文件系统，敏感路径以 tmpfs/`/dev/null` 遮挡 | 工作目录 + 私有 `/tmp`（+ `ExtraWritable`） | 默认独立 net namespace（断网） | 是（真实隔离） |
| `landlock` | Linux（无 bwrap，内核 ABI ≥ 1） | 允许列表 = 根目录减去敏感路径 | 工作目录 + 临时目录 | 仅 TCP bind/connect；**UDP 与 raw socket 不受限**；可叠加 seccomp 与出口白名单代理 | 仅当调用方显式允许网络（此时只承诺文件隔离）；断网请求仍需人工审批 |
| `appcontainer` | Windows（native 直接 argv，宿主支持时） | 仅工作目录、`ExtraWritable` 与解释器目录；`%USERPROFILE%` 下 `.ssh`/`.aws`/`.gnupg`/`.kube`/`.docker`/凭据由无用户 SID token 保证不可读（M32 人工探测；自动测试覆盖 cwd 外临时目录） | 工作目录 + `ExtraWritable` + 每次调用私有临时目录；越界写入拒绝（本机测试） | 默认无 `internetClient`；loopback TCP 实测被拒，UDP 由能力约束推断关闭（无专用探针）；`network=true` 才放行，allowlist 代理为 advisory | 是（读/写/默认断网由 token + ACL 强制） |
| `restricted-token` | Windows（AppContainer 不可用时的回退） | **不隔离** | 写入受限令牌 + 能力 SID ACL：工作目录、`ExtraWritable`、每次调用私有临时目录可写；`Everyone` 可写目录仍可写，其余写入拒绝 | **不隔离** | 否（只隔离写入） |
| `jobobject-only` | Windows shell / 降级 | 不隔离 | 不隔离 | 不隔离 | 否 |
| `unsupported` | 其它 | 不隔离 | 不隔离 | 不隔离 | 否 |

所有级别都会剥离敏感环境变量、限制输出大小，并在超时/取消时清理进程树。Linux 的 Landlock/容器路径还可叠加 **seccomp** 与 **出口白名单代理** 两个附加层，状态栏会追加显示（如 `landlock+seccomp+egress`），不会把附加层算作完整网络隔离。

## 各平台的真实边界

### macOS Seatbelt

`sandbox-exec` 生成 `(deny default)` 配置：允许进程执行、fork、读取系统信息；文件读取默认放行但显式拒绝敏感目录与凭证文件；写入只允许工作目录、系统临时目录与 `/dev/null` 等设备；网络默认拒绝。适用于 `bash` 与 `run_code` 的宿主解释器。

### Linux bubblewrap

优先使用 `bwrap`：根文件系统只读挂载，工作目录可写，`/tmp` 换成私有 tmpfs，敏感目录用 tmpfs 覆盖、敏感文件绑定到 `/dev/null`；`network=false` 时加 `--unshare-net`。状态栏显示 `bwrap+net-off`。

### Linux Landlock（无 bwrap）

内核支持 Landlock（ABI ≥ 1）时，Forge 通过重新执行的包装层在 `exec` 前施加规则：

- 文件系统：工作目录/临时目录可写；其余路径按允许列表只读，敏感路径从允许列表移除。
- 网络：ABI ≥ 4 起可限制 TCP `bind`/`connect`。**Landlock 在所有 ABI 上都不限制 UDP（DNS、QUIC）与 raw socket**，因此状态栏只显示 `landlock`，绝不标成 `net-off`。
- 因为断网承诺不完整，`run_code` 在 `network=false` 时不能免审批；只有 `network=true`（仅承诺文件隔离）才被视为可免审批的真实隔离。
- ABI 探测或规则构造失败、包装层不可用时，明确降级为无隔离并说明原因。

### Linux seccomp-bpf（附加层）

在无 bwrap 的 Landlock 路径与容器包装层中，Forge 会在 `exec` 目标命令前安装纯 Go 构造的 seccomp-bpf 过滤器：

- deny 表覆盖 `ptrace`、`mount`/`umount2`、`pivot_root`、`init_module`/`finit_module`/`delete_module`、`kexec_*`、`io_uring_setup`/`io_uring_enter`/`io_uring_register` 等高危系统调用；
- 安装前设置 `PR_SET_NO_NEW_PRIVS`，命中时返回 `EPERM`（不直接杀进程）；
- 通过一次性子进程探测确认内核支持；探测或安装失败时**命令不运行**（fail-closed，exit 126），并在 Note/状态栏明说“seccomp 不可用、未过滤”，不会把未生效说成已隔离；
- bwrap 路径也会通过包装层注入 seccomp；出口白名单代理只在 Landlock 路径生效。

### Linux 出口白名单代理（附加层）

- 代理只监听 `127.0.0.1:0`，支持 HTTP absolute-form、`CONNECT` 隧道与 SOCKS5（仅 no-auth + CONNECT）。
- 白名单条目为 `host`、`host:port` 或 `*.example.com`；零配置表示拒绝全部出站。域名在代理内解析一次后按 IP 直连，避免 DNS Rebinding。
- 通过 `http_proxy` / `https_proxy` / `all_proxy` / `NO_PROXY` 注入沙箱子进程；代理生命周期绑定子进程（stdin 管道），子进程退出即关闭。
- 配置：`--sandbox-egress-allow <host[:port],...>` 或 `FORGE_SANDBOX_EGRESS_ALLOW`。
- 已知限制：Landlock ABI < 4 时代理只能靠环境变量引导，程序可绕过；需要强断网时应使用 bwrap；每个沙箱命令会多一个代理进程。

### Windows AppContainer（native 直执行）

宿主支持 AppContainer 时，`run_code` 的 native 直接 argv 以 AppContainer token 启动（无用户 SID），在读/写/网络三个方向都施加真实限制：

- **读取**：工作目录、`ExtraWritable` 与解释器/系统运行目录按 ACL 放行；**本机实测**只覆盖 cwd 外临时目录读取被拒。`%USERPROFILE%` 下的 `.ssh`、`.aws`、`.gnupg`、`.kube`、`.docker` 与凭据文件不可读，是由“AppContainer token 不含用户 SID”这一机制保证的（M32 人工探测），不是自动测试逐路径扫描的结果。
- **写入**：工作目录、`ExtraWritable`、每次调用的私有临时目录通过 ACL 授权；cwd 外临时目录写入被拒（本机测试）。
- **网络**：默认不授予 `internetClient`；**本机实测** loopback TCP 连接被拒。UDP 同样应因能力未授予而不可用，但这是能力约束推断，**没有专用 UDP 探针**。只有 `network=true` 才放行。
- **标签**：TUI 状态栏显示 `appcontainer (shell: jobobject-only)`——native/`run_code` 是 AppContainer，而 `bash`/后台 shell 仍是 `jobobject-only`，不会把 shell 层说成完整隔离。
- **失败回退**：AppContainer profile、ACL、目录遍历链或探测失败时回退 `restricted-token`（仅写隔离）并在 Note 中说明原因。`restricted-token` 计划本身由 `sandbox_windows_test.go` 覆盖，但这次回退的触发路径尚未做故障注入测试。MSYS/Git Bash 与 Node.js 无法在容器内初始化，降级 `jobobject-only`；其中 MSYS/Git Bash 的降级有本机测试，Node.js 的判定未单独注入测试。

**AppContainer 下的出口代理是 advisory**：`network=true` 且配置 `--sandbox-egress-allow` 时会注入 `http_proxy`/`https_proxy`/`all_proxy`，但 AppContainer 已持有 `internetClient`，忽略代理变量的程序仍可直连。容器回环默认被阻断，经代理的出站请求需要管理员执行 `CheckNetIsolation LoopbackExempt`；未配置时代理连接会失败。它不是防火墙，不能替代 bwrap/网络策略。

### Windows 写入受限令牌（回退）

AppContainer 不可用时，`run_code` 的 native 直接 argv 回退到写入受限令牌：

- 进程以受限令牌启动，并对工作目录、`ExtraWritable`、每次调用的私有临时目录授予能力 SID 写 ACL。
- 受限令牌下，**`Everyone` 可写目录仍然可写**（ACL 无法撤销 Everyone 的写权限）；其余位置写入被拒绝。**读取与网络完全未隔离。**
- `node.exe` 与 MSYS/Git Bash 二进制在受限令牌下无法初始化运行时（`STATUS_DLL_INIT_FAILED`，`0xC0000142`），因此会被识别并降级为 `jobobject-only`，而不是崩溃后让用户猜原因。
- MSYS 识别不只看文件名：解析 PE 导入表找 `msys-2.0.dll`/`cygwin1.dll`；对 `bash.exe`/`sh.exe`/`git.exe` 等启动器，再向上查找安装根的 `usr/bin/msys-2.0.dll`。这覆盖了 Git for Windows 的 `bin/bash.exe`（导入表是 native，真正运行时在安装根）。

### Windows Shell（jobobject-only）

默认 shell 是 Git Bash，而 MSYS/Git Bash 无法在受限令牌或 AppContainer 内初始化，因此 `bash` 工具的 shell 命令统一直报 `jobobject-only`：

- 只做进程树清理（超时/取消时终止子进程）；
- 剥离敏感环境变量；
- 无文件系统与网络隔离。

TUI 状态栏在 Windows 上显示 `appcontainer (shell: jobobject-only)`（或 `restricted-token (shell: jobobject-only)`）：前者是 native/`run_code` 的实际级别，括号内是 shell 层实际级别；具体边界也会写在工具描述与审批预览里。

## 审批与降级

`run_code` 是非只读工具，默认审批策略（`--approval writes`）下每次调用都会询问，并支持本会话记住规则。在此之上：

- **真实隔离**（Seatbelt / bwrap / Windows AppContainer；或显式允许网络的 Landlock）：外层审批即可，不再额外强制确认。
- **部分隔离**（Windows 受限令牌回退、断网 Landlock）：审批预览会说明实际可写/可读/联网边界，并要求人工确认。
- **无隔离**：每次调用都强制人工确认。`approval=never` / `--yes`（含 MCP 自动允许）没有人工通道，**直接拒绝执行**，并返回“请勿假定脚本已执行”的明确错误。

`bash` 工具在平台支持沙箱时默认断网执行；确需联网传 `network=true`，或设置 `sandboxNetwork: true` 作为默认。`run_code` 的宿主解释器固定 `network=false`。

## 状态与配置

```json
{
  "sandbox": true,
  "sandboxNetwork": false
}
```

- `sandbox` 默认 `true`：允许 `bash` 使用检测到的 OS 沙箱。
- `sandboxNetwork` 默认 `false`：shell 命令默认断网；`network=true` 可对单条命令放行。
- TUI 状态栏与工具描述始终显示实际级别；不会把 `jobobject-only` 或 `landlock` 描述成完整隔离。

## 已知限制

- **本机验证边界**：当前开发机是 Windows，seccomp/出口代理只有交叉编译与平台无关/模拟测试；**未在真实 Linux 内核上跑过端到端拦截**，需要 Linux CI 或实机确认。
- Windows 的 AppContainer 覆盖 native/`run_code` 的读/写与默认网络限制；`bash`、后台 shell、MSYS/Git Bash 与 Node.js 仍只能 `jobobject-only`。AppContainer 不可用时回退 `restricted-token`（仅写隔离）。
- **证据边界**：自动化测试覆盖 cwd 外临时目录读写与 loopback TCP；`%USERPROFILE%`/凭据路径来自 M32 人工探测 + token 无用户 SID，UDP 关闭来自能力约束推断。引用时不要把三类证据混为“单测已覆盖”。
- **AppContainer 的 egress 白名单是 advisory**：持有 `internetClient` 的程序可忽略代理变量直连；容器回环默认阻断，经代理的出站需要管理员 `CheckNetIsolation LoopbackExempt`。不要把它当作强制出站防火墙。
- Landlock 无 UDP 限制；依赖断网的场景应使用 bwrap，或接受“需人工审批”的降级；seccomp 可额外拒绝 `AF_INET`/`AF_INET6` 的 `SOCK_DGRAM`，但不替代完整网络隔离。
- 出口代理在 Landlock ABI < 4 时只能靠环境变量引导，程序可主动绕过；它也不是防火墙。
- 受限令牌只覆盖 native 直接执行；Git Bash/MSYS、Node.js 无法在其下启动，只能降级。
- `Everyone` 可写目录在 Windows 写入受限令牌下仍可写，这是 ACL 语义决定的边界，不是配置遗漏。
- JavaScript PTC 不需要 OS 沙箱：VM 本身无宿主能力，所有副作用都经 Guard 的普通工具路径（见 [run-code.md](run-code.md)）。
