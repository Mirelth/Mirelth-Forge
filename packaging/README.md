# 包管理器清单模板

这些文件由 `scripts/gen_packaging.mjs` 用真实的 `dist-release/SHA256SUMS.txt`
填充，输出到 `dist-release/packaging/`（不提交构建产物）。

```bash
# 先构建六个平台归档
bash scripts/build_release.sh 1.1.0

# 再生成 scoop / winget / homebrew 清单
node scripts/gen_packaging.mjs 1.1.0
```

生成的清单：

- `packaging/scoop/forge.json` → Scoop bucket
- `packaging/winget/Mirelth.Forge.yaml` → winget（单文件校验）
- `packaging/homebrew/forge.rb` → Homebrew tap formula

发布前请把 `packaging/` 下的模板与实际 SHA256 对照一遍；`gen_packaging.mjs`
只接受完整的 6 个归档哈希，缺任何一个都会报错而不是写出半成品。
