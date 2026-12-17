#!/usr/bin/env python3
"""Ratchet operator-based Go mutation scores (gremlins) per package.

tools/mutation-baseline.json lists the packages, the files left out of each
(with the reason), and the efficacy each last reached: killed / (killed +
lived), in percent. Mutants that time out, fail to build or are not covered by
any test are reported but are not part of the score.

  python3 -B tools/mutation-ratchet.py                 # run every package, fail below baseline
  python3 -B tools/mutation-ratchet.py --package ./pkg/budgets
  python3 -B tools/mutation-ratchet.py --update        # raise baselines that improved
  python3 -B tools/mutation-ratchet.py --report-only out/  # gremlins JSON already in out/

A package fails when its efficacy drops more than `tolerance` points below its
baseline. The tolerance absorbs mutants whose verdict depends on timing (a
mutant that slows a test into a timeout one night and is killed the next);
it is recorded in the baseline file, not hidden here. --update only ever
raises a baseline; lowering one is a reviewed edit of the JSON file.

gremlins is installed with the version pinned in the baseline file:
  go install github.com/go-gremlins/gremlins/cmd/gremlins@<version>
"""

import argparse
import json
import os
from pathlib import Path
import shutil
import subprocess
import sys
import time

ROOT = Path(__file__).resolve().parent.parent
BASELINE = ROOT / "tools" / "mutation-baseline.json"


def slug(package):
    return package.strip("./").replace("/", "_")


def efficacy(report):
    killed, lived = report["mutants_killed"], report["mutants_lived"]
    return 100.0 * killed / (killed + lived) if killed + lived else 0.0


def lived_mutants(report):
    for f in report.get("files", []):
        for m in f.get("mutations", []):
            if m.get("status") == "LIVED":
                yield m


def run_gremlins(gremlins, package, spec, out, workers):
    cmd = [gremlins, "unleash", "--test-selection", "--workers", str(workers), "-o", str(out)]
    for pattern in spec.get("exclude_files", {}):
        cmd += ["-E", pattern]
    cmd.append(package)
    print("+", " ".join(cmd), flush=True)
    started = time.monotonic()
    proc = subprocess.run(cmd, cwd=ROOT, capture_output=True, text=True)
    elapsed = time.monotonic() - started
    if proc.returncode not in (0, 10, 11, 12) or not out.exists():
        print(proc.stdout[-4000:] + proc.stderr[-4000:])
        raise SystemExit(f"{package}: gremlins exited {proc.returncode}")
    return elapsed


def main():
    parser = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    parser.add_argument("--package", action="append", help="run only this package (repeatable)")
    parser.add_argument("--update", action="store_true", help="raise baselines that improved")
    parser.add_argument("--report-only", metavar="DIR", help="read <slug>.json reports from DIR instead of running gremlins")
    parser.add_argument("--out", default=os.environ.get("RUNNER_TEMP", "/tmp") + "/mutation", help="where gremlins writes its JSON")
    parser.add_argument("--gremlins", default=shutil.which("gremlins") or "gremlins")
    parser.add_argument("--workers", type=int, default=max((os.cpu_count() or 2) // 2, 1))
    args = parser.parse_args()

    baseline = json.loads(BASELINE.read_text(encoding="utf-8"))
    tolerance = float(baseline["tolerance"])
    packages = baseline["packages"]
    selected = args.package or list(packages)
    unknown = [p for p in selected if p not in packages]
    if unknown:
        raise SystemExit(f"not in {BASELINE.name}: {', '.join(unknown)}")

    out_dir = Path(args.report_only or args.out)
    out_dir.mkdir(parents=True, exist_ok=True)
    failures, changed = [], False
    for package in selected:
        spec = packages[package]
        out = out_dir / f"{slug(package)}.json"
        elapsed = None
        if not args.report_only:
            out.unlink(missing_ok=True)
            elapsed = run_gremlins(args.gremlins, package, spec, out, args.workers)
        report = json.loads(out.read_text(encoding="utf-8"))
        score = efficacy(report)
        # A null efficacy means no baseline has been recorded yet: the run is
        # reported but cannot fail until --update records one.
        base = None if spec["efficacy"] is None else float(spec["efficacy"])
        took = f", {elapsed / 60:.1f} min" if elapsed is not None else ""
        shown = "none recorded" if base is None else f"{base:.2f}%"
        print(
            f"{package}: efficacy {score:.2f}% (baseline {shown}), "
            f"killed {report['mutants_killed']}, lived {report['mutants_lived']}, "
            f"timed out {report['mutants_timed_out'] + report['mutants_run_timed_out']}, "
            f"not viable {report['mutants_not_viable']}, not covered {report['mutants_not_covered']}, "
            f"mutant coverage {report['mutations_coverage']:.2f}%{took}"
        )
        for m in lived_mutants(report):
            print(f"  LIVED {m['type']} {m['id'].split(':')[0]}:{m['line']}:{m['column']} ({m['function']})")
        if base is not None and score + tolerance < base:
            failures.append(f"{package}: efficacy {score:.2f}% is below the baseline {base:.2f}% (tolerance {tolerance})")
        elif args.update and (base is None or score > base):
            spec["efficacy"] = round(score, 2)
            spec["killed"], spec["lived"] = report["mutants_killed"], report["mutants_lived"]
            if elapsed is not None:
                spec["minutes"] = round(elapsed / 60, 1)
            changed = True

    if changed:
        BASELINE.write_text(json.dumps(baseline, indent=2) + "\n", encoding="utf-8")
        print(f"raised baselines in {BASELINE.relative_to(ROOT)}")
    for line in failures:
        print(line)
    return 1 if failures else 0


if __name__ == "__main__":
    sys.exit(main())
