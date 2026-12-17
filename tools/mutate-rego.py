#!/usr/bin/env python3
"""Operator mutation testing for the Rego scope policy.

Applies one operator mutation at a time to policies/aiplex_authz.rego, copies
the policies directory (tests and data included) into a temporary directory,
and runs `opa test` on the copy. A mutant is:

  killed       `opa check` accepts it and `opa test` fails
  survived     `opa check` accepts it and every test still passes
  not viable   `opa check` rejects it (a syntax or type error, not a test gap)

Every survivor must be listed in tools/mutate-rego-allowlist.json with a
one-line reason why it is equivalent to the original policy. The run fails on
an unlisted survivor, and also on an allowlist entry that no longer survives
(so the allowlist only shrinks or stays honest).

Operators:
  eq-neq        `==` <-> `!=`
  cmp-boundary  `<` <-> `<=`, `>` <-> `>=`
  bool          `true` <-> `false`
  drop-not      remove one `not `
  drop-line     delete one line of a rule body
  swap-claim    swap two of the "cert"/"iss"/"aud"/"time" constraint keys

Mutant IDs do not use line numbers, so they survive unrelated edits: an ID is
`<operator>|<rule head>|<original line, stripped>|<mutated line, stripped>`,
with `#<n>` appended when the same text occurs more than once in a rule.

Usage: python3 -B tools/mutate-rego.py [--opa PATH] [--jobs N] [--list]
"""

import argparse
from concurrent.futures import ThreadPoolExecutor
from dataclasses import dataclass
import itertools
import json
import os
from pathlib import Path
import re
import shutil
import subprocess
import sys
import tempfile

ROOT = Path(__file__).resolve().parent.parent
POLICY_DIR = ROOT / "policies"
POLICY = POLICY_DIR / "aiplex_authz.rego"
ALLOWLIST = ROOT / "tools" / "mutate-rego-allowlist.json"
CLAIM_KEYS = ("cert", "iss", "aud", "time")


@dataclass(frozen=True)
class Mutant:
    id: str
    operator: str
    line: int  # 1-based, for the report only
    text: str  # the whole mutated policy


def code_part(line):
    """Return the part of a line before a comment, ignoring # inside strings."""
    in_str = False
    escaped = False
    for i, ch in enumerate(line):
        if escaped:
            escaped = False
            continue
        if ch == "\\" and in_str:
            escaped = True
            continue
        if ch == '"':
            in_str = not in_str
        elif ch == "#" and not in_str:
            return line[:i]
    return line


def string_spans(code):
    """Spans of double-quoted string literals in one line of code."""
    spans, start, escaped = [], None, False
    for i, ch in enumerate(code):
        if start is not None and escaped:
            escaped = False
            continue
        if start is not None and ch == "\\":
            escaped = True
            continue
        if ch == '"':
            if start is None:
                start = i
            else:
                spans.append((start, i + 1))
                start = None
    return spans


def outside_strings(code, pos):
    return all(not (a <= pos < b) for a, b in string_spans(code))


def rule_heads(lines):
    """Map each line index to the head of the rule that contains it."""
    heads, current, depth = [], "<top>", 0
    for line in lines:
        code = code_part(line)
        if depth == 0 and code.strip():
            current = code.strip().rstrip("{").strip() or current
        heads.append(current)
        stripped = "".join(
            ch for i, ch in enumerate(code) if outside_strings(code, i)
        )
        depth += stripped.count("{") + stripped.count("(") + stripped.count("[")
        depth -= stripped.count("}") + stripped.count(")") + stripped.count("]")
        depth = max(depth, 0)
    return heads


def body_lines(lines):
    """Indices of lines that sit inside a rule body (brace depth >= 1)."""
    out, depth = [], 0
    for idx, line in enumerate(lines):
        code = code_part(line)
        stripped = "".join(
            ch for i, ch in enumerate(code) if outside_strings(code, i)
        )
        opens = stripped.count("{") + stripped.count("(") + stripped.count("[")
        closes = stripped.count("}") + stripped.count(")") + stripped.count("]")
        content = code.strip()
        if depth >= 1 and content and content not in {"}", "]", ")", "},", "],", "),"}:
            out.append(idx)
        depth = max(depth + opens - closes, 0)
    return out


TOKEN_SWAPS = (
    ("eq-neq", re.compile(r"(?<![=!<>:])==(?!=)"), "!="),
    ("eq-neq", re.compile(r"!="), "=="),
    ("cmp-boundary", re.compile(r"<=|>="), None),
    ("cmp-boundary", re.compile(r"(?<![-=<])<(?![=-])|(?<![-=>])>(?!=)"), None),
    ("bool", re.compile(r"\btrue\b"), "false"),
    ("bool", re.compile(r"\bfalse\b"), "true"),
    ("drop-not", re.compile(r"\bnot\s+"), ""),
)
BOUNDARY = {"<=": "<", ">=": ">", "<": "<=", ">": ">="}


def generate(source):
    lines = source.split("\n")
    heads = rule_heads(lines)
    raw = []  # (operator, line index, new line or None for deletion)

    for idx, line in enumerate(lines):
        code = code_part(line)
        for op, pattern, replacement in TOKEN_SWAPS:
            for m in pattern.finditer(code):
                if not outside_strings(code, m.start()):
                    continue
                new = replacement if replacement is not None else BOUNDARY[m.group(0)]
                raw.append((op, idx, line[: m.start()] + new + line[m.end():]))

    for idx in body_lines(lines):
        raw.append(("drop-line", idx, None))

    present = {}
    for idx, line in enumerate(lines):
        for key in CLAIM_KEYS:
            if re.search(r'^\s*"%s"\s*:' % key, line):
                present[key] = idx
    for a, b in itertools.combinations(sorted(present, key=CLAIM_KEYS.index), 2):
        ia, ib = present[a], present[b]
        new = list(lines)
        new[ia] = lines[ia].replace('"%s"' % a, '"%s"' % b, 1)
        new[ib] = lines[ib].replace('"%s"' % b, '"%s"' % a, 1)
        ident = f"swap-claim|{heads[ia]}|{a}<->{b}"
        raw.append(("swap-claim", ia, (ident, "\n".join(new))))

    mutants, seen = [], {}
    for op, idx, new in raw:
        if op == "swap-claim":
            ident, text = new
        else:
            mutated = list(lines)
            if new is None:
                del mutated[idx]
                after = "<deleted>"
            else:
                mutated[idx] = new
                after = new.strip()
            text = "\n".join(mutated)
            ident = f"{op}|{heads[idx]}|{lines[idx].strip()}|{after}"
        seen[ident] = seen.get(ident, 0) + 1
        if seen[ident] > 1:
            ident = f"{ident}#{seen[ident]}"
        mutants.append(Mutant(ident, op, idx + 1, text))
    return mutants


def run(cmd, cwd=None):
    return subprocess.run(cmd, cwd=cwd, capture_output=True, text=True, timeout=120)


def evaluate(opa, mutant):
    with tempfile.TemporaryDirectory(prefix="rego-mutant-") as tmp:
        dest = Path(tmp) / "policies"
        shutil.copytree(POLICY_DIR, dest)
        (dest / POLICY.name).write_text(mutant.text, encoding="utf-8")
        check = run([opa, "check", str(dest)])
        if check.returncode != 0:
            return "not viable"
        test = run([opa, "test", str(dest)])
        return "killed" if test.returncode != 0 else "survived"


def load_allowlist():
    if not ALLOWLIST.exists():
        return {}
    entries = json.loads(ALLOWLIST.read_text(encoding="utf-8"))
    out = {}
    for entry in entries:
        reason = entry.get("reason", "").strip()
        if not reason:
            raise SystemExit(f"allowlist entry {entry.get('id')!r} has no reason")
        out[entry["id"]] = reason
    return out


def main():
    parser = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    parser.add_argument("--opa", default=os.environ.get("OPA", shutil.which("opa") or "opa"))
    parser.add_argument("--jobs", type=int, default=os.cpu_count() or 2)
    parser.add_argument("--list", action="store_true", help="print the mutants and exit")
    parser.add_argument("-v", "--verbose", action="store_true", help="print every mutant's status")
    args = parser.parse_args()

    source = POLICY.read_text(encoding="utf-8")
    mutants = generate(source)
    if args.list:
        for m in mutants:
            print(f"{m.line:4d} {m.id}")
        print(f"{len(mutants)} mutants")
        return 0

    # The unmutated copy must pass, or every mutant would look killed.
    if evaluate(args.opa, Mutant("original", "none", 0, source)) != "survived":
        print(run([args.opa, "test", str(POLICY_DIR)]).stdout)
        print("opa check or opa test fails on the unmutated policy; fix that first")
        return 1

    allow = load_allowlist()
    with ThreadPoolExecutor(max_workers=max(args.jobs, 1)) as pool:
        results = list(pool.map(lambda m: (m, evaluate(args.opa, m)), mutants))

    counts = {"killed": 0, "survived": 0, "not viable": 0}
    failures, allowed = [], set()
    for mutant, status in results:
        counts[status] += 1
        if args.verbose:
            print(f"{status:<11} line {mutant.line}: {mutant.id}")
        if status != "survived":
            continue
        if mutant.id in allow:
            allowed.add(mutant.id)
            print(f"equivalent  line {mutant.line}: {mutant.id}\n            ({allow[mutant.id]})")
            continue
        failures.append(f"SURVIVED    line {mutant.line}: {mutant.id}")

    ids = {m.id for m in mutants}
    for ident in sorted(set(allow) - allowed):
        state = "is killed now" if ident in ids else "no longer exists"
        failures.append(f"STALE       allowlist entry {ident!r} {state}; remove it")

    viable = counts["killed"] + counts["survived"]
    score = 100.0 * counts["killed"] / viable if viable else 0.0
    print(
        f"{len(mutants)} mutants: {counts['killed']} killed, {counts['survived']} survived "
        f"({len(allowed)} allowlisted as equivalent), {counts['not viable']} not viable; "
        f"score {score:.1f}%"
    )
    for line in failures:
        print(line)
    return 1 if failures else 0


if __name__ == "__main__":
    sys.exit(main())
