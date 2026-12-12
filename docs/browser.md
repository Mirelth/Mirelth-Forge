# 无头浏览器工具

浏览器能力是**显式 opt-in**：只有传入 `--browser`、设置 `browserUse: true` 或 `FORGE_BROWSER=1` 时才会启动 Chrome/Edge/Chromium，并注册 `browser_*` 工具。

```bash
forge --browser
# 或
FORGE_BROWSER=1 forge
# 指定浏览器
FORGE_BROWSER_PATH="/path/to/chrome" forge --browser
```

## 工具

| 工具 | 说明 | 只读 |
| --- | --- | --- |
| `browser_open` | 打开公网页面，返回标题与可见文本（默认截断 12000 字符） | 是 |
| `browser_observe` | 列出可交互元素（按钮/链接/输入框/select 等）及稳定 ref `@e1…` | 是 |
| `browser_extract` | 按 ref、CSS 选择器、role+name 或文本提取内容；`all=true` 返回选择器匹配数组 | 是 |
| `browser_click` | 按 ref、CSS 选择器、role+name 或文本点击元素 | 否 |
| `browser_type` | 按上述任一方式定位输入框并输入文本，可选提交表单 | 否 |
| `browser_screenshot` | 截取视口 PNG，按 SHA-256 内容寻址保存 | 是 |
| `browser_program` | 在一次调用中运行多步 `page.*` 程序（goja 沙箱） | 否 |

浏览器输出会标记会话污点；写操作类工具（click/type/program）在 Plan 模式和审批策略下同样受限。

## observe 与 ref

`browser_observe` 通过 CDP 的 `DOM.getDocument` 与 `Accessibility.getFullAXTree` 合并出可交互元素清单：

```text
@e1 [button] name="提交" tag=button
@e2 [textbox] name="邮箱" tag=input type=email
@e3 [textbox] name="密码" tag=input type=password value=[REDACTED]
```

- ref 形如 `@e1`，在**同一文档生命周期内稳定**：重复 observe 不会改变已有元素的 ref，新元素追加编号。
- 页面导航后 ref 全部失效（重新从 `@e1` 分配）。使用失效 ref 会返回明确错误，而不是操作到新页面的同位置元素。
- 定位优先级：`ref` → `selector` → `role`/`name` → `text`。`role`、`name`、`text` 均为不区分大小写的包含匹配；`text` 在无障碍树没有命中时会回退到 DOM 文本搜索。

## 多步程序 `browser_program`

`browser_program` 复用 PTC 的纯 Go goja 运行时执行 JavaScript，VM 本身没有文件系统、网络或进程权限；所有浏览器操作都经过同一个 `Session`，因此 Fetch 网络沙箱照常生效。

```js
page.goto("https://example.com/login");
page.waitFor({selector: "#form"}, {timeout: 5000});
const els = page.observe();
const email = els.find(e => e.type === "email"); // 也可用循环
const password = els.find(e => e.type === "password");
page.fill({ref: email.ref}, "user@example.com");
page.fill({ref: password.ref}, "secret", {submit: false});
page.click({role: "button", name: "登录"});
page.waitFor("text=欢迎");
({ title: page.extract({selector: "h1"}), shot: page.screenshot() });
```

可用 API：

| API | 说明 |
| --- | --- |
| `page.goto(url)` | 导航并返回 `{url, title}`；仍受公网 http/https 限制 |
| `page.observe(opts?)` | 返回 `[{ref, role, name, tag, type, href, disabled, checked, value?}]` |
| `page.click(target)` | target 为 `"@e1"`、CSS 选择器或 `{ref}/{selector}/{role,name}/{text}` |
| `page.fill(target, text, opts?)` | 对 input/textarea/contenteditable 写入值并派发 input/change；`opts.submit` 提交表单 |
| `page.press(key)` | 对当前焦点发送按键（Enter/Tab/Escape/方向键等），单字符走 `Input.insertText` |
| `page.waitFor(cond, opts?)` | 毫秒数、CSS 选择器、`"text=..."`、`{selector|text, timeout}` 或返回真值的函数；默认 10s，上限 30s |
| `page.extract(target)` | 提取文本或表单值；`select` 返回选中项文本 |
| `page.screenshot()` | 截图并返回 `{path, sha256, bytes}` |

限制：

- **操作次数上限**：每次 `page.*` 调用计一次；默认 200（`max_ops` 可调，最大 2000）。超限会以不可捕获的 limit 终止 VM，脚本无法用 try/catch 吞掉。
- **墙钟上限**：默认 120s（`timeout` 可调，最大 300s）；CPU 时间片、内存、输出上限与 `run_code` 相同的 PTC 默认值。
- 返回值为最后一个表达式的 JSON；`console.log` 输出一并返回。浏览器数据整体包在 `<untrusted-data>` 边界内。

## 密码脱敏

`type=password`（或无障碍树标记 `protected`）的输入框遵循固定规则：

- `value` 在 observe、extract、程序返回值中始终为 `[REDACTED]`。
- `page.fill`/`browser_type` 不回显输入内容，程序结果只返回 `redacted: true`。
- 程序自身不提供 `evaluate`，无法直接读取页面上的密码值。
- 截图属于视觉输出，仍可能显示密码字符，按敏感内容处理。

## 网络沙箱

Forge 通过 CDP 的 `Fetch.enable` 拦截**每一个请求**（包括重定向与子资源）：

- 仅允许公网 `http/https`；`localhost`、回环、私有网段、链路本地、NAT64、云元数据地址一律 `BlockedByClient`。
- 主机名先解析，任一解析结果为非公网地址即拒绝；结果按会话缓存。
- 导航阶段额外拒绝 `file:`、`javascript:`、`data:` 与 `about:`；仅允许 `data:image/*`、`blob:` 作为子资源。
- 浏览器使用独立临时 profile，退出时删除。

## 限制

- 需要本机安装 Chrome/Edge/Chromium；未安装时 `browser_*` 不会注册，其他功能不受影响。
- 启动一次约需数百毫秒到数秒，因此是显式 opt-in，而不是默认能力。
- 仅操作单个页面；不处理下载、文件选择器、弹窗与多标签页。
- 跨域 iframe 内部的元素可能不在当前页面的 DOM/无障碍树中，无法 observe 或操作。
- `browser_program` 的 `page.waitFor` 轮询间隔约 100ms，极端依赖亚秒级时序的页面需要自行拆分等待条件。
