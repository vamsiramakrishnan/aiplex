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
