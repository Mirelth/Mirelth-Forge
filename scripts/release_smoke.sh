#!/usr/bin/env bash
# Install smoke for a packaged Forge binary: run `--version` and one offline
# single-turn demo prompt, with an isolated data directory so the check never
# touches the caller's config or network.
#
# Usage: scripts/release_smoke.sh <path-to-forge> [expected-version]
set -euo pipefail

BIN="${1:-}"
EXPECTED="${2:-${FORGE_SMOKE_VERSION:-}}"

if [[ -z "${BIN}" ]]; then
  echo "usage: $0 <path-to-forge> [expected-version]" >&2
  exit 2
fi
if [[ ! -f "${BIN}" ]]; then
  echo "release-smoke: binary not found: ${BIN}" >&2
  exit 2
fi

work="$(mktemp -d "${TMPDIR:-/tmp}/forge-smoke.XXXXXX")"
cleanup() {
  rm -rf "${work}"
}
trap cleanup EXIT

mkdir -p "${work}/home" "${work}/cwd"
export FORGE_HOME="${work}/home"
export XDG_CACHE_HOME="${work}/cache"
export XDG_CONFIG_HOME="${work}/config"

run() {
  echo "+ $*" >&2
  "$@"
}

echo "==> forge --version"
version_out="$(run "${BIN}" --version 2>&1)"
echo "${version_out}"
case "${version_out}" in
  *[Ff]orge*) ;;
  *)
    echo "release-smoke: --version output does not mention forge" >&2
    exit 1
    ;;
esac
if [[ -n "${EXPECTED}" && "${version_out}" != *"${EXPECTED}"* ]]; then
  echo "release-smoke: --version output does not contain expected version ${EXPECTED}" >&2
  exit 1
fi

echo "==> forge --provider demo -p (offline single turn)"
demo_out="$(run "${BIN}" --provider demo --cwd "${work}/cwd" --approval never -y -p "hello from release smoke" 2>&1)"
echo "${demo_out}"
if [[ -z "$(printf '%s' "${demo_out}" | tr -d '[:space:]')" ]]; then
  echo "release-smoke: demo turn produced no output" >&2
  exit 1
fi

echo "release-smoke: OK"
