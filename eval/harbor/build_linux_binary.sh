#!/usr/bin/env bash
set -euo pipefail

ARCH="${1:-amd64}"
REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
OUT_DIR="${REPO_ROOT}/bin"
mkdir -p "${OUT_DIR}"
OUT_BIN="${OUT_DIR}/forge-linux-${ARCH}"

echo "Building ${OUT_BIN} (linux/${ARCH})..."
cd "${REPO_ROOT}"
CGO_ENABLED=0 GOOS=linux GOARCH="${ARCH}" go build -trimpath -ldflags "-s -w" -o "${OUT_BIN}" ./cmd/forge
echo "Built ${OUT_BIN}"
