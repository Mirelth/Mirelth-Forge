#!/usr/bin/env bash
# Publish the generated package-manager manifests to their upstream repos.
#
# The manifests themselves are produced offline by scripts/gen_packaging.mjs;
# this script only pushes them. Every target is opt-in via environment
# variables, so running it with none set is a no-op that prints the checklist.
#
# Environment:
#   WINGET_TOKEN + WINGET_REPO          (default microsoft/winget-pkgs)
#   HOMEBREW_TAP_REPO + HOMEBREW_TAP_TOKEN
#   SCOOP_BUCKET_REPO + SCOOP_BUCKET_TOKEN
set -euo pipefail

cd "$(dirname "$0")/.."
VERSION="${1:-}"
DIST="dist-release"

if [[ -z "$VERSION" ]]; then
  echo "用法：scripts/publish_packages.sh <version>（例如 0.4.0）" >&2
  exit 1
fi

if [[ ! -f "$DIST/SHA256SUMS.txt" ]]; then
  echo "缺少 $DIST/SHA256SUMS.txt；先运行 scripts/build_release.sh $VERSION" >&2
  exit 1
fi

echo "生成清单 $VERSION"
node scripts/gen_packaging.mjs "$VERSION"

publish_winget() {
  if [[ -z "${WINGET_TOKEN:-}" ]]; then
    echo "跳过 winget：未设置 WINGET_TOKEN"
    return 0
  fi
  if ! command -v wingetcreate >/dev/null 2>&1; then
    echo "跳过 winget：未安装 wingetcreate（winget install Microsoft.WingetCreate）" >&2
    return 0
  fi
  local manifest="$DIST/packaging/winget/Mirelth.Forge.yaml"
  wingetcreate submit --token "$WINGET_TOKEN" \
    --replace "$VERSION" "$manifest"
  echo "已提交 winget PR"
}

publish_homebrew() {
  if [[ -z "${HOMEBREW_TAP_REPO:-}" || -z "${HOMEBREW_TAP_TOKEN:-}" ]]; then
    echo "跳过 Homebrew：未设置 HOMEBREW_TAP_REPO / HOMEBREW_TAP_TOKEN"
    return 0
  fi
  local work
  work="$(mktemp -d)"
  trap 'rm -rf "$work"' RETURN
  git clone --depth 1 "https://x-access-token:${HOMEBREW_TAP_TOKEN}@github.com/${HOMEBREW_TAP_REPO}.git" "$work/tap"
  mkdir -p "$work/tap/Formula"
  cp "$DIST/packaging/homebrew/forge.rb" "$work/tap/Formula/forge.rb"
  (
    cd "$work/tap"
    git config user.name "forge-release-bot"
    git config user.email "release-bot@users.noreply.github.com"
    git add Formula/forge.rb
    if git diff --cached --quiet; then
      echo "Homebrew 清单无变化"
      exit 0
    fi
    git commit -m "forge ${VERSION}"
    git push
  )
  echo "已更新 Homebrew tap：$HOMEBREW_TAP_REPO"
}

publish_scoop() {
  if [[ -z "${SCOOP_BUCKET_REPO:-}" || -z "${SCOOP_BUCKET_TOKEN:-}" ]]; then
    echo "跳过 Scoop：未设置 SCOOP_BUCKET_REPO / SCOOP_BUCKET_TOKEN"
    return 0
  fi
  local work
  work="$(mktemp -d)"
  trap 'rm -rf "$work"' RETURN
  git clone --depth 1 "https://x-access-token:${SCOOP_BUCKET_TOKEN}@github.com/${SCOOP_BUCKET_REPO}.git" "$work/bucket"
  mkdir -p "$work/bucket/bucket"
  cp "$DIST/packaging/scoop/forge.json" "$work/bucket/bucket/forge.json"
  (
    cd "$work/bucket"
    git config user.name "forge-release-bot"
    git config user.email "release-bot@users.noreply.github.com"
    git add bucket/forge.json
    if git diff --cached --quiet; then
      echo "Scoop 清单无变化"
      exit 0
    fi
    git commit -m "forge ${VERSION}"
    git push
  )
  echo "已更新 Scoop bucket：$SCOOP_BUCKET_REPO"
}

publish_winget
publish_homebrew
publish_scoop

echo
echo "完成。未配置 token 的目标保持未发布；清单已留在 $DIST/packaging/ 供手工上传。"
