import argparse
import contextlib
import importlib.util
import io
import os
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location("g2loss", Path(__file__).with_name("region-ha-g2-loss-witness.py"))
driver = importlib.util.module_from_spec(spec)
spec.loader.exec_module(driver)


class LossDriverTest(unittest.TestCase):
    def test_dry_run_has_no_process_or_network(self):
        with tempfile.TemporaryDirectory(dir=os.environ["TMPDIR"]) as directory:
            root = Path(directory)
            args = argparse.Namespace(worktree=str(root), evidence_dir=str(root / "evidence"),
                                      expected_tip="a" * 40, dry_run=True, keep_on_fail="false")
            run = driver.Run(args)
            with patch.object(driver.shared.subprocess, "run", side_effect=AssertionError("process")), \
                 patch.object(driver.shared.urllib.request, "urlopen", side_effect=AssertionError("network")), \
                 patch.object(driver.shared.signal, "signal"), contextlib.redirect_stdout(io.StringIO()) as output:
                run.execute(root)
                run.cleanup()
            self.assertEqual(run.manifest["checks"], ["baseline", "mutant-stop", "mutant-cancel", "restored"])
            self.assertLessEqual(run.work_minutes, 45)
            self.assertIn("TestRootG2LostLeaseResponses", output.getvalue())
            self.assertIn("terminate-instances", output.getvalue())
            self.assertFalse((root / "evidence").exists())

    def test_result_requires_all_cases(self):
        log = "--- PASS: TestRootG2LostLeaseResponses (1.0s)\n" + "\n".join(
            f"CASE {case} PASS" for case in driver.REQUIRED_CASES)
        for phase in ("baseline", "restored"):
            driver.verify_result({"Status": "Success"}, log, phase)
            for case in driver.REQUIRED_CASES:
                with self.subTest(case=case), self.assertRaises(RuntimeError):
                    driver.verify_result({"Status": "Success"}, log.replace(f"CASE {case} PASS", ""), phase)
            with self.assertRaises(RuntimeError):
                driver.verify_result({"Status": "Success"}, log + "\n--- SKIP: missing", phase)
        for phase, code in driver.MUTATION_FAILURES.items():
            driver.verify_result({"Status": "Failed"}, code, phase)
            for bad in ("missing prerequisite", "G2_FIXTURE_ERROR " + code, "G2_ENVIRONMENT_NOT_READY " + code):
                with self.assertRaises(RuntimeError):
                    driver.verify_result({"Status": "Failed"}, bad, phase)
            with self.assertRaises(RuntimeError):
                driver.verify_result({"Status": "Success"}, code, phase)

    def test_mutations_are_isolated_and_anchors_fail_closed(self):
        worktree = Path(__file__).resolve().parents[1]
        with tempfile.TemporaryDirectory(dir=os.environ["TMPDIR"]) as directory:
            overlays = driver.mutant_overlays(worktree, Path(directory))
            self.assertEqual(set(overlays), {"carlos-stop-mutant", "carlos-cancel-mutant"})
            import json
            for overlay in overlays.values():
                replacements = json.loads(overlay.read_text())["Replace"]
                for source, replacement in replacements.items():
                    self.assertNotEqual(Path(source).read_text(), Path(replacement).read_text())
            with self.assertRaises(ValueError):
                driver.replace_once("missing", "anchor", "replacement")


if __name__ == "__main__":
    unittest.main()
