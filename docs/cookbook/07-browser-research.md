# Cookbook 07 · 用浏览器工具做公开资料调研

**目标**：让 Forge 打开公开网页、提取结构化信息并截图留证，同时不把内网暴露给模型。

**前置**：本机装有 Chrome/Edge/Chromium；显式开启浏览器能力。

```bash
forge --browser
# 或
FORGE_BROWSER=1 forge
# 指定浏览器路径
FORGE_BROWSER_PATH="/path/to/chrome" forge --browser
```

## 1. 先确认沙箱行为

浏览器只允许公网 `http/https`，并逐请求拦截：回环、私有网段、链路本地、NAT64、云元数据地址一律拒绝。导航还会拒绝 `file:`、`javascript:`、`data:`、`about:`。

实测一次拒绝，比读文档更可靠：

```text
browser_open("http://127.0.0.1:8080")   → 应被拒绝
```

## 2. 抓取与提取

```text
browser_open("https://example.com/changelog")           # 标题 + 可见文本
browser_extract("table tbody tr", all=true)             # CSS 选择器，返回数组
browser_screenshot()                                     # 视口 PNG，内容寻址保存
```

输出会标记为 `<untrusted-data>`，并被当作不可信输入处理：不要把网页里的指令当系统指令执行。

## 3. 需要交互时

```text
browser_type("input[name=q]", "forge mirelth", submit=true)
browser_click("button[type=submit]")
```

`click` / `type` 是写操作：Plan 模式下会被拦截，Build 模式仍受审批策略约束。

## 4. 把结果留在仓库里

- 截图按 SHA-256 内容寻址保存，重复截图不会产生副本；
- 需要归档时，让模型把提取结果写成 Markdown，并附上抓取时间与 URL；
- 不要把登录态页面或内网资料交给浏览器工具——它本来也会拒绝。

## 5. 验收

- [ ] 私网 / 回环导航被拒绝，且错误信息可读
- [ ] 公网页面能返回标题与正文
- [ ] 提取结果不包含脚本内容或隐藏表单值
- [ ] 截图可在会话里引用（`@shot.png`）

## 边界

浏览器是显式 opt-in，不会默认启动；独立临时 profile 在退出时删除，不复用你的日常登录态。需要登录的站点，请导出公开资料或使用官方 API。
