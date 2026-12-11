# 发布流程（Go + Mirelth-Synth v8.0）

发布是**人工**决策操作。`.github/workflows/release.yml` 仅在手动触发时构建并检验多平台静态产物，不自动创建 tag，也不持有发布凭据。

## 发版前硬性检查

1. **禁止本地 `replace`**：确认根目录 `go.mod` 不含指向本机的 `replace` 指令，且依赖的 `github.com/Mirelth/Mirelth-Synth/v8` 版本已在远端 GitHub / `proxy.golang.org` 公开解析。
2. **版本号对齐**：
   - 更新 `cmd/forge/main.go` 中的 `var version = "X.Y.Z"`
   - 更新 `CHANGELOG.md`：将 `[未发布]` 改为 `[X.Y.Z] - YYYY-MM-DD` 并补充说明
3. **Go 模块与远程仓库名对齐提示**：
   - 当前 `go.mod` 模块名为 `github.com/Mirelth/Mirelth-Forge`，若对外推广 `go install github.com/Mirelth/Mirelth-Forge/cmd/forge@latest`，请确保 GitHub 仓库路径与大小写拼写与 `go.mod` 一致。

## 本地多平台构建与自检

```bash
CGO_ENABLED=0 go mod tidy
CGO_ENABLED=0 go vet ./...
CGO_ENABLED=0 go test -count=1 ./...

CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=0.5.0" -o bin/forge ./cmd/forge
./bin/forge --version
./bin/forge --selftest
./bin/forge --provider demo -p "你好"
```

## 发布步骤

1. 合并改动到 `main`，提交版本号、[`NOTICE`](NOTICE) 与 [`CHANGELOG.md`](CHANGELOG.md)。
2. 手动运行 GitHub Actions 中的 `release-build` workflow（填入 `version`，如 `0.5.0`），确认 6 平台零 CGO 静态产物（`linux/amd64`、`linux/arm64`、`darwin/amd64`、`darwin/arm64`、`windows/amd64`、`windows/arm64`）与 `SHA256SUMS.txt` 全部生成并通过自检。
3. 下载上述构建产物及 `SHA256SUMS.txt`，打 tag 并创建 GitHub Release：
   ```bash
   git tag v0.5.0 && git push origin v0.5.0
   ```
4. 上传 6 平台归档包与 `SHA256SUMS.txt` 到 GitHub Release，并附带基于 Mirelth-Synth v8.0 的核心变更摘要。
