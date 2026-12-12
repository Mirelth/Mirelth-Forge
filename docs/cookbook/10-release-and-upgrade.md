# Cookbook 10 · 发布与自更新

**目标**：把一个版本从 tag 发到六个平台归档，并让用户用一条命令升级。

**前置**：`git`、Go、Node（仅用于生成包管理器清单）。

## 1. 发布前检查

```bash
go vet ./...
go test ./... -count=1
forge --selftest
forge --version
```

`forge --version`、ACP `initialize`、MCP `clientInfo` 必须读到同一个链接期版本；版本号来自 `internal/version`，不要再硬编码。

## 2. 构建六个平台

```bash
bash scripts/build_release.sh 0.6.0
```

产物在 `dist-release/`：linux/darwin/windows × amd64/arm64，附 `SHA256SUMS.txt`。脚本、`.goreleaser.yml` 与 CI 使用相同命名与 `-trimpath`。

```bash
cd dist-release && sha256sum -c SHA256SUMS.txt
```

## 3. 包管理器清单

```bash
node scripts/gen_packaging.mjs 0.6.0
```

从 `SHA256SUMS.txt` 生成 Scoop、Homebrew、winget 清单；缺任一哈希会直接失败，避免发布半成品。清单在 `dist-release/packaging/`。

## 4. 打 tag 与 CI

```bash
git tag v0.6.0
git push origin v0.6.0
```

`.github/workflows/release.yml` 会构建并上传；使用 GoReleaser 时：

```bash
goreleaser release --clean
```

当前配置为 draft release，发布前人工核对归档与校验和。

## 5. 更新 CHANGELOG

- 把 `[Unreleased]` 移到 `0.6.0`；
- 安全修复单独成节；
- 破坏性变更写迁移方式，不只写“已变更”。

## 6. 自更新与回滚

```bash
forge upgrade --check
forge upgrade --yes
```

更新器只允许 HTTPS 与 GitHub 主机，校验 SHA-256 后原子替换；校验和缺失或不匹配会拒绝安装。Windows 上旧文件可能暂存为 `forge.exe.old`，重启后清理。

回滚：重新安装上一版本归档，或 `forge upgrade --yes` 指定 tag（若发布源支持）。

## 7. 签名与公证状态

- Windows Authenticode 与 macOS notarization 需要证书，当前仓库未内置；
- 没有证书时不要声称“已签名”，在发布说明里如实标注；
- Linux 包仓库签名同理。

## 发布检查表

- [ ] vet / test / selftest 全绿
- [ ] 六平台归档与 `SHA256SUMS.txt` 齐全且校验通过
- [ ] 三个入口版本号一致
- [ ] CHANGELOG 与 README 命令对齐
- [ ] 隐私承诺未被破坏（默认无遥测、无上传）
