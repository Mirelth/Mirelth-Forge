#!/usr/bin/env bash
# Sign the release artifacts that are already in dist-release/.
#
# Nothing here is required to build or run Forge; it only adds platform trust
# signals when you have the credentials. `--check` reports what is available
# without touching any file.
#
# Environment:
#   FORGE_WIN_CERT / FORGE_WIN_CERT_PASSWORD    Windows Authenticode (.pfx)
#   FORGE_WIN_TS_URL                            timestamp server (default DigiCert)
#   FORGE_MAC_IDENTITY / FORGE_MAC_KEYCHAIN     codesign identity (Developer ID ...)
#   FORGE_MAC_NOTARY_PROFILE                    notarytool keychain profile
#   FORGE_GPG_KEY                               GPG key id for Linux archives
set -euo pipefail

cd "$(dirname "$0")/.."
DIST="dist-release"
MODE="sign"
if [[ "${1:-}" == "--check" ]]; then
  MODE="check"
fi

have() { command -v "$1" >/dev/null 2>&1; }
ok()   { printf '  \033[32m✓\033[0m %s\n' "$1"; }
miss() { printf '  \033[33m·\033[0m %s\n' "$1"; }

WIN_READY=0
MAC_READY=0
LINUX_READY=0
[[ -n "${FORGE_WIN_CERT:-}" && -n "${FORGE_WIN_CERT_PASSWORD:-}" ]] && WIN_READY=1
[[ -n "${FORGE_MAC_IDENTITY:-}" ]] && MAC_READY=1
[[ -n "${FORGE_GPG_KEY:-}" ]] && LINUX_READY=1

echo "Forge 发布签名检查"
if have signtool || [[ -n "${FORGE_SIGNTOOL:-}" ]]; then ok "signtool 可用"; else miss "signtool 未找到（Windows 证书签名）"; fi
if have codesign; then ok "codesign 可用"; else miss "codesign 未找到（macOS 签名需要 macOS 主机）"; fi
if have gpg; then ok "gpg 可用"; else miss "gpg 未找到（Linux 归档签名）"; fi
[[ $WIN_READY -eq 1 ]]   && ok "FORGE_WIN_CERT 已设置"   || miss "FORGE_WIN_CERT / FORGE_WIN_CERT_PASSWORD 未设置"
[[ $MAC_READY -eq 1 ]]   && ok "FORGE_MAC_IDENTITY 已设置" || miss "FORGE_MAC_IDENTITY 未设置"
[[ $LINUX_READY -eq 1 ]] && ok "FORGE_GPG_KEY 已设置"      || miss "FORGE_GPG_KEY 未设置"

if [[ "$MODE" == "check" ]]; then
  echo
  echo "缺少凭据的环节会被跳过；补齐环境变量后重新运行本脚本即可。"
  exit 0
fi

shopt -s nullglob
archives=("$DIST"/forge-*.zip "$DIST"/forge-*.tar.gz)
if [[ ${#archives[@]} -eq 0 ]]; then
  echo "dist-release/ 下没有归档，先运行 scripts/build_release.sh <version>" >&2
  exit 1
fi

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

sign_windows() {
  local zip="$1"
  local tool="${FORGE_SIGNTOOL:-signtool}"
  if ! command -v "$tool" >/dev/null 2>&1; then
    echo "跳过 $zip：signtool 不可用" >&2
    return 0
  fi
  local work="$TMP/win"
  rm -rf "$work" && mkdir -p "$work"
  unzip -q "$zip" -d "$work"
  local found=0
  while IFS= read -r -d '' exe; do
    found=1
    "$tool" sign /fd sha256 /td sha256 /tr "${FORGE_WIN_TS_URL:-http://timestamp.digicert.com}" \
      /f "$FORGE_WIN_CERT" /p "$FORGE_WIN_CERT_PASSWORD" "$exe"
  done < <(find "$work" -name '*.exe' -print0)
  if [[ $found -eq 0 ]]; then
    echo "跳过 $zip：归档中没有 .exe" >&2
    return 0
  fi
  rm -f "$zip"
  (cd "$work" && zip -qr "$OLDPWD/$zip" .)
  echo "已签名 $zip"
}

notarize_macos() {
  local tarball="$1"
  if ! command -v codesign >/dev/null 2>&1; then
    echo "跳过 $tarball：codesign 不可用（需要 macOS）" >&2
    return 0
  fi
  local work="$TMP/mac"
  rm -rf "$work" && mkdir -p "$work"
  tar -xzf "$tarball" -C "$work"
  while IFS= read -r -d '' bin; do
    codesign --force --timestamp --options runtime \
      ${FORGE_MAC_KEYCHAIN:+--keychain "$FORGE_MAC_KEYCHAIN"} \
      --sign "$FORGE_MAC_IDENTITY" "$bin"
  done < <(find "$work" -type f -perm -u+x -print0)
  if [[ -n "${FORGE_MAC_NOTARY_PROFILE:-}" ]] && command -v xcrun >/dev/null 2>&1; then
    local submit="$TMP/notarize.zip"
    (cd "$work" && zip -qr "$submit" .)
    xcrun notarytool submit "$submit" --keychain-profile "$FORGE_MAC_NOTARY_PROFILE" --wait
  fi
  rm -f "$tarball"
  tar -czf "$tarball" -C "$work" .
  echo "已签名 $tarball"
}

sign_linux() {
  local tarball="$1"
  gpg --batch --yes --armor --detach-sign --local-user "$FORGE_GPG_KEY" "$tarball"
  echo "已签名 $tarball（.asc）"
}

for archive in "${archives[@]}"; do
  case "$archive" in
    *.zip)
      [[ $WIN_READY -eq 1 ]] || { echo "跳过 $archive：未设置 Windows 证书"; continue; }
      sign_windows "$archive"
      ;;
    *darwin*.tar.gz)
      [[ $MAC_READY -eq 1 ]] || { echo "跳过 $archive：未设置 macOS 身份"; continue; }
      notarize_macos "$archive"
      ;;
    *linux*.tar.gz)
      [[ $LINUX_READY -eq 1 ]] || { echo "跳过 $archive：未设置 GPG 密钥"; continue; }
      sign_linux "$archive"
      ;;
  esac
done

# Refresh checksums for anything that changed, and sign the checksum file too.
( cd "$DIST" && rm -f SHA256SUMS.txt && sha256sum forge-* > SHA256SUMS.txt )
if [[ $LINUX_READY -eq 1 ]]; then
  gpg --batch --yes --armor --detach-sign --local-user "$FORGE_GPG_KEY" "$DIST/SHA256SUMS.txt"
fi
echo
echo "完成。已更新 $DIST/SHA256SUMS.txt（$(wc -l < "$DIST/SHA256SUMS.txt") 项）。"
echo "未配置凭据的平台保持未签名——不会伪造签名，也不会静默替换证书。"
