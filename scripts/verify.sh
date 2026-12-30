#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "${ROOT}"

if [ -d "${ROOT}/.github" ] || [ -d "${ROOT}/.github/workflows" ]; then
  echo "ERROR: .github/workflows must not exist (local CI only)" >&2
  exit 1
fi

TC="${REBAC_TOOLCHAIN_DIR:-${ROOT}/.toolchain}"
"${ROOT}/scripts/install_toolchain.sh" verify

export GOPATH="${GOPATH:-${TC}/go-mod}"
export GOMODCACHE="${GOMODCACHE:-${GOPATH}/pkg/mod}"
export GOCACHE="${GOCACHE:-${TC}/go-cache}"
export GOTOOLCHAIN=local

GO_MSRV="${TC}/go1.26.12/bin"
GO_STABLE="${TC}/go1.27.5/bin"
LINT_BIN="${TC}/bin/golangci-lint"

run_go_suite() {
  local label="$1"
  local gobin="$2"
  local saved_path="${PATH}"
  export PATH="${gobin}:${TC}/bin:${saved_path}"

  echo "==> [${label}] $(go version)"

  echo "==> [${label}] gofmt check"
  local unformatted
  unformatted="$(gofmt -s -l .)"
  if [ -n "${unformatted}" ]; then
    echo "ERROR: unformatted Go files:" >&2
    printf '%s\n' "${unformatted}" >&2
    exit 1
  fi

  echo "==> [${label}] go vet"
  go vet ./...

  echo "==> [${label}] golangci-lint"
  "${LINT_BIN}" run ./...

  echo "==> [${label}] go test -race"
  go test -race -count=1 ./...

  echo "==> [${label}] go build"
  go build -trimpath -ldflags="-s -w" ./...

  export PATH="${saved_path}"
}

run_go_suite "MSRV go1.26.12" "${GO_MSRV}"
run_go_suite "STABLE go1.27.5" "${GO_STABLE}"

echo "verify.sh: ALL CHECKS PASSED"
