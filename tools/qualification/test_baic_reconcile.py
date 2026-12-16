import copy
import json
from pathlib import Path
import tempfile
import unittest

from baic import reconcile


class ReconcileTests(unittest.TestCase):
    def setUp(self):
        self.batch = {
            "project": "fixture", "location": "global", "start_utc": "2026-12-15T00:00:00Z",
            "end_utc": "2026-12-15T01:00:00Z", "tenant_id": "tenant", "model_version": "local-v1",
            "isolated_payg": True, "complete": True, "basis": "USD_list_before_credits",
            "evidence_ref": "synthetic-export", "sku_ids": ["synthetic-input", "synthetic-output"],
            "attempt_count": 2,
            "token_totals": {"uncached_input_tokens": 2, "cached_tokens": 0, "output_tokens": 0, "thought_tokens": 0},
            "cost_at_list_micros": 3,
        }
        self.records = {}
        for i in range(2):
            row = {"tenant_id": "tenant", "attempt_id": str(i), "model_version": "local-v1",
                   "evidence_ref": "synthetic-attempt", "counters": {"requests": 1, "uncached_input_tokens": 1,
                   "cached_tokens": 0, "output_tokens": 0, "thought_tokens": 0},
                   "money": {"USD": {"scale": 6, "amount": 2}}}
            self.records[("tenant", str(i))] = row

    def test_rounding(self):
        # Two 1.25 micro-dollar calls each ceil to 2; aggregate ceils to 3.
        self.assertTrue(reconcile.reconcile(self.records, self.batch)["matched"])
        for cost in (2, 5):
            with self.subTest(cost=cost):
                modified = dict(self.batch, cost_at_list_micros=cost)
                self.assertFalse(reconcile.reconcile(self.records, modified)["matched"])

    def test_incomplete_and_mixed_basis_fail(self):
        for key, value in (("complete", False), ("isolated_payg", False), ("basis", "net"),
                           ("start_utc", "2026-12-15T00:00:00"), ("sku_ids", [])):
            with self.subTest(key=key), self.assertRaises(ValueError):
                reconcile.reconcile(self.records, dict(self.batch, **{key: value}))

    def test_missing_attempt_and_counter_drift(self):
        self.assertFalse(reconcile.reconcile(dict(list(self.records.items())[:1]), self.batch)["matched"])
        modified = copy.deepcopy(self.batch)
        modified["token_totals"]["thought_tokens"] = 1
        self.assertFalse(reconcile.reconcile(self.records, modified)["matched"])

    def test_missing_and_changed_revision(self):
        modified = copy.deepcopy(self.records)
        next(iter(modified.values()))["model_version"] = "other"
        with self.assertRaises(ValueError):
            reconcile.reconcile(modified, self.batch)
        modified = copy.deepcopy(self.records)
        del next(iter(modified.values()))["counters"]["thought_tokens"]
        with self.assertRaises(ValueError):
            reconcile.reconcile(modified, self.batch)

    def test_zero_charge_not_a_complete_payg_record(self):
        modified = copy.deepcopy(self.records)
        next(iter(modified.values()))["money"]["USD"]["amount"] = 0
        with self.assertRaises(ValueError):
            reconcile.reconcile(modified, self.batch)

    def test_identical_usage_at_one_price_cannot_have_different_debits(self):
        modified = copy.deepcopy(self.records)
        for row, amount in zip(modified.values(), (1, 3)):
            row["money"]["USD"]["amount"] = amount
        with self.assertRaises(ValueError):
            reconcile.reconcile(modified, self.batch)

    def test_blank_references(self):
        for field, value in (("project", "   "), ("evidence_ref", " "), ("sku_ids", ["  "])):
            with self.subTest(field=field), self.assertRaises(ValueError):
                reconcile.reconcile(self.records, dict(self.batch, **{field: value}))
        next(iter(self.records.values()))["evidence_ref"] = " "
        with self.assertRaises(ValueError):
            reconcile.reconcile(self.records, self.batch)

    def test_synthetic_files(self):
        fixtures = Path(__file__).parent / "baic" / "fixtures"
        attempts = reconcile.billing.load(fixtures / "attempts.jsonl")
        batch = reconcile.load_batch(fixtures / "batch.json")
        result = reconcile.reconcile(attempts, batch)
        self.assertTrue(result["matched"])
        self.assertEqual(result["local_minus_provider_micros"], 1)

    def test_duplicate_and_float_evidence(self):
        for raw in ('{"complete":true,"complete":false}', '{"cost_at_list_micros":3.0}'):
            with self.subTest(raw=raw), tempfile.TemporaryDirectory() as d:
                p = Path(d) / "batch.json"
                p.write_text(raw)
                with self.assertRaises(ValueError):
                    reconcile.load_batch(p)


if __name__ == "__main__":
    unittest.main()
