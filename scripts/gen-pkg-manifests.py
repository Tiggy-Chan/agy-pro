#!/usr/bin/env python3
"""Generate Homebrew Formula (agy-pro.rb) and Scoop manifest (agy-pro.json) from checksums.txt."""

import argparse
import json
import os
import sys


def parse_checksums(path: str) -> dict[str, str]:
    sums: dict[str, str] = {}
    with open(path, "r", encoding="utf-8") as f:
        for line in f:
            parts = line.strip().split()
            if len(parts) >= 2 and len(parts[0]) == 64:
                sums[parts[1].lstrip("*")] = parts[0].lower()
    return sums


def render_homebrew_formula(version: str, repo: str, sums: dict[str, str]) -> str:
    tag = f"v{version}"
    base = f"https://github.com/{repo}/releases/download/{tag}"
    return f'''class AgyPro < Formula
  desc "Zero-interruption multi-account pool, seamless 429 hot-swap & live session monitor for Antigravity CLI (agy)"
  homepage "https://github.com/{repo}"
  version "{version}"
  license :cannot_represent

  on_macos do
    on_arm do
      url "{base}/agy-pro-darwin-arm64"
      sha256 "{sums['agy-pro-darwin-arm64']}"
    end
    on_intel do
      url "{base}/agy-pro-darwin-amd64"
      sha256 "{sums['agy-pro-darwin-amd64']}"
    end
  end

  on_linux do
    on_arm do
      url "{base}/agy-pro-linux-arm64"
      sha256 "{sums['agy-pro-linux-arm64']}"
    end
    on_intel do
      url "{base}/agy-pro-linux-amd64"
      sha256 "{sums['agy-pro-linux-amd64']}"
    end
  end

  def install
    bin.install Dir["agy-pro-*"].first => "agy-pro"
  end

  def caveats
    <<~EOS
      agy-pro requires Google's official Antigravity CLI (`agy`) installed locally.
      Run `agy-pro doctor` to verify your environment and `agy-pro auth login` to add accounts.
    EOS
  end

  test do
    assert_match "agy-pro", shell_output("#{{bin}}/agy-pro --version")
  end
end
'''


def render_scoop_manifest(version: str, repo: str, sums: dict[str, str]) -> str:
    tag = f"v{version}"
    base = f"https://github.com/{repo}/releases/download/{tag}"
    manifest = {
        "version": version,
        "description": "Zero-interruption multi-account pool, seamless 429 hot-swap & live session monitor for Antigravity CLI (agy)",
        "homepage": f"https://github.com/{repo}",
        "license": {
            "identifier": "Freeware",
            "url": f"https://github.com/{repo}/blob/main/LICENSE",
        },
        "architecture": {
            "64bit": {
                "url": f"{base}/agy-pro-windows-amd64.exe#/agy-pro.exe",
                "hash": sums["agy-pro-windows-amd64.exe"],
            },
            "arm64": {
                "url": f"{base}/agy-pro-windows-arm64.exe#/agy-pro.exe",
                "hash": sums["agy-pro-windows-arm64.exe"],
            },
        },
        "bin": "agy-pro.exe",
        "notes": [
            "agy-pro requires Google's official Antigravity CLI (agy) installed locally.",
            "Run 'agy-pro doctor' to verify your environment and 'agy-pro auth login' to add accounts.",
        ],
        "checkver": "github",
        "autoupdate": {
            "architecture": {
                "64bit": {
                    "url": f"https://github.com/{repo}/releases/download/v$version/agy-pro-windows-amd64.exe#/agy-pro.exe",
                    "hash": {
                        "url": "$baseurl/checksums.txt",
                        "regex": "$sha256\\s+agy-pro-windows-amd64\\.exe",
                    },
                },
                "arm64": {
                    "url": f"https://github.com/{repo}/releases/download/v$version/agy-pro-windows-arm64.exe#/agy-pro.exe",
                    "hash": {
                        "url": "$baseurl/checksums.txt",
                        "regex": "$sha256\\s+agy-pro-windows-arm64\\.exe",
                    },
                },
            }
        },
    }
    return json.dumps(manifest, indent=2) + "\n"


def main() -> int:
    ap = argparse.ArgumentParser()
    ap.add_argument("--version", required=True, help="Release version without leading v (e.g. 0.1.0)")
    ap.add_argument("--checksums", required=True, help="Path to checksums.txt")
    ap.add_argument("--repo", default="Tiggy-Chan/agy-pro")
    ap.add_argument("--homebrew-out", required=True)
    ap.add_argument("--scoop-out", required=True)
    args = ap.parse_args()

    version = args.version.lstrip("v")
    sums = parse_checksums(args.checksums)
    required = [
        "agy-pro-darwin-arm64",
        "agy-pro-darwin-amd64",
        "agy-pro-linux-arm64",
        "agy-pro-linux-amd64",
        "agy-pro-windows-amd64.exe",
        "agy-pro-windows-arm64.exe",
    ]
    missing = [k for k in required if k not in sums]
    if missing:
        sys.stderr.write(f"error: missing checksum entries: {', '.join(missing)}\n")
        return 1

    os.makedirs(os.path.dirname(os.path.abspath(args.homebrew_out)), exist_ok=True)
    with open(args.homebrew_out, "w", encoding="utf-8") as f:
        f.write(render_homebrew_formula(version, args.repo, sums))

    os.makedirs(os.path.dirname(os.path.abspath(args.scoop_out)), exist_ok=True)
    with open(args.scoop_out, "w", encoding="utf-8") as f:
        f.write(render_scoop_manifest(version, args.repo, sums))
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
