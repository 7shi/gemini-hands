#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
NATIVE_DIR="$(cd "${SCRIPT_DIR}/.." && pwd)"

GOOS_TARGET="${1:-$(go env GOOS)}"
GOARCH_TARGET="${2:-$(go env GOARCH)}"
VERSION="${CLOUDFLARED_VERSION:-2026.12.0}"
BASE_URL="${CLOUDFLARED_BASE_URL:-https://github.com/cloudflare/cloudflared/releases/download}"

case "${GOOS_TARGET}/${GOARCH_TARGET}" in
  darwin/arm64)
    ASSET="cloudflared-darwin-arm64.tgz"
    ARCHIVE="tgz"
    SHA256="898c3fbb9660b56c1badc03e9cb978e9c503c206dc9ce611126da681de726d60"
    ;;
  darwin/amd64)
    ASSET="cloudflared-darwin-amd64.tgz"
    ARCHIVE="tgz"
    SHA256="09d1bf18ac1659e14d008e4111be2e312b0227173ace39f96219c8e1fa3bf5a7"
    ;;
  linux/amd64)
    ASSET="cloudflared-linux-amd64"
    ARCHIVE="raw"
    SHA256="55a73f40dfac9bee4a3bde83d8e8ff9364ba35816c4921adca949dc4fb9ba3ef"
    ;;
  linux/arm64)
    ASSET="cloudflared-linux-arm64"
    ARCHIVE="raw"
    SHA256="113022beb797eb4bb1fa4a32f451aac7ea013dbfad1a55ee22b59c424bf2d373"
    ;;
  windows/amd64)
    ASSET="cloudflared-windows-amd64.exe"
    ARCHIVE="raw"
    SHA256="d0e5ea55d46d0d28e5b55029f5a960b08751594634eb75e43652aeeb0082bcba"
    ;;
  *)
    echo "Unsupported target: ${GOOS_TARGET}/${GOARCH_TARGET}" >&2
    exit 1
    ;;
esac

DEST_DIR="${NATIVE_DIR}/internal/tunnel/embedded"
DEST_FILE="${DEST_DIR}/cloudflared.gz"
mkdir -p "${DEST_DIR}"

TMP_DIR="$(mktemp -d)"
cleanup() {
  rm -rf "${TMP_DIR}"
}
trap cleanup EXIT

URL="${BASE_URL%/}/${VERSION}/${ASSET}"
echo "Fetching ${URL}"
curl -fL --retry 3 --retry-delay 2 -o "${TMP_DIR}/${ASSET}" "${URL}"

if [[ "${VERSION}" == "2026.12.0" ]]; then
  if command -v sha256sum >/dev/null 2>&1; then
    ACTUAL_SHA="$(sha256sum "${TMP_DIR}/${ASSET}" | awk '{print $1}')"
  elif command -v shasum >/dev/null 2>&1; then
    ACTUAL_SHA="$(shasum -a 256 "${TMP_DIR}/${ASSET}" | awk '{print $1}')"
  else
    echo "Neither sha256sum nor shasum found for verification" >&2
    exit 1
  fi
  if [[ "${ACTUAL_SHA}" != "${SHA256}" ]]; then
    echo "SHA256 mismatch for ${ASSET}: got ${ACTUAL_SHA}, want ${SHA256}" >&2
    exit 1
  fi
fi

if [[ "${ARCHIVE}" == "tgz" ]]; then
  tar -xzf "${TMP_DIR}/${ASSET}" -C "${TMP_DIR}"
  BIN_PATH="${TMP_DIR}/cloudflared"
  if [[ ! -f "${BIN_PATH}" ]]; then
    BIN_PATH="$(find "${TMP_DIR}" -maxdepth 2 -type f -name 'cloudflared' | head -n1)"
  fi
  if [[ -z "${BIN_PATH}" || ! -f "${BIN_PATH}" ]]; then
    echo "cloudflared binary not found in ${ASSET}" >&2
    exit 1
  fi
else
  BIN_PATH="${TMP_DIR}/${ASSET}"
fi

gzip -9 -c "${BIN_PATH}" > "${DEST_FILE}.tmp"
mv "${DEST_FILE}.tmp" "${DEST_FILE}"
echo "Wrote ${DEST_FILE} ($(wc -c < "${DEST_FILE}" | tr -d ' ') bytes)"
