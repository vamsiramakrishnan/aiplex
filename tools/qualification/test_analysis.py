"""Check the shared review protocol, including failures of the analyzers themselves."""

import contextlib
import io
import json
import sys
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

sys.path.insert(0, str(Path(__file__).resolve().parents[1]))
import analysis_core as core
import analyze


class Analysis(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name).resolve()
        self.path = self.root / "src,a"
        self.path.write_text("private-line\n")
        self.issue = core.Finding("RULE001", self.path.name, 1, "Error: 1%", "Retry")
        revision = patch.object(core.subprocess, "check_output", return_value="a" * 40)
        revision.start()
        self.addCleanup(revision.stop)

    def test_no_scan_and_partial_runs_never_pass(self):
        with self.assertRaises(ValueError):
            core.analyze("aiplex", {}, self.root)

        def fail():
            raise SystemExit(0)

        result = core.analyze("aiplex", {"broken": fail, "other": lambda: [self.issue]}, self.root)
        self.assertEqual(core.status(result), 2)
        self.assertEqual([c["status"] for c in result["checks"]], ["error", "findings"])
        self.assertFalse(core.sarif(result)["runs"][0]["invocations"][0]["executionSuccessful"])

    def test_reject_bad_locations_without_including_source(self):
        for path, line in (("../src", 1), ("src,a", 0), ("src,a", 2), (str(self.path), 1)):
            issue = core.Finding("RULE001", path, line, "Broken", "Fix")
            result = core.analyze("aiplex", {"bad": lambda issue=issue: [issue]}, self.root)
            self.assertEqual(core.status(result), 2)
            self.assertNotIn("private-line", json.dumps(result))

    def test_fingerprint_survives_line_movement_and_preserves_count(self):
        first = core.analyze("aiplex", {"a": lambda: [self.issue]}, self.root)
        self.path.write_text("unrelated\nprivate-line\n")
        moved = core.Finding("RULE001", self.path.name, 2, "Error: 1%", "Retry")
        second = core.analyze("aiplex", {"a": lambda: [moved, moved]}, self.root)
        self.assertEqual(first["findings"][0]["fingerprint"], second["findings"][0]["fingerprint"])
        self.assertEqual(second["checks"][0]["count"], 2)
        self.assertEqual(core.status(second), 1)
        self.assertNotIn("private-line", json.dumps(second))

    def test_annotations_and_sarif_preserve_location(self):
        result = core.analyze("aiplex", {"a": lambda: [self.issue]}, self.root)
        with contextlib.redirect_stdout(io.StringIO()) as output:
            core.render(result, True)
        self.assertIn("file=src%2Ca,line=1,col=1,title=RULE001::RULE001 Error%3A 1%25", output.getvalue())
        run = core.sarif(result)["runs"][0]
        self.assertTrue(run["invocations"][0]["executionSuccessful"])
        self.assertEqual(run["results"][0]["locations"][0]["physicalLocation"]["artifactLocation"]["uri"], "src%2Ca")

    def test_fixture_disagreement_and_missing_peer_are_distinct(self):
        peer = self.root / "peer"
        peer.write_text("different")

        def check():
            return core.parity(self.root, "src,a", self.root, "peer")

        self.assertEqual(check()[0].rule, "CONTRACT001")
        peer.write_bytes(self.path.read_bytes())
        self.assertEqual(check(), [])
        peer.unlink()
        self.assertEqual(core.status(core.analyze("aiplex", {"peer": check}, self.root)), 2)

    def run_review(self):
        args = core.parser().parse_args(["--json", "--report-dir", str(self.root)])
        with contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(io.StringIO()) as errors:
            result = core.review("aiplex", args, {"fixture": list})
        self.assertNotIn("private-line", errors.getvalue())
        return result

    def test_failed_revision_invalidates_previous_reports(self):
        for revision in (OSError("private-line"), core.subprocess.TimeoutExpired("git", 10), "HEAD"):
            with self.subTest(revision=revision):
                self.assertEqual(self.run_review(), 0)
                with patch.object(core.subprocess, "check_output", side_effect=[revision]):
                    self.assertEqual(self.run_review(), 2)
                self.assertEqual(list(self.root.glob("analysis.*")), [])
                self.assertEqual(self.path.read_text(), "private-line\n")

    def test_second_write_failure_does_not_publish_partial_results(self):
        self.assertEqual(self.run_review(), 0)
        write = Path.write_text

        def write_or_fail(path, *args, **kwargs):
            if path.name == "analysis.sarif":
                raise OSError("private-line")
            return write(path, *args, **kwargs)

        with patch.object(Path, "write_text", write_or_fail):
            self.assertEqual(self.run_review(), 2)
        self.assertEqual(list(self.root.glob("analysis.*")), [])
        self.assertEqual(self.run_review(), 0)

    def test_failed_json_publication_clears_sarif(self):
        replace = Path.replace

        def publish_or_fail(path, target):
            if path.name == "analysis.json":
                raise PermissionError("private-line")
            return replace(path, target)

        with patch.object(Path, "replace", publish_or_fail):
            self.assertEqual(self.run_review(), 2)
        self.assertEqual(list(self.root.iterdir()), [self.path])

    def test_reports_are_machine_readable(self):
        args = core.parser().parse_args(["--json", "--report-dir", str(self.root)])
        with contextlib.redirect_stdout(io.StringIO()) as output:
            self.assertEqual(core.review("aiplex", args, {"fixture": list}), 0)
        self.assertEqual(json.loads(output.getvalue()), json.loads((self.root / "analysis.json").read_text()))
        self.assertFalse(json.loads(output.getvalue())["live"])
        self.assertEqual(json.loads(output.getvalue())["evidence"], "static")
        self.assertEqual(json.loads((self.root / "analysis.sarif").read_text())["version"], "2.1.0")

    def test_download_progress_does_not_count_as_a_result(self):
        downloading = "go: downloading example.test/module v1.0.0"
        self.assertEqual(analyze.diagnostics(0, downloading + "\nplexlint: checked 1 production packages"), [])
        with self.assertRaises(RuntimeError):
            analyze.diagnostics(0, downloading)

    def test_partial_compiler_outputs_fail_closed(self):
        good = "plexlint: checked 104 production packages"
        problem = "x.go:5:3: TENANT001 unverified"
        summary = "plexlint: 1 findings in 104 packages"
        self.assertEqual(analyze.diagnostics(0, good), [])
        for code, text in [(1, good), (0, ""), (1, problem), (1, summary), (0, f"{problem}\n{good}")]:
            with self.assertRaises(RuntimeError):
                analyze.diagnostics(code, text)
        result = analyze.diagnostics(1, f"{problem}\n{summary}\nexit status 1")
        self.assertEqual((result[0].rule, result[0].line, result[0].column), ("TENANT001", 5, 3))

    def test_contract_rejects_empty_skipped_and_duplicate_success(self):
        with patch.object(analyze.subprocess, "run") as invocation:
            result = invocation.return_value
            result.returncode = 0

            def event(action):
                return json.dumps({"Action": action, "Test": "TestSandboxSchedulerContract"}) + "\n"

            for output in ("", event("skip"), event("pass") * 2):
                result.stdout = output
                with self.assertRaises(RuntimeError):
                    analyze.contract()
            result.stdout = event("pass")
            self.assertEqual(analyze.contract(), [])
            result.stdout = event("fail")
            result.returncode = 1
            self.assertEqual(analyze.contract()[0].rule, "CONTRACT002")


class PlexlintOutput(unittest.TestCase):
    def test_rejects_partial_or_ambiguous_findings(self):
        problem = "x.go:5:3: TENANT001 unverified"
        summary = "plexlint: 1 findings in 104 packages"
        trailer = "exit status 1"
        download = "go: downloading example.test/module v1.0.0"
        for lines in [
            ["go: build failed", problem, summary],
            ["go: build failed", problem, "plexlint: 2 findings in 104 packages"],
            ["x.go:0:3: TENANT001 unverified", summary],
            ["x.go:5:3: UNKNOWN001 unknown", summary],
            [problem, "could not compile", summary, trailer],
            [problem, summary, "go: build failed"],
            [problem, summary, problem, trailer],
            [problem, summary, summary],
            [problem, problem, summary],
            [problem, "plexlint: 2 findings in 104 packages"],
            [problem, summary, "exit status 2"],
            [problem, trailer, summary],
            [problem, summary, trailer, trailer],
            [problem, summary, download],
        ]:
            with self.subTest(lines=lines), self.assertRaises(RuntimeError):
                analyze.diagnostics(1, "\n".join(lines))

    def test_accepts_download_preamble_and_matching_count_with_or_without_go_run(self):
        output = (
            "go: downloading example.test/module v1.0.0\n"
            "x.go:5:3: TENANT001 unverified\n"
            "x.go:7:2: STORE001 ignored\n"
            "plexlint: 2 findings in 104 packages\n"
        )
        for trailer in ("", "exit status 1\n"):
            findings = analyze.diagnostics(1, output + trailer)
            self.assertEqual([f.rule for f in findings], ["TENANT001", "STORE001"])
