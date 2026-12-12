"""Accelerate local feedback only. CI always runs the full Go suite."""
import argparse
from collections import defaultdict
import json
from pathlib import Path
import subprocess

ROOT = Path(__file__).resolve().parents[2]
ALL = ["./..."]
FIELDS = "Dir,ImportPath,GoFiles,CgoFiles,TestGoFiles,XTestGoFiles,Imports,TestImports,XTestImports"


def select(paths, packages):
    owners, reverse = {}, defaultdict(set)
    for package in packages:
        name = package["ImportPath"]
        folder = Path(package["Dir"]).relative_to(ROOT)
        for field in ("GoFiles", "CgoFiles", "TestGoFiles", "XTestGoFiles"):
            for file in package.get(field, ()):
                owners[str(folder / file)] = name
        for field in ("Imports", "TestImports", "XTestImports"):
            for dep in package.get(field, ()):
                reverse[dep].add(name)
    # Treat removed files, inactive build tags and other inputs conservatively.
    if not paths or not set(paths) <= owners.keys():
        return ALL
    targets = {owners[path] for path in paths}
    pending = [owners[p] for p in paths if not p.endswith("_test.go")]
    seen = set()
    while pending:
        name = pending.pop()
        if name not in seen:
            seen.add(name)
            targets.update(reverse[name])
            pending.extend(reverse[name])
    return sorted(targets)


def changes(base):
    def names(*args):
        raw = subprocess.check_output(["git", *args], cwd=ROOT)
        return set(raw.decode().split("\0")) - {""}

    revision = subprocess.check_output(["git", "rev-parse", "--verify", "--end-of-options",
                                        base + "^{commit}"], cwd=ROOT, text=True).strip()
    return names("diff", "--name-only", "-z", "--no-renames", revision, "--") | names(
        "ls-files", "--others", "--exclude-standard", "-z")


def packages():
    raw = subprocess.check_output(["go", "list", "-mod=readonly", "-json=" + FIELDS, "./..."],
                                  cwd=ROOT, text=True)
    decoder = json.JSONDecoder()
    offset = 0
    while offset < len(raw):
        package, offset = decoder.raw_decode(raw, offset)
        yield package
        while offset < len(raw) and raw[offset].isspace():
            offset += 1


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--base", default="HEAD")
    parser.add_argument("--list", action="store_true")
    args = parser.parse_args()
    paths = changes(args.base)
    targets = select(paths, packages())
    print("Go test selection", *targets, flush=True)
    if not args.list:
        subprocess.run(["go", "test", "-mod=readonly", *targets], cwd=ROOT, check=True)
        if any(p.startswith("tests/e2e/") for p in paths):
            subprocess.run(["go", "test", "-mod=readonly", "-tags=e2e", "-count=1", "./tests/e2e"],
                           cwd=ROOT, check=True)


if __name__ == "__main__":
    main()
