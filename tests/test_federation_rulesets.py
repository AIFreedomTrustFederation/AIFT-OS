import importlib.util
import pathlib
import subprocess
import sys
import unittest

ROOT = pathlib.Path(__file__).resolve().parents[1]
SCRIPT = ROOT / "scripts" / "federation_rulesets.py"
spec = importlib.util.spec_from_file_location("federation_rulesets", SCRIPT)
fr = importlib.util.module_from_spec(spec)
spec.loader.exec_module(fr)


def ruleset(name="Protect main", rules=None, checks=(), enforcement="active", include=("~DEFAULT_BRANCH",)):
    out = [{"type": t} for t in (rules if rules is not None else ["deletion", "non_fast_forward", "pull_request"])]
    if checks:
        out.append({"type": "required_status_checks", "parameters": {"required_status_checks": [{"context": c} for c in checks]}})
    return {"name": name, "target": "branch", "enforcement": enforcement,
            "conditions": {"ref_name": {"include": list(include), "exclude": []}}, "rules": out}


class EvaluateTests(unittest.TestCase):
    def test_ok(self):
        self.assertEqual(fr.evaluate("r", ["test"], [ruleset(checks=["test"])]), [])

    def test_no_ruleset(self):
        self.assertEqual(len(fr.evaluate("r", ["test"], [])), 1)

    def test_inactive_ruleset_ignored(self):
        self.assertTrue(fr.evaluate("r", [], [ruleset(enforcement="disabled")]))

    def test_missing_check_and_rule(self):
        problems = fr.evaluate("r", ["a", "b"], [ruleset(rules=["deletion"], checks=["a"])])
        self.assertTrue(any("non_fast_forward" in p for p in problems))
        self.assertTrue(any("'b'" in p for p in problems))

    def test_union_of_rulesets(self):
        rs = [ruleset(name="x", rules=["deletion", "non_fast_forward"]), ruleset(name="y", rules=["pull_request"], checks=["t"])]
        self.assertEqual(fr.evaluate("r", ["t"], rs), [])

    def test_legacy_overlap_flagged(self):
        rs = [ruleset(checks=["t"]), ruleset(name="aift-required-pr-check-t", checks=["t"])]
        self.assertTrue(any("legacy" in p for p in fr.evaluate("r", ["t"], rs)))

    def test_expected_repos_use_real_names(self):
        self.assertIn("Aether_Coin_biozonecurrency", fr.EXPECTED)
        self.assertNotIn("Aether_Coin", fr.EXPECTED)
        self.assertEqual(fr.EXPECTED["AIFT-OS"], ["bootstrap", "collector", "test"])


class CliTests(unittest.TestCase):
    def test_apply_is_refused_without_network(self):
        proc = subprocess.run([sys.executable, str(SCRIPT), "--apply"], capture_output=True, text=True)
        self.assertEqual(proc.returncode, 2)
        self.assertIn("REFUSED", proc.stderr)

    def test_source_is_read_only(self):
        text = SCRIPT.read_text()
        for verb in ('"POST"', '"PUT"', '"PATCH"', '"DELETE"'):
            self.assertNotIn(verb, text)


if __name__ == "__main__":
    unittest.main()
