"""Exercise the PostgreSQL fixture without contacting a cluster."""

import json
import os
from pathlib import Path
import runpy
import subprocess
import unittest
from unittest.mock import call, patch


CONTEXT = "kind-aiplex-0123456789abcdef"
KUBE = ["kubectl", "--context", CONTEXT, "-n", "aiplex-system"]


@patch.dict(os.environ, AIPLEX_KIND_CONTEXT=CONTEXT)
@patch("secrets.token_hex", new=lambda size: "0" * (2 * size))
def postgres():
    runpy.run_path(str(Path(__file__).with_name("kind-check.py")))["postgres"]()


class PostgresFixtureTests(unittest.TestCase):
    @patch("subprocess.run")
    def test_wait_for_namespace_controller_before_creating_fixture(self, run):
        postgres()
        self.assertEqual(run.call_args_list[0], call(
            [*KUBE, "wait", "--for=create", "serviceaccount/default", "--timeout=60s"], check=True))
        creates = [json.loads(c.kwargs["input"]) for c in run.call_args_list
                   if c.args[0] == [*KUBE, "create", "-f", "-"]]
        self.assertEqual([obj["kind"] for obj in creates], ["Secret", "Pod"])
        self.assertIs(creates[1]["spec"]["automountServiceAccountToken"], False)

    @patch("subprocess.run", side_effect=subprocess.CalledProcessError(1, "kubectl wait"))
    def test_wait_failure_stops_before_creating_secrets_or_pods(self, run):
        with self.assertRaises(subprocess.CalledProcessError):
            postgres()
        run.assert_called_once()
        self.assertIn("serviceaccount/default", run.call_args.args[0])
