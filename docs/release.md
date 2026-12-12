# 发版、分发与自更新

## 本地构建六个平台

```bash
bash scripts/build_release.sh 0.6.0
```

产物在 `dist-release/`：linux/darwin/windows × amd64/arm64，附 `SHA256SUMS.txt`。脚本与 `.github/workflows/release.yml`、`.goreleaser.yml` 使用相同的命名与 `-trimpath` 设置。

## GoReleaser

```bash
goreleaser release --clean
```

打 tag 后由 GoReleaser 生成同样的归档与校验和；当前配置为 draft release。

## 包管理器清单

```bash
node scripts/gen_packaging.mjs 0.6.0
```

从 `dist-release/SHA256SUMS.txt` 生成 Scoop、Homebrew、winget 清单到 `dist-release/packaging/`。缺少任一归档哈希会直接失败，避免发布半成品。

## 自更新

```bash
forge upgrade --check   # 只检查
forge upgrade --yes     # 下载、校验 SHA-256、原子替换
```

更新器只允许 HTTPS 与 GitHub 主机，校验和缺失或不匹配会拒绝安装。Windows 上旧文件可能暂存为 `forge.exe.old`，重启后清理。

## 签名与公证（需要证书）

```bash
bash scripts/sign_artifacts.sh --check   # 只检查本机有哪些工具与凭据
bash scripts/sign_artifacts.sh           # 对已有 dist-release/ 归档签名
```

- Windows：`FORGE_WIN_CERT`（.pfx）+ `FORGE_WIN_CERT_PASSWORD`，调用 signtool 逐个签名归档内的 `.exe`，再重新打包。
- macOS：`FORGE_MAC_IDENTITY`（Developer ID Application），可选 `FORGE_MAC_NOTARY_PROFILE` 交给 `notarytool --wait`。
- Linux：`FORGE_GPG_KEY`，对 tarball 与 `SHA256SUMS.txt` 生成 `.asc` 分离签名。
- 没有凭据的目标会被明确跳过，不会生成伪造签名；脚本最后会重算校验和。

## 上架包管理器（需要账号）

清单由 `node scripts/gen_packaging.mjs <version>` 离线生成，推送才需要 token：

```bash
WINGET_TOKEN=... \
HOMEBREW_TAP_REPO=mirelth/homebrew-tap HOMEBREW_TAP_TOKEN=... \
SCOOP_BUCKET_REPO=mirelth/scoop-bucket SCOOP_BUCKET_TOKEN=... \
bash scripts/publish_packages.sh 0.6.0
```

`.github/workflows/publish-packages.yml` 在 release 发布后按同样规则执行；未配置的 secret 对应目标自动跳过。

## 发布说明

```bash
bash scripts/release_notes.sh 0.6.0
```

优先取 `CHANGELOG.md` 中 `## [0.6.0]` 小节，没有则回退到上一个 tag 以来的提交，附上 `SHA256SUMS.txt`，写入 `dist-release/RELEASE_NOTES.md`。

## 文档站

```bash
go run ./scripts/docs_site -src docs -out dist-docs
```

零依赖生成器，输出可直接托管的静态页；`.github/workflows/docs.yml` 推送 `docs/**` 后自动构建并部署到 GitHub Pages。

## 发布检查表

- [ ] `go vet ./...` 与 `go test ./...` 通过
- [ ] `forge --selftest` 10/10
- [ ] 六个平台归档与 `SHA256SUMS.txt` 齐全
- [ ] `forge --version`、ACP initialize、MCP clientInfo 版本一致
- [ ] CHANGELOG 将 `[Unreleased]` 移到对应版本
