#!/usr/bin/env python3
"""Generate structured GitHub Release notes for agy-pro.

Priority:
  1. Curated section matching `## [vX.Y.Z]` (or `## vX.Y.Z`) in CHANGELOG.md.
  2. Automatic grouping from `git log <prev_tag>..<tag>` using Conventional Commits
     so releases pushed directly via `git tag` (without GitHub PRs) never ship blank.
"""

from __future__ import annotations

import argparse
import os
import re
import subprocess
import sys
from pathlib import Path

DEFAULT_REPO = "Tiggy-Chan/agy-pro"

SECTION_ORDER = [
    ("feat", "### ✨ New Features"),
    ("fix", "### 🐛 Bug Fixes"),
    ("perf", "### ⚡ Improvements"),
    ("refactor", "### ⚡ Improvements"),
    ("docs", "### 📚 Documentation & Maintenance"),
    ("test", "### 📚 Documentation & Maintenance"),
    ("ci", "### 📚 Documentation & Maintenance"),
    ("build", "### 📚 Documentation & Maintenance"),
    ("chore", "### 📚 Documentation & Maintenance"),
    ("other", "### 📝 Other Changes"),
]

SECTION_ORDER_ZH = [
    ("feat", "### ✨ 新增功能"),
    ("fix", "### 🐛 问题修复"),
    ("perf", "### ⚡ 体验与性能优化"),
    ("refactor", "### ⚡ 体验与性能优化"),
    ("docs", "### 📚 文档与维护"),
    ("test", "### 📚 文档与维护"),
    ("ci", "### 📚 文档与维护"),
    ("build", "### 📚 文档与维护"),
    ("chore", "### 📚 文档与维护"),
    ("other", "### 📝 其他变更"),
]

CONV_RE = re.compile(r"^(?P<type>[a-zA-Z]+)(?:\((?P<scope>[^)]+)\))?(?P<bang>!)?:\s*(?P<desc>.+)$")
RELEASE_BUMP_RE = re.compile(r"^chore\(release\):\s*bump version\b", re.IGNORECASE)


def run_git(*args: str) -> str:
    res = subprocess.run(
        ["git", *args],
        check=False,
        stdout=subprocess.PIPE,
        stderr=subprocess.PIPE,
        text=True,
    )
    if res.returncode != 0:
        return ""
    return res.stdout.strip()


def normalize_tag(tag: str) -> str:
    t = tag.strip()
    if t and not t.startswith("v"):
        return "v" + t
    return t


def find_previous_tag(tag: str) -> str:
    tags = [t.strip() for t in run_git("tag", "--sort=v:refname", "--list", "v*").splitlines() if t.strip()]
    if tag in tags:
        idx = tags.index(tag)
        if idx > 0:
            return tags[idx - 1]
        return ""
    # Tag may not exist yet (preview mode); return latest existing tag.
    return tags[-1] if tags else ""


def extract_changelog_section(changelog_path: Path, tag: str) -> str:
    if not changelog_path.is_file():
        return ""
    text = changelog_path.read_text(encoding="utf-8", errors="replace")
    ver_plain = tag.lstrip("v")
    # Match `## [v0.1.12]`, `## [0.1.12]`, `## v0.1.12`, with optional date suffix.
    heading_re = re.compile(
        rf"^##\s+\[?v?{re.escape(ver_plain)}\]?(?:\s*[-–—]\s*.*|\s*\(.*\))?\s*$",
        re.IGNORECASE,
    )
    lines = text.splitlines()
    start = -1
    for i, line in enumerate(lines):
        if heading_re.match(line.strip()):
            start = i + 1
            break
    if start < 0:
        return ""
    end = len(lines)
    for j in range(start, len(lines)):
        if lines[j].startswith("## "):
            end = j
            break
    return "\n".join(lines[start:end]).strip()


def collect_commits(prev_tag: str, tag: str) -> list[tuple[str, str, str]]:
    rev_spec = f"{prev_tag}..{tag}" if prev_tag else tag
    # Verify tag exists; fall back to HEAD for local dry-runs before tagging.
    if not run_git("rev-parse", "--verify", "--quiet", tag):
        rev_spec = f"{prev_tag}..HEAD" if prev_tag else "HEAD"
    raw = run_git(
        "log",
        rev_spec,
        "--no-merges",
        "--pretty=format:%h%x1f%s%x1f%b%x1e",
    )
    if not raw:
        return []
    commits: list[tuple[str, str, str]] = []
    for entry in raw.split("\x1e"):
        entry = entry.strip()
        if not entry:
            continue
        parts = entry.split("\x1f")
        sha = parts[0].strip() if len(parts) > 0 else ""
        subj = parts[1].strip() if len(parts) > 1 else ""
        body = parts[2].strip() if len(parts) > 2 else ""
        if sha and subj:
            commits.append((sha, subj, body))
    return commits


def render_from_git(prev_tag: str, tag: str, repo: str, lang: str = "en") -> str:
    commits = collect_commits(prev_tag, tag)
    if not commits:
        return f"发布 `{tag}`。" if lang == "zh" else f"Release `{tag}`."

    # Hide pure version-bump commits when substantive commits exist in the same release.
    non_bump = [c for c in commits if not RELEASE_BUMP_RE.match(c[1])]
    if non_bump:
        commits = non_bump

    sec_spec = SECTION_ORDER_ZH if lang == "zh" else SECTION_ORDER
    other_heading = "### 📝 其他变更" if lang == "zh" else "### 📝 Other Changes"

    buckets: dict[str, list[str]] = {}
    heading_by_type = dict(sec_spec)
    ordered_headings: list[str] = []
    for _, h in sec_spec:
        if h not in ordered_headings:
            ordered_headings.append(h)

    for sha, subj, body in commits:
        m = CONV_RE.match(subj)
        if m:
            ctype = m.group("type").lower()
            scope = (m.group("scope") or "").strip()
            desc = m.group("desc").strip()
            heading = heading_by_type.get(ctype, other_heading)
            prefix = f"**{scope}**: " if scope else ""
            item = f"- {prefix}{desc} (`{sha}`)"
        else:
            heading = other_heading
            item = f"- {subj} (`{sha}`)"

        # Include concise sub-bullets from commit body when present.
        extra_bullets: list[str] = []
        for bl in body.splitlines():
            s = bl.strip()
            if s.startswith(("- ", "* ")) and len(extra_bullets) < 6:
                extra_bullets.append("  " + s)
        if extra_bullets:
            item = item + "\n" + "\n".join(extra_bullets)
        buckets.setdefault(heading, []).append(item)

    sections: list[str] = []
    for heading in ordered_headings:
        items = buckets.get(heading)
        if items:
            sections.append(heading + "\n\n" + "\n".join(items))
    return "\n\n".join(sections)


def wrap_zh_details(zh_body: str) -> str:
    return (
        "<details>\n"
        "<summary>🇨🇳 中文更新说明 (Chinese Release Notes)</summary>\n\n"
        f"{zh_body.strip()}\n\n"
        "</details>"
    )


def build_release_notes(tag: str, changelog_path: Path, repo: str) -> str:
    norm_tag = normalize_tag(tag)
    prev_tag = find_previous_tag(norm_tag)

    body = extract_changelog_section(changelog_path, norm_tag)
    if not body:
        en_body = render_from_git(prev_tag, norm_tag, repo, lang="en")
        zh_body = render_from_git(prev_tag, norm_tag, repo, lang="zh")
        body = en_body + "\n\n" + wrap_zh_details(zh_body)
    elif "<details>" not in body and "中文更新说明" not in body:
        zh_body = render_from_git(prev_tag, norm_tag, repo, lang="zh")
        body = body.strip() + "\n\n" + wrap_zh_details(zh_body)

    parts = [body.strip()]

    if "Install / Upgrade" not in body and "install.sh" not in body:
        parts.append(
            "### 📦 Install / Upgrade\n\n"
            "```bash\n"
            f"curl -fsSL https://raw.githubusercontent.com/{repo}/main/install.sh | bash\n"
            "agy-pro plugin install\n"
            "```"
        )

    if prev_tag and "Full Changelog" not in body:
        parts.append(
            f"**Full Changelog**: https://github.com/{repo}/compare/{prev_tag}...{norm_tag}"
        )

    return "\n\n".join(p for p in parts if p).strip() + "\n"


def main() -> int:
    parser = argparse.ArgumentParser(description="Generate GitHub Release notes for agy-pro.")
    parser.add_argument("--tag", required=True, help="Release tag, e.g. v0.1.12")
    parser.add_argument("--changelog", default="CHANGELOG.md", help="Path to CHANGELOG.md")
    parser.add_argument(
        "--repo",
        default=os.environ.get("GITHUB_REPOSITORY", DEFAULT_REPO),
        help="GitHub repository slug (owner/name)",
    )
    parser.add_argument("--out", default="", help="Output file path (defaults to stdout)")
    args = parser.parse_args()

    notes = build_release_notes(args.tag, Path(args.changelog), args.repo)
    if args.out:
        out_path = Path(args.out)
        out_path.parent.mkdir(parents=True, exist_ok=True)
        out_path.write_text(notes, encoding="utf-8")
    else:
        sys.stdout.write(notes)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
