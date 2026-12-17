from pathlib import Path
from tempfile import TemporaryDirectory
from unittest import TestCase
from unittest.mock import patch

import behavior


def evidence(package):
    name = f"github.com/vamsiramakrishnan/aiplex/{package}"
    return [
        {"Package": name, "Action": "start"},
        {"Package": name, "Action": "pass", "Test": "TestOutcome"},
        {"Package": name, "Action": "pass"},
    ]


class BehaviorTests(TestCase):
    def test_trace_is_a_plan_and_keeps_external_gaps_visible(self):
        with patch("behavior.subprocess.run") as run:
            trace = behavior.plan(report=True)
            run.assert_not_called()
        self.assertEqual(trace["evidence"], "plan-only")
        self.assertEqual(tuple(trace["release_journeys"]), behavior.enterprise.STACK)
        self.assertIn("console", trace["consumers"])
        self.assertIn("unverified", trace["boundaries"]["deploy/ory"])
        for goal in trace["requirements"].values():
            self.assertTrue(goal["journeys"])
            self.assertTrue(goal["mutations"])

    def test_product_requirements_must_own_each_contract_once(self):
        docs = (behavior.ROOT / "docs/behavior-contracts.md").read_text(encoding="utf-8")
        for before, after in (("`session.storage`, ", ""), ("`session.storage`", "`session.refresh`"),
                              ("`connect`", "`deliver`"), ("`connect`", "``")):
            with self.subTest(before=before, after=after), self.assertRaises(ValueError):
                behavior.requirements(docs.replace(before, after, 1))

    def test_unmapped_artifacts_and_unknown_ci_jobs_fail_closed(self):
        with patch.dict(behavior.BOUNDARIES):
            del behavior.BOUNDARIES["sdk/python"]
            with self.assertRaisesRegex(ValueError, "unmapped boundary sdk/python"):
                behavior.boundary_checks()
        missing_job = ("budget.refusal", "nonexistent", "sdk/python/tests/test_error_fixture.py")
        with patch.dict(behavior.BOUNDARIES, {"sdk/python": missing_job}):
            with self.assertRaisesRegex(ValueError, "missing CI job"):
                behavior.boundary_checks()

    def test_stale_or_missing_release_and_mutation_evidence_blocks_the_plan(self):
        with patch.dict(behavior.enterprise.JOURNEYS, {behavior.enterprise.STACK[0]: ("missing.contract",)}):
            with self.assertRaisesRegex(ValueError, "invalid contract for release journey"):
                behavior.plan()
        with patch.object(behavior.mutate, "CASES", ()):
            with self.assertRaisesRegex(ValueError, "needs a release journey and a targeted mutation"):
                behavior.plan()
        with patch.object(behavior.mutate, "CASES", behavior.mutate.CASES * 2):
            with self.assertRaisesRegex(ValueError, "unique contract witness"):
                behavior.plan()

    def test_package_discovery_includes_new_roots_and_build_tagged_sources(self):
        with TemporaryDirectory() as root, patch.object(behavior, "ROOT", Path(root)):
            for file in ("new/build/feature.go", "pkg/target/api.go", "testdata/in.go",
                         "tests/fixture.go", "lib/check_test.go", "vendor/foreign.go"):
                path = Path(root, file)
                path.parent.mkdir(parents=True)
                path.write_text("//go:build windows\n\npackage example\n", encoding="utf-8")
            self.assertEqual(set(behavior.production_packages()), {"new/build", "pkg/target"})

    def test_new_packages_and_undocumented_outcomes_require_evidence(self):
        production = set(behavior.production_packages())
        self.assertTrue(behavior.plan())
        with patch.object(behavior, "production_packages", return_value=production | {"pkg/new"}):
            with self.assertRaisesRegex(ValueError, "pkg/new"):
                behavior.plan()
        with patch.dict(behavior.CONTRACTS, {"unknown": {}}):
            with self.assertRaisesRegex(ValueError, "documented contract"):
                behavior.plan()

    def test_passes_are_scoped_by_package_and_require_completion(self):
        packages = {"pkg/a": {"TestOutcome": ["a"]}, "pkg/b": {"TestOutcome": ["b"]}}
        a, b = evidence("pkg/a"), evidence("pkg/b")
        behavior.verify_packages(a + b, packages)
        skip = dict(b[1], Action="skip", Test="TestOutcome/edge")
        for events in (a, a + a, a + b[:-1], a + b + [skip], a + b + [b[-1]],
                       a + b + evidence("pkg/other"), a + b + [dict(a[1], Action="fail")]):
            with self.subTest(events=events), self.assertRaises(ValueError):
                behavior.verify_packages(events, packages)
