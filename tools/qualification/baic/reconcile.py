#!/usr/bin/env python3
"""Compare one isolated PAYG cohort to aggregate billing evidence, offline.

An operator must independently normalize SKUs and establish isolation and export
completeness. This program never manufactures per-attempt provider charges.
"""
from __future__ import annotations

import argparse
from datetime import datetime
import json
from pathlib import Path
import sys

sys.path.insert(0, str(Path(__file__).resolve().parent.parent))
import compare_billing as billing

METERS = {"uncached_input_tokens", "cached_tokens", "output_tokens", "thought_tokens"}
FIELDS = {
    "project", "location", "start_utc", "end_utc", "tenant_id", "model_version",
    "isolated_payg", "complete", "basis", "evidence_ref", "sku_ids",
    "attempt_count", "token_totals", "cost_at_list_micros",
}


def required_text(value):
    value = billing.text(value)
    if value != value.strip():
        raise ValueError("leading or trailing whitespace in evidence")
    return value


def load_batch(path: Path):
    with path.open("rb") as stream:
        raw = stream.read(billing.MAX_LINE_BYTES + 1)
    if len(raw) > billing.MAX_LINE_BYTES:
        raise ValueError("oversized batch")
    return json.loads(raw, object_pairs_hook=billing.unique_object,
                      parse_float=billing.forbidden_number, parse_constant=billing.forbidden_number)


def reconcile(attempts, batch):
    if not isinstance(batch, dict) or set(batch) != FIELDS:
        raise ValueError("invalid batch fields")
    for field in ("project", "location", "tenant_id", "model_version", "evidence_ref"):
        required_text(batch[field])
    start, end = (datetime.fromisoformat(required_text(batch[k]).replace("Z", "+00:00"))
                  for k in ("start_utc", "end_utc"))
    if any(x.utcoffset() is None or x.utcoffset().total_seconds() != 0 for x in (start, end)) or end <= start:
        raise ValueError("positive UTC interval required")
    if batch["isolated_payg"] is not True or batch["complete"] is not True or batch["basis"] != "USD_list_before_credits":
        raise ValueError("unqualified cohort; need isolated PAYG and reviewed complete list-price evidence")
    skus = batch["sku_ids"]
    if not isinstance(skus, list) or not skus or len(skus) > 128 or len(set(map(required_text, skus))) != len(skus):
        raise ValueError("unique reviewed SKU IDs required")
    reported = batch["token_totals"]
    if not isinstance(reported, dict) or set(reported) != METERS:
        raise ValueError("exact four billable meter totals required")
    reported = {k: billing.integer(v) for k, v in reported.items()}
    provider_micros = billing.integer(batch["cost_at_list_micros"])
    n = billing.integer(batch["attempt_count"], billing.MAX_RECORDS)
    if not n or not attempts:
        raise ValueError("nonempty cohort required")
    totals = dict.fromkeys(METERS, 0)
    local_micros = 0
    debits = {}
    for record in attempts.values():
        if (record["tenant_id"], record["model_version"]) != (batch["tenant_id"], batch["model_version"]):
            raise ValueError("mixed tenant or price revision")
        required_text(record.get("evidence_ref"))
        required_text(record.get("attempt_id"))
        cs = record["counters"]
        if set(cs) != METERS | {"requests"} or cs["requests"] != 1 or not sum(cs[k] for k in METERS):
            raise ValueError("settled generation with complete disjoint counters required")
        money = record["money"]
        if set(money) != {"USD"} or money["USD"]["scale"] != 6 or money["USD"]["amount"] <= 0:
            raise ValueError("USD micro-unit gross list accounting required")
        amount = money["USD"]["amount"]
        vector = tuple(cs[k] for k in sorted(METERS))
        if debits.setdefault(vector, amount) != amount:
            raise ValueError("identical usage has different costs at one price revision")
        for k in METERS:
            totals[k] = billing.integer(totals[k] + cs[k])
        local_micros = billing.integer(local_micros + amount)
    # Each local charge is ceiled once; normalized provider list total is
    # ceiled once after summation. Under identical rates/counters, the local
    # total minus provider total lies in [0, attempt_count - 1].
    delta = local_micros - provider_micros
    differences = []
    if n != len(attempts):
        differences.append("attempt_count")
    if totals != reported:
        differences.append("token_totals")
    if not 0 <= delta <= len(attempts) - 1:
        differences.append("gross_list_cost_outside_rounding_envelope")
    return {
        "mode": "aggregate_comparison_not_invoice_or_cap_certification",
        "matched": not differences, "differences": differences,
        "quota_attempts": len(attempts), "provider_attempts": n,
        "local_token_totals": totals, "provider_token_totals": reported,
        "local_gross_micros": local_micros, "provider_list_micros": provider_micros,
        "local_minus_provider_micros": delta,
        "per_call_rounding_envelope_micros": [0, len(attempts) - 1],
    }


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--quota", required=True, type=Path)
    parser.add_argument("--batch", required=True, type=Path)
    args = parser.parse_args(argv)
    try:
        report = reconcile(billing.load(args.quota), load_batch(args.batch))
    except (OSError, UnicodeError, ValueError, TypeError, KeyError, OverflowError, RecursionError):
        print(json.dumps({"matched": False, "error": "invalid_evidence"}))
        return 2
    print(json.dumps(report, sort_keys=True))
    return 0 if report["matched"] else 1


if __name__ == "__main__":
    sys.exit(main())
