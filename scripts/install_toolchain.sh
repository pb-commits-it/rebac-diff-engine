#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
TC="${REBAC_TOOLCHAIN_DIR:-${ROOT}/.toolchain}"
BIN_DIR="${TC}/bin"
mkdir -p "${BIN_DIR}" "${TC}/go-cache" "${TC}/go-mod"

MODE="${1:-all}"

GO_MSRV_VER="go1.26.12"
GO_MSRV_URL="https://go.dev/dl/${GO_MSRV_VER}.linux-amd64.tar.gz"
GO_MSRV_SHA="625e6b3f7170876645a980a9c5813c1bba8b3182ba2d06f002b8dcbb599b9f1f"

GO_STABLE_VER="go1.27.5"
GO_STABLE_URL="https://go.dev/dl/${GO_STABLE_VER}.linux-amd64.tar.gz"
GO_STABLE_SHA="174b28eaedab04ef98bf14ee72d24122d14f66fcde618c76028b61d9f88fff91"

GOLANGCI_VER="2.16.0"
GOLANGCI_URL="https://github.com/golangci/golangci-lint/releases/download/v${GOLANGCI_VER}/golangci-lint-${GOLANGCI_VER}-linux-amd64.tar.gz"
GOLANGCI_SHA="9bb2f6f4a1d527a30f4dbf185efcb6435e86578f3bef62eb0a476467ca15e758"

GITLEAKS_VER="8.30.1"
GITLEAKS_URL="https://github.com/gitleaks/gitleaks/releases/download/v${GITLEAKS_VER}/gitleaks_${GITLEAKS_VER}_linux_x64.tar.gz"
GITLEAKS_SHA="551f6fc83ea457d62a0d98237cbad105af8d557003051f41f3e7ca7b3f2470eb"

GOVULNCHECK_VER="v1.11.0"

TMP_DIRS=()
cleanup() {
  for d in "${TMP_DIRS[@]:-}"; do
    if [ -n "${d}" ] && [ -d "${d}" ]; then
      rm -rf "${d}"
    fi
  done
}
trap cleanup EXIT

make_tmp() {
  local d
  d="$(mktemp -d)"
  TMP_DIRS+=("${d}")
  printf '%s\n' "${d}"
}

is_offline() {
  [ "${REBAC_OFFLINE:-0}" = "1" ] || [ "${GOPROXY:-}" = "off" ]
}

require_online() {
  local tool="$1"
  local expected_path="$2"
  local expected_ver="$3"
  if is_offline; then
    local reason="REBAC_OFFLINE=${REBAC_OFFLINE:-0}, GOPROXY=${GOPROXY:-default}"
    echo "ERROR: offline mode (${reason}) cannot download ${tool} (${expected_ver}); pre-seed ${expected_path} in REBAC_TOOLCHAIN_DIR=${TC}" >&2
    exit 2
  fi
}

download_verified() {
  local url="$1"
  local expected_sha="$2"
  local dest="$3"
  curl -fsSL --retry 3 --retry-delay 2 -o "${dest}" "${url}"
  printf '%s  %s\n' "${expected_sha}" "${dest}" | sha256sum --strict -c - >/dev/null
}

install_go() {
  local ver="$1"
  local url="$2"
  local sha="$3"
  local dest="${TC}/${ver}"
  if [ -x "${dest}/bin/go" ] && "${dest}/bin/go" version | grep -q "${ver} "; then
    return 0
  fi
  require_online "Go" "${dest}/bin/go" "${ver}"
  echo "==> Installing ${ver}"
  local tmp
  tmp="$(make_tmp)"
  download_verified "${url}" "${sha}" "${tmp}/${ver}.tar.gz"
  rm -rf "${dest}"
  mkdir -p "${dest}"
  tar -xzf "${tmp}/${ver}.tar.gz" -C "${dest}" --strip-components=1
}

install_golangci() {
  local bin="${BIN_DIR}/golangci-lint"
  local stamp="${TC}/.golangci-${GOLANGCI_VER}.stamp"
  if [ -x "${bin}" ] && [ -f "${stamp}" ]; then
    return 0
  fi
  require_online "golangci-lint" "${bin} and ${stamp}" "v${GOLANGCI_VER}"
  echo "==> Installing golangci-lint v${GOLANGCI_VER}"
  local tmp
  tmp="$(make_tmp)"
  download_verified "${GOLANGCI_URL}" "${GOLANGCI_SHA}" "${tmp}/golangci.tar.gz"
  tar -xzf "${tmp}/golangci.tar.gz" -C "${tmp}"
  install -m 0755 "${tmp}/golangci-lint-${GOLANGCI_VER}-linux-amd64/golangci-lint" "${bin}"
  # Verify binary supports Go 1.27 export data; rebuild with go1.27.5 if built on an older minor.
  if ! "${bin}" version 2>&1 | grep -q "go1\.27"; then
    echo "==> Rebuilding golangci-lint v${GOLANGCI_VER} with ${GO_STABLE_VER} for Go 1.27 compatibility"
    GOBIN="${BIN_DIR}" \
      GOPATH="${GOPATH:-${TC}/go-mod}" \
      GOMODCACHE="${GOMODCACHE:-${GOPATH:-${TC}/go-mod}/pkg/mod}" \
      GOCACHE="${GOCACHE:-${TC}/go-cache}" \
      GOTOOLCHAIN=local \
      "${TC}/${GO_STABLE_VER}/bin/go" install "github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v${GOLANGCI_VER}"
  fi
  printf '%s\n' "${GOLANGCI_VER}" > "${stamp}"
}

install_gitleaks() {
  local bin="${BIN_DIR}/gitleaks"
  local stamp="${TC}/.gitleaks-${GITLEAKS_VER}.stamp"
  if [ -x "${bin}" ] && [ -f "${stamp}" ]; then
    return 0
  fi
  require_online "gitleaks" "${bin} and ${stamp}" "v${GITLEAKS_VER}"
  echo "==> Installing gitleaks v${GITLEAKS_VER}"
  local tmp
  tmp="$(make_tmp)"
  download_verified "${GITLEAKS_URL}" "${GITLEAKS_SHA}" "${tmp}/gitleaks.tar.gz"
  tar -xzf "${tmp}/gitleaks.tar.gz" -C "${tmp}" gitleaks
  install -m 0755 "${tmp}/gitleaks" "${bin}"
  printf '%s\n' "${GITLEAKS_VER}" > "${stamp}"
}

install_govulncheck() {
  local bin="${BIN_DIR}/govulncheck"
  local stamp="${TC}/.govulncheck-${GOVULNCHECK_VER}.stamp"
  if [ -x "${bin}" ] && [ -f "${stamp}" ]; then
    return 0
  fi
  require_online "govulncheck" "${bin} and ${stamp}" "${GOVULNCHECK_VER}"
  echo "==> Installing govulncheck ${GOVULNCHECK_VER}"
  GOBIN="${BIN_DIR}" \
    GOPATH="${GOPATH:-${TC}/go-mod}" \
    GOMODCACHE="${GOMODCACHE:-${GOPATH:-${TC}/go-mod}/pkg/mod}" \
    GOCACHE="${GOCACHE:-${TC}/go-cache}" \
    GOTOOLCHAIN=local \
    "${TC}/${GO_STABLE_VER}/bin/go" install "golang.org/x/vuln/cmd/govulncheck@${GOVULNCHECK_VER}"
  printf '%s\n' "${GOVULNCHECK_VER}" > "${stamp}"
}

case "${MODE}" in
  verify)
    install_go "${GO_MSRV_VER}" "${GO_MSRV_URL}" "${GO_MSRV_SHA}"
    install_go "${GO_STABLE_VER}" "${GO_STABLE_URL}" "${GO_STABLE_SHA}"
    install_golangci
    ;;
  security)
    install_go "${GO_STABLE_VER}" "${GO_STABLE_URL}" "${GO_STABLE_SHA}"
    install_gitleaks
    install_govulncheck
    ;;
  all)
    install_go "${GO_MSRV_VER}" "${GO_MSRV_URL}" "${GO_MSRV_SHA}"
    install_go "${GO_STABLE_VER}" "${GO_STABLE_URL}" "${GO_STABLE_SHA}"
    install_golangci
    install_gitleaks
    install_govulncheck
    ;;
  *)
    echo "Usage: $0 [verify|security|all]" >&2
    exit 2
    ;;
esac
