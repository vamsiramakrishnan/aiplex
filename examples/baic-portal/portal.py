"""Apply a portal decision to a dedicated AIPlex request budget. Read only by default."""

import argparse
import json
import os
import re
from urllib.parse import urlsplit

from aiplex import AiplexError, Client

BUDGET = "baic-portal"
MEMBERS = {
    "access_points": ["agy"],
    "providers": ["google-businessaicode"],
    "model_prefixes": ["gemini-", "claude-"],
}


def adjustment(scope, generation, blocked):
    entry = {
        "id": f"portal-{generation}",
        "mode": "override_limit",
        "unit": "requests",
        "amount": "0",
        "reason": "Portal spend decision",
    }
    if not blocked:
        # Retain the generation and CAS history. Expired overrides have no effect.
        entry["expires_at"] = "1970-01-01T00:00:00Z"
    return {"target_kind": "budget", "target_id": BUDGET, "scope_key": scope, "entries": [entry]}


def state(record, tenant, scope):
    spec = dict(record.spec or {})
    if record.tenant_id != tenant or record.revision <= 0 or spec.pop("id", None) != record.id:
        raise ValueError("unexpected adjustment identity")
    entries = spec.get("entries")
    if not entries or len(entries) != 1:
        raise ValueError("refusing to replace unrelated adjustments")
    entry = dict(entries[0])
    entry.pop("created_at", None)  # The server serializes a zero timestamp on PUT.
    spec["entries"] = [entry]
    match = re.fullmatch(r"portal-([1-9][0-9]{0,18})", entry.get("id", ""))
    blocked = "expires_at" not in entry
    if not match or spec != adjustment(scope, int(match[1]), blocked):
        raise ValueError("foreign adjustment, target or scope")
    return int(match[1]), blocked


def switch(client, tenant, principal, generation, blocked, *, expected=None):
    """Omitting expected performs only GETs. Tenant is a guard, never a request parameter."""
    if (not principal or not principal.isprintable() or principal != principal.strip()
            or principal.startswith(("principal:", "actor:")) or any(c in principal for c in "*?[]")):
        raise ValueError("supply one verified, unprefixed principal ID")
    if type(generation) is not int or not 0 < generation < 10**19:
        raise ValueError("expected a positive portal generation of at most 19 digits")
    if type(blocked) is not bool or (expected is not None and (type(expected) is not int or expected < 0)):
        raise ValueError("expected a boolean decision and an optional nonnegative revision")
    budget = client.get_budget(BUDGET)
    b = budget.spec
    if (not tenant or budget.tenant_id != tenant or budget.id != BUDGET or b.id != BUDGET
            or b.partition != "per_principal" or b.override_group or b.windows
            or not b.limit or b.limit.unit != "requests" or not b.members
            or b.members.to_wire() != MEMBERS):
        raise ValueError("wrong tenant or budget configuration")
    scope = "principal:" + principal
    records = client.list_budget_adjustments(BUDGET, scope_key=scope)
    revision, current, held = 0, 0, False
    if records:
        record, = records
        current, held = state(record, tenant, scope)
        revision = record.revision
    if (generation, blocked) == (current, held):
        return {"result": "unchanged", "revision": revision}
    if (blocked and generation <= current) or (not blocked and generation != current):
        raise ValueError("stale block or release for a different hold")
    if expected is None:
        return {"result": "would block" if blocked else "would release", "revision": revision}
    if expected != revision:
        raise ValueError("revision changed, reconcile with the portal")
    saved = client.put_budget_adjustment(BUDGET, adjustment(scope, generation, blocked), revision=expected)
    if saved.revision <= revision or state(saved, tenant, scope) != (generation, blocked):
        raise ValueError("unexpected write receipt, reconcile before retrying")
    return {"result": "saved", "revision": saved.revision}


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__, allow_abbrev=False)
    parser.add_argument("action", choices=("block", "release"))
    parser.add_argument("principal")
    parser.add_argument("generation", type=int)
    parser.add_argument("--apply-at-revision", type=int, help="omit for dry run, 0 for creation")
    args = parser.parse_args()
    url = urlsplit(os.environ.get("AIPLEX_URL", ""))
    if url.scheme != "https" or not url.hostname or url.username or url.password:
        parser.error("set AIPLEX_URL to the approved HTTPS endpoint")
    try:
        with Client() as api:
            print(json.dumps(switch(api, os.environ.get("PORTAL_TENANT", ""), args.principal,
                                    args.generation, args.action == "block", expected=args.apply_at_revision)))
    except AiplexError as exc:
        parser.error(f"AIPlex {exc.status_code} {exc.code}. Reconcile the decision before retrying.")
    except ValueError as exc:
        parser.error(str(exc))
