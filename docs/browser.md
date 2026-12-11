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
| `browser_extract` | 用 CSS 选择器提取文本，`all=true` 返回数组 | 是 |
| `browser_click` | 点击第一个匹配元素 | 否 |
| `browser_type` | 聚焦输入框、输入文本，可选提交表单 | 否 |
| `browser_screenshot` | 截取视口 PNG，按 SHA-256 内容寻址保存 | 是 |

浏览器输出会标记会话污点；写操作类工具（click/type）在 Plan 模式和审批策略下同样受限。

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
