#!/usr/bin/env python3
"""Gate the coverage of changed Go lines against a base revision.

Usage:
  python3 -B tools/patch-coverage.py --profile cover.out --base origin/main
  python3 -B tools/patch-coverage.py --profile cover.out --base HEAD^1 \
      --measured-elsewhere internal/registry/sqlstore --measured-elsewhere internal/api
  python3 -B tools/patch-coverage.py --profile api.out --base HEAD^1 --only internal/api

The script diffs the merge base of --base and HEAD against HEAD, keeps the
added and modified lines of non-test .go files, and looks each line up in a
Go coverage profile (`go test -coverprofile`). A line is executable when a
profile block spans it; it is covered when any block spanning it ran. The
gate is covered / executable over all changed executable lines and fails
below --threshold (default 60%).

Lines and files the profile cannot speak for are never silently counted as
covered. Each is printed with its reason:

  generated       file carries the "Code generated ... DO NOT EDIT." header;
                  excluded from the ratio.
  build-tagged    file has a //go:build constraint and is not in the profile,
                  so the measured build did not compile it; excluded.
  no-statements   the file's package is in the profile but the file is not:
                  it declares no executable statements; excluded.
  elsewhere       the package matches --measured-elsewhere; excluded. Another
                  CI job runs this script for it, with --only.
  unmeasured      the package has no coverage data at all. This FAILS the gate
                  unless --allow-unmeasured is given: a package nobody
                  measures is not evidence of coverage.

Why 60%: the gate applies only to lines a change adds or edits, not to the
whole repository. Error branches for store outages and upstream failures are
often only reachable through fault injection, so asking for every changed
line is unrealistic, while a change whose new lines are mostly unexecuted by
any test should be visible in review. Raise the threshold as coverage grows;
never lower it to admit one change.
"""

from __future__ import annotations

import argparse
import os
import re
import subprocess
import sys
from collections import defaultdict
from pathlib import Path

ROOT = Path(__file__).resolve().parent.parent
GENERATED = re.compile(r"^// Code generated .* DO NOT EDIT\.$", re.M)
BUILD_TAG = re.compile(r"^//go:build ", re.M)
HUNK = re.compile(r"^@@ -\d+(?:,\d+)? \+(\d+)(?:,(\d+))? @@")
BLOCK = re.compile(r"^(.+):(\d+)\.(\d+),(\d+)\.(\d+) (\d+) (\d+)$")


def git(*args: str) -> str:
    return subprocess.run(
        ["git", *args], cwd=ROOT, check=True, capture_output=True, text=True
    ).stdout


def module_path() -> str:
    for line in (ROOT / "go.mod").read_text().splitlines():
        if line.startswith("module "):
            return line.split()[1].strip()
    raise SystemExit("go.mod has no module line")


def changed_lines(base: str, head: str) -> dict[str, set[int]]:
    merge_base = git("merge-base", base, head).strip()
    diff = git(
        "diff", "--unified=0", "--no-color", "--no-ext-diff", "--diff-filter=AMR",
        merge_base, head, "--", "*.go",
    )
    out: dict[str, set[int]] = defaultdict(set)
    current = None
    for line in diff.splitlines():
        if line.startswith("+++ "):
            target = line[4:]
            current = target[2:] if target.startswith("b/") else None
            continue
        m = HUNK.match(line)
        if m and current:
            start = int(m.group(1))
            count = 1 if m.group(2) is None else int(m.group(2))
            out[current].update(range(start, start + count))
    return out


def load_profiles(paths: list[str], module: str):
    """Return {repo-relative file: [(start, end, count)]} and the set of package dirs."""
    blocks: dict[str, list[tuple[int, int, int]]] = defaultdict(list)
    for path in paths:
        with open(path, encoding="utf-8") as fh:
            first = fh.readline()
            if not first.startswith("mode: "):
                raise SystemExit(f"{path}: not a Go coverage profile")
            for raw in fh:
                raw = raw.strip()
                if not raw or raw.startswith("mode: "):
                    continue
                m = BLOCK.match(raw)
                if not m:
                    raise SystemExit(f"{path}: malformed profile line: {raw}")
                name = m.group(1)
                if name.startswith(module + "/"):
                    name = name[len(module) + 1:]
                elif os.path.isabs(name):
                    name = os.path.relpath(name, ROOT)
                else:
                    continue  # a file outside this module
                blocks[name].append((int(m.group(2)), int(m.group(4)), int(m.group(7))))
    packages = {os.path.dirname(f) for f in blocks}
    return blocks, packages


def under(path: str, prefixes: list[str]) -> bool:
    d = os.path.dirname(path)
    return any(d == p.rstrip("/") or d.startswith(p.rstrip("/") + "/") for p in prefixes)


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--profile", action="append", required=True, help="Go coverage profile (repeatable)")
    ap.add_argument("--base", required=True, help="base revision; the diff starts at merge-base(base, head)")
    ap.add_argument("--head", default="HEAD")
    ap.add_argument("--threshold", type=float, default=60.0, help="minimum percent of changed executable lines covered")
    ap.add_argument("--measured-elsewhere", action="append", default=[], metavar="DIR",
                    help="package directory (and below) that another job measures; excluded, not failed")
    ap.add_argument("--only", action="append", default=[], metavar="DIR",
                    help="package directory (and below) to judge; the default is every package")
    ap.add_argument("--allow-unmeasured", action="store_true",
                    help="report packages with no coverage data instead of failing")
    ap.add_argument("--max-print", type=int, default=200, help="maximum uncovered lines to print")
    args = ap.parse_args()

    module = module_path()
    blocks, packages = load_profiles(args.profile, module)
    changes = changed_lines(args.base, args.head)
    if args.only:
        changes = {path: lines for path, lines in changes.items() if under(path, args.only)}

    covered = executable = 0
    uncovered: list[str] = []
    excluded: list[tuple[str, str, int]] = []
    unmeasured: list[tuple[str, int]] = []
    tests = 0

    for path in sorted(changes):
        lines = changes[path]
        if path.endswith("_test.go"):
            tests += 1
            continue
        if "/testdata/" in f"/{path}":
            excluded.append((path, "testdata", len(lines)))
            continue
        file_blocks = blocks.get(path)
        if file_blocks is None:
            try:
                text = (ROOT / path).read_text(encoding="utf-8", errors="replace")
            except FileNotFoundError:
                text = ""
            if GENERATED.search(text):
                excluded.append((path, "generated", len(lines)))
            elif under(path, args.measured_elsewhere):
                excluded.append((path, "elsewhere", len(lines)))
            elif os.path.dirname(path) in packages:
                reason = "build-tagged" if BUILD_TAG.search(text) else "no-statements"
                excluded.append((path, reason, len(lines)))
            elif BUILD_TAG.search(text):
                excluded.append((path, "build-tagged", len(lines)))
            else:
                unmeasured.append((path, len(lines)))
            continue
        for line in sorted(lines):
            spans = [count for start, end, count in file_blocks if start <= line <= end]
            if not spans:
                continue  # declarations, comments, braces: not executable
            executable += 1
            if any(count > 0 for count in spans):
                covered += 1
            else:
                uncovered.append(f"{path}:{line}")

    print(f"patch coverage: base {args.base}, profiles {', '.join(args.profile)}")
    print(f"  changed non-test Go files: {len(changes) - tests} (plus {tests} test files, not measured)")
    for path, reason, n in excluded:
        print(f"  EXCLUDED {reason:13} {path} ({n} changed lines)")
    for path, n in unmeasured:
        print(f"  UNMEASURED            {path} ({n} changed lines): its package has no coverage data")
    for loc in uncovered[: args.max_print]:
        print(f"  UNCOVERED {loc}")
    if len(uncovered) > args.max_print:
        print(f"  ... {len(uncovered) - args.max_print} more uncovered lines")

    failed = False
    if executable == 0:
        print("  no changed executable lines with coverage data; nothing to gate")
    else:
        pct = 100.0 * covered / executable
        print(f"  covered {covered}/{executable} changed executable lines = {pct:.1f}% (threshold {args.threshold:.1f}%)")
        if pct + 1e-9 < args.threshold:
            print(f"FAIL: patch coverage {pct:.1f}% is below {args.threshold:.1f}%")
            failed = True
    if unmeasured and not args.allow_unmeasured:
        print("FAIL: changed files in packages without coverage data; test them in this job, "
              "or pass --measured-elsewhere DIR when another job measures them")
        failed = True
    if not failed:
        print("OK")
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main())
