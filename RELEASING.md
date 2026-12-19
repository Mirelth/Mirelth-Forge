# 发布流程（Go + Mirelth-Synth v8.0）

发布是**人工**决策操作。`.github/workflows/release.yml` 仅在手动触发时构建并检验多平台静态产物，不自动创建 tag，也不持有发布凭据。**当前状态（2026-12-19）**：`cmd/forge/main.go` 的 `version` 已 bump 至预发布候选 `1.1.0-rc1`（本地 6 平台归档输出至 `dist-release/v1.1.0-rc1/`）；**未打 tag、未推送、未创建 GitHub Release、未提交上游 Harbor PR**。正式 `v1.1.0` 发版前仍需补齐 [docs/roadmap-v1.1-plan.md](docs/roadmap-v1.1-plan.md) 第七节所列全量 L2-89 与外部数据集验收项（详见 [docs/eval-baselines/v1.1.0-release-notes-draft.md](docs/eval-baselines/v1.1.0-release-notes-draft.md)）。

## 发版前硬性检查

1. **禁止本地 `replace`**：确认根目录 `go.mod` 不含指向本机的 `replace` 指令，且依赖的 `github.com/Mirelth/Mirelth-Synth/v8` 版本已在远端 GitHub / `proxy.golang.org` 公开解析。
2. **版本号对齐**：
   - 更新 `cmd/forge/main.go` 中的 `var version = "X.Y.Z"`
   - 更新 `CHANGELOG.md`：将 `[未发布]` 改为 `[X.Y.Z] - YYYY-MM-DD` 并补充说明
   - `scripts/build_release.sh` 不带版本参数时会自动读取 `cmd/forge/main.go` 的 `var version`；显式传入版本号（如 `bash scripts/build_release.sh X.Y.Z`）会覆盖归档名与 `-X main.version`，因此发版时应保证两者一致。
3. **干净工作树**：脚本默认拒绝在 `git status --porcelain` 非空时构建，因为发布二进制会通过 `-buildvcs=true` 内嵌 `vcs.revision`/`vcs.modified`，而 Harbor `ForgeAgent` 的提交门禁默认拒绝 `vcs.modified=true` 的脏构建。仅本地调试可显式加 `--allow-dirty`（该产物不可用于正式评测或发布）。
4. **Go 模块与远程仓库名对齐提示**：
   - 当前 `go.mod` 模块名为 `github.com/Mirelth/Mirelth-Forge`，若对外推广 `go install github.com/Mirelth/Mirelth-Forge/cmd/forge@latest`，请确保 GitHub 仓库路径与大小写拼写与 `go.mod` 一致。

## 跨平台零 CGO 本地构建（无需推送 tag）

```bash
bash scripts/build_release.sh --help        # 用法、参数与校验和格式
bash scripts/build_release.sh --dry-run     # 只打印 6 平台矩阵、归档名与构建命令
bash scripts/build_release.sh               # 用 cmd/forge/main.go 当前版本构建
bash scripts/build_release.sh X.Y.Z         # 显式版本（不带 v），例如正式发版时指定 1.1.0
bash scripts/build_release.sh X.Y.Z --out /path/to/out   # 自定义输出目录（默认 dist-release/）
```

- **无需 tag**：脚本只读取当前工作树与 `HEAD`；不执行 `git tag`、`git push`、`git fetch`。版本号仅用于归档名与 `-ldflags "-s -w -X main.version=..."`；内嵌 VCS 信息来自当前提交。
- **运行环境**：Linux / macOS 的 bash，或 Windows Git Bash；需要 Go 工具链。Windows 归档优先用可实际运行的 `python3`/`python`/`py`（会先用 `-c "import sys"` 探活，避开 Windows Store 的 `python3` 占位别名）标准库 `zipfile` 生成，缺少可用 Python 时回退到 `zip` 命令。`SHA256SUMS.txt` 依次尝试 `sha256sum`、`shasum -a 256`、`openssl dgst -sha256`、Python `hashlib`，因此 macOS 无需额外安装 coreutils。
- **矩阵与命名**（与 `.github/workflows/release.yml`、`.goreleaser.yml` 一致）：

| Target | 归档名 | 归档内容 |
| --- | --- | --- |
| `linux/amd64` | `forge-X.Y.Z-linux-amd64.tar.gz` | `forge`、`README.md`、`LICENSE`、`NOTICE`、`CHANGELOG.md` |
| `linux/arm64` | `forge-X.Y.Z-linux-arm64.tar.gz` | 同上 |
| `darwin/amd64` | `forge-X.Y.Z-darwin-amd64.tar.gz` | 同上 |
| `darwin/arm64` | `forge-X.Y.Z-darwin-arm64.tar.gz` | 同上 |
| `windows/amd64` | `forge-X.Y.Z-windows-amd64.zip` | `forge.exe`、`README.md`、`LICENSE`、`NOTICE`、`CHANGELOG.md` |
| `windows/arm64` | `forge-X.Y.Z-windows-arm64.zip` | 同上 |

- 每个二进制均以 `CGO_ENABLED=0 GOOS=<goos> GOARCH=<goarch> go build -trimpath -buildvcs=true -ldflags "-s -w -X main.version=X.Y.Z"` 构建，归档内顶层目录为 `forge-X.Y.Z-<goos>-<goarch>/`，构建用临时目录在打包后删除。

### `SHA256SUMS.txt` 格式

`dist-release/SHA256SUMS.txt` 固定 6 行、UTF-8/LF，按归档文件名 `LC_ALL=C` 排序（先 `darwin-*`、再 `linux-*`、最后 `windows-*.zip`），每行严格为 GNU coreutils 文本模式：

```text
<64 位小写十六进制 sha256><两个空格><归档文件名>
```

示例（哈希为占位符）：

```text
<sha256>  forge-X.Y.Z-darwin-amd64.tar.gz
<sha256>  forge-X.Y.Z-darwin-arm64.tar.gz
<sha256>  forge-X.Y.Z-linux-amd64.tar.gz
<sha256>  forge-X.Y.Z-linux-arm64.tar.gz
<sha256>  forge-X.Y.Z-windows-amd64.zip
<sha256>  forge-X.Y.Z-windows-arm64.zip
```

该格式同时被 `internal/upgrade.ParseChecksums`（`forge upgrade` 校验下载）、`scripts/gen_packaging.mjs`（生成 Scoop/Homebrew/winget 清单，缺任一归档哈希即失败）与 `sha256sum -c` 解析。脚本在写出后断言行数恰为 6，并校验 6 个归档均已生成。自检：

```bash
cd dist-release && sha256sum -c SHA256SUMS.txt
```

## 本地多平台构建与自检

```bash
CGO_ENABLED=0 go mod tidy
CGO_ENABLED=0 go vet ./...
CGO_ENABLED=0 go test -count=1 ./...

CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=X.Y.Z" -o bin/forge ./cmd/forge
./bin/forge --version
./bin/forge --selftest
./bin/forge --provider demo -p "你好"

# 六平台归档（含内嵌 vcs.revision；要求工作树干净）
bash scripts/build_release.sh X.Y.Z
cd dist-release && sha256sum -c SHA256SUMS.txt && cd ..

# 解包后的安装冒烟（Linux/macOS bash 与 Windows PowerShell 各一份）
tar -xzf dist-release/forge-X.Y.Z-linux-amd64.tar.gz -C /tmp
bash scripts/release_smoke.sh /tmp/forge-X.Y.Z-linux-amd64/forge X.Y.Z
```

可选：`bash scripts/release_notes.sh X.Y.Z` 从 `CHANGELOG.md` 的 `## [X.Y.Z]` 小节（找不到时回退到上一个 tag 以来的 git 历史）生成 `dist-release/RELEASE_NOTES.md` 并附加 `SHA256SUMS.txt`；`node scripts/gen_packaging.mjs X.Y.Z` 依赖完整的 `SHA256SUMS.txt` 生成包管理器清单。

## 发布步骤

1. 合并改动到 `main`，提交版本号、[`NOTICE`](NOTICE) 与 [`CHANGELOG.md`](CHANGELOG.md)。
2. 手动运行 GitHub Actions 中的 `release-build` workflow（`workflow_dispatch` 时填入实际 `version`，如 `1.1.0`，不带 `v`；不要沿用输入框里的旧示例值），确认 6 平台零 CGO 静态产物（`linux/amd64`、`linux/arm64`、`darwin/amd64`、`darwin/arm64`、`windows/amd64`、`windows/arm64`）与 `SHA256SUMS.txt` 全部生成，并通过 `verify-and-cross-build` 的 `go vet`/`go test`/`--selftest` 以及 `install-smoke` 三平台矩阵（Ubuntu/macOS/Windows）。
3. 下载上述构建产物及 `SHA256SUMS.txt`，校验后打 tag 并创建 GitHub Release：
   ```bash
   cd dist-release && sha256sum -c SHA256SUMS.txt && cd ..
   git tag vX.Y.Z && git push origin vX.Y.Z
   ```
4. 上传 6 平台归档包与 `SHA256SUMS.txt` 到 GitHub Release，并附带基于 Mirelth-Synth v8.0 的核心变更摘要；如需签名/公证与包管理器发布，按 [docs/release.md](docs/release.md) 的 `scripts/sign_artifacts.sh` / `scripts/publish_packages.sh` 执行（无证书时显式跳过，不伪造签名）。
5. 上游 Harbor PR 与发版材料按 [docs/eval-baselines/harbor-upstream-pr.md](docs/eval-baselines/harbor-upstream-pr.md) 与 `packaging/harbor-pr/`（`python packaging/harbor-pr/stage_bundle.py`）准备；**当前上游 PR 与 v1.1.0 tag/Release 均未执行**。
