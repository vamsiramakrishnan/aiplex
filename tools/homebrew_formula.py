#!/usr/bin/env python3
"""Render a cross-platform Homebrew formula (macOS + Linux) from GoReleaser checksums.txt.

Usage:
    python3 tools/homebrew_formula.py --version 0.1.0 --checksums dist/checksums.txt --output dist/aiplex.rb
"""

from __future__ import annotations

import argparse
import pathlib
import re
import sys

TARGETS = (
    ("darwin", "arm64"),
    ("darwin", "amd64"),
    ("linux", "arm64"),
    ("linux", "amd64"),
)

VERSION_RE = re.compile(r"^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.+-]+)?$")
SHA256_RE = re.compile(r"^[0-9a-fA-F]{64}$")


def parse_checksums(text: str) -> dict[str, str]:
    sums: dict[str, str] = {}
    for line in text.splitlines():
        line = line.strip()
        if not line:
            continue
        parts = line.split()
        if len(parts) < 2:
            continue
        digest, name = parts[0], parts[1].lstrip("*")
        if not SHA256_RE.match(digest):
            raise ValueError(f"malformed sha256 digest for {name!r}: {digest!r}")
        sums[name] = digest.lower()
    return sums


def render_formula(
    version: str,
    checksums_text: str,
    repo: str = "vamsiramakrishnan/aiplex",
) -> str:
    clean = version.lstrip("v")
    if not VERSION_RE.match(clean):
        raise ValueError(f"invalid version {version!r} (expected semver like 0.1.0)")

    sums = parse_checksums(checksums_text)
    entries: dict[tuple[str, str], tuple[str, str]] = {}
    missing: list[str] = []
    for goos, goarch in TARGETS:
        archive = f"aiplex_{clean}_{goos}_{goarch}.tar.gz"
        digest = sums.get(archive)
        if not digest:
            missing.append(archive)
        else:
            entries[(goos, goarch)] = (archive, digest)

    if missing:
        raise ValueError(
            "checksums.txt is missing required Homebrew archive(s): " + ", ".join(missing)
        )

    tag = f"v{clean}"
    base = f"https://github.com/{repo}/releases/download/{tag}"

    return f"""# Generated from release checksums.txt by tools/homebrew_formula.py.
class Aiplex < Formula
  desc "Connect agents, models, tools and coding harnesses (single binary: CLI, API server, local dev stack, Console, MCP)"
  homepage "https://github.com/{repo}"
  version "{clean}"
  license "Apache-2.0"

  livecheck do
    url :stable
    strategy :github_latest
  end

  on_macos do
    if Hardware::CPU.arm?
      url "{base}/{entries[("darwin", "arm64")][0]}"
      sha256 "{entries[("darwin", "arm64")][1]}"
    else
      url "{base}/{entries[("darwin", "amd64")][0]}"
      sha256 "{entries[("darwin", "amd64")][1]}"
    end
  end

  on_linux do
    if Hardware::CPU.arm?
      url "{base}/{entries[("linux", "arm64")][0]}"
      sha256 "{entries[("linux", "arm64")][1]}"
    else
      url "{base}/{entries[("linux", "amd64")][0]}"
      sha256 "{entries[("linux", "amd64")][1]}"
    end
  end

  def install
    bin.install "aiplex"
    doc.install "README.md" if File.exist?("README.md")
    doc.install "CHANGELOG.md" if File.exist?("CHANGELOG.md")
    generate_completions_from_executable(bin/"aiplex", "completion")
  end

  def caveats
    <<~EOS
      AIPlex ships as a single self-contained binary (`aiplex`), including the
      API server (`aiplex serve`), local mock stack (`aiplex dev`), embedded
      Console (`aiplex console`), and stdio MCP server (`aiplex mcp serve`).

      Quick start (no cloud account required):
        aiplex dev --detach
        eval "$(aiplex dev env)"
        aiplex dev try
    EOS
  end

  test do
    assert_match version.to_s, shell_output("#{{bin}}/aiplex version")
    assert_match "Run the AIPlex API server", shell_output("#{{bin}}/aiplex serve --help")
  end
end
"""


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--version", required=True, help="Release version (e.g. 0.1.0 or v0.1.0)")
    parser.add_argument("--checksums", required=True, type=pathlib.Path, help="Path to checksums.txt")
    parser.add_argument("--output", required=True, type=pathlib.Path, help="Output .rb file path")
    parser.add_argument("--repo", default="vamsiramakrishnan/aiplex", help="GitHub owner/repo")
    args = parser.parse_args(argv)

    formula = render_formula(args.version, args.checksums.read_text(encoding="utf-8"), repo=args.repo)
    args.output.parent.mkdir(parents=True, exist_ok=True)
    args.output.write_text(formula, encoding="utf-8")
    return 0


if __name__ == "__main__":
    sys.exit(main())
