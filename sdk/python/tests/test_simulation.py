import json
from pathlib import Path
from unittest import IsolatedAsyncioTestCase

import httpx

from aiplex import AiplexError, AsyncClient, Client, Simulation


FIXTURE = json.loads((Path(__file__).resolve().parents[3] / "schemas/control-plane/testdata/simulation.json").read_text())
MODEL = FIXTURE["model"]
DRAFT = {"id": "preview", "scope": {"kind": "tenant"}, "mode": "enforce"}


class SimulationTests(IsolatedAsyncioTestCase):
    def reply(self, request):
        self.assertEqual(request.method, "POST")
        self.assertEqual(request.url.path, "/api/v1/access-points/local/simulate")
        self.assertEqual(json.loads(request.content), {"model": MODEL, "candidate": DRAFT})
        return httpx.Response(200, json=FIXTURE)

    async def test_client_parity(self):
        transport = httpx.MockTransport(self.reply)
        with httpx.Client(transport=transport) as http:
            client = Client("https://example.test", "test", http_client=http)
            result = client.simulate_access_point("local", MODEL, candidate=DRAFT)
            self.assertEqual(result.candidates[1].rule_id, "deny-secondary")
            self.assertEqual([c.code for c in result.candidates], [None, "ACCESS_POLICY_DENIED"])
            self.assertEqual(result.candidates[0].price_amount, "0.000000000000000001")
            self.assertIsNone(result.candidates[1].price_amount)
        async with httpx.AsyncClient(transport=transport) as http:
            client = AsyncClient("https://example.test", "test", http_client=http)
            self.assertEqual(await client.simulate_access_point("local", MODEL, candidate=DRAFT), result)

    def test_inconsistent_evidence(self):
        first, second = FIXTURE["candidates"]
        unknown = {**second, "decision": "uncertain"}
        for patch in [
            {"outcome": "blocked"}, {"access_point_id": "wrong"}, {"model": "wrong"}, {"notes": []},
            {"candidates": []}, {"candidates": [unknown, first]}, {"candidates": [{**first, "breaker": "open"}]},
            {"candidates": [{**first, "price_amount": "0.0000000000000000001"}]},
            {"candidates": [{**first, "code": 503}]}, {"candidates": [{**first, "price_known": 0}]}, {"candidates": [{**first, "budget_known": False}]},
        ]:
            with self.subTest(patch=patch), self.assertRaises(AiplexError):
                Simulation.from_wire({**FIXTURE, **patch}, "local", MODEL)
        mixed = {**FIXTURE, "outcome": "uncertain", "candidates": [unknown, first]}
        self.assertEqual(Simulation.from_wire(mixed, "local", MODEL).outcome, "uncertain")
