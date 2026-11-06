import argparse
import contextlib
import importlib.util
import io
import json
import os
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location("g2driver", Path(__file__).with_name("region-ha-g2-pool-witness.py"))
driver = importlib.util.module_from_spec(spec)
spec.loader.exec_module(driver)


class DriverOfflineTest(unittest.TestCase):
    def args(self, root):
        return argparse.Namespace(worktree=str(root), evidence_dir=str(root / "evidence"),
                                  expected_tip="a" * 40, dry_run=True, keep_on_fail="false")

    def test_dry_run_never_invokes_process_or_network(self):
        with tempfile.TemporaryDirectory(dir=os.environ["TMPDIR"]) as directory:
            root = Path(directory)
            run = driver.Run(self.args(root))
            output = io.StringIO()
            with patch.object(driver.subprocess, "run", side_effect=AssertionError("process in dry run")), \
                 patch.object(driver.urllib.request, "urlopen", side_effect=AssertionError("network in dry run")), \
                 patch.object(run, "aws", wraps=run.aws) as aws, \
                 patch.object(driver.signal, "signal"), contextlib.redirect_stdout(output):
                run.execute(root)
                run.cleanup()
            text = output.getvalue()
            for call in ("run-instances", "terminate-instances", "delete-security-group", "describe-volumes",
                         "describe-network-interfaces", "get-command-invocation", "list-objects-v2"):
                self.assertIn(call, text)
            self.assertLess(text.index("verify sha256="), text.index("get-caller-identity"))
            self.assertEqual(run.manifest["checks"], ["baseline", "mutant", "restored"])
            self.assertFalse((root / "evidence").exists())
            launches = [call.args for call in aws.call_args_list
                        if call.args[:2] == ("ec2", "run-instances")]
            self.assertEqual(len(launches), 2)
            for launch in launches:
                interfaces = json.loads(launch[launch.index("--network-interfaces") + 1])
                self.assertEqual(len(interfaces), 1)
                self.assertIs(interfaces[0]["AssociatePublicIpAddress"], True)
                self.assertEqual(interfaces[0]["Groups"], [driver.RUNNER_SG, run.sg])
            ingress = [call.args for call in aws.call_args_list
                       if call.args[:2] == ("ec2", "authorize-security-group-ingress")]
            self.assertEqual(len(ingress), 1)
            self.assertEqual(ingress[0][ingress[0].index("--group-id") + 1], run.sg)
            self.assertEqual(json.loads(ingress[0][ingress[0].index("--ip-permissions") + 1]),
                             [{"IpProtocol": "tcp", "FromPort": 1, "ToPort": 65535,
                               "UserIdGroupPairs": [{"GroupId": run.sg}]}])

    def test_group_waits_for_terminated_readback(self):
        with tempfile.TemporaryDirectory(dir=os.environ["TMPDIR"]) as directory:
            run = driver.Run(self.args(Path(directory)))
            run.sg = "sg-owned"
            run.instances = ["i-A", "i-B"]
            calls = []
            original = run.aws
            def failed_termination(*args, **kwargs):
                calls.append(args[:2])
                if args[:2] == ("ec2", "terminate-instances"):
                    raise RuntimeError("termination failed")
                return original(*args, **kwargs)
            with patch.object(run, "aws", failed_termination), patch.object(driver.time, "sleep"), \
                 patch.object(driver.signal, "signal"), contextlib.redirect_stdout(io.StringIO()), \
                 contextlib.redirect_stderr(io.StringIO()), self.assertRaises(RuntimeError):
                run.cleanup()
            self.assertNotIn(("ec2", "delete-security-group"), calls)
            self.assertFalse(run.manifest["cleanup"]["verified"])

    def test_no_false_cleanup_after_volume_survives(self):
        with tempfile.TemporaryDirectory(dir=os.environ["TMPDIR"]) as directory:
            run = driver.Run(self.args(Path(directory)))
            run.sg = "sg-owned"
            run.instances = ["i-A"]
            run.volumes = ["vol-owned"]
            original = run.aws
            def bad_volume(*args, **kwargs):
                if args[:2] == ("ec2", "describe-volumes"):
                    raise RuntimeError("volume not gone")
                return original(*args, **kwargs)
            with patch.object(run, "aws", bad_volume), patch.object(driver.signal, "signal"), \
                 contextlib.redirect_stdout(io.StringIO()), self.assertRaises(RuntimeError):
                run.cleanup()
            self.assertFalse(run.manifest["cleanup"]["verified"])
            self.assertIn("vol-owned", " ".join(run.manifest["cleanup"]["failures"]))

    def test_ssm_refuses_unowned_machine(self):
        run = driver.Run(self.args(Path("/uncreated")))
        with self.assertRaisesRegex(ValueError, "not owned"):
            run.ssm("i-dev-box", "true", "bad")

    def test_acceptance_requires_every_case_and_a_specific_mutation_failure(self):
        complete = "--- PASS: TestRootG2PoolIngress (1.0s)\n" + "\n".join(
            f"CASE {name} PASS" for name in driver.REQUIRED_CASES)
        for phase in ("baseline", "restored"):
            driver.verify_result({"Status": "Success"}, complete, phase)
            for case in driver.REQUIRED_CASES:
                with self.subTest(phase=phase, missing=case), self.assertRaises(RuntimeError):
                    driver.verify_result({"Status": "Success"}, complete.replace(f"CASE {case} PASS", ""), phase)
        for projection in ("old-row-startup", "row-absent"):
            negative = f"{projection}/absent-leftover"
            self.assertIn(negative, driver.REQUIRED_CASES)
            with self.assertRaises(RuntimeError):
                driver.verify_result({"Status": "Success"}, complete.replace(f"CASE {negative} PASS", ""), "baseline")
        for bad in (complete.replace("CASE signed-hop-ineligible PASS", ""), complete + "\n--- SKIP: prerequisite"):
            with self.assertRaises(RuntimeError):
                driver.verify_result({"Status": "Success"}, bad, "restored")
        for status, log in (("Success", "G2_POOL_VIOLATION"), ("Failed", "missing systemd")):
            with self.assertRaises(RuntimeError):
                driver.verify_result({"Status": status}, log, "mutant")
        driver.verify_result({"Status": "Failed"}, "G2_POOL_VIOLATION", "mutant")

    def test_environment_not_ready_is_distinct_from_product_failure(self):
        history = 'G2_ENVIRONMENT_NOT_READY box=B history=[probe fail not yet run]'
        for phase in ("baseline", "mutant", "restored"):
            with self.subTest(phase=phase), self.assertRaisesRegex(RuntimeError, history.replace('[', r'\[').replace(']', r'\]')):
                driver.verify_result({"Status": "Failed"}, history + "\nG2_POOL_VIOLATION", phase)

    def test_fixture_failure_is_never_mutation_acceptance(self):
        for phase in ("baseline", "mutant", "restored"):
            with self.subTest(phase=phase), self.assertRaisesRegex(RuntimeError, "G2_FIXTURE_ERROR"):
                driver.verify_result({"Status": "Failed"},
                                     "G2_POOL_VIOLATION\nG2_FIXTURE_ERROR: journalctl failed", phase)

    def test_mutation_does_not_edit_source(self):
        with tempfile.TemporaryDirectory(dir=os.environ["TMPDIR"]) as directory:
            root = Path(directory)
            source = root / "internal/activator/backend_exec.go"
            source.parent.mkdir(parents=True)
            original = "return b.ServedPools != nil && b.ServedPools().Serves(rt.Pool)"
            source.write_text(original)
            overlay = driver.mutant_overlay(root, root)
            self.assertTrue(overlay.exists())
            self.assertEqual(source.read_text(), original)
            self.assertIn("return true", (root / "backend_exec.go").read_text())
            source.write_text(original + "\n" + original)
            with self.assertRaisesRegex(ValueError, "anchor changed"):
                driver.mutant_overlay(root, root)


if __name__ == "__main__":
    unittest.main()
