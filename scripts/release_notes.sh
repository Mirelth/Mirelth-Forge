#!/usr/bin/env bash
# Draft the release notes for a version from CHANGELOG.md, falling back to git
# history since the previous tag. Writes dist-release/RELEASE_NOTES.md.
set -euo pipefail

cd "$(dirname "$0")/.."
VERSION="${1:-}"
if [[ -z "$VERSION" ]]; then
  echo "用法：scripts/release_notes.sh <version>（例如 0.4.0）" >&2
  exit 1
fi
VERSION="${VERSION#v}"

OUT="dist-release/RELEASE_NOTES.md"
mkdir -p dist-release

section=""
if [[ -f CHANGELOG.md ]]; then
  section="$(awk -v v="$VERSION" '
    $0 ~ "^## \\[" v "\\]" { found=1; next }
    found && /^## \[/ { exit }
    found { print }
  ' CHANGELOG.md)"
fi

if [[ -z "$(printf '%s' "$section" | tr -d '[:space:]')" ]]; then
  prev="$(git describe --tags --abbrev=0 2>/dev/null || true)"
  if [[ -n "$prev" ]]; then
    section="$(git log --no-merges --pretty='- %s (%h)' "${prev}..HEAD")"
  else
    section="$(git log --no-merges --pretty='- %s (%h)' -n 40)"
  fi
fi

{
  echo "# Forge v${VERSION}"
  echo
  echo "零 CGO 单二进制 · Mirelth-Synth v8.0 · linux/darwin/windows × amd64/arm64"
  echo
  printf '%s\n' "$section" | sed '/^[[:space:]]*$/d'
  echo
  if [[ -f dist-release/SHA256SUMS.txt ]]; then
    echo "## 校验和"
    echo
    echo '```'
    cat dist-release/SHA256SUMS.txt
    echo '```'
    echo
  fi
  echo "## 安装"
  echo
  echo '```bash'
  echo "# 下载对应平台归档后："
  echo "forge --version"
  echo "forge --selftest"
  echo '```'
  echo
  echo "签名状态：Windows Authenticode / macOS notarization 仅在发布环境提供证书时启用（见 docs/release.md）。"
} > "$OUT"

echo "已写入 $OUT（$(wc -l < "$OUT") 行）"
