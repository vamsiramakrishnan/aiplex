import json
import os
import unittest
from unittest.mock import call, patch, Mock

import enterprise


class EnterpriseTests(unittest.TestCase):
    def test_skip_removal_or_duplicate_cannot_pass(self):
        ok = {"Action": "pass", "Test": "Required"}
        self.assertEqual(enterprise.verify([ok], ["Required"]), ["Required"])
        for events in ([], [ok, ok], [ok, {"Action": "skip", "Test": "Required/branch"}],
                       [{"Action": "pass", "Test": "Other"}], [ok, {"Action": "fail"}]):
            with self.subTest(events=events), self.assertRaises(ValueError):
                enterprise.verify(events, ["Required"])

    @patch("builtins.print")
    @patch("enterprise.go_suite", side_effect=[ValueError("first"), ["ok"], ["ok"]])
    def test_rerun_cannot_erase_failure(self, suite, output):
        with self.assertRaises(ValueError):
            enterprise.exercise_stack({}, 3)
        self.assertEqual(suite.call_count, 3)
        self.assertTrue(json.loads(output.call_args.args[0])["inconsistent"])

    @patch.dict(os.environ, {"AIPLEX_QUALIFY_LIVE": "1", "AIPLEX_TOKEN": "private",
                              "E2E_UNIFIED_BINARY": "/bad", "GOFLAGS": "-race",
                              "AIPLEX_REPLAY_CASE": "42:1", "HTTPS_PROXY": "http://proxy",
                              "GOCACHEPROG": "external-helper"})
    def test_explicit_local_modes_ignore_ambient_overrides(self):
        with patch("sys.argv", ["enterprise", "--plan"]), patch("enterprise.probe") as probe:
            self.assertEqual(enterprise.main()["evidence"], "plan-only")
            probe.assert_not_called()
        env = enterprise.local_env()
        for name in ("AIPLEX_QUALIFY_LIVE", "AIPLEX_TOKEN", "E2E_UNIFIED_BINARY",
                     "AIPLEX_REPLAY_CASE", "HTTPS_PROXY", "GOCACHEPROG"):
            self.assertNotIn(name, env)
        self.assertEqual((env["GOFLAGS"], env["GOPROXY"]), ("", "off"))

    @patch("http.client.HTTPSConnection")
    def test_probe_is_three_gets_and_never_sends_auth_to_readiness(self, conn):
        bodies = [{"status": "ok"}, {"principal_id": "alice", "budgets": []}, {"data": [{"id": "m"}]}]
        response = conn.return_value.getresponse.return_value
        response.status = 200
        response.read.side_effect = [json.dumps(v).encode() for v in bodies]
        result = enterprise.probe("https://example.test", "eng", "private")
        self.assertEqual(result["evidence"], "live-read-only")
        auth = {"Authorization": "Bearer private"}
        self.assertEqual(conn.return_value.request.call_args_list, [
            call("GET", "/readyz", headers={}), call("GET", "/api/v1/me/budgets", headers=auth),
            call("GET", "/ap/eng/v1/models", headers=auth)])
        self.assertNotIn("private", str(result))

    @patch("http.client.HTTPSConnection")
    def test_discovery_needs_at_least_one_named_model(self, conn):
        response = conn.return_value.getresponse.return_value
        response.status = 200
        for models in ([], [{"id": " "}], [{"id": "m"}, {}]):
            response.read.side_effect = [b'{"status":"ok"}', b'{"principal_id":"alice","budgets":[]}',
                                         json.dumps({"data": models}).encode()]
            with self.subTest(models=models), self.assertRaises(ValueError):
                enterprise.probe("https://example.test", "eng", "private")

    @patch("http.client.HTTPSConnection")
    def test_rejects_redirects_bad_data_and_untrusted_arguments(self, conn):
        for url, ap, token in (("http://example.test", "eng", "x"), ("https://u@host", "eng", "x"),
                               ("https://host", "../", "x"), ("https://host", "eng", "x\ry")):
            with self.assertRaises(ValueError):
                enterprise.probe(url, ap, token)
        conn.assert_not_called()
        for status, data in [(302, b"{}"), (200, b"{}"), (200, b"x" * 1048577)]:
            reply = Mock(status=status)
            reply.read.return_value = data
            conn.return_value.getresponse.return_value = reply
            with self.assertRaises(ValueError):
                enterprise.probe("https://example.test", "eng", "x")
        self.assertEqual(conn.return_value.request.call_count, 3)
