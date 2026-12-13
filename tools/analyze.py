"""Review production Go packages and optionally exercise the scheduler contract."""

import json
import re
import subprocess
from itertools import dropwhile

from analysis_core import ROOT, Check, Finding, parser, review

GUIDANCE = {
    "TENANT001": "Use the authenticated tenant at this boundary, including through local aliases.",
    "STORE001": "Propagate persistence failures before returning success.",
    "QUOTA002": "Handle the accounting result before continuing or retrying.",
    "SANDBOX001": "Check the admission or state change result before scheduling work.",
    "SANDBOX002": "Read both fields from the same durable lease.",
}


def diagnostics(code: int, output: str) -> list[Finding]:
    """Require plexlint's final count. A partial scan or compiler error cannot pass."""
    download = re.compile(r"go: downloading \S+ \S+")
    lines = list(dropwhile(download.fullmatch, output.splitlines()))
    if code == 0 and len(lines) == 1 and re.fullmatch(r"plexlint: checked [1-9]\d* production packages", lines[0]):
        return []

    incomplete = "Run bash tools/plexlint/check.sh to diagnose incomplete analysis"
    if lines and lines[-1] == "exit status 1":  # go run adds this after plexlint exits.
        lines.pop()
    if code != 1 or len(lines) < 2:
        raise RuntimeError(incomplete)
    summary = lines.pop()
    if not re.fullmatch(rf"plexlint: {len(lines)} findings in [1-9]\d* packages", summary):
        raise RuntimeError(incomplete)

    found: list[Finding] = []
    for line in lines:
        match = re.fullmatch(r"(.+\.go):([1-9]\d*):([1-9]\d*): ([A-Z]+\d{3}) (.+)", line)
        if not match:
            raise RuntimeError(incomplete)
        path, row, col, rule, message = match.groups()
        if rule not in GUIDANCE:
            raise RuntimeError(incomplete)
        found.append(Finding(rule, path, int(row), message, GUIDANCE[rule], int(col)))
    return found


def plexlint() -> list[Finding]:
    result = subprocess.run(["bash", "tools/plexlint/check.sh"], cwd=ROOT, capture_output=True, text=True, timeout=600)
    return diagnostics(result.returncode, result.stderr)


def contract() -> list[Finding]:
    name = "TestSandboxSchedulerContract"
    command = ["go", "test", "-json", "-count=1", "./internal/apiserver", "-run", f"^{name}$"]
    result = subprocess.run(command, cwd=ROOT, capture_output=True, text=True, timeout=360)
    events = [json.loads(s) for s in result.stdout.splitlines()]
    actions = [e["Action"] for e in events if e.get("Test") == name and e["Action"] in ("pass", "fail", "skip")]
    if actions == ["pass"] and result.returncode == 0 and not any(e["Action"] in ("skip", "fail") for e in events):
        return []
    if actions != ["fail"] or result.returncode != 1:
        raise RuntimeError("Incomplete Go contract test")
    return [
        Finding(
            "CONTRACT002",
            "tools/qualification/sandbox_contract.json",
            1,
            "The local API failed the scheduler contract.",
            "Run go test ./internal/apiserver -run TestSandboxSchedulerContract -count=1 -v.",
            evidence="local-api",
        )
    ]


if __name__ == "__main__":
    args = parser().parse_args()
    checks: dict[str, Check] = {"plexlint": plexlint}
    if args.extended:
        checks["contract"] = contract
    raise SystemExit(review("aiplex", args, checks))
