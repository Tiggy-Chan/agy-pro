#!/usr/bin/env bash
# Sync Tiggy-Chan/homebrew-tap and Tiggy-Chan/scoop-bucket from a published GitHub Release tag.
# Usage: ./scripts/sync-taps.sh v0.1.0
set -euo pipefail

TAG="${1:-}"
if [ -z "$TAG" ]; then
  echo "Usage: $0 <vX.Y.Z>" >&2
  exit 2
fi
VER="${TAG#v}"
GH_BIN="${GH_BIN:-$(command -v gh || echo "$HOME/.local/bin/gh")}"
SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
TD="$(mktemp -d)"
trap 'rm -rf "$TD"' EXIT

echo "Downloading checksums.txt for ${TAG}..."
"$GH_BIN" release download "$TAG" -R Tiggy-Chan/agy-pro -p checksums.txt -D "$TD" --clobber
python3 "$SCRIPT_DIR/gen-pkg-manifests.py" \
  --version "$VER" \
  --checksums "$TD/checksums.txt" \
  --homebrew-out "$TD/agy-pro.rb" \
  --scoop-out "$TD/agy-pro.json"

echo "Syncing Tiggy-Chan/homebrew-tap..."
git clone --depth 1 https://github.com/Tiggy-Chan/homebrew-tap.git "$TD/homebrew-tap"
mkdir -p "$TD/homebrew-tap/Formula"
cp "$TD/agy-pro.rb" "$TD/homebrew-tap/Formula/agy-pro.rb"
(
  cd "$TD/homebrew-tap"
  git config user.name "Tiggy-Chan"
  git config user.email "tiggychan233@gmail.com"
  git add Formula/agy-pro.rb
  git diff --cached --quiet || (git commit -m "chore(agy-pro): update formula to ${TAG}" && git push origin main)
)

echo "Syncing Tiggy-Chan/scoop-bucket..."
git clone --depth 1 https://github.com/Tiggy-Chan/scoop-bucket.git "$TD/scoop-bucket"
mkdir -p "$TD/scoop-bucket/bucket"
cp "$TD/agy-pro.json" "$TD/scoop-bucket/bucket/agy-pro.json"
(
  cd "$TD/scoop-bucket"
  git config user.name "Tiggy-Chan"
  git config user.email "tiggychan233@gmail.com"
  git add bucket/agy-pro.json
  git diff --cached --quiet || (git commit -m "chore(agy-pro): update manifest to ${TAG}" && git push origin main)
)

echo "✓ Homebrew tap & Scoop bucket synced to ${TAG}"
