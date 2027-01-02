#!/usr/bin/env bash
# Build the six zero-CGO release archives locally (Git Bash on Windows works).
# Mirrors .github/workflows/release.yml: same targets, layout, and SHA256SUMS.
#
# Usage: scripts/build_release.sh [version] [--out DIR] [--dry-run] [--allow-dirty]
#        scripts/build_release.sh --help
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
OUT="$ROOT/dist-release"
VERSION=""
DRY_RUN=0
ALLOW_DIRTY=0

TARGETS=(
  linux/amd64
  linux/arm64
  darwin/amd64
  darwin/arm64
  windows/amd64
  windows/arm64
)

usage() {
  cat <<'EOF'
Usage: scripts/build_release.sh [version] [options]

Build zero-CGO archives for the six supported platforms and write
SHA256SUMS.txt. No git tag or push is required; the script only reads the
working tree and stamps the current commit into every binary via -buildvcs.

Arguments:
  version            Release version without leading "v" (default: the
                     `var version` value in cmd/forge/main.go)

Options:
  --out DIR          Output directory (default: <repo>/dist-release)
  --dry-run          Print the build matrix, archive names, and commands
                     without building anything
  --allow-dirty      Do not refuse to build when the git worktree is dirty
                     (dirty binaries carry vcs.modified=true and are rejected
                     by ForgeAgent's commit gate)
  -h, --help         Show this help

Targets: linux/amd64 linux/arm64 darwin/amd64 darwin/arm64
         windows/amd64 windows/arm64

Archives: forge-<version>-<goos>-<goarch>.tar.gz (unix)
          forge-<version>-<goos>-<goarch>.zip    (windows)
Each archive contains forge[.exe], README.md, LICENSE, NOTICE, CHANGELOG.md.
SHA256SUMS.txt records one sorted line per archive:
  <64-hex sha256>  <archive filename>
EOF
}

die() {
  echo "build_release: $*" >&2
  exit 1
}

while [ $# -gt 0 ]; do
  case "$1" in
    -h|--help)
      usage
      exit 0
      ;;
    --dry-run)
      DRY_RUN=1
      shift
      ;;
    --allow-dirty)
      ALLOW_DIRTY=1
      shift
      ;;
    --out)
      [ $# -ge 2 ] || die "--out requires a directory"
      OUT="$2"
      shift 2
      ;;
    --out=*)
      OUT="${1#*=}"
      shift
      ;;
    -*)
      usage >&2
      die "unknown option: $1"
      ;;
    *)
      [ -z "$VERSION" ] || die "unexpected argument: $1"
      VERSION="$1"
      shift
      ;;
  esac
done

source_version() {
  sed -n 's/^var version = "\([^"]*\)".*/\1/p' "$ROOT/cmd/forge/main.go" | head -n 1
}

if [ -z "$VERSION" ]; then
  VERSION="$(source_version)"
  [ -n "$VERSION" ] || die "cannot read version from cmd/forge/main.go; pass a version explicitly"
fi
VERSION="${VERSION#v}"
if ! [[ "$VERSION" =~ ^[0-9]+\.[0-9]+\.[0-9]+([-+][0-9A-Za-z.-]+)?$ ]]; then
  die "invalid version '$VERSION' (expected X.Y.Z without leading v)"
fi

case "$OUT" in
  /*|[A-Za-z]:[/\\]*) ;;
  *) OUT="$ROOT/$OUT" ;;
esac

archive_name() {
  local goos="$1" goarch="$2"
  if [ "$goos" = "windows" ]; then
    printf 'forge-%s-%s-%s.zip' "$VERSION" "$goos" "$goarch"
  else
    printf 'forge-%s-%s-%s.tar.gz' "$VERSION" "$goos" "$goarch"
  fi
}

ARCHIVES=()
for target in "${TARGETS[@]}"; do
  ARCHIVES+=("$(archive_name "${target%/*}" "${target#*/}")")
done

if [ "$DRY_RUN" = "1" ]; then
  echo "version: $VERSION"
  echo "out: $OUT"
  echo "targets:"
  for target in "${TARGETS[@]}"; do
    GOOS="${target%/*}"
    GOARCH="${target#*/}"
    BIN="forge"
    [ "$GOOS" = "windows" ] && BIN="forge.exe"
    echo "  $target -> $(archive_name "$GOOS" "$GOARCH") (contains $BIN)"
    echo "    CGO_ENABLED=0 GOOS=$GOOS GOARCH=$GOARCH go build -trimpath -buildvcs=true -gcflags=\"all=-l\" -ldflags \"-s -w -funcalign=1 -X main.version=$VERSION\" -o $OUT/forge-$VERSION-$GOOS-$GOARCH/$BIN ./cmd/forge"
  done
  echo "checksums: $OUT/SHA256SUMS.txt (6 entries, \"<sha256>  <archive>\")"
  exit 0
fi

if [ "$ALLOW_DIRTY" != "1" ]; then
  if git -C "$ROOT" rev-parse --is-inside-work-tree >/dev/null 2>&1; then
    dirty="$(git -C "$ROOT" status --porcelain)"
    [ -z "$dirty" ] || die "git worktree is dirty; commit/stash changes or pass --allow-dirty (dirty binaries embed vcs.modified=true)"
  fi
fi

command -v go >/dev/null 2>&1 || die "go toolchain not found in PATH"
mkdir -p "$OUT"
OUT="$(cd "$OUT" && pwd)"

PYTHON_BIN=""
for candidate in python3 python py; do
  if command -v "$candidate" >/dev/null 2>&1 && "$candidate" -c 'import sys' >/dev/null 2>&1; then
    PYTHON_BIN="$candidate"
    break
  fi
done

make_zip() {
  local name="$1" stage="$2"
  if [ -n "$PYTHON_BIN" ]; then
    "$PYTHON_BIN" - "$OUT/$name.zip" "$name" "$stage" <<'PY'
import os, sys, zipfile
out, base, stage = sys.argv[1:4]
with zipfile.ZipFile(out, "w", zipfile.ZIP_DEFLATED, compresslevel=9) as z:
    for dirpath, _, files in os.walk(stage):
        for f in files:
            p = os.path.join(dirpath, f)
            z.write(p, os.path.join(base, os.path.relpath(p, stage)))
PY
  elif command -v zip >/dev/null 2>&1; then
    (cd "$OUT" && zip -rq "$name.zip" "$name")
  else
    die "python3/python or zip is required to create $name.zip"
  fi
}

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
      go build -trimpath -buildvcs=true -gcflags="all=-l" -ldflags "-s -w -funcalign=1 -X main.version=$VERSION" \
      -o "$STAGE/$BIN" ./cmd/forge
  )
  cp "$ROOT/README.md" "$ROOT/LICENSE" "$ROOT/NOTICE" "$ROOT/CHANGELOG.md" "$STAGE/"

  if [ "$GOOS" = "windows" ]; then
    make_zip "$NAME" "$STAGE"
  else
    tar -C "$OUT" -czf "$OUT/$NAME.tar.gz" "$NAME"
  fi
  rm -rf "$STAGE"
done

sha256_of() {
  local file="$1"
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$file" | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$file" | awk '{print $1}'
  elif command -v openssl >/dev/null 2>&1; then
    openssl dgst -sha256 "$file" | awk '{print $NF}'
  elif [ -n "$PYTHON_BIN" ]; then
    "$PYTHON_BIN" -c 'import hashlib,sys; print(hashlib.sha256(open(sys.argv[1],"rb").read()).hexdigest())' "$file"
  else
    die "no sha256 tool found (need sha256sum, shasum, openssl, or python3)"
  fi
}

sorted_archives=()
while IFS= read -r name; do
  if [ -n "$name" ]; then
    sorted_archives+=("$name")
  fi
done < <(printf '%s\n' "${ARCHIVES[@]}" | LC_ALL=C sort)

SUMS="$OUT/SHA256SUMS.txt"
: > "$SUMS"
for name in "${sorted_archives[@]}"; do
  [ -f "$OUT/$name" ] || die "expected archive missing: $OUT/$name"
  printf '%s  %s\n' "$(sha256_of "$OUT/$name")" "$name" >> "$SUMS"
done
[ "$(wc -l < "$SUMS" | tr -d '[:space:]')" = "6" ] || die "SHA256SUMS.txt does not contain 6 entries"
cat "$SUMS"
