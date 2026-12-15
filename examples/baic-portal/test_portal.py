"""Exercise the repository SDK against an offline, revision-checking HTTP fixture."""

import json
import unittest

import httpx
from aiplex import AiplexError, Client

from portal import switch


class PortalTests(unittest.TestCase):
    def setUp(self):
        self.budget = {
            "id": "baic-portal", "partition": "per_principal",
            "limit": {"unit": "requests", "amount": "10000"},
            "members": {"access_points": ["agy"], "providers": ["google-businessaicode"],
                        "model_prefixes": ["gemini-", "claude-"]},
        }
        self.records = {}
        self.writes = []
        self.race = None
        http = httpx.Client(transport=httpx.MockTransport(self.server))
        self.addCleanup(http.close)
        self.client = Client("https://example.invalid", "fixture", http_client=http)

    def server(self, req):
        base = "/api/v1/budgets/baic-portal"
        if req.url.path == base:
            self.assertEqual(req.method, "GET")
            return httpx.Response(200, json={"tenant_id": "eng", "id": "baic-portal",
                                             "spec": self.budget, "revision": 3})
        self.assertEqual(req.url.path, base + "/adjustments")
        if req.method == "GET":
            record = self.records.get(req.url.params["scope_key"])
            return httpx.Response(200, json=[record] if record else [])
        self.assertEqual(req.method, "PUT")
        spec = json.loads(req.content)
        key = spec["scope_key"]
        if self.race:
            race, self.race = self.race, None
            race()
        revision = self.records.get(key, {}).get("revision", 0)
        if req.headers["If-Match"] != str(revision):
            return httpx.Response(409, json={"error": "REVISION_CONFLICT"})
        self.writes.append(spec)
        spec["id"] = "fixture-id"
        spec["entries"][0]["created_at"] = "0001-01-01T00:00:00Z"
        self.records[key] = {"id": spec["id"], "tenant_id": "eng", "revision": revision + 1, "spec": spec}
        return httpx.Response(200, json=self.records[key])

    def decide(self, generation, block=True, expected=None, principal="corp:alex"):
        return switch(self.client, "eng", principal, generation, block, expected=expected)

    def test_unchanged_retries_never_write_or_reopen_a_released_hold(self):
        self.assertEqual(self.decide(1), {"result": "would block", "revision": 0})
        self.assertFalse(self.writes)
        self.assertEqual(self.decide(1, expected=0)["revision"], 1)
        self.assertEqual(self.decide(1, expected=0)["result"], "unchanged")
        entry = self.records["principal:corp:alex"]["spec"]["entries"][0]
        self.assertEqual((entry["mode"], entry["amount"], entry["unit"]), ("override_limit", "0", "requests"))
        self.assertNotIn("expires_at", entry)
        self.assertEqual(self.decide(1, False, 1)["revision"], 2)
        entry = self.records["principal:corp:alex"]["spec"]["entries"][0]
        self.assertEqual(entry["expires_at"], "1970-01-01T00:00:00Z")
        self.assertEqual(self.decide(1, False, 1)["result"], "unchanged")
        with self.assertRaises(ValueError):
            self.decide(1, expected=2)
        self.assertEqual(len(self.writes), 2)

    def test_release_keeps_other_principal_blocked(self):
        self.decide(1, expected=0)
        self.decide(1, expected=0, principal="corp:bea")
        self.decide(1, False, 1)
        self.assertEqual(self.decide(1, principal="corp:bea"), {"result": "unchanged", "revision": 1})
        self.assertEqual(self.decide(2), {"result": "would block", "revision": 2})

    def test_release_racing_a_new_hold_is_rejected_by_if_match(self):
        self.decide(1, expected=0)
        self.race = lambda: self.decide(2, expected=1)
        with self.assertRaises(AiplexError):
            self.decide(1, False, 1)
        for generation, revision in [(1, 2), (2, 1)]:
            with self.assertRaises(ValueError):
                self.decide(generation, False, revision)
        self.assertEqual(self.decide(2)["result"], "unchanged")
        self.assertEqual(len(self.writes), 2)

    def test_foreign_entries_and_identity_mismatch_are_never_overwritten(self):
        self.decide(1, expected=0)
        record = self.records["principal:corp:alex"]
        record["spec"]["entries"].append({"id": "other", "mode": "top_up", "amount": "3"})
        with self.assertRaises(ValueError):
            self.decide(1, False, 1)
        record["spec"]["entries"].pop()
        record["spec"]["scope_key"] = "principal:corp:bea"
        with self.assertRaises(ValueError):
            self.decide(1, False, 1)
        self.assertEqual(len(self.writes), 1)

    def test_refuse_ambiguous_principals_and_misconfigured_budgets(self):
        for principal in ("", "actor:user", "principal:", "corp:*", " alice"):
            with self.assertRaises(ValueError):
                self.decide(1, expected=0, principal=principal)
        with self.assertRaises(ValueError):
            switch(self.client, "other", "alice", 1, True, expected=0)
        with self.assertRaises(ValueError):
            self.decide(1, None, 0)
        self.budget["members"]["providers"] = ["wrong-provider"]
        with self.assertRaises(ValueError):
            self.decide(1, expected=0)
        self.budget["members"]["providers"] = ["google-businessaicode"]
        self.budget["partition"] = "shared"
        with self.assertRaises(ValueError):
            self.decide(1, expected=0)
        self.assertFalse(self.writes)


if __name__ == "__main__":
    unittest.main()
