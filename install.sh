#!/usr/bin/env sh
# One-line installer for agy-pro (Linux, macOS & Windows Git Bash/MSYS2, amd64 & arm64)
# Usage: curl -fsSL https://raw.githubusercontent.com/Tiggy-Chan/agy-pro/main/install.sh | sh
set -eu

REPO="Tiggy-Chan/agy-pro"
VERSION="${AGY_PRO_VERSION:-}"

OS="$(uname -s | tr '[:upper:]' '[:lower:]')"
EXT=""
case "$OS" in
  linux|darwin)
    INSTALL_DIR="${AGY_PRO_INSTALL_DIR:-$HOME/.local/bin}"
    ;;
  mingw*|msys*|cygwin*)
    OS="windows"
    EXT=".exe"
    if [ -n "${AGY_PRO_INSTALL_DIR:-}" ]; then
      INSTALL_DIR="$AGY_PRO_INSTALL_DIR"
    elif [ -n "${LOCALAPPDATA:-}" ]; then
      if command -v cygpath >/dev/null 2>&1; then
        INSTALL_DIR="$(cygpath -u "$LOCALAPPDATA")/agy/bin"
      else
        INSTALL_DIR="$LOCALAPPDATA/agy/bin"
      fi
    else
      INSTALL_DIR="$HOME/.local/bin"
    fi
    ;;
  *)
    echo "error: unsupported OS '$OS' (expected linux, darwin, or Windows Git Bash/MSYS2)" >&2
    exit 1
    ;;
esac

ARCH="$(uname -m)"
case "$ARCH" in
  x86_64|amd64) ARCH="amd64" ;;
  arm64|aarch64) ARCH="arm64" ;;
  *)
    echo "error: unsupported architecture '$ARCH' (expected amd64 or arm64)" >&2
    exit 1
    ;;
esac

if [ -z "$VERSION" ]; then
  LATEST_URL="$(curl -fsSL --retry 3 --retry-delay 2 -o /dev/null -w '%{url_effective}' "https://github.com/${REPO}/releases/latest")"
  VERSION="${LATEST_URL##*/}"
  if [ -z "$VERSION" ] || [ "$VERSION" = "releases" ] || [ "$VERSION" = "latest" ]; then
    echo "error: could not resolve latest release tag from github.com/${REPO}" >&2
    exit 1
  fi
fi

ASSET="agy-pro-${OS}-${ARCH}${EXT}"
BASE_URL="https://github.com/${REPO}/releases/download/${VERSION}"

TMP_DIR="$(mktemp -d)"
trap 'rm -rf "$TMP_DIR"' EXIT

echo "Downloading agy-pro ${VERSION} (${OS}/${ARCH})..."
curl -fsSL --retry 3 --retry-delay 2 "${BASE_URL}/${ASSET}" -o "${TMP_DIR}/${ASSET}"
curl -fsSL --retry 3 --retry-delay 2 "${BASE_URL}/checksums.txt" -o "${TMP_DIR}/checksums.txt"

EXPECTED="$(grep "  ${ASSET}\$" "${TMP_DIR}/checksums.txt" | awk '{print $1}')"
if [ -z "$EXPECTED" ]; then
  echo "error: checksum entry for ${ASSET} not found in checksums.txt" >&2
  exit 1
fi

if command -v sha256sum >/dev/null 2>&1; then
  ACTUAL="$(sha256sum "${TMP_DIR}/${ASSET}" | awk '{print $1}')"
elif command -v shasum >/dev/null 2>&1; then
  ACTUAL="$(shasum -a 256 "${TMP_DIR}/${ASSET}" | awk '{print $1}')"
else
  echo "error: sha256sum or shasum is required to verify download integrity" >&2
  exit 1
fi

if [ "$ACTUAL" != "$EXPECTED" ]; then
  echo "error: SHA-256 verification failed for ${ASSET}" >&2
  echo "  expected: ${EXPECTED}" >&2
  echo "  actual:   ${ACTUAL}" >&2
  exit 1
fi

mkdir -p "$INSTALL_DIR"
install -m 0755 "${TMP_DIR}/${ASSET}" "${INSTALL_DIR}/agy-pro${EXT}"
echo "Installed agy-pro ${VERSION} -> ${INSTALL_DIR}/agy-pro${EXT}"

case ":${PATH}:" in
  *":${INSTALL_DIR}:"*) ;;
  *)
    echo ""
    echo "Note: ${INSTALL_DIR} is not in your PATH yet. Add this line to your shell profile:"
    echo "  export PATH=\"${INSTALL_DIR}:\$PATH\""
    ;;
esac

if ! command -v agy >/dev/null 2>&1 && [ ! -x "$HOME/.local/bin/agy" ]; then
  echo ""
  echo "Prerequisite: official Antigravity CLI (agy) was not detected on this machine."
  echo "  Install official agy first, then run \`agy-pro doctor\` to verify your environment."
fi
