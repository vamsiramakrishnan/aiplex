"""Review production Go packages and optionally exercise the scheduler contract."""

import json
import re
import subprocess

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
    found: list[Finding] = []
    lines = [s for s in output.splitlines() if not s.startswith("go: downloading ")]
    if code == 0 and len(lines) == 1 and re.fullmatch(r"plexlint: checked [1-9]\d* production packages", lines[0]):
        return []
    complete = False
    for line in lines:
        match = re.fullmatch(r"(.+\.go):(\d+):(\d+): ([A-Z]+\d{3}) (.+)", line)
        if match:
            path, row, col, rule, message = match.groups()
            found.append(Finding(rule, path, int(row), message, GUIDANCE[rule], int(col)))
        elif re.fullmatch(r"plexlint: [1-9]\d* findings in [1-9]\d* packages", line):
            complete = line.split()[1] == str(len(found))
    if not complete or not found or code != 1:
        raise RuntimeError("Run bash tools/plexlint/check.sh to diagnose incomplete analysis")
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
