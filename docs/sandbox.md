# 沙箱级别与降级

Forge 不假设“标了沙箱就等于隔离”。每个平台只声明实际能落地的边界，做不到的部分如实降级；`run_code` 与 `bash` 的工具描述、审批弹窗和 TUI 状态栏都以当前真实级别为准。

## 级别总览

| 级别 | 平台 | 文件读 | 文件写 | 网络 | 能否免人工审批 |
| --- | --- | --- | --- | --- | --- |
| `seatbelt` | macOS | 全盘可读，`~/.ssh`、`~/.aws`、`~/.gnupg`、`~/.kube`、`~/.docker`、`credentials.json`、`.netrc` 等敏感路径拒绝 | 工作目录 + 临时目录（+ 调用方 `ExtraWritable`） | 默认拒绝，`network=true` 才放行 | 是（真实隔离） |
| `bwrap+net-off` | Linux（已安装 bubblewrap） | 只读根文件系统，敏感路径以 tmpfs/`/dev/null` 遮挡 | 工作目录 + 私有 `/tmp`（+ `ExtraWritable`） | 默认独立 net namespace（断网） | 是（真实隔离） |
| `landlock` | Linux（无 bwrap，内核 ABI ≥ 1） | 允许列表 = 根目录减去敏感路径 | 工作目录 + 临时目录 | 仅 TCP bind/connect；**UDP 与 raw socket 不受限** | 仅当调用方显式允许网络（此时只承诺文件隔离）；断网请求仍需人工审批 |
| `restricted-token` | Windows（native 直接 argv） | **不隔离** | 写入受限令牌 + 能力 SID ACL：工作目录、`ExtraWritable`、每次调用私有临时目录可写；`Everyone` 可写目录仍可写，其余写入拒绝 | **不隔离** | 否（只隔离写入） |
| `jobobject-only` | Windows shell / 降级 | 不隔离 | 不隔离 | 不隔离 | 否 |
| `unsupported` | 其它 | 不隔离 | 不隔离 | 不隔离 | 否 |

所有级别都会剥离敏感环境变量、限制输出大小，并在超时/取消时清理进程树。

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

### Windows 写入受限令牌

Windows 没有可用的 FS/网络全隔离机制。`run_code` 的 native 直接 argv 使用写入受限令牌：

- 进程以受限令牌启动，并对工作目录、`ExtraWritable`、每次调用的私有临时目录授予能力 SID 写 ACL。
- 受限令牌下，**`Everyone` 可写目录仍然可写**（ACL 无法撤销 Everyone 的写权限）；其余位置写入被拒绝。**读取与网络完全未隔离。**
- `node.exe` 与 MSYS/Git Bash 二进制在受限令牌下无法初始化运行时（`STATUS_DLL_INIT_FAILED`，`0xC0000142`），因此会被识别并降级为 `jobobject-only`，而不是崩溃后让用户猜原因。
- MSYS 识别不只看文件名：解析 PE 导入表找 `msys-2.0.dll`/`cygwin1.dll`；对 `bash.exe`/`sh.exe`/`git.exe` 等启动器，再向上查找安装根的 `usr/bin/msys-2.0.dll`。这覆盖了 Git for Windows 的 `bin/bash.exe`（导入表是 native，真正运行时在安装根）。

### Windows Shell（jobobject-only）

默认 shell 是 Git Bash，受限令牌会打崩它，因此 `bash` 工具的 shell 命令统一直报 `jobobject-only`：

- 只做进程树清理（超时/取消时终止子进程）；
- 剥离敏感环境变量；
- 无文件系统与网络隔离。

TUI 状态栏显示 `jobobject-only`，表示 shell 层可用的级别；`run_code` 的 native 路径可能在本次调用中使用更强的写入隔离，具体级别会写在工具描述与审批预览里。

## 审批与降级

`run_code` 是非只读工具，默认审批策略（`--approval writes`）下每次调用都会询问，并支持本会话记住规则。在此之上：

- **真实隔离**（Seatbelt / bwrap；或显式允许网络的 Landlock）：外层审批即可，不再额外强制确认。
- **部分隔离**（Windows 受限令牌、断网 Landlock）：审批预览会说明实际可写/可读/联网边界，并要求人工确认。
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

- Windows 没有只读隔离与网络隔离；敏感目录读只能依赖工具层路径沙箱，`run_code` 的宿主解释器仍需人工审批。
- Landlock 无 UDP 限制；依赖断网的场景应使用 bwrap，或接受“需人工审批”的降级。
- 受限令牌只覆盖 native 直接执行；Git Bash/MSYS、Node.js 无法在其下启动，只能降级。
- `Everyone` 可写目录在 Windows 写入受限令牌下仍可写，这是 ACL 语义决定的边界，不是配置遗漏。
- JavaScript PTC 不需要 OS 沙箱：VM 本身无宿主能力，所有副作用都经 Guard 的普通工具路径（见 [run-code.md](run-code.md)）。
