#!/usr/bin/env bash
# Build the six zero-CGO release archives locally (Git Bash on Windows works).
# Mirrors .github/workflows/release.yml: same targets, layout, and SHA256SUMS.
set -euo pipefail

VERSION="${1:-0.7.0}"
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
OUT="$ROOT/dist-release"
mkdir -p "$OUT"

TARGETS=(
  linux/amd64 linux/arm64
  darwin/amd64 darwin/arm64
  windows/amd64 windows/arm64
)

for target in "${TARGETS[@]}"; do
  GOOS="${target%/*}"
  GOARCH="${target#*/}"
  NAME="forge-${VERSION}-${GOOS}-${GOARCH}"
  STAGE="$OUT/$NAME"
  BIN="forge"
  [ "$GOOS" = "windows" ] && BIN="forge.exe"

  echo "==> $NAME"
  rm -rf "$STAGE"
  mkdir -p "$STAGE"
  (
    cd "$ROOT"
    CGO_ENABLED=0 GOOS="$GOOS" GOARCH="$GOARCH" \
      go build -trimpath -ldflags "-s -w -X main.version=$VERSION" \
      -o "$STAGE/$BIN" ./cmd/forge
  )
  cp "$ROOT/README.md" "$ROOT/LICENSE" "$ROOT/NOTICE" "$ROOT/CHANGELOG.md" "$STAGE/"

  if [ "$GOOS" = "windows" ]; then
    python - "$OUT/$NAME.zip" "$NAME" "$STAGE" <<'PY'
import os, sys, zipfile
out, base, stage = sys.argv[1:4]
with zipfile.ZipFile(out, "w", zipfile.ZIP_DEFLATED, compresslevel=9) as z:
    for dirpath, _, files in os.walk(stage):
        for f in files:
            p = os.path.join(dirpath, f)
            z.write(p, os.path.join(base, os.path.relpath(p, stage)))
PY
  else
    tar -C "$OUT" -czf "$OUT/$NAME.tar.gz" "$NAME"
  fi
  rm -rf "$STAGE"
done

(
  cd "$OUT"
  sha256sum *.tar.gz *.zip > SHA256SUMS.txt
)
cat "$OUT/SHA256SUMS.txt"
