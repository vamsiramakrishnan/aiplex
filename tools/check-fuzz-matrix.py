#!/usr/bin/env python3
"""Fail when a Go fuzz target is not scheduled in .github/workflows/fuzz.yml.

Seeds of an unscheduled target still run as unit tests, so nothing signals
that it never fuzzes. This keeps the nightly matrix and the code in step.
"""

from pathlib import Path
import re
import sys

ROOT = Path(__file__).resolve().parent.parent
FUZZ = re.compile(r"^func (Fuzz\w+)\(\w+ \*testing\.F\)", re.M)
SKIP = {"node_modules", "vendor", ".git", "testdata"}


def declared():
    found = set()
    for path in ROOT.rglob("*_test.go"):
        parts = path.relative_to(ROOT).parts
        # Hidden directories hold tool state such as .claude/worktrees, which
        # Go ignores as well; they are not part of the module.
        if SKIP & set(parts) or any(part.startswith((".", "_")) for part in parts[:-1]):
            continue
        for name in FUZZ.findall(path.read_text(encoding="utf-8")):
            found.add(("./" + str(path.parent.relative_to(ROOT)), name))
    return found


ENTRY = re.compile(r"^\s*- package: (\S+)\n\s+target: (\w+)$", re.M)


def scheduled():
    # Standard library only, so it runs in any CI job without a venv.
    return set(ENTRY.findall((ROOT / ".github/workflows/fuzz.yml").read_text()))


def main():
    code, matrix = declared(), scheduled()
    missing, stale = sorted(code - matrix), sorted(matrix - code)
    for package, target in missing:
        print(f"{package} {target}: not in the fuzz.yml matrix")
    for package, target in stale:
        print(f"{package} {target}: in fuzz.yml but not declared")
    if missing or stale:
        sys.exit(1)
    print(f"All {len(code)} fuzz targets are scheduled.")


if __name__ == "__main__":
    main()
