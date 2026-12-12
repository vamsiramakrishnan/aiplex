"""Regression checks for the local-only qualification runner. No SDK or server needed."""
from pathlib import Path
from types import SimpleNamespace
import unittest
from unittest import mock

import cross_client as runner


class CrossClientTests(unittest.TestCase):
    def test_requires_own_loopback_mock_stack(self):
        state = {"pid": 37, "provider": "mock", "quota": True,
                 "url": "http://127.0.0.1:1234", "issuer_url": "http://127.0.0.1:2345"}
        self.assertEqual(runner.validate_state(state, 37), state["url"])
        for key, value in [("pid", 36), ("provider", "openai"), ("quota", False),
                           ("url", "http://127.0.0.1:1234@example.com"),
                           ("issuer_url", "https://example.com"), ("url", "http://127.0.0.1:65536")]:
            with self.subTest(key=key, value=value), self.assertRaises(runner.Failure):
                runner.validate_state({**state, key: value}, 37)

    def test_rate_limits_and_upstream_rejections_are_not_budget_denials(self):
        headers = {"X-Aiplex-Error-Code": "QUOTA_BUDGET_EXHAUSTED", "X-Aiplex-Attempts": "0", "Retry-After": "1"}
        runner.verify_denial(SimpleNamespace(status_code=429, headers=headers))
        for status, changes in [(403, {}), (429, {"X-Aiplex-Attempts": "1"}),
                                (429, {"X-Aiplex-Error-Code": "RATE_LIMITED"}), (429, {"Retry-After": ""})]:
            with self.subTest(status=status, changes=changes), self.assertRaises(runner.Failure):
                runner.verify_denial(SimpleNamespace(status_code=status, headers={**headers, **changes}))

    def test_rejects_extra_or_paginated_ledger_rows(self):
        for count, cursor in [(3, None), (2, "more")]:
            page = SimpleNamespace(records=list(range(count)), next_cursor=cursor)
            with self.assertRaises(runner.Failure):
                runner.read_ledger(SimpleNamespace(list_usage_records=lambda limit: page))

    def test_failure_stops_owned_stack_without_inheriting_ambient_settings(self):
        ambient = {"AIPLEX_API_BIN": "/wrong", "AIPLEX_URL": "https://example.com",
                   "AIPLEX_TOKEN": "secret", "OTEL_EXPORTER_OTLP_ENDPOINT": "https://example.com"}
        with (mock.patch.dict(runner.os.environ, ambient),
              mock.patch.object(runner.subprocess, "Popen") as start,
              mock.patch.object(runner, "wait_stack", side_effect=runner.Failure("early failure"))):
            with self.assertRaisesRegex(runner.Failure, "early failure"):
                runner.run(Path(__file__), False)
        env = start.call_args.kwargs["env"]
        self.assertFalse(set(ambient).intersection(env))
        self.assertIn("--no-default-origins", start.call_args.args[0])
        start.return_value.terminate.assert_called_once()
        start.return_value.wait.assert_called_once_with(timeout=15)
        self.assertFalse(Path(env["HOME"]).exists())
