#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "${ROOT}"

TC="${REBAC_TOOLCHAIN_DIR:-${ROOT}/.toolchain}"
"${ROOT}/scripts/install_toolchain.sh" security

export PATH="${TC}/go1.27.5/bin:${TC}/bin:${PATH}"
export GOPATH="${GOPATH:-${TC}/go-mod}"
export GOMODCACHE="${GOMODCACHE:-${GOPATH}/pkg/mod}"
export GOCACHE="${GOCACHE:-${TC}/go-cache}"
export GOTOOLCHAIN=local

echo "==> go mod verify"
go mod verify

echo "==> gitleaks dir"
gitleaks dir --redact --exit-code 1 --no-banner "${ROOT}"

echo "==> gitleaks git"
gitleaks git --redact --exit-code 1 --no-banner "${ROOT}"

echo "==> govulncheck"
if [ -n "${GOVULNCHECK_DB:-}" ]; then
  govulncheck -db "${GOVULNCHECK_DB}" ./...
elif [ "${REBAC_OFFLINE:-0}" = "1" ] || [ "${GOPROXY:-}" = "off" ]; then
  echo "ERROR: offline mode requires GOVULNCHECK_DB (e.g. file:///path/to/vuln-db) for govulncheck" >&2
  exit 2
else
  govulncheck ./...
fi

echo "security.sh: ALL CHECKS PASSED"
