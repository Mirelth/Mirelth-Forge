# 贡献指南

## 开发环境

- **Go 1.26+**（推荐开启 `CGO_ENABLED=0`，确保单二进制与交叉编译零 C 依赖）
- 底层运行时依赖已发布在公开 Go 模块仓库的 `github.com/Mirelth/Mirelth-Synth/v8`；**禁止**直接在 `cmd/` 或 `internal/` 中引入 `synth/internal/*`，只使用 `github.com/Mirelth/Mirelth-Synth/v8/synth/pkg`。

## 本地与 Mirelth-Synth 联调

若需同时修改本地的 `Mirelth-Synth` 源码并在 Forge 中联调，请使用 Go Workspace（已被 `.gitignore` 忽略，不会污染 `go.mod`）：

```bash
go work init . ../Mirelth-Synth
```

提交 PR 前请移除或忽略 `go.work`，并保证在 `GOWORK=off` 下 `go test ./...` 全部通过。

## 常用验证命令

```bash
CGO_ENABLED=0 go vet ./...
CGO_ENABLED=0 go test -count=1 ./...
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o bin/forge ./cmd/forge
./bin/forge --selftest
./bin/forge --provider demo
```

## 归档 TS 版本

早期 Node.js / TypeScript 版（`legacy-ts/`）已于 `v1.0.0` 从仓库移除，历史代码可通过 Git 历史追溯；新特性统一在根目录 Go + Synth v8.0 主线上开发。
