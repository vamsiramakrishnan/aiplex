import unittest

from affected import ALL, ROOT, select


class AffectedTests(unittest.TestCase):
    graph = [
        dict(ImportPath="base", Dir=str(ROOT / "base"), GoFiles=["base.go"], TestGoFiles=["base_test.go"]),
        dict(ImportPath="caller", Dir=str(ROOT / "caller"), Imports=["base"]),
        dict(ImportPath="indirect", Dir=str(ROOT / "indirect"), XTestImports=["caller"]),
        dict(ImportPath="test", Dir=str(ROOT / "test"), TestImports=["base"]),
        dict(ImportPath="unrelated", Dir=str(ROOT / "unrelated")),
    ]

    def test_production_and_external_test_dependents(self):
        self.assertEqual(select(["base/base.go"], self.graph), ["base", "caller", "indirect", "test"])
        self.assertEqual(select(["base/base_test.go"], self.graph), ["base"])

    def test_uncertainty_expands_selection(self):
        for paths in [[], ["go.mod"], ["base/base.go", "deleted.go"], ["a.sql"], ["x_linux.go"]]:
            self.assertEqual(select(paths, self.graph), ALL)
