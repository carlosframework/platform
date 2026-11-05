"""Offline tests for the unchanged-member Standby probe."""
import copy
import importlib.util
import io
import inspect
import json
import os
from pathlib import Path
import tempfile
import textwrap
import sys
import unittest
from unittest.mock import patch
from contextlib import closing, redirect_stdout, redirect_stderr

from scripts.region_group_roll_test import CLIHarness, CloseLostArgvChecks, Fake, Death, IID, PEER, OLD, NEW, test_config

SPEC = importlib.util.spec_from_file_location(
    "region_group_probe", Path(__file__).with_name("region-group-probe.py"))
probe = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(probe)
roll = probe.roll


class ProbeFake(Fake):
    def request(self, op, args):
        if op in {"complete", "complete_lifecycle_action", "ABANDON", "desired", "terminate"}:
            self.calls.append((op, copy.deepcopy(args)))
            raise AssertionError((op, args))
        if op == "session" and args["verb"] != "status":
            self.calls.append((op, copy.deepcopy(args)))
            raise AssertionError((op, args))
        # The imported fake raises the exception from its own loaded module.
        try:
            return super().request(op, args)
        except Exception as exc:
            if type(exc).__name__ == "Uncertain":
                raise roll.Uncertain(str(exc)) from exc
            if type(exc).__name__ == "Refusal":
                raise roll.Refusal(str(exc)) from exc
            raise


class ProbeArgvTests(CLIHarness, unittest.TestCase):
    roll_module = roll
    entry = probe

    def assert_minimum_refused(self, tx):
        self.assert_first_group()
        self.assert_refusal("api")
        self.assertEqual(self.calls[-1][:2], ("autoscaling", "update-auto-scaling-group"))
        with closing(self.store.load(tx, readonly=True)) as journal:
            self.assertEqual(journal.events[0]["iid"], IID)
            self.assertEqual(journal.events[0]["header"]["kind"], "probe")
            self.assertEqual(journal.events[0]["attended_by"], "argv operator")
            self.assertEqual(journal.last("intent")["args"], {"value": 1})
            self.assertEqual(journal.last("validated")["old"], OLD)

    def test_probe(self):
        self.assertEqual(self.cli("probe", "--member", IID), 1)
        tx = self.store.active_id()
        self.assertRegex(tx, r"^probe-[0-9a-f]{32}$")
        self.assert_minimum_refused(tx)

    def test_resume(self):
        tx = self.seed(kind="probe")
        self.assertEqual(self.cli("resume", "--transaction", tx), 1)
        self.assert_minimum_refused(tx)

    def test_status(self):
        tx = self.seed(kind="probe")
        before = {p.name: p.read_bytes() for p in self.store.directory.iterdir()}
        with self.store.lock():
            self.assertEqual(self.cli("status", "--transaction", tx), 0)
        self.assertEqual(self.calls, [])
        self.assertEqual(self.stderr.getvalue(), "")
        status = json.loads(self.stdout.getvalue())
        self.assertEqual((status["transaction"], status["iid"], status["new_sha256"]), (tx, IID, OLD))
        self.assertEqual(before, {p.name: p.read_bytes() for p in self.store.directory.iterdir()})

    def test_abandon(self):
        tx = self.seed(kind="probe", validated=False)
        self.assertEqual(self.cli("abandon", "--transaction", tx), 0)
        self.assertEqual(self.calls, [])
        self.assertEqual(self.stderr.getvalue(), "")
        self.assertIsNone(self.store.active_id())
        with closing(self.store.load(tx, readonly=True)) as journal:
            self.assertEqual(journal.last("done")["outcome"], "abandoned")
            self.assertEqual(journal.last("abandoned")["attended_by"], "argv operator")
        self.assertIn(roll.TEXT["abandoned"], self.stdout.getvalue())


class ProbeCloseLostArgvTests(CloseLostArgvChecks, CLIHarness, unittest.TestCase):
    roll_module = roll
    entry = probe
    kind = "probe"


class ProbeTests(unittest.TestCase):
    def setUp(self):
        self.tmp = tempfile.TemporaryDirectory(prefix="b1-test-")
        self.addCleanup(self.tmp.cleanup)
        self.config = test_config(self.tmp.name)
        self.store = roll.State(self.config, owner=os.geteuid())
        self.fake = ProbeFake(self.config)
        self.fake.target_warmup = 0
        wait = patch.object(roll, "WAIT", 15)
        wait.start()
        self.addCleanup(wait.stop)
        self.output = io.StringIO()
        self.addCleanup(self.assert_no_forbidden_calls)

    def assert_no_forbidden_calls(self):
        for op, args in self.fake.calls:
            self.assertNotIn(op, {"complete", "complete_lifecycle_action", "ABANDON", "desired", "terminate"})
            if op == "session":
                self.assertEqual(args["verb"], "status")
        self.assertFalse(self.store.observation.exists())

    def engine(self, journal=None):
        return probe.Probe(self.config, self.fake, self.store, journal=journal,
                           clock=lambda: self.fake.now, sleep=self.fake.sleep,
                           output=self.output, attended_by="test operator")

    def run_probe(self):
        with self.store.lock():
            op = self.engine()
            try:
                op.probe(IID)
            finally:
                if op.j:
                    self.path = op.j.path
                    op.j.close()

    def resume(self):
        with self.store.lock():
            j = self.store.load(self.store.active_id())
            try:
                self.engine(j).resume()
            finally:
                j.close()

    def rows(self):
        with self.path.open() as reader:
            return [json.loads(line) for line in reader]

    def test_instance_health_casing_preflight(self):
        for health, accepted in (("HEALTHY", True), ("UNHEALTHY", False)):
            with self.subTest(health=health):
                original = self.fake.request

                def request(op, args):
                    result = original(op, args)
                    if op == "instance":
                        result[0]["HealthStatus"] = health
                    return result

                with self.store.lock(), patch.object(self.fake, "request", request):
                    journal = self.store.create(dict(
                        kind="probe", transaction="probe-" + roll.uuid.uuid4().hex,
                        config=self.config, iid=IID, attended_by="test operator"))
                    try:
                        engine = self.engine(journal)
                        if accepted:
                            engine.preflight(IID)
                            self.assertIsNotNone(journal.last("validated"))
                        else:
                            with self.assertRaisesRegex(roll.Refusal, "Every peer"):
                                engine.preflight(IID)
                            self.assertIsNone(journal.last("validated"))
                        self.assertEqual(self.fake.writes, [])
                    finally:
                        journal.add("done", outcome="preflight-test")
                        journal.close()
                        self.store.finish()

    def test_probe_pass_order(self):
        self.run_probe()
        self.assertEqual(self.fake.writes, ["minimum", "enter", "exit", "minimum"])
        self.assertEqual((self.fake.minimum, self.fake.desired), (2, 2))
        rows = self.rows()
        self.assertEqual(rows[0]["header"]["kind"], "probe")
        self.assertRegex(self.path.name, r"^probe-[0-9a-f]{32}\.jsonl$")
        self.assertEqual(self.path.stat().st_mode & 0o777, 0o600)
        self.assertFalse(self.store.active.exists())
        passed = next(r for r in rows if r["kind"] == "probe-pass")
        expected = dict(v=1, group_arn=self.config["group_arn"], hook=self.config["hook"],
                        template=self.fake.perform("group", {})["template"], documented_no_hook=True)
        self.assertEqual(passed["record"], expected)
        self.assertEqual(passed["return_completions"], 0)
        self.assertIs(passed["return_hook_observed"], False)
        printed = [json.loads(line) for line in self.output.getvalue().splitlines() if line.startswith("{")]
        self.assertEqual(printed, [expected])
        self.assertIn(str(self.path), self.output.getvalue())
        with_journal = roll.Journal(self.path, os.geteuid(), readonly=True)
        with_journal.close()
        instances = [r["result"] for r in rows if r["kind"] == "response" and r.get("op") == "instance"]
        self.assertIn("Standby", [r[0]["LifecycleState"] for r in instances])
        self.assertEqual(instances[0][0]["LifecycleState"], "InService")
        self.assertEqual(instances[-1][0]["LifecycleState"], "InService")
        exit_intent = next(r for r in rows if r["kind"] == "exit-intent")
        exit_call = next(r for r in rows if r["kind"] == "intent" and r.get("op") == "exit")
        self.assertLess(exit_intent["seq"], exit_call["seq"])
        exit_response = next(r for r in rows if r["kind"] == "response" and r.get("op") == "exit")
        self.assertLessEqual(exit_response["exit_observation_age"], 5)
        self.assertEqual([op for op, _ in self.fake.calls[:2]], ["group", "instance"])
        self.assertTrue(all(a["decrement"] is True for op, a in self.fake.calls if op == "enter"))
        calls = self.fake.calls
        enter_index = next(i for i, (op, _) in enumerate(calls) if op == "enter")
        exit_index = next(i for i, (op, _) in enumerate(calls) if op == "exit")
        self.assertEqual([op for op, _ in calls[exit_index - 3:exit_index]], ["session", "edges", "session"])
        for op, args in (calls[exit_index - 3], calls[exit_index - 1]):
            self.assertEqual(args, dict(iid=IID, verb="status"))
        drained = [r for r in rows if r["kind"] == "snapshot" and
                   r["group"]["members"][IID] == "Standby" and r["seq"] < exit_intent["seq"]]
        self.assertTrue(drained)
        self.assertTrue(all(t.get(IID, "unused") == "unused" for t in drained[-1]["group"]["targets"]))
        self.assertEqual([op for op, _ in calls[enter_index + 1:enter_index + 3]], ["group", "instance"])
        self.assertEqual([op for op, _ in calls[exit_index + 1:exit_index + 3]], ["group", "instance"])
        for member in (IID, PEER):
            self.assertIn(("online", dict(iid=member)), calls[:enter_index])
        valid = next(r for r in rows if r["kind"] == "validated")
        self.assertEqual(valid["old"], valid["new"])
        self.assertEqual(valid["old"], OLD)

    def interrupted(self, number=2, before=False):
        self.fake.fault_at, self.fake.fault = number, "death"
        self.fake.fail_before = before
        with self.assertRaises(Death):
            self.run_probe()
        self.assertEqual(self.store.active_id(), self.path.stem)

    def test_probe_lost_exit_response(self):
        self.fake.fault_at, self.fake.fault = 3, "uncertain"
        original = self.fake.request
        lost = False

        def request(op, args):
            nonlocal lost
            if lost:
                self.assertEqual(op, "group")
                self.fake.calls.append((op, copy.deepcopy(args)))
                lost = False
                raise roll.Uncertain("describe unavailable")
            try:
                return original(op, args)
            except roll.Uncertain:
                if op == "exit":
                    lost = True
                raise

        with patch.object(self.fake, "request", request), self.assertRaises(roll.Uncertain):
            self.run_probe()
        self.assertEqual(self.fake.exits, 1)
        start = len(self.fake.calls)
        self.resume()
        self.assertEqual([op for op, _ in self.fake.calls[start:start + 2]], ["group", "instance"])
        self.assertEqual(self.fake.exits, 1)
        self.assertTrue(any(r["kind"] == "error" and r.get("op") == "exit" for r in self.rows()))
        self.assertTrue(any(r["kind"] == "probe-pass" for r in self.rows()))

    def test_probe_pending_wait(self):
        self.fake.hook = True
        with self.assertRaises(roll.Refusal):
            self.run_probe()
        self.assertTrue(self.store.blocked.exists())
        self.assertIn("ALERT", self.output.getvalue())
        hook = next(r for r in self.rows() if r["kind"] == "return-hook")
        self.assertEqual(hook["iid"], IID)
        self.assertEqual(hook["hook"], self.config["hook"])
        self.assertEqual(hook["deadline"], self.fake.deadline)
        before = list(self.fake.writes)
        start = len(self.fake.calls)
        with self.assertRaises(roll.Refusal):
            self.resume()
        self.assertEqual(self.fake.writes, before)
        self.assertEqual([op for op, _ in self.fake.calls[start:start + 2]], ["group", "instance"])
        self.assertFalse(any(r["kind"] == "probe-pass" for r in self.rows()))

    def test_probe_provider_inservice_after_hook(self):
        self.fake.hook = True
        with self.assertRaises(roll.Refusal):
            self.run_probe()
        self.fake.states[IID], self.fake.tg[IID] = "InService", "healthy"
        with self.assertRaises(roll.DivergenceHeld):
            self.resume()
        self.assertEqual(self.fake.writes, ["minimum", "enter", "exit", "enter"])
        self.assertEqual((self.fake.minimum, self.fake.desired), (1, 1))
        self.assertEqual(self.fake.states[IID], "Standby")
        self.assertEqual(self.fake.tg[IID], "unused")
        self.assertTrue(any(r["kind"] == "divergence-held" for r in self.rows()))
        before = list(self.fake.writes)
        with self.assertRaises(roll.DivergenceHeld):
            self.resume()
        self.assertEqual(self.fake.writes, before)

    def test_probe_default_abandon_fail(self):
        self.fake.hook = True
        with self.assertRaises(roll.Refusal):
            self.run_probe()
        self.fake.sleep(901)
        before = list(self.fake.writes)
        for _ in range(2):
            with self.assertRaises(roll.FailedProbe):
                self.resume()
        self.assertEqual(self.fake.abandons, 1)
        self.assertEqual(self.fake.launches, 1)
        self.assertEqual(self.fake.writes, before)
        self.assertTrue(self.store.blocked.exists())
        self.assertIn("FAIL", self.output.getvalue())
        self.assertEqual(len([r for r in self.rows() if r["kind"] == "failed-probe"]), 2)

    def test_probe_stale_observation(self):
        add = roll.Journal.add

        def delayed(journal, kind, **data):
            row = add(journal, kind, **data)
            if kind == "intent" and data.get("op") == "exit":
                self.fake.now += 6
            return row

        with patch.object(roll.Journal, "add", delayed), self.assertRaises(roll.ObservationExpired):
            self.run_probe()
        self.assertEqual(self.fake.exits, 0)
        self.assertEqual(self.fake.states[IID], "Standby")
        error = next(r for r in self.rows() if r["kind"] == "error" and r.get("op") == "exit")
        self.assertFalse(error["dispatched"])
        self.assertGreater(error["exit_observation_age"], 5)
        self.resume()
        self.assertEqual(self.fake.exits, 1)

    def test_probe_lock_and_active(self):
        with self.assertRaisesRegex(roll.Refusal, roll.TEXT["busy"]):
            self.engine().probe(IID)
        self.assertEqual(self.fake.calls, [])
        self.assertIsNone(self.store.active_id())
        other = roll.State(self.config, owner=os.geteuid())
        with self.store.lock(), self.assertRaisesRegex(roll.Refusal, roll.TEXT["busy"]):
            with other.lock():
                self.engine().probe(IID)
        self.assertEqual(self.fake.calls, [])
        with self.store.lock():
            j = self.store.create(dict(transaction="roll-active", config=self.config, iid=IID, new=NEW))
            j.close()
            with self.assertRaisesRegex(roll.Refusal, roll.TEXT["active"]):
                self.engine().probe(IID)
        self.assertEqual(self.fake.calls, [])
        with self.store.lock():
            j = self.store.load("roll-active")
            j.add("done", outcome="test")
            j.close()
            self.store.finish()
        self.interrupted()
        before = list(self.fake.writes)
        with self.store.lock():
            operator = roll.Operator(self.config, self.fake, self.store, output=self.output,
                                     clock=lambda: self.fake.now, sleep=self.fake.sleep)
            try:
                self.assertFalse(operator.plan(IID, NEW))
                self.assertIn(roll.TEXT["active"], operator.j.last("done")["refusals"])
            finally:
                operator.j.close()
            with self.assertRaisesRegex(roll.Refusal, roll.TEXT["active"]):
                operator.roll(IID, NEW)
        self.assertEqual(self.fake.writes, before)

    def probe_cli(self, *args):
        config_path = Path(self.tmp.name) / "config.json"
        config_path.write_text(json.dumps(self.config))
        real_state = roll.State

        def state(config, **kwargs):
            return real_state(config, owner=os.getuid(), **kwargs)

        with patch.object(roll.os, "geteuid", return_value=0), patch.object(roll, "State", state), \
                patch.object(roll, "AWS", return_value=self.fake), \
                redirect_stdout(self.output), redirect_stderr(self.output):
            return probe.main(["--config", str(config_path), "--attended-by", "operator", *args])

    def test_probe_abandon_before_group_write(self):
        with self.store.lock():
            j = self.store.create(dict(kind="probe", transaction="probe-" + "a" * 32,
                                       config=self.config, iid=IID, attended_by="operator"))
            self.path = j.path
            try:
                op = self.engine(j)
                op.preflight(IID)
                self.fake.tg[PEER] = "unhealthy"
                with self.assertRaises(roll.Refusal):
                    op.resume()
                self.assertIsNone(j.last("done"))
            finally:
                j.close()
        self.assertEqual(self.fake.writes, [])
        calls = list(self.fake.calls)
        self.assertEqual(self.probe_cli("abandon", "--transaction", self.path.stem), 0)
        self.assertEqual(self.fake.calls, calls)
        self.assertIsNone(self.store.active_id())
        self.assertEqual([r["kind"] for r in self.rows()[-2:]], ["abandoned", "done"])
        self.assertEqual(self.rows()[-1]["outcome"], "abandoned")
        self.assertEqual(self.rows()[-2]["attended_by"], "operator")
        self.fake.tg[PEER] = "healthy"
        self.run_probe()

    def test_probe_abandon_refuses_group_intent(self):
        for intent in ("minimum", "enter", "exit", "exit-intent"):
            with self.subTest(intent=intent):
                self.output = io.StringIO()
                state_dir = Path(self.tmp.name) / intent
                state_dir.mkdir(mode=0o700)
                self.config = dict(self.config, state_dir=str(state_dir))
                self.store = roll.State(self.config, owner=os.geteuid())
                with self.store.lock():
                    j = self.store.create(dict(kind="probe", transaction="probe-" + "b" * 32,
                                               config=self.config, iid=IID))
                    self.path = j.path
                    try:
                        if intent == "exit-intent":
                            j.add(intent)
                        else:
                            j.add("intent", op=intent, args={})
                    finally:
                        j.close()
                before = self.path.read_bytes()
                self.assertEqual(self.probe_cli("abandon", "--transaction", self.path.stem), 1)
                self.assertIn(roll.TEXT["abandon_refused"], self.output.getvalue())
                self.assertEqual(self.store.active_id(), self.path.stem)
                self.assertEqual(self.path.read_bytes(), before)
        self.assertEqual(self.fake.calls, [])

    def test_probe_pass_refuses_journal_evidence(self):
        for evidence in ("group", "instance", "return-hook", "complete", "complete_lifecycle_action", "abandon"):
            with self.subTest(evidence=evidence):
                self.output = io.StringIO()
                self.config = dict(self.config, group_arn=self.config["group_arn"] + "x")
                self.store = roll.State(self.config, owner=os.geteuid())
                self.fake = ProbeFake(self.config)
                with self.store.lock():
                    j = self.store.create(dict(kind="probe", transaction="probe-" + "c" * 32,
                                               config=self.config, iid=IID))
                    try:
                        op = self.engine(j)
                        op.preflight(IID)
                        ready = op.readiness(IID)
                        if evidence == "group":
                            group = self.fake.perform("group", {})
                            group["members"][IID] = "Pending:Wait"
                            j.add("response", op="group", result=group)
                        elif evidence == "instance":
                            instances = self.fake.perform("instance", dict(iid=IID))
                            instances[0]["LifecycleState"] = "Pending:Wait"
                            j.add("response", op="instance", result=instances)
                        elif evidence == "return-hook":
                            j.add("return-hook", iid=IID)
                        else:
                            j.add("intent", op=evidence, args={})
                        self.assertEqual(op.decision_facts("return")["hook"],
                                         evidence in {"group", "instance", "return-hook"})
                        self.assertFalse(self.store.blocked.exists())
                        calls = list(self.fake.calls)
                        with self.assertRaises(roll.Refusal):
                            op.finish_return(ready)
                        self.assertEqual(self.fake.calls, calls)
                        self.assertIsNone(j.last("probe-pass"))
                        self.assertIsNone(j.last("done"))
                        self.assertEqual(self.store.active_id(), j.path.stem)
                        self.assertFalse(any(line.startswith("{") for line in self.output.getvalue().splitlines()))
                    finally:
                        j.close()

    def test_probe_journal_isolation(self):
        self.interrupted()
        self.fake.calls.clear()
        with self.store.lock():
            for verb in ("resume", "return_member", "rollback", "abandon"):
                with self.subTest(verb=verb):
                    j = self.store.load(self.path.stem)
                    try:
                        operator = roll.Operator(self.config, self.fake, self.store, journal=j)
                        with self.assertRaisesRegex(roll.Refusal, roll.TEXT["journal_kind"]):
                            getattr(operator, verb)(*([IID] if verb == "rollback" else []))
                    finally:
                        j.close()
            # Use a real roll begin record in a separate state directory.
            config = dict(self.config, group_arn=self.config["group_arn"] + "-other")
            state = roll.State(config, owner=os.geteuid())
            with state.lock():
                j = state.create(dict(transaction="roll-journal", config=config, iid=IID, new=NEW))
                try:
                    operator = probe.Probe(config, self.fake, state, journal=j)
                    for verb in ("resume", "abandon"):
                        with self.assertRaisesRegex(roll.Refusal, roll.TEXT["journal_kind"]):
                            getattr(operator, verb)()
                finally:
                    j.close()
        self.assertEqual(self.fake.calls, [])

    def test_probe_death_at_every_write(self):
        # Each attempt uses a fresh group state, including all before-dispatch cuts.
        for before in (True, False):
            for boundary in range(1, 5):
                with self.subTest(before=before, boundary=boundary):
                    self.config = dict(self.config, group_arn=self.config["group_arn"] + "x")
                    self.store = roll.State(self.config, owner=os.geteuid())
                    self.fake = ProbeFake(self.config)
                    self.fake.target_warmup = 0
                    self.interrupted(boundary, before)
                    start = len(self.fake.calls)
                    self.resume()
                    self.assertEqual([op for op, _ in self.fake.calls[start:start + 2]], ["group", "instance"])
                    self.assertEqual(self.fake.exits, 1)
                    self.assertEqual(self.fake.writes, ["minimum", "enter", "exit", "minimum"])
                    self.assertEqual((self.fake.minimum, self.fake.desired), (2, 2))
                    self.assertTrue(any(r["kind"] == "probe-pass" for r in self.rows()))
                    self.assert_no_forbidden_calls()

    def test_probe_changed_process(self):
        for changed in ("identity", "binary"):
            for boundary in ("enter", "exit"):
                with self.subTest(changed=changed, boundary=boundary):
                    self.config = dict(self.config, group_arn=self.config["group_arn"] + "x")
                    self.store = roll.State(self.config, owner=os.geteuid())
                    self.fake = ProbeFake(self.config)
                    self.fake.target_warmup = 0

                    def after(name):
                        if name == boundary:
                            if changed == "identity":
                                self.fake.boxes[IID]["edge"]["identity"] = "changed"
                            else:
                                self.fake.boxes[IID]["binary_sha256"] = NEW

                    self.fake.after = after
                    with self.assertRaises(roll.Refusal):
                        self.run_probe()
                    self.assertEqual(self.fake.minimum, 1)
                    self.assertEqual(self.fake.exits, int(boundary == "exit"))
                    self.assertEqual(self.fake.states[IID], "Standby" if boundary == "enter" else "InService")
                    self.assertTrue(any(r["kind"] == "alert" for r in self.rows()))
                    self.assertFalse(any(r["kind"] == "probe-pass" for r in self.rows()))
                    self.assert_no_forbidden_calls()

    def test_probe_waits_for_both_deregistrations(self):
        original = self.fake.perform

        def perform(op, args):
            result = original(op, args)
            if op == "targets" and self.fake.states[IID] == "Standby" and args["arn"] == self.config["target_groups"][1]:
                result[IID] = "draining"
            return result

        with patch.object(self.fake, "perform", perform), self.assertRaises(roll.Refusal):
            self.run_probe()
        self.assertEqual(self.fake.exits, 0)
        self.assertEqual(self.fake.writes, ["minimum", "enter"])
        self.assertTrue(any(r["kind"] == "alert" for r in self.rows()))
        self.resume()
        self.assertEqual(self.fake.exits, 1)

    def test_probe_instance_hook_survives_target_error(self):
        original = self.fake.perform

        def perform(op, args):
            result = original(op, args)
            if self.fake.exits and op == "instance":
                result[0]["LifecycleState"] = "Pending:Wait"
            if self.fake.exits and op == "targets":
                raise roll.Uncertain("targets unavailable")
            return result

        with patch.object(self.fake, "perform", perform), self.assertRaises(roll.Refusal):
            self.run_probe()
        self.assertTrue(self.store.blocked.exists())
        self.assertTrue(any(r["kind"] == "return-hook" for r in self.rows()))
        self.assertEqual(self.fake.minimum, 1)

    def test_probe_no_revoke_when_permit_appears(self):
        def after(name):
            if name == "exit":
                self.fake.boxes[IID]["permit"] = dict(state="present", transaction=self.store.active_id(), action="apply", expires=self.fake.now + 900)
        self.fake.after = after
        with self.assertRaises(roll.Refusal):
            self.run_probe()
        self.assertEqual(self.fake.minimum, 1)
        self.assertFalse(any(r["kind"] == "probe-pass" for r in self.rows()))

    def test_probe_preflight_refusals(self):
        for change in ("offline", "hook", "template", "permit", "health", "blocked", "shape"):
            with self.subTest(change=change):
                self.config = dict(self.config, group_arn=self.config["group_arn"] + "x")
                self.store = roll.State(self.config, owner=os.geteuid())
                self.fake = ProbeFake(self.config)
                original = self.fake.perform
                if change == "offline":
                    self.fake.online = False
                elif change == "permit":
                    self.fake.boxes[IID]["permit"] = dict(state="present", transaction="other", action="apply", expires=self.fake.now + 900)
                elif change == "health":
                    self.fake.tg[PEER] = "unhealthy"
                elif change == "blocked":
                    with self.store.lock():
                        self.store.write(self.store.blocked, dict(reason="test"))
                elif change == "shape":
                    self.fake.minimum = 1

                def perform(op, args):
                    result = original(op, args)
                    if change == "hook" and op == "hooks":
                        result["timeout"] = 901
                    if change == "template" and op in {"group", "instance"}:
                        (result["template"] if op == "group" else result[0]["LaunchTemplate"])["Version"] = "$Latest"
                    return result

                with patch.object(self.fake, "perform", perform), self.assertRaises(roll.Refusal):
                    self.run_probe()
                self.assertEqual(self.fake.writes, [])
                self.assertFalse(self.store.active.exists())
                self.assertEqual(self.rows()[-1]["outcome"], "preflight-refused")

    def test_probe_cli_and_status(self):
        config_path = Path(self.tmp.name) / "config.json"
        config_path.write_text(json.dumps(self.config))
        real_state = roll.State

        def state(config, **kwargs):
            return real_state(config, owner=os.getuid(), **kwargs)

        argv = ["--config", str(config_path), "--attended-by", "operator"]
        with patch.object(roll.os, "geteuid", return_value=0), patch.object(roll, "State", state), \
                patch.object(roll, "AWS", return_value=self.fake), redirect_stdout(self.output), redirect_stderr(self.output):
            # Stop immediately after Exit so the CLI must translate the alert to 1.
            self.fake.hook = True
            self.assertEqual(probe.main(argv + ["probe", "--member", IID]), 1)
            tx = self.store.active_id()
            self.path = self.store.directory / (tx + ".jsonl")
            before = len(self.fake.calls)
            self.assertEqual(probe.main(argv + ["status", "--transaction", tx]), 0)
            self.assertEqual(roll.main(argv + ["status", "--transaction", tx]), 0)
            for verb in ("resume", "return", "rollback", "abandon"):
                extra = ["--member", IID] if verb == "rollback" else []
                self.assertEqual(roll.main(argv + [verb, "--transaction", tx] + extra), 1)
            self.assertEqual(len(self.fake.calls), before)
            self.assertEqual(probe.main(argv + ["resume", "--transaction", tx]), 1)

    def test_probe_actual_member_transitions(self):
        # The group/activity view alone says InService; the instance API does not.
        original = self.fake.perform
        phases = iter(("Pending", "PreInService", "InService"))
        seen = []

        def perform(op, args):
            result = original(op, args)
            if op == "instance" and self.fake.exits:
                phase = next(phases, "InService")
                result[0]["LifecycleState"] = phase
                seen.append((phase, self.fake.minimum))
            return result

        with patch.object(self.fake, "perform", perform):
            self.run_probe()
        self.assertEqual(seen[:3], [("Pending", 1), ("PreInService", 1), ("InService", 1)])
        self.assertEqual(self.fake.exits, 1)
        phases = [r["result"][0]["LifecycleState"] for r in self.rows()
                  if r["kind"] == "response" and r.get("op") == "instance"]
        self.assertIn("Pending", phases)
        self.assertIn("PreInService", phases)

    def test_probe_lost_hold_response(self):
        self.fake.hook = True
        with self.assertRaises(roll.Refusal):
            self.run_probe()
        self.fake.states[IID], self.fake.tg[IID] = "InService", "healthy"
        self.fake.fault_at, self.fake.fault = 4, "uncertain"
        with self.assertRaises(roll.DivergenceHeld):
            self.resume()
        self.assertEqual((self.fake.minimum, self.fake.desired), (1, 1))
        self.assertEqual(self.fake.writes, ["minimum", "enter", "exit", "enter"])
        error = next(r for r in self.rows() if r["kind"] == "error" and r.get("op") == "enter")
        next_op = next(r["op"] for r in self.rows() if r["seq"] > error["seq"] and r["kind"] == "intent")
        self.assertEqual(next_op, "group")

    def test_probe_root_and_attendance_required(self):
        argv = ["--config", "unread", "probe", "--member", IID]
        with patch.object(roll.os, "geteuid", return_value=1234), redirect_stderr(self.output):
            self.assertEqual(probe.main(argv), 1)
        self.assertIn(roll.TEXT["root"], self.output.getvalue())
        with patch.object(roll.os, "geteuid", return_value=0), \
                patch.object(probe.sys.stdin, "isatty", return_value=False), redirect_stderr(self.output):
            self.assertEqual(probe.main(argv), 1)
        self.assertIn(roll.TEXT["attended_required"], self.output.getvalue())
        with redirect_stderr(self.output), self.assertRaises(SystemExit) as caught:
            probe.main(["--config", "unused", "probe"])
        self.assertEqual(caught.exception.code, 2)
        self.assertEqual(self.fake.calls, [])

    def test_instance_adapter(self):
        adapter = roll.AWS(self.config)
        instances = self.fake.perform("instance", dict(iid=IID))
        with patch.object(adapter, "invoke", return_value={"AutoScalingInstances": instances}) as invoke:
            self.assertEqual(adapter.request("instance", dict(iid=IID)), instances)
        invoke.assert_called_once_with("autoscaling", "describe-auto-scaling-instances", ["--instance-ids", IID])


class ProbeMutationTests(unittest.TestCase):
    def test_five_probe_mutations(self):
        cases = [
            ("drop decrement", roll.Operator, "resume", "decrement=True", "decrement=False",
             "test_probe_pass_order"),
            ("skip freshness", roll.Operator, "call", "if not 0 <= age <= 5:", "if False:",
             "test_probe_stale_observation"),
            ("skip deregistration", roll, "classify", 'not f.get("deregistered")', "False",
             "test_probe_waits_for_both_deregistrations"),
            ("restore minimum in hold", roll, "classify",
             'if context == "return" and (f.get("hook") or f.get("hold_started")):',
             'if False and context == "return" and (f.get("hook") or f.get("hold_started")):',
             "test_probe_provider_inservice_after_hook"),
            ("allow roll resume of probe", roll.Operator, "check_journal_kind",
             "require(self.j and", "require(True or self.j and", "test_probe_journal_isolation"),
        ]
        for name, owner, method, old, new, test in cases:
            with self.subTest(mutation=name):
                original = getattr(owner, method)
                source = textwrap.dedent(inspect.getsource(original))
                self.assertIn(old, source)
                namespace = {}
                exec(compile(source.replace(old, new), "<probe-mutation>", "exec"), roll.__dict__, namespace)
                output = io.StringIO()
                with patch.object(owner, method, namespace[method]):
                    result = unittest.TextTestRunner(stream=output).run(unittest.TestSuite([ProbeTests(test)]))
                self.assertFalse(result.wasSuccessful(), name + " survived: " + output.getvalue())
                self.assertIs(getattr(owner, method), original)
                print("probe mutation caught: " + name + " by " + test, file=sys.stderr)


if __name__ == "__main__":
    unittest.main()
