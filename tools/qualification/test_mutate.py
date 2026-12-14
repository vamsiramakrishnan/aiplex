from contextlib import redirect_stderr, redirect_stdout
from dataclasses import replace
import io
import json
from pathlib import Path
import subprocess
import tempfile
import unittest
from unittest.mock import patch

import mutate


CASE = mutate.CASES[0]


def result(action, message="", test=CASE.test):
    package = f"github.com/vamsiramakrishnan/aiplex/{CASE.package}"
    events = [
        {"Action": "start"},
        {"Action": "run", "Test": test},
        {"Action": "output", "Test": test, "Output": message},
        {"Action": action, "Test": test},
        {"Action": "fail" if action == "fail" else "pass"},
    ]
    stdout = "\n".join(json.dumps(dict(e, Package=package)) for e in events)
    return subprocess.CompletedProcess(["go"], int(action == "fail"), stdout, "")


class MutationTests(unittest.TestCase):
    def test_each_edit_is_unique_and_leaves_sources_intact(self):
        self.assertEqual(len(mutate.CASES), len({case.name for case in mutate.CASES}))
        for case in mutate.CASES:
            with self.subTest(name=case.name), tempfile.TemporaryDirectory() as tmp:
                source = mutate.ROOT / case.source
                original = source.read_text()
                manifest = mutate.overlay(case, Path(tmp))
                replacements = json.loads(manifest.read_text())["Replace"]
                self.assertEqual(list(replacements), [str(source)])
                changed = Path(replacements[str(source)])
                self.assertEqual(changed.parent, Path(tmp))
                self.assertNotEqual(changed.read_text(), original)
                self.assertEqual(source.read_text(), original)

    def test_stale_ambiguous_and_noop_edits_are_errors(self):
        for before in ("absent target", "func ", CASE.after):
            with self.subTest(before=before), tempfile.TemporaryDirectory() as tmp:
                with self.assertRaisesRegex(ValueError, "stale"):
                    mutate.overlay(replace(CASE, before=before), Path(tmp))

    def test_requires_one_expected_assertion_in_the_selected_test(self):
        mutate.verify(CASE, result("pass"), mutated=False)
        mutate.verify(CASE, result("fail", CASE.assertion), mutated=True)
        bad_build = result("fail", CASE.assertion)
        bad_build.stdout += '\n{"Action":"build-fail","FailedBuild":"pkg"}'
        for bad in (result("pass"), result("skip"), result("fail", "unrelated"),
                    result("fail", CASE.assertion, test="TestOther"),
                    result("fail", "panic: " + CASE.assertion), bad_build,
                    subprocess.CompletedProcess(["go"], 1, "", "build error")):
            with self.subTest(bad=bad), self.assertRaises(ValueError):
                mutate.verify(CASE, bad, mutated=True)

    def test_baseline_failure_stops_the_case_and_timeout_fails_the_run(self):
        for outputs in ([result("fail", CASE.assertion)], [result("skip")],
                        [result("pass"), subprocess.TimeoutExpired("go", 180)]):
            with patch("sys.argv", ["mutate", "--only", CASE.name]), \
                    patch("subprocess.run", side_effect=outputs) as run, \
                    redirect_stdout(io.StringIO()), redirect_stderr(io.StringIO()):
                self.assertEqual(mutate.main(), 1)
                self.assertEqual(run.call_count, len(outputs))


if __name__ == "__main__":
    unittest.main()
