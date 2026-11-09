"""Offline witnesses for the attended group maintenance transaction."""
import copy
from contextlib import closing, redirect_stderr, redirect_stdout
import importlib.util
import io
import json
import os
import random
import re
import time
from collections import Counter
from pathlib import Path
import shlex
import subprocess
import sys
import tempfile
import types
import unittest
from unittest.mock import patch

from scripts import region_group_live_fixtures as live

SPEC = importlib.util.spec_from_file_location(
    "region_group_roll", Path(__file__).with_name("region-group-roll.py"))
roll = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(roll)

OLD, NEW = "a" * 64, "b" * 64
IID, PEER = live.MEMBER, live.PEER


def test_config(state_dir):
    account_scope = "eu-west-1:" + "0" * 12
    return dict(
        deployment="example", account="0" * 12, region="eu-west-1",
        group="example-group", hook="example-launch",
        group_arn="arn:aws:autoscaling:" + account_scope +
                  ":autoScalingGroup:example:autoScalingGroupName/example-group",
        target_groups=["arn:aws:elasticloadbalancing:" + account_scope +
                       ":targetgroup/example-" + p + "/" + p * 16 for p in ("8", "4")],
        bucket="example-deployment", document="AWS-StartNonInteractiveCommand",
        state_dir=state_dir, profile="example", min_release="v0.34.0")


class Death(BaseException):
    pass


class ValidationError(Exception):
    pass


class Fake:
    parse_response = roll.AWS.request

    def __init__(self, config):
        self.c = config
        self.now = 1800000000.0
        self.minimum = self.desired = self.maximum = 2
        self.states = {IID: "InService", PEER: "InService"}
        self.ec2_state = "running"
        self.tg = {iid: "healthy" for iid in self.states}
        self.boxes = {iid: self.box(iid) for iid in self.states}
        self.online = True
        self.admitted = True
        self.writes = []
        self.calls = []
        self.fault = None
        self.fault_at = None
        self.fail_before = False
        self.hook = False
        self.deadline = None
        self.loss_after_exit = False
        self.outage = False
        self.prepare_bad = False
        self.continues = self.exits = self.launches = self.abandons = 0
        self.activity = []
        self.used = set()
        self.permit_bodies = {}
        self.after = None
        self.launch_receipt = True
        self.publication_lag = 2
        self.published = {iid: self.now - 5 for iid in self.states}
        self.version = "v0.34.0"
        self.previous_result = None
        self.target_warmup = 30
        self.target_ready_at = None

    def box(self, iid):
        boot = "boot-" + iid
        status = live.status()
        status.update(iid=iid, boot_id=boot, account=self.c["account"],
                      region=self.c["region"], group=self.c["group"],
                      config_digest="c" * 64, box_ref="g-" + iid[2:], binary_sha256=OLD)
        status["edge"].update(pid=100, start_time="100", identity=boot + ":100:100",
                              started_at=roll.stamp(self.now - 60))
        return status

    def sleep(self, seconds):
        self.now += seconds
        if self.deadline and self.now >= self.deadline and self.states[IID] == "Pending:Wait":
            self.states[IID] = "Terminated"
            self.abandons += 1
            self.launches += 1
            replacement = "i-" + "3" * 17
            self.states[replacement] = "Pending:Wait"
            self.tg.pop(IID, None)
            self.tg[replacement] = "initial"
            self.deadline = None

    def request(self, op, args):
        self.calls.append((op, copy.deepcopy(args)))
        write = op in ("minimum", "enter", "exit", "complete", "desired", "terminate") or (
            op == "session" and args["verb"] != "status")
        if write and self.fail_before and self.fault_at == len(self.writes) + 1:
            self.fault_at = None
            raise Death(op)
        result = self.perform(op, args)
        if write:
            name = args["verb"] if op == "session" else op
            self.writes.append(name)
            if self.after:
                self.after(name)
            if self.fault_at == len(self.writes):
                fault, self.fault_at = self.fault, None
                if fault == "death":
                    raise Death(name)
                raise roll.Uncertain(name)
        return copy.deepcopy(result)

    def fixture(self, name):
        return live.configured(name, self.c, IID, PEER)

    def invoke(self, service, verb, args, **kwargs):
        if (service, verb) == ("ec2", "describe-instances"):
            result = self.fixture("describe-instances.json")
            if self.ec2_state is None:
                result["Reservations"] = []
            else:
                result["Reservations"][0]["Instances"][0]["State"] = dict(
                    Name=self.ec2_state, Code={"pending": 0, "running": 16, "shutting-down": 32,
                        "terminated": 48, "stopping": 64, "stopped": 80}.get(self.ec2_state, 0))
            return result
        if verb == "describe-auto-scaling-groups":
            result = self.fixture(verb + ".json")
            group = result["AutoScalingGroups"][0]
            group.update(MinSize=self.minimum, DesiredCapacity=self.desired, MaxSize=self.maximum)
            member = group["Instances"][0]
            members = {row["InstanceId"]: row for row in group["Instances"]}
            group["Instances"] = [dict(copy.deepcopy(members.get(iid, member)), InstanceId=iid, LifecycleState=state)
                                  for iid, state in self.states.items() if state != "Terminated"]
            return result
        if verb == "describe-auto-scaling-instances":
            iid = args[args.index("--instance-ids") + 1]
            result = self.fixture(verb + ".json")
            member = next((r for r in result["AutoScalingInstances"] if r["InstanceId"] == iid),
                          result["AutoScalingInstances"][0])
            result["AutoScalingInstances"] = ([] if iid not in self.states or self.states[iid] == "Terminated"
                else [dict(member, InstanceId=iid, LifecycleState=self.states[iid])])
            return result
        if verb == "describe-target-health":
            if (self.target_ready_at is not None and self.now >= self.target_ready_at
                    and self.states[IID] in {"InService", "PreInService", "Pending:Proceed"}):
                self.tg[IID] = "healthy"
            arn = args[args.index("--target-group-arn") + 1]
            port = (443, 80)[self.c["target_groups"].index(arn)]
            result = self.fixture(f"describe-target-health-example-{port}.json")
            target = result["TargetHealthDescriptions"][0]
            rows = []
            for iid, state in self.tg.items():
                row = copy.deepcopy(target)
                row["Target"]["Id"] = iid
                row["TargetHealth"]["State"] = state
                rows.append(row)
            result["TargetHealthDescriptions"] = rows
            return result
        if verb == "describe-instance-information":
            iid = json.loads(args[args.index("--filters") + 1])[0]["Values"][0]
            result = self.fixture(verb + ".json")
            result["InstanceInformationList"] = [r for r in result["InstanceInformationList"]
                                                  if r["InstanceId"] == iid]
            for row in result["InstanceInformationList"]:
                row["PingStatus"] = "Online" if self.online else "ConnectionLost"
            return result
        if verb == "describe-lifecycle-hooks":
            return self.fixture(verb + ".json")
        if verb == "describe-scaling-activities":
            result = self.fixture(verb + ".json")
            activity = result["Activities"][0]
            # Transition states are synthetic; the captured activities are launches.
            result["Activities"] = [dict(copy.deepcopy(activity), ActivityId=a["id"],
                Description="Moving EC2 instance " + ("out of" if a["kind"] == "exit" else "to") +
                            " Standby: " + a["iid"], StartTime=roll.stamp(a["time"])) for a in self.activity]
            return result
        if verb == "get-object":
            if self.outage:
                raise roll.Uncertain("edges")
            box_ref = Path(args[args.index("--key") + 1]).stem
            iid = next(i for i, status in self.boxes.items() if status["box_ref"] == box_ref)
            started = roll.instant(self.boxes[iid]["edge"]["started_at"])
            lag = self.publication_lag if iid == IID else 2
            if self.now >= started + lag:
                self.published[iid] = started + lag
            result = live.load("edges-" + (live.BOX if iid == IID else live.PEER_BOX) + ".json")
            result.update(box=box_ref, box_id=box_ref, generation=roll.stamp(self.published[iid]),
                          admitted=self.admitted)
            return result
        raise AssertionError((service, verb, args, kwargs))

    def perform(self, op, a):
        if op in {"group", "instance", "targets", "online", "hooks", "activities", "edges"}:
            return self.parse_response(op, a)
        if op == "minimum":
            self.minimum = a["value"]
            self.desired = max(self.desired, self.minimum)
            return {}
        if op == "desired":
            self.desired = a["value"]
            return {}
        if op == "enter":
            if a["decrement"] and self.desired - 1 < self.minimum:
                raise ValidationError("desired below minimum")
            self.activity.append(dict(id="enter-" + str(len(self.activity)), iid=IID,
                                      time=self.now, kind="enter"))
            self.states[IID] = "Standby"
            self.tg[IID] = "unused"
            self.target_ready_at = None
            if a["decrement"]:
                self.desired -= 1
            else:
                self.launches += 1
            return {"activity": self.activity[-1]["id"]}
        if op == "exit":
            self.exits += 1
            self.desired += 1
            self.states[IID] = "Pending:Wait" if self.hook else "InService"
            self.tg[IID] = "initial"
            self.target_ready_at = None if self.hook else self.now + self.target_warmup
            self.activity.append(dict(id="exit-1", iid=IID, time=self.now, kind="exit"))
            if self.hook:
                self.deadline = self.now + 900
            if self.loss_after_exit:
                self.admitted = False
            return {"activity": "exit-1"}
        if op == "complete":
            assert a == dict(iid=IID, hook=self.c["hook"], result="CONTINUE")
            self.continues += 1
            self.states[IID] = "InService"
            self.tg[IID] = "initial"
            self.target_ready_at = self.now + self.target_warmup
            return {}
        if op == "session":
            s = self.boxes[a["iid"]]
            verb = a["verb"]
            if verb == "status":
                p = s["permit"]
                if p["state"] == "present":
                    p["accepted"] = p["expires"] > self.now
                    p["consumed"] = (p["transaction"], p["action"]) in self.used
                return s
            if verb == "prepare":
                if self.prepare_bad:
                    raise roll.Refusal("prepare")
                return dict(v=1, version=self.version, previous_result=self.previous_result,
                            artifact_sha256=a["sha256"], old_binary_sha256=OLD,
                            cache_state="verified", request_written=True, config_check="valid")
            if verb == "permit":
                p = a["permit"]
                assert self.states[IID] == "Standby" and self.tg[IID] == "unused"
                assert self.desired == self.minimum == 1 and self.maximum == 2
                assert (p["transaction"], p["action"]) not in self.used
                self.permit_bodies[a["iid"]] = copy.deepcopy(p)
                s["permit"] = live.status()["permit"]
                s["permit"].update({k: p[k] for k in ("transaction", "action", "expires")},
                                   state="present", accepted=True, consumed=False, rollback_consumed=False)
                return s
            if verb == "revoke":
                s["permit"] = live.status()["permit"]
                self.permit_bodies.pop(a["iid"], None)
                return {}
            if verb in ("apply", "rollback"):
                p = s["permit"]
                assert p["action"] == verb and p["accepted"] and not p["consumed"]
                assert self.states[IID] == "Standby"
                self.used.add((p["transaction"], verb))
                body = self.permit_bodies[a["iid"]]
                s["binary_sha256"] = body["new_sha256"] if verb == "apply" else body["old_sha256"]
                s["edge"].update(pid=101 if verb == "apply" else 102,
                                 identity=verb + "-process", started_at=roll.stamp(self.now))
                self.now += 1
                if self.outage:
                    self.admitted = False
                    s["health"].update(state="unhealthy", code=503)
                return {}
        raise AssertionError((op, a))


class CLIHarness:
    def setUp(self):
        base = os.environ.get("TMPDIR") or str(Path.home() / ".cache")
        tmp = tempfile.TemporaryDirectory(prefix="region-argv-", dir=base)
        self.addCleanup(tmp.cleanup)
        self.config = test_config(tmp.name)
        self.config["document"] = "example-document"
        self.config_path = Path(tmp.name) / "config.json"
        self.config_path.write_text(json.dumps(self.config))
        self.store = self.roll_module.State(self.config, owner=os.getuid())
        self.fake = Fake(self.config)
        self.fake.now = time.time()
        self.fake.boxes = {iid: self.fake.box(iid) for iid in (IID, PEER)}
        self.fake.published = {iid: self.fake.now - 5 for iid in (IID, PEER)}
        self.template = self.fake.fixture("describe-auto-scaling-groups.json")["AutoScalingGroups"][0]["LaunchTemplate"]
        self.calls = []
        self.stdout, self.stderr = io.StringIO(), io.StringIO()

    def invoke(self, adapter, service, verb, args, **kwargs):
        self.assertEqual(adapter.c, self.config)
        self.calls.append((service, verb, copy.deepcopy(args), kwargs))
        if (service, verb) == ("ssm", "start-session"):
            iid = args[1]
            self.assertIn(iid, (IID, PEER))
            self.assertEqual(args[:4], ["--target", iid, "--document-name", "example-document"])
            self.assertEqual(args[4], "--parameters")
            self.assertEqual(len(args), 6)
            command = json.loads(args[5])["command"][0]
            nonce = re.search(r"([0-9a-f]{32}):BEGIN", command)[1]
            if "group-maintenance prepare " in command:
                self.assertEqual(iid, IID)
                self.assertIn("group-maintenance prepare --sha256 " + NEW, shlex.split(command)[-1])
                self.assertEqual(kwargs, dict(timeout=360, raw=True))
                raise self.roll_module.Refusal(self.roll_module.TEXT["api"])
            self.assertIn("group-maintenance status); result=$?;", shlex.split(command)[-1])
            self.assertEqual(kwargs, dict(timeout=15, raw=True))
            return live.frame().replace(live.NONCE, nonce).replace(
                live.frame().splitlines()[1], json.dumps(self.fake.boxes[iid]))
        if (service, verb) == ("autoscaling", "update-auto-scaling-group"):
            self.assertEqual(args, ["--auto-scaling-group-name", self.config["group"], "--min-size", "1"])
            raise self.roll_module.Refusal(self.roll_module.TEXT["api"])
        self.assertIn((service, verb), {
            ("ec2", "describe-instances"),
            ("autoscaling", "describe-auto-scaling-groups"),
            ("autoscaling", "describe-auto-scaling-instances"),
            ("autoscaling", "describe-lifecycle-hooks"),
            ("autoscaling", "describe-scaling-activities"),
            ("elbv2", "describe-target-health"),
            ("ssm", "describe-instance-information"),
            ("s3api", "get-object"),
        })
        return self.fake.invoke(service, verb, args, **kwargs)

    def cli(self, *args):
        state_class = self.roll_module.State
        with patch.object(self.roll_module.os, "geteuid", return_value=0), \
                patch.object(self.roll_module, "State", side_effect=lambda c, **kw:
                             state_class(c, owner=os.getuid(), **kw)), \
                patch.object(self.roll_module.AWS, "invoke", autospec=True, side_effect=self.invoke), \
                redirect_stdout(self.stdout), redirect_stderr(self.stderr):
            return self.entry.main(["--config", str(self.config_path),
                                    "--attended-by", "argv operator", *args])

    def seed(self, kind="roll", validated=True):
        tx = "probe-argv-test" if kind == "probe" else "argv-test"
        with self.store.lock(), closing(self.store.create(dict(
                kind=kind, transaction=tx, config=self.config, iid=IID,
                new=NEW, attended_by="argv operator"))) as journal:
            if validated:
                status = self.fake.boxes[IID]
                journal.add("validated", old=OLD, new=OLD if kind == "probe" else NEW,
                            n=2, members=sorted((IID, PEER)), template=self.template,
                            original_process=status["edge"]["identity"],
                            identity={k: status[k] for k in
                                      ("iid", "boot_id", "account", "region", "group", "config_digest", "box_ref")})
        return tx

    def assert_first_group(self):
        self.assertEqual(self.calls[0], ("autoscaling", "describe-auto-scaling-groups",
            ["--auto-scaling-group-names", self.config["group"]], {}))

    def assert_refusal(self, reason):
        self.assertEqual(self.stderr.getvalue(),
                         self.roll_module.TEXT["refused"].format(reason=self.roll_module.TEXT[reason]) + "\n")


class RollArgvTests(CLIHarness, unittest.TestCase):
    roll_module = entry = roll

    def setUp(self):
        super().setUp()
        with self.store.lock():
            self.store.write(self.store.observation, dict(v=1, group_arn=self.config["group_arn"],
                hook=self.config["hook"], template=self.template, documented_no_hook=True))

    def test_plan(self):
        self.assertEqual(self.cli("plan", "--member", IID, "--to-sha256", NEW), 0)
        self.assert_first_group()
        self.assertEqual(self.stderr.getvalue(), "")
        paths = list(self.store.directory.glob("plan-*.log"))
        self.assertEqual(len(paths), 1)
        with closing(roll.Journal(paths[0], os.getuid(), readonly=True)) as journal:
            self.assertEqual(journal.last("done")["refusals"], [])
            self.assertEqual(journal.events[0]["attended_by"], "argv operator")

    def check_roll(self, transaction=None):
        args = ["roll", "--member", IID, "--to-sha256", NEW]
        if transaction is not None:
            args += ["--transaction", transaction]
        self.assertEqual(self.cli(*args), 1)
        self.assert_first_group()
        self.assert_refusal("api")
        tx = self.store.active_id()
        if transaction is None:
            self.assertRegex(tx, r"^[0-9a-f]{32}$")
        else:
            self.assertEqual(tx, transaction)
        with closing(self.store.load(tx, readonly=True)) as journal:
            self.assertEqual(journal.events[0]["iid"], IID)
            self.assertEqual(journal.events[0]["new"], NEW)
            self.assertEqual(journal.events[0]["attended_by"], "argv operator")
            self.assertIsNotNone(journal.last("validated"))
            self.assertEqual(journal.last("intent")["args"], dict(iid=IID, verb="prepare", sha256=NEW))

    def test_roll_generated_transaction(self):
        self.check_roll()

    def test_roll_chosen_transaction(self):
        self.check_roll("B6_fault-2026_11_05")

    def test_resume(self):
        tx = self.seed()
        self.assertEqual(self.cli("resume", "--transaction", tx), 1)
        self.assertEqual(len(self.calls), 1)
        self.assertEqual(self.calls[0][:2], ("ssm", "start-session"))
        self.assert_refusal("api")

    def test_status(self):
        tx = self.seed()
        before = {p.name: p.read_bytes() for p in self.store.directory.iterdir()}
        with self.store.lock():
            self.assertEqual(self.cli("status", "--transaction", tx), 0)
        self.assertEqual(self.calls, [])
        self.assertEqual(self.stderr.getvalue(), "")
        status = json.loads(self.stdout.getvalue())
        self.assertEqual((status["transaction"], status["iid"], status["new_sha256"]), (tx, IID, NEW))
        self.assertEqual(before, {p.name: p.read_bytes() for p in self.store.directory.iterdir()})

    def test_return(self):
        tx = self.seed()
        self.assertEqual(self.cli("return", "--transaction", tx), 1)
        self.assert_first_group()
        self.assert_refusal("return_intent")

    def test_rollback(self):
        tx = self.seed()
        self.assertEqual(self.cli("rollback", "--member", IID, "--transaction", tx), 1)
        self.assertEqual(self.calls[0][:2], ("ssm", "start-session"))
        self.assert_refusal("held")

    def test_abandon(self):
        tx = self.seed(validated=False)
        self.assertEqual(self.cli("abandon", "--transaction", tx), 0)
        self.assertEqual(self.calls, [])
        self.assertEqual(self.stderr.getvalue(), "")
        self.assertIsNone(self.store.active_id())
        with closing(self.store.load(tx, readonly=True)) as journal:
            self.assertEqual(journal.last("done")["outcome"], "abandoned")
            self.assertEqual(journal.last("abandoned")["attended_by"], "argv operator")


class CloseLostArgvChecks:
    def seed_lost(self):
        tx = self.seed(kind=self.kind)
        self.fake.states[IID] = "Terminated"
        self.fake.ec2_state = "terminated"
        with self.store.lock(), closing(self.store.load(tx)) as journal:
            journal.add("intent", op="exit", args=dict(iid=IID))
        return tx

    def assert_reads_only(self):
        self.assertTrue(all((service, verb) in {
            ("autoscaling", "describe-auto-scaling-groups"),
            ("ec2", "describe-instances"),
        } for service, verb, _, _ in self.calls), self.calls)
        self.assertEqual(self.fake.writes, [])

    def assert_still_active(self, tx):
        self.assertEqual(self.store.active_id(), tx)
        with closing(self.store.load(tx, readonly=True)) as journal:
            self.assertIsNone(journal.last("lost-member-closed"))
            self.assertIsNone(journal.last("done"))
        self.assert_reads_only()

    def check_closed(self, tx):
        self.assertEqual(self.cli("close-lost", "--transaction", tx), 0)
        self.assertEqual(self.stderr.getvalue(), "")
        self.assertIsNone(self.store.active_id())
        self.assertEqual(self.calls, [
            ("autoscaling", "describe-auto-scaling-groups",
             ["--auto-scaling-group-names", self.config["group"]], {}),
            ("ec2", "describe-instances", ["--filters", "Name=instance-id,Values=" + IID], {}),
        ])
        self.assert_reads_only()
        with closing(self.store.load(tx, readonly=True)) as journal:
            self.assertEqual([r["kind"] for r in journal.events[-6:]],
                             ["intent", "response", "intent", "response", "lost-member-closed", "done"])
            closed = journal.last("lost-member-closed")
            self.assertEqual(closed["iid"], IID)
            self.assertEqual(closed["group"]["arn"], self.config["group_arn"])
            self.assertNotIn(IID, closed["group"]["members"])
            self.assertEqual(closed["describe"]["state"], self.fake.ec2_state or "not-found")
            self.assertEqual(closed["describe"], journal.last("response", op="ec2_instance")["result"])
            self.assertEqual(journal.last("done")["outcome"], "failed-member-lost")
        self.assertIn(self.roll_module.TEXT["lost_closed"], self.stdout.getvalue())

    def test_close_lost_terminated_preserves_flags_and_status(self):
        tx = self.seed_lost()
        with self.store.lock():
            self.store.write(self.store.blocked, dict(transaction=tx, phase="Pending:Wait"))
            self.store.write(self.store.observation, dict(evidence="preserve exactly"))
        before = {p: p.read_bytes() for p in (self.store.blocked, self.store.observation)}
        self.check_closed(tx)
        self.assertEqual(before, {p: p.read_bytes() for p in before})
        self.assertIn(str(self.store.blocked), self.stdout.getvalue())
        self.stdout.seek(0)
        self.stdout.truncate()
        self.calls.clear()
        self.assertEqual(self.cli("status", "--transaction", tx), 0)
        self.assertEqual(json.loads(self.stdout.getvalue())["done"]["outcome"], "failed-member-lost")
        self.assertEqual(self.calls, [])
        saved = (self.store.directory / (tx + ".jsonl")).read_bytes()
        self.assertEqual(self.cli("close-lost", "--transaction", tx), 1)
        self.assertEqual(self.calls, [])
        self.assertEqual(saved, (self.store.directory / (tx + ".jsonl")).read_bytes())

    def test_close_lost_not_found(self):
        tx = self.seed_lost()
        self.fake.ec2_state = None
        self.check_closed(tx)

    def test_close_lost_refuses_present_group_states(self):
        tx = self.seed_lost()
        for state in ("Standby", "InService", "Pending", "Pending:Wait", "Terminating", "Terminated"):
            with self.subTest(state=state):
                original = self.fake.invoke
                def present(service, verb, args, **kwargs):
                    result = original(service, verb, args, **kwargs)
                    if verb == "describe-auto-scaling-groups":
                        member = self.fake.fixture(verb + ".json")["AutoScalingGroups"][0]["Instances"][0]
                        member.update(InstanceId=IID, LifecycleState=state)
                        result["AutoScalingGroups"][0]["Instances"].append(member)
                    return result
                with patch.object(self.fake, "invoke", side_effect=present):
                    self.assertEqual(self.cli("close-lost", "--transaction", tx), 1)
                self.assert_still_active(tx)

    def test_close_lost_refuses_nonterminal_ec2_states(self):
        tx = self.seed_lost()
        for state in ("pending", "running", "shutting-down", "stopping", "stopped", "unknown", "not-found"):
            with self.subTest(state=state):
                self.fake.ec2_state = state
                self.assertEqual(self.cli("close-lost", "--transaction", tx), 1)
                self.assert_still_active(tx)

    def test_close_lost_refuses_read_errors(self):
        tx = self.seed_lost()
        for verb in ("describe-auto-scaling-groups", "describe-instances"):
            with self.subTest(verb=verb):
                original = self.fake.invoke
                def fail(service, called, args, **kwargs):
                    if called == verb:
                        raise self.roll_module.Uncertain(self.roll_module.TEXT["api"])
                    return original(service, called, args, **kwargs)
                with patch.object(self.fake, "invoke", side_effect=fail):
                    self.assertEqual(self.cli("close-lost", "--transaction", tx), 1)
                self.assert_still_active(tx)

    def test_close_lost_refuses_wrong_group_identity(self):
        tx = self.seed_lost()
        original = self.fake.invoke
        def replaced(service, verb, args, **kwargs):
            result = original(service, verb, args, **kwargs)
            if verb == "describe-auto-scaling-groups":
                result["AutoScalingGroups"][0]["AutoScalingGroupARN"] += "-recreated"
            return result
        with patch.object(self.fake, "invoke", side_effect=replaced):
            self.assertEqual(self.cli("close-lost", "--transaction", tx), 1)
        self.assert_still_active(tx)

    def test_close_lost_refuses_invalid_ec2_evidence(self):
        tx = self.seed_lost()
        for fault in ("missing", "pagination", "owner", "iid", "duplicate", "state", "reservations"):
            with self.subTest(fault=fault):
                original = self.fake.invoke
                def invalid(service, verb, args, **kwargs):
                    result = original(service, verb, args, **kwargs)
                    if verb == "describe-instances":
                        reservation = result["Reservations"][0]
                        instance = reservation["Instances"][0]
                        if fault == "missing":
                            result = {}
                        elif fault == "pagination":
                            result["NextToken"] = "more-results"
                        elif fault == "owner":
                            reservation["OwnerId"] = "999999999999"
                        elif fault == "iid":
                            instance["InstanceId"] = PEER
                        elif fault == "duplicate":
                            reservation["Instances"].append(copy.deepcopy(instance))
                        elif fault == "state":
                            instance.pop("State")
                        elif fault == "reservations":
                            result["Reservations"] = {}
                    return result
                with patch.object(self.fake, "invoke", side_effect=invalid):
                    self.assertEqual(self.cli("close-lost", "--transaction", tx), 1)
                self.assert_still_active(tx)

    def test_close_lost_refuses_no_journal(self):
        self.assertEqual(self.cli("close-lost", "--transaction", "missing"), 1)
        self.assertEqual(self.calls, [])

    def test_close_lost_refuses_finished_journal_even_with_active_pointer(self):
        tx = self.seed_lost()
        with self.store.lock(), closing(self.store.load(tx)) as journal:
            journal.add("done", outcome="failed-member-lost")
        self.assertEqual(self.cli("close-lost", "--transaction", tx), 1)
        self.assertEqual(self.calls, [])
        self.assertEqual(self.store.active_id(), tx)

    def test_close_lost_refuses_wrong_kind(self):
        tx = self.seed(kind="probe" if self.kind == "roll" else "roll")
        self.assertEqual(self.cli("close-lost", "--transaction", tx), 1)
        self.assertEqual(self.calls, [])
        self.assert_still_active(tx)

    def test_close_lost_refuses_without_active_pointer(self):
        tx = self.seed_lost()
        self.store.active.unlink()
        self.assertEqual(self.cli("close-lost", "--transaction", tx), 1)
        self.assertEqual(self.calls, [])
        with closing(self.store.load(tx, readonly=True)) as journal:
            self.assertIsNone(journal.last("done"))

    def test_close_lost_obeys_group_lock(self):
        tx = self.seed_lost()
        with self.store.lock():
            self.assertEqual(self.cli("close-lost", "--transaction", tx), 1)
        self.assertEqual(self.calls, [])
        self.assert_still_active(tx)

    def test_later_roll_can_start(self):
        tx = self.seed_lost()
        self.check_closed(tx)
        self.fake.states[IID] = "InService"
        with self.store.lock():
            self.store.write(self.store.observation, dict(v=1, group_arn=self.config["group_arn"],
                hook=self.config["hook"], template=self.template, documented_no_hook=True))
        # The argv harness refuses prepare, after the new roll becomes active.
        self.entry = self.roll_module
        self.assertEqual(self.cli("roll", "--member", IID, "--to-sha256", NEW,
                                  "--transaction", "after-loss"), 1)
        self.assertEqual(self.store.active_id(), "after-loss")
        with closing(self.store.load("after-loss", readonly=True)) as journal:
            self.assertIsNotNone(journal.last("validated"))
        self.assertFalse(any(service == "autoscaling" and not verb.startswith("describe-")
                             for service, verb, _, _ in self.calls))


class RollCloseLostArgvTests(CloseLostArgvChecks, CLIHarness, unittest.TestCase):
    roll_module = entry = roll
    kind = "roll"


class StandbyTests(unittest.TestCase):
    def setUp(self):
        base = os.environ.get("TMPDIR") or str(Path.home() / ".cache")
        self.tmp = tempfile.TemporaryDirectory(prefix="region-roll-test-", dir=base)
        self.addCleanup(self.tmp.cleanup)
        self.config = test_config(self.tmp.name)
        self.fake = Fake(self.config)
        self.output = io.StringIO()
        self.store = roll.State(self.config, owner=os.geteuid())
        self.store.observation.write_text(json.dumps(dict(
            v=1, group_arn=self.config["group_arn"], hook=self.config["hook"],
            template=self.fake.perform("group", {})["template"], documented_no_hook=True)))
        self.store.observation.chmod(0o600)

    def engine(self, journal=None):
        return roll.Operator(self.config, self.fake, self.store, journal=journal,
                             clock=lambda: self.fake.now, sleep=self.fake.sleep,
                             output=self.output, attended_by="test operator")

    def run_roll(self):
        with self.store.lock():
            op = self.engine()
            try:
                return op.roll(IID, NEW)
            finally:
                if op.j:
                    op.j.close()

    def resume(self, returning=False):
        with self.store.lock():
            journal = self.store.load(self.store.active_id())
            try:
                op = self.engine(journal)
                return op.return_member() if returning else op.resume()
            finally:
                journal.close()

    def assert_retained(self):
        self.assertEqual(set(self.fake.states), {IID, PEER})
        self.assertEqual(self.fake.launches, 0)
        self.assertEqual(self.fake.abandons, 0)
        self.assertTrue(all(op != "desired" for op, _ in self.fake.calls))

    def test_standby_roll_order(self):
        self.run_roll()
        self.assertEqual(self.fake.writes, ["prepare", "minimum", "enter", "permit", "apply",
                                           "exit", "minimum", "revoke"])
        self.assertEqual((self.fake.minimum, self.fake.desired, self.fake.maximum), (2, 2, 2))
        self.assertEqual(self.fake.boxes[IID]["binary_sha256"], NEW)
        self.assertIsNone(self.store.active_id())
        self.assert_retained()

    def test_standby_response_loss(self):
        for boundary in range(1, 9):
            with self.subTest(boundary=boundary):
                self.setUp()
                self.fake.fault, self.fake.fault_at = "loss", boundary
                try:
                    self.run_roll()
                except (roll.Refusal, roll.Uncertain):
                    pass
                if self.store.active_id():
                    self.resume()
                self.assertEqual(self.fake.states[IID], "InService")
                self.assertEqual(self.fake.exits, 1)
                self.assert_retained()

    def test_standby_resume(self):
        for boundary in range(1, 9):
            with self.subTest(boundary=boundary):
                self.setUp()
                self.fake.fault, self.fake.fault_at = "death", boundary
                with self.assertRaises(Death):
                    self.run_roll()
                self.resume()
                self.assertEqual(self.fake.minimum, 2)
                self.assertEqual(self.fake.exits, 1)
                self.assert_retained()

    def test_standby_resume_before_every_write(self):
        for boundary in range(1, 9):
            with self.subTest(boundary=boundary):
                self.setUp()
                self.fake.fail_before = True
                self.fake.fault_at = boundary
                with self.assertRaises(Death):
                    self.run_roll()
                self.resume()
                self.assertEqual(self.fake.minimum, 2)
                self.assertEqual(self.fake.exits, 1)
                self.assert_retained()

    def test_standby_shared_outage(self):
        # The fault starts only after preparation and peer preflight.
        self.fake.after = lambda name: setattr(self.fake, "outage", True) if name == "permit" else None
        with self.assertRaises(roll.Refusal):
            self.run_roll()
        self.assertEqual(self.fake.states[IID], "Standby")
        self.assertGreaterEqual(self.fake.now, 1800000900)
        self.assertEqual((self.fake.exits, self.fake.continues), (0, 0))
        self.assertIsNotNone(self.store.active_id())
        self.assert_retained()
        self.fake.outage = False
        self.fake.admitted = True
        self.fake.boxes[IID]["health"] = dict(state="healthy", code=200)
        self.resume()
        self.assert_retained()

    def test_standby_exit_pending_wait(self):
        CutTests.test_hook_is_divergence_without_completion(self)

    def test_standby_exit_pending_wait_resume_and_loss(self):
        for before, fault in ((False, "death"), (True, "death"), (False, "loss")):
            with self.subTest(before=before, fault=fault):
                self.setUp()
                self.fake.hook = True
                self.fake.fail_before = before
                self.fake.fault, self.fake.fault_at = fault, 6
                with self.assertRaises((Death, roll.Refusal)):
                    self.run_roll()
                with self.assertRaises(roll.Refusal):
                    self.resume()
                self.assertEqual(self.fake.continues, 0)
                self.assertEqual(self.fake.exits, 1)
                self.assertEqual(self.fake.states[IID], "Pending:Wait")
                self.assertTrue(self.store.blocked.exists())
                self.assert_retained()

    def test_standby_exit_pending_wait_admission_loss(self):
        CutTests.test_default_abandon_and_resume_stay_failed(self)

    def test_precheck_failures_before_minimum(self):
        cases = (lambda: setattr(self.fake, "online", False),
                 lambda: setattr(self.fake, "prepare_bad", True),
                 lambda: setattr(self.fake, "minimum", 1),
                 lambda: self.fake.boxes[IID].update(group="wrong"),
                 lambda: self.fake.boxes[PEER]["health"].update(state="unknown"),
                 lambda: setattr(self.fake, "admitted", False))
        for change in cases:
            with self.subTest(change=change):
                self.setUp()
                change()
                with self.assertRaises(roll.Refusal):
                    self.run_roll()
                self.assertNotIn("minimum", self.fake.writes)
                self.assertNotIn("enter", self.fake.writes)

    def test_lock_refuses_second_writer(self):
        with self.store.lock():
            with self.assertRaises(roll.Refusal):
                self.run_roll()
        self.assertEqual(self.fake.writes, [])

    def test_rollback_same_transaction(self):
        self.fake.fault, self.fake.fault_at = "death", 5
        with self.assertRaises(Death):
            self.run_roll()
        tx = self.store.active_id()
        with self.store.lock():
            op = self.engine(self.store.load(tx))
            try:
                op.rollback(IID)
            finally:
                op.j.close()
        self.assertEqual(self.fake.boxes[IID]["binary_sha256"], OLD)
        self.assertEqual(self.fake.writes[5:9], ["revoke", "permit", "rollback", "exit"])
        self.assertEqual(self.fake.used, {(tx, "apply"), (tx, "rollback")})
        self.assert_retained()

    def test_standby_rollback_crash_boundaries(self):
        for boundary in range(6, 12):
            with self.subTest(boundary=boundary):
                self.setUp()
                self.fake.fault, self.fake.fault_at = "death", 5
                with self.assertRaises(Death):
                    self.run_roll()
                tx = self.store.active_id()
                self.fake.fault_at = boundary
                with self.store.lock():
                    op = self.engine(self.store.load(tx))
                    try:
                        with self.assertRaises(Death):
                            op.rollback(IID)
                    finally:
                        op.j.close()
                self.resume()
                self.assertEqual(self.fake.boxes[IID]["binary_sha256"], OLD)
                self.assertEqual(self.fake.states[IID], "InService")
                self.assert_retained()

    def test_standby_preinservice_is_not_inservice(self):
        describe = self.fake.perform
        polls = 0

        def perform(op, a):
            nonlocal polls
            result = describe(op, a)
            if op == "exit":
                self.fake.states[IID] = "PreInService"
            if op == "group" and self.fake.states[IID] == "PreInService":
                polls += 1
                # Targets finish warming before the lifecycle transition.
                # Healthy targets alone must never authorize minimum restore.
                if polls == 9:
                    self.fake.states[IID] = "InService"
            if op == "minimum" and a["value"] == 2:
                self.assertEqual(self.fake.states[IID], "InService")
            return result

        self.fake.perform = perform
        self.run_roll()
        self.assertGreaterEqual(polls, 9)
        self.assertEqual(self.fake.exits, 1)

    def test_standby_pending_proceed_without_completion(self):
        perform = self.fake.perform
        polls = 0
        def delayed(op, a):
            nonlocal polls
            result = perform(op, a)
            if op == "exit":
                self.fake.states[IID] = "Pending:Proceed"
            if op == "group" and self.fake.states[IID] == "Pending:Proceed":
                polls += 1
                if polls == 3:
                    self.fake.states[IID] = "InService"
            return result
        self.fake.perform = delayed
        self.run_roll()
        self.assertGreaterEqual(polls, 3)
        self.assertEqual(self.fake.continues, 0)

    def test_fake_abandon_terminates_and_replaces(self):
        self.fake.hook = True
        self.fake.states[IID] = "Standby"
        self.fake.desired = self.fake.minimum = 1
        self.fake.request("exit", dict(iid=IID))
        self.assertTrue(self.fake.launch_receipt)
        self.fake.sleep(901)
        self.assertEqual(self.fake.abandons, 1)
        self.assertEqual(self.fake.states[IID], "Terminated")
        self.assertEqual(self.fake.states["i-" + "3" * 17], "Pending:Wait")
        self.assertNotIn(IID, self.fake.request("group", {})["members"])
        self.assertEqual(self.fake.launches, 1)


    def test_standby_return_process_or_transaction_changes(self):
        for kind in ("process", "transaction", "boot"):
            with self.subTest(kind=kind):
                self.setUp()
                self.fake.fault, self.fake.fault_at = "death", 5
                with self.assertRaises(Death):
                    self.run_roll()
                if kind == "transaction":
                    self.fake.boxes[IID]["permit"]["transaction"] = "other"
                elif kind == "boot":
                    self.fake.boxes[IID]["boot_id"] = "other"
                else:
                    self.fake.boxes[IID]["edge"]["identity"] = self.fake.boxes[IID]["boot_id"] + ":100:100"
                with self.assertRaises(roll.Refusal):
                    self.resume(returning=True)
                self.assertEqual(self.fake.exits, 0)
                self.assert_retained()

    def test_standby_post_exit_api_loss_is_resumable(self):
        self.fake.hook = True
        self.fake.fault, self.fake.fault_at = "loss", 6
        request = self.fake.request

        def fail_describe(op, a):
            if op == "group" and self.fake.exits:
                raise roll.Uncertain("API unavailable")
            return request(op, a)

        self.fake.request = fail_describe
        with self.assertRaises(roll.Uncertain):
            self.run_roll()
        self.assertLess(self.fake.now, self.fake.deadline)
        self.assertEqual(self.fake.continues, 0)
        self.assertFalse(self.store.blocked.exists())
        self.fake.request = request
        with self.assertRaises(roll.Refusal):
            self.resume()
        self.assertTrue(self.store.blocked.exists())

    def test_consumed_uncertain_action_never_replays(self):
        self.fake.fault, self.fake.fault_at = "death", 5
        with self.assertRaises(Death):
            self.run_roll()
        self.fake.boxes[IID]["binary_sha256"] = OLD
        before = list(self.fake.writes)
        with self.assertRaises(roll.Refusal):
            self.resume()
        self.assertEqual(self.fake.writes, before)
        self.assertEqual(self.fake.states[IID], "Standby")

    def test_permit_readiness_requires_action_and_unconsumed(self):
        for field, value in (("accepted", False), ("consumed", True), ("action", "repair")):
            with self.subTest(field=field):
                self.setUp()
                self.fake.fault, self.fake.fault_at = "death", 4
                with self.assertRaises(Death):
                    self.run_roll()
                original = self.fake.perform

                def status(op, a):
                    result = original(op, a)
                    if op == "session" and a["verb"] == "status" and a["iid"] == IID:
                        result["permit"][field] = value
                    return result

                self.fake.perform = status
                with self.assertRaises(roll.Refusal):
                    self.resume()
                self.assertNotIn("apply", self.fake.writes)

    def test_stale_and_racing_readiness(self):
        for race in ("generation", "slow", "restart"):
            with self.subTest(race=race):
                self.setUp()
                request = self.fake.request

                def racing(op, a):
                    result = request(op, a)
                    if op == "edges":
                        if race == "generation":
                            result["generation"] = self.fake.boxes[IID]["edge"]["started_at"]
                        elif race == "slow":
                            self.fake.sleep(61)
                        else:
                            self.fake.boxes[IID]["edge"]["identity"] += "-restarted"
                    return result

                self.fake.request = racing
                with self.assertRaises(roll.Refusal):
                    self.run_roll()
                self.assertEqual(self.fake.writes, [])

    def test_journal_missing_or_corrupt_refuses_before_write(self):
        for fault in ("missing", "partial", "changed", "lost-active", "symlink"):
            with self.subTest(fault=fault):
                self.setUp()
                self.fake.fault, self.fake.fault_at = "death", 3
                with self.assertRaises(Death):
                    self.run_roll()
                tx = self.store.active_id()
                path = self.store.directory / (tx + ".jsonl")
                if fault == "missing":
                    path.unlink()
                elif fault == "partial":
                    with path.open("ab") as file:
                        file.write(b'{"partial":')
                elif fault == "changed":
                    data = path.read_bytes().replace(NEW.encode(), OLD.encode(), 1)
                    path.write_bytes(data)
                elif fault == "lost-active":
                    self.store.active.unlink()
                else:
                    original = path.with_suffix(".saved")
                    path.rename(original)
                    path.symlink_to(original)
                before = list(self.fake.writes)
                with self.assertRaises((roll.Refusal, OSError)):
                    self.resume()
                self.assertEqual(before, self.fake.writes)

    def test_plan_collects_refusals_without_mutation(self):
        self.fake.minimum = 1
        self.fake.online = False
        self.fake.tg[PEER] = "unhealthy"
        with self.store.lock():
            op = self.engine()
            try:
                self.assertFalse(op.plan(IID, NEW))
            finally:
                op.j.close()
        self.assertEqual(self.fake.writes, [])
        self.assertIn(roll.TEXT["offline"], self.output.getvalue())
        self.assertIn(roll.TEXT["shape"], self.output.getvalue())
        self.assertIn(roll.TEXT["peer"], self.output.getvalue())


class CutTests(unittest.TestCase):
    setUp = StandbyTests.setUp
    engine = StandbyTests.engine
    run_roll = StandbyTests.run_roll
    resume = StandbyTests.resume

    def test_hook_is_divergence_without_completion(self):
        for admitted in (True, False):
            with self.subTest(admitted=admitted):
                self.setUp()
                self.fake.hook = True
                self.fake.loss_after_exit = not admitted
                with self.assertRaises(roll.Refusal):
                    self.run_roll()
                self.assertEqual(self.fake.states[IID], "Pending:Wait")
                self.assertEqual(self.fake.continues, 0)
                self.assertFalse(any(op == "complete" for op, _ in self.fake.calls))
                self.assertTrue(self.store.blocked.exists())
                self.assertIn("ALERT", self.output.getvalue())
                with closing(self.store.load(self.store.active_id())) as j:
                    self.assertIsNotNone(j.last("return-hook"))
                    self.assertIsNotNone(j.last("alert"))
                    self.assertIsNone(j.last("done"))
                self.assertLess(self.fake.now, self.fake.deadline)
                writes = list(self.fake.writes)
                with self.assertRaises(roll.Refusal):
                    self.resume()
                self.assertEqual(self.fake.writes, writes)

    def test_default_abandon_and_resume_stay_failed(self):
        self.fake.hook = True
        with self.assertRaises(roll.Refusal):
            self.run_roll()
        self.fake.sleep(900)
        self.assertEqual(self.fake.states[IID], "Terminated")
        self.assertEqual((self.fake.abandons, self.fake.launches), (1, 1))
        for _ in range(2):
            with self.assertRaises(roll.FailedProbe):
                self.resume()
            with closing(self.store.load(self.store.active_id())) as j:
                self.assertIsNotNone(j.last("failed-probe"))
                self.assertIsNone(j.last("done"))
        self.assertIn("FAIL", self.output.getvalue())
        self.assertEqual(self.fake.continues, 0)
        self.assertFalse(any(op == "complete" for op, _ in self.fake.calls))
        writes = list(self.fake.writes)
        with self.assertRaisesRegex(roll.Refusal, roll.TEXT["blocked"]):
            self.engine().preflight(IID, NEW)
        self.assertEqual(self.fake.writes, writes)

    def test_hook_observed_before_target_describe_error_blocks(self):
        self.fake.hook = True
        request = self.fake.request
        def unavailable(op, args):
            if op == "targets" and self.fake.states[IID] == "Pending:Wait":
                raise roll.Uncertain("targets unavailable")
            return request(op, args)
        self.fake.request = unavailable
        with self.assertRaises(roll.Refusal):
            self.run_roll()
        self.assertTrue(self.store.blocked.exists())
        self.assertEqual(self.fake.continues, 0)
        with closing(self.store.load(self.store.active_id())) as j:
            self.assertIsNotNone(j.last("return-hook"))
            self.assertIsNone(j.last("done"))

    def test_death_during_divergence_recording(self):
        for boundary in ("response", "snapshot", "return-hook", "alert"):
            with self.subTest(boundary=boundary):
                self.setUp()
                self.fake.hook = True
                add = roll.Journal.add
                def die(j, kind, **data):
                    row = add(j, kind, **data)
                    if kind == boundary and self.fake.states[IID] == "Pending:Wait" and (kind != "response" or data.get("op") == "group"):
                        raise Death(kind)
                    return row
                with patch.object(roll.Journal, "add", die):
                    with self.assertRaises(Death):
                        self.run_roll()
                self.fake.states[IID] = "InService"
                self.fake.deadline = None
                # A partial divergence record is repaired with an alert first.
                for _ in range(2):
                    with self.assertRaises(roll.Refusal):
                        self.resume()
                self.assertEqual(self.fake.states[IID], "Standby")
                self.assertTrue(self.store.blocked.exists())
                self.assertEqual(self.fake.continues, 0)
                with closing(self.store.load(self.store.active_id())) as j:
                    self.assertIsNotNone(j.last("return-hook"))
                    self.assertIsNotNone(j.last("divergence-held"))
                    self.assertIsNone(j.last("done"))

    def test_provider_return_without_tool_completion_is_held(self):
        self.fake.hook = True
        with self.assertRaises(roll.Refusal):
            self.run_roll()
        self.fake.states[IID] = "InService"
        self.fake.admitted = False
        self.fake.deadline = None
        with self.assertRaises(roll.DivergenceHeld):
            self.resume()
        self.assertEqual(self.fake.states[IID], "Standby")
        self.assertEqual(self.fake.tg[IID], "unused")
        self.assertEqual((self.fake.minimum, self.fake.desired), (1, 1))
        self.assertEqual(self.fake.continues, 0)


class RoundOneTests(unittest.TestCase):
    setUp = StandbyTests.setUp
    engine = StandbyTests.engine
    run_roll = StandbyTests.run_roll
    resume = StandbyTests.resume
    assert_retained = StandbyTests.assert_retained

    def pause_after_apply(self):
        self.fake.fault, self.fake.fault_at = "death", 5
        with self.assertRaises(Death):
            self.run_roll()

    def test_prepare_previous_results_refuse_before_group_write(self):
        for previous, message in (("applied", "already applied"),
                                  ("rolled-back", "already rolled back"),
                                  ("rollback-failed", "rollback failed")):
            with self.subTest(previous=previous):
                self.setUp()
                self.fake.previous_result = previous
                with self.assertRaisesRegex(roll.Refusal, message):
                    self.run_roll()
                self.assertEqual(self.fake.writes, ["prepare"])

    def test_release_floor_matches_go(self):
        floor = "v0.34.0"
        for version, below in (("v0.33.99", True), ("0.33.0", True), ("v0.34.0", False),
                               ("1.0.0", False), ("0.9.0", True), ("dev", False),
                               ("v00.33.0", False), ("0.33.0-1", False),
                               ("v0.33.0+build", False), ("v0.33.0\n", False),
                               ("v0.33.0000000000", False), ("v0.33.١", False)):
            with self.subTest(version=version):
                self.assertEqual(roll.below_floor(version, floor), below)
        self.fake.version = "v0.33.0"
        with self.assertRaises(roll.Refusal):
            self.run_roll()
        self.assertEqual(self.fake.writes, ["prepare"])
        for value in ("dev", "v0.034.0", "v0.34", "0.34.0-1", "v1000000000.0.0"):
            with self.assertRaises(roll.Refusal):
                roll.validate_config(dict(self.config, min_release=value))
        c = dict(self.config)
        del c["min_release"]
        with self.assertRaises(roll.Refusal):
            roll.validate_config(c)

    def test_wrong_digest_or_unchanged_process_is_immediate(self):
        for action in ("apply", "rollback"):
            for bad in ("digest", "process"):
                with self.subTest(action=action, bad=bad):
                    self.setUp()
                    if action == "rollback":
                        self.pause_after_apply()
                    before = copy.deepcopy(self.fake.boxes[IID])
                    def damage(name):
                        if name == action:
                            if bad == "digest":
                                self.fake.boxes[IID]["binary_sha256"] = "d" * 64
                            else:
                                self.fake.boxes[IID]["edge"] = before["edge"]
                    self.fake.after = damage
                    started = self.fake.now
                    with self.assertRaises(roll.Refusal):
                        if action == "apply":
                            self.run_roll()
                        else:
                            with self.store.lock():
                                op = self.engine(self.store.load(self.store.active_id()))
                                try:
                                    op.rollback(IID)
                                finally:
                                    op.j.close()
                    self.assertLess(self.fake.now - started, 10)
                    self.assertIn("ALERT", self.output.getvalue())
                    self.assertEqual(self.fake.states[IID], "Standby")
                    self.assertEqual(self.fake.exits, 0)
                    self.assertEqual(self.fake.boxes[IID]["permit"]["state"], "present")

    def test_publication_lag_and_two_second_margin(self):
        self.fake.publication_lag = 20
        self.run_roll()
        self.assertGreaterEqual(self.fake.now, 1800000020)
        for lag in (0, 1, 1.999):
            with self.subTest(lag=lag):
                self.setUp()
                self.pause_after_apply()
                self.fake.publication_lag = lag
                with self.assertRaises(roll.Refusal):
                    self.resume()
                self.assertEqual(self.fake.exits, 0)

    def test_readiness_clock_starts_at_first_response_and_peers_get_sixty(self):
        request = self.fake.request
        def slow_status(op, a):
            if op == "session" and a["verb"] == "status":
                self.fake.sleep(20 if a["iid"] == PEER else 3)
            return request(op, a)
        self.fake.request = slow_status
        self.run_roll()
        self.assertEqual(self.fake.exits, 1)


    def test_observation_age_includes_first_response_journal_flush(self):
        engine = self.engine()
        original = engine.event
        responses = 0
        def delayed(kind, **data):
            nonlocal responses
            result = original(kind, **data)
            if kind == "response" and data.get("op") == "session":
                responses += 1
                if responses == 1:
                    self.fake.sleep(10)
            return result
        engine.event = delayed
        start = self.fake.now
        ready = engine.readiness(IID)
        self.assertEqual(ready["observed"], start)

    def test_divergence_hold_crash_and_response_loss(self):
        for before, fault in ((False, "death"), (True, "death"), (False, "loss")):
            with self.subTest(before=before, fault=fault):
                self.setUp()
                self.fake.hook = True
                with self.assertRaises(roll.Refusal):
                    self.run_roll()
                self.fake.states[IID] = "InService"
                self.fake.deadline = None
                self.fake.fail_before = before
                self.fake.fault, self.fake.fault_at = fault, 7
                with self.assertRaises((Death, roll.Refusal)):
                    self.resume()
                with self.assertRaises(roll.DivergenceHeld):
                    self.resume()
                writes = list(self.fake.writes)
                with self.assertRaises(roll.DivergenceHeld):
                    self.resume(returning=True)
                self.assertEqual(writes, self.fake.writes)
                self.assertEqual(self.fake.continues, 0)
                self.assertEqual(self.fake.states[IID], "Standby")
                self.assertEqual((self.fake.minimum, self.fake.desired), (1, 1))
                self.assertEqual(self.fake.writes.count("enter"), 2)
                self.assert_retained()

    def test_cut_apply_terminates_session_then_reads_status(self):
        request = self.fake.request
        def timeout(op, a):
            if op == "terminate_session":
                self.fake.calls.append((op, a))
                return {}
            result = request(op, a)
            if op == "session" and a["verb"] == "apply":
                self.fake.last_session_id = "owned-session"
                raise roll.Uncertain("timeout", timeout=True)
            return result
        self.fake.request = timeout
        with self.assertRaises(roll.Uncertain):
            self.run_roll()
        index = next(i for i, (op, a) in enumerate(self.fake.calls)
                     if op == "session" and a["verb"] == "apply")
        self.assertEqual(self.fake.calls[index + 1:index + 3], [
            ("terminate_session", {"session_id": "owned-session"}),
            ("session", {"iid": IID, "verb": "status"})])

    def test_unexpected_exit_success_is_journaled_before_describe(self):
        request = self.fake.request
        def unexpected(op, a):
            result = request(op, a)
            return {"outcome": "uncertain-success", "response": {}} if op == "exit" else result
        self.fake.request = unexpected
        self.run_roll()
        path = next(self.store.directory.glob("*.jsonl"))
        j = roll.Journal(path, self.store.owner, readonly=True)
        try:
            response = j.last("response", op="exit")
            self.assertEqual(response["result"]["outcome"], "uncertain-success")
            following = next(r for r in j.events[response["seq"] + 1:] if r["kind"] == "intent")
            self.assertEqual(following["op"], "group")
        finally:
            j.close()

    def test_tty_operator_identity_is_recorded(self):
        with patch.dict(os.environ, {"SUDO_USER": "example-operator"}):
            engine = roll.Operator(self.config, self.fake, self.store)
        self.assertEqual(engine.attended, "example-operator")
        with patch.dict(os.environ, {"SUDO_USER": ""}), patch.object(roll.getpass, "getuser", return_value="login"):
            engine = roll.Operator(self.config, self.fake, self.store)
        self.assertEqual(engine.attended, "login")

    def test_expired_exit_observation_leaves_resumable_record(self):
        self.pause_after_apply()
        original = roll.Operator.event
        def delayed(engine, kind, **data):
            result = original(engine, kind, **data)
            if kind == "intent" and data.get("op") == "exit":
                self.fake.sleep(6)
            return result
        with patch.object(roll.Operator, "event", delayed):
            with self.assertRaises(roll.Refusal):
                self.resume()
        self.assertEqual(self.fake.exits, 0)
        self.assertFalse(self.store.blocked.exists())
        self.resume()
        self.assertEqual(self.fake.exits, 1)

    def test_ordinary_describe_blip_and_interrupt_do_not_block(self):
        for failure in (roll.Uncertain("describe blip"), KeyboardInterrupt()):
            with self.subTest(failure=type(failure).__name__):
                self.setUp()
                request = self.fake.request
                def fail(op, a):
                    if op == "group" and self.fake.exits:
                        raise failure
                    return request(op, a)
                self.fake.request = fail
                with self.assertRaises(type(failure)):
                    self.run_roll()
                self.assertFalse(self.store.blocked.exists())
                j = self.store.load(self.store.active_id())
                try:
                    self.assertIsNone(j.last("failed-probe"))
                    self.assertEqual(j.last("error")["error"], type(failure).__name__)
                finally:
                    j.close()
                self.fake.request = request
                self.resume()

    def test_unknown_or_replaced_member_is_explicit_failed_probe(self):
        for phase in ("Unknown", "Terminated", "replaced"):
            with self.subTest(phase=phase):
                self.setUp()
                def alter(name):
                    if name == "exit":
                        self.fake.states[IID] = "Terminated" if phase == "replaced" else phase
                        if phase == "replaced":
                            self.fake.states["i-" + "3" * 17] = "InService"
                self.fake.after = alter
                with self.assertRaises(roll.Refusal):
                    self.run_roll()
                j = self.store.load(self.store.active_id())
                try:
                    self.assertIsNotNone(j.last("failed-probe"))
                    if phase != "Unknown":
                        self.assertIn("member terminated or replaced: failed probe", j.last("failed-probe")["reason"])
                finally:
                    j.close()

    def test_external_minimum_change_is_not_adopted(self):
        self.fake.after = lambda name: setattr(self.fake, "minimum", 1) if name == "prepare" else None
        with self.assertRaises(roll.Refusal):
            self.run_roll()
        self.assertEqual(self.fake.writes, ["prepare"])

    def test_fake_capacity_rules(self):
        with self.assertRaises(ValidationError):
            self.fake.request("enter", dict(iid=IID, decrement=True))
        self.fake.desired = self.fake.minimum = 1
        self.fake.request("minimum", {"value": 2})
        self.assertEqual(self.fake.desired, 2)


    def test_resume_reads_status_first_after_cut_apply(self):
        self.pause_after_apply()
        self.fake.calls.clear()
        self.resume()
        self.assertEqual(self.fake.calls[0], ("session", dict(iid=IID, verb="status")))

    def test_status_is_lock_free_and_read_only(self):
        self.pause_after_apply()
        config = Path(self.tmp.name) / "config.json"
        config.write_text(json.dumps(self.config))
        before = {p.name: p.read_bytes() for p in self.store.directory.iterdir()}
        state_class = roll.State
        with self.store.lock(), patch.object(roll.os, "geteuid", return_value=0), \
                patch.object(roll, "State", side_effect=lambda c, **kw: state_class(c, owner=os.getuid(), **kw)), \
                patch.object(roll.sys, "stdout", self.output):
            rc = roll.main(["--config", str(config), "--attended-by", "tester", "status",
                            "--transaction", self.store.active_id()])
        self.assertEqual(rc, 0)
        self.assertEqual(before, {p.name: p.read_bytes() for p in self.store.directory.iterdir()})


class RollTransactionTests(unittest.TestCase):
    setUp = StandbyTests.setUp
    engine = StandbyTests.engine
    run_roll = StandbyTests.run_roll

    def test_chosen_transaction_cli_reaches_journal_active_and_permit(self):
        tx = "B6_fault-2026_11_05"
        config = Path(self.tmp.name) / "config.json"
        config.write_text(json.dumps(self.config))
        op = self.engine()
        observed = []

        def after(name):
            if name == "permit":
                observed.append(self.store.read(self.store.active))
                self.assertEqual(op.j.events[0]["transaction"], tx)
                self.assertEqual(self.fake.boxes[IID]["permit"]["transaction"], tx)

        self.fake.after = after
        with patch.object(roll.os, "geteuid", return_value=0), \
                patch.object(roll, "State", return_value=self.store), \
                patch.object(roll, "AWS", return_value=self.fake), \
                patch.object(roll, "Operator", return_value=op):
            rc = roll.main(["--config", str(config), "--attended-by", "tester", "roll",
                            "--member", IID, "--to-sha256", NEW, "--transaction", tx])
        self.assertEqual(rc, 0)
        self.assertEqual(observed, [{"transaction": tx}])
        with closing(self.store.load(tx)) as journal:
            self.assertEqual(journal.events[0]["transaction"], tx)
            self.assertIsNotNone(journal.last("done"))
        self.assertIsNone(self.store.active_id())

    def test_finished_transaction_refuses_without_calls_or_writes(self):
        self.run_roll()
        tx = next(self.store.directory.glob("*.jsonl")).stem
        self.fake.calls.clear()
        with self.store.lock():
            before = {p.name: p.read_bytes() for p in self.store.directory.iterdir()}
            with self.assertRaisesRegex(roll.Refusal, roll.TEXT["record"]):
                self.engine().roll(IID, OLD, transaction=tx)
            self.assertEqual(before, {p.name: p.read_bytes() for p in self.store.directory.iterdir()})
        self.assertEqual(self.fake.calls, [])
        self.assertFalse(self.store.active.exists())

    def test_unfinished_transaction_refuses_without_calls_or_writes(self):
        tx = "unfinished-roll"
        with self.store.lock():
            with closing(self.store.create(dict(transaction=tx, config=self.config))):
                pass
            before = {p.name: p.read_bytes() for p in self.store.directory.iterdir()}
            with self.assertRaisesRegex(roll.Refusal, roll.TEXT["active"]):
                self.engine().roll(IID, NEW, transaction=tx)
            self.assertEqual(before, {p.name: p.read_bytes() for p in self.store.directory.iterdir()})
        self.assertEqual(self.fake.calls, [])

    def test_invalid_or_probe_transaction_refuses_before_state_access(self):
        for tx in ("", "../escape", "has.dot", "space id", "x" * 81, "id\n", "caf\u00e9", "probe-", "probe-test", 42):
            with self.subTest(transaction=tx), \
                    patch.object(self.store, "active_id", side_effect=AssertionError("state accessed")):
                before = {p.name: p.read_bytes() for p in self.store.directory.iterdir()}
                with self.assertRaisesRegex(roll.Refusal, roll.TEXT["record"]):
                    self.engine().roll(IID, NEW, transaction=tx)
                self.assertEqual(before, {p.name: p.read_bytes() for p in self.store.directory.iterdir()})
        self.assertEqual(self.fake.calls, [])

    def test_cli_invalid_or_probe_transaction_refuses_before_config_or_state(self):
        for tx in ("", "../escape", "x" * 81, "probe-test"):
            with self.subTest(transaction=tx), \
                    patch.object(roll.os, "geteuid", side_effect=AssertionError("validation was late")), \
                    patch.object(roll.Path, "read_bytes", side_effect=AssertionError("config read")), \
                    patch.object(roll, "State") as state, patch.object(roll, "AWS") as aws, \
                    patch.object(roll.sys, "stderr", self.output):
                self.assertEqual(roll.main([
                    "--config", "unused.json", "roll", "--member", IID,
                    "--to-sha256", NEW, "--transaction", tx]), 1)
                state.assert_not_called()
                aws.assert_not_called()
        self.assertEqual(self.fake.calls, [])

    def test_default_transaction_is_uuid_hex(self):
        self.run_roll()
        path, = self.store.directory.glob("*.jsonl")
        self.assertRegex(path.stem, r"^[0-9a-f]{32}$")
        with closing(self.store.load(path.stem)) as journal:
            self.assertEqual(journal.events[0]["transaction"], path.stem)
        self.assertEqual(self.fake.writes, ["prepare", "minimum", "enter", "permit", "apply",
                                           "exit", "minimum", "revoke"])


class RoundTwoTests(unittest.TestCase):
    setUp = StandbyTests.setUp
    engine = StandbyTests.engine
    run_roll = StandbyTests.run_roll
    resume = StandbyTests.resume
    assert_retained = StandbyTests.assert_retained

    def journal(self):
        j = self.store.load(self.store.active_id())
        self.addCleanup(j.close)
        return j

    def rollback(self):
        with self.store.lock():
            return self.engine(self.journal()).rollback(IID)

    def test_return_waits_for_warming_targets(self):
        for target in ("initial", "draining", "unused"):
            with self.subTest(target=target):
                self.setUp()
                self.fake.after = lambda name: self.fake.tg.update({IID: target}) if name == "exit" else None
                start = self.fake.now
                self.run_roll()
                self.assertGreaterEqual(self.fake.now - start, self.fake.target_warmup)
                self.assertEqual(self.fake.tg[IID], "healthy")
                self.assertEqual(self.fake.exits, 1)
                self.assertFalse(self.store.blocked.exists())
                self.assert_retained()

    def test_warming_timeout_retains_record_then_resumes(self):
        self.fake.target_warmup = 1000
        start = self.fake.now
        with self.assertRaises(roll.Refusal):
            self.run_roll()
        self.assertGreaterEqual(self.fake.now - start, 900)
        self.assertLess(self.fake.now - start, 910)
        self.assertIn("ALERT", self.output.getvalue())
        self.assertFalse(self.store.blocked.exists())
        self.assertIsNone(self.journal().last("failed-probe"))
        self.assertEqual(self.fake.minimum, 1)
        self.assertEqual(self.fake.boxes[IID]["permit"]["state"], "present")
        self.resume()
        self.assertIsNone(self.store.active_id())
        self.assertEqual(self.fake.exits, 1)
        self.assert_retained()


    def test_rollback_after_failed_apply_readback(self):
        for installed, unchanged in ((NEW, True), (OLD, False), (OLD, True), ("d" * 64, False)):
            with self.subTest(installed=installed, unchanged=unchanged):
                self.setUp()
                original_edge = copy.deepcopy(self.fake.boxes[IID]["edge"])
                def damage(name):
                    if name == "apply":
                        self.fake.boxes[IID]["binary_sha256"] = installed
                        if unchanged:
                            self.fake.boxes[IID]["edge"] = original_edge
                self.fake.after = damage
                with self.assertRaises(roll.Refusal):
                    self.run_roll()
                before = len(self.fake.calls)
                writes = list(self.fake.writes)
                if installed not in (OLD, NEW):
                    with self.assertRaisesRegex(roll.Refusal, "recorded old or new"):
                        self.rollback()
                    self.assertEqual(self.fake.writes, writes)
                    self.assertEqual(self.fake.states[IID], "Standby")
                else:
                    self.rollback()
                    self.assertEqual(self.fake.boxes[IID]["binary_sha256"], OLD)
                    self.assertEqual(self.fake.states[IID], "InService")
                    self.assertIsNone(self.store.active_id())
                    self.assertEqual(self.fake.writes.count("rollback"), int(installed == NEW))
                    self.assertEqual(self.fake.writes.count("permit"), 2 if installed == NEW else 1)
                self.assertEqual(self.fake.calls[before], ("session", dict(iid=IID, verb="status")))
                self.assert_retained()

    def test_direct_return_classifies_pending_wait_before_refusal(self):
        for missing_intent in (False, True):
            with self.subTest(missing_intent=missing_intent):
                self.setUp()
                self.fake.fault, self.fake.fault_at = "death", 5
                with self.assertRaises(Death):
                    self.run_roll()
                self.fake.states[IID] = "Pending:Wait"
                with self.store.lock():
                    j = self.journal()
                    if not missing_intent:
                        j.add("exit-intent", process="apply-process", at=self.fake.now)
                    with self.assertRaises(roll.Refusal):
                        self.engine(j).return_member()
                    self.assertIsNotNone(j.last("return-hook"))
                    self.assertTrue(self.store.blocked.exists())
                self.assertEqual(self.fake.continues, 0)

    def test_unparseable_pointer_versions_refuse_before_group_write(self):
        for version in ("dev", "v00.34.0", "0.34.0+build", "0.34.0-rc1", "0.34", "v0.34.١"):
            with self.subTest(version=version):
                self.setUp()
                self.fake.version = version
                with self.assertRaisesRegex(roll.Refusal, "version"):
                    self.run_roll()
                self.assertEqual(self.fake.writes, ["prepare"])

    def test_automatic_rollback_resume_after_recording_decision(self):
        def restored(name):
            if name == "apply":
                self.fake.boxes[IID]["binary_sha256"] = OLD
        self.fake.after = restored
        with self.assertRaises(roll.Refusal):
            self.run_roll()
        add = roll.Journal.add
        def die_after_decision(j, kind, **data):
            row = add(j, kind, **data)
            if kind == "rollback-requested":
                raise Death(kind)
            return row
        with patch.object(roll.Journal, "add", die_after_decision):
            with self.assertRaises(Death):
                self.rollback()
        self.resume()
        self.assertNotIn("rollback", self.fake.writes)
        self.assertEqual(self.fake.boxes[IID]["binary_sha256"], OLD)
        self.assertIsNone(self.store.active_id())
        self.assert_retained()

    def test_failed_apply_digest_readback_can_recover_to_new(self):
        perform = self.fake.perform
        failed = False
        def bad_once(op, args):
            nonlocal failed
            result = copy.deepcopy(perform(op, args))
            if op == "session" and args["verb"] == "status" and "apply" in self.fake.writes and not failed:
                failed = True
                result["binary_sha256"] = "d" * 64
            return result
        self.fake.perform = bad_once
        with self.assertRaises(roll.Refusal):
            self.run_roll()
        self.rollback()
        self.assertEqual(self.fake.writes.count("rollback"), 1)
        self.assertEqual(self.fake.boxes[IID]["binary_sha256"], OLD)
        self.assert_retained()

    def test_hold_describe_blip_after_provider_return_is_resumable(self):
        perform = self.fake.perform
        def blip(op, args):
            if op == "group" and self.fake.writes.count("enter") == 2:
                raise roll.Uncertain("describe")
            return perform(op, args)
        self.fake.perform = blip
        self.fake.hook = True
        with self.assertRaises(roll.Refusal):
            self.run_roll()
        self.fake.states[IID] = "InService"
        self.fake.deadline = None
        with self.assertRaises(roll.Uncertain):
            self.resume()
        self.assertIsNone(self.journal().last("failed-probe"))
        self.fake.perform = perform
        with self.assertRaises(roll.DivergenceHeld):
            self.resume()
        self.assertEqual(self.fake.continues, 0)
        self.assertEqual(self.fake.writes.count("enter"), 2)
        self.assert_retained()

    def test_abandon_cli_after_interrupted_preflight(self):
        self.fake.perform = lambda op, args: (_ for _ in ()).throw(KeyboardInterrupt())
        with self.assertRaises(KeyboardInterrupt):
            self.run_roll()
        tx = self.store.active_id()
        config = Path(self.tmp.name) / "config.json"
        config.write_text(json.dumps(self.config))
        state_class = roll.State
        with patch.object(roll.os, "geteuid", return_value=0), \
                patch.object(roll, "State", side_effect=lambda c, **kw: state_class(c, owner=os.getuid(), **kw)), \
                patch.object(roll, "AWS", return_value=self.fake), \
                patch.object(roll.Operator, "say"):
            rc = roll.main(["--config", str(config), "--attended-by", "tester", "abandon",
                            "--transaction", tx])
        self.assertEqual(rc, 0)
        self.assertIsNone(self.store.active_id())
        with self.store.lock():
            j = self.store.load(tx)
            self.addCleanup(j.close)
            self.assertEqual(j.last("done")["outcome"], "abandoned")
            self.assertIsNone(j.last("validated"))

    def test_abandon_before_group_write_only(self):
        for operation in (None, "minimum", "enter", "exit", "complete"):
            with self.subTest(operation=operation):
                self.setUp()
                self.fake.prepare_bad = True
                with self.assertRaises(roll.Refusal):
                    self.run_roll()
                tx = self.store.active_id()
                with self.store.lock():
                    j = self.journal()
                    if operation:
                        j.add("intent", op=operation, args={})
                    calls = list(self.fake.calls)
                    op = self.engine(j)
                    if operation:
                        with self.assertRaisesRegex(roll.Refusal, "resume.*rollback.*return"):
                            op.abandon()
                        self.assertEqual(self.store.active_id(), tx)
                        self.assertIsNone(j.last("done"))
                    else:
                        op.abandon()
                        self.assertEqual(j.last("done")["outcome"], "abandoned")
                        self.assertIsNotNone(j.last("abandoned"))
                        self.assertIsNone(self.store.active_id())
                    self.assertEqual(self.fake.calls, calls)


class LiveFixtureTests(unittest.TestCase):
    def setUp(self):
        self.group = live.load("describe-auto-scaling-groups.json")["AutoScalingGroups"][0]
        self.config = dict(test_config("/unused"), account="123456789012",
                           group_arn=self.group["AutoScalingGroupARN"],
                           target_groups=self.group["TargetGroupARNs"])
        self.adapter = roll.AWS(self.config)

    def parse(self, op, name, **args):
        raw = live.load(name)
        with patch.object(self.adapter, "invoke", return_value=raw) as invoke:
            result = self.adapter.request(op, args)
        self.assertEqual(invoke.call_count, 1)
        return result

    def test_live_group_and_instance_parsing(self):
        group = self.parse("group", "describe-auto-scaling-groups.json")
        self.assertEqual(group, dict(name="example-group", arn=self.config["group_arn"],
            deployment="example", region="eu-west-1", minimum=2, desired=2, maximum=2,
            members={IID: "InService", PEER: "InService"}, healthy={IID: True, PEER: True},
            target_groups=self.config["target_groups"], template={
                "LaunchTemplateId": "lt-0123456789abcdef0",
                "LaunchTemplateName": "example-group", "Version": "1"}))
        rows = self.parse("instance", "describe-auto-scaling-instances.json", iid=IID)
        self.assertEqual([r["InstanceId"] for r in rows], [IID, PEER])
        for row in rows:
            self.assertEqual(row["HealthStatus"], "HEALTHY")
            self.assertEqual(row["LifecycleState"], "InService")
            self.assertEqual(row["LaunchTemplate"], group["template"])
        self.assertTrue(all(r["HealthStatus"] == "Healthy" for r in self.group["Instances"]))

    def test_live_targets_both_ports_and_duplicate_registration(self):
        expected = {IID: "healthy", PEER: "healthy",
                    "i-11111111111111111": "healthy", "i-22222222222222222": "healthy"}
        for port in (80, 443):
            name = f"describe-target-health-example-{port}.json"
            with self.subTest(port=port):
                self.assertEqual(self.parse("targets", name, arn="example"), expected)
                raw = live.load(name)
                duplicate = copy.deepcopy(raw["TargetHealthDescriptions"][0])
                duplicate["Target"]["Port"] += 1
                duplicate["TargetHealth"].update(State="draining", Reason="Target.DeregistrationInProgress")
                raw["TargetHealthDescriptions"].append(duplicate)
                with patch.object(self.adapter, "invoke", return_value=raw):
                    result = self.adapter.request("targets", {"arn": "example"})
                self.assertEqual(result[duplicate["Target"]["Id"]], "unknown")

    def test_live_online_and_hook_parsing(self):
        raw = live.load("describe-instance-information.json")
        for iid in (IID, PEER):
            row = next(r for r in raw["InstanceInformationList"] if r["InstanceId"] == iid)
            for ping, expected in (("Online", True), ("ConnectionLost", False), ("Inactive", False)):
                with self.subTest(iid=iid, ping=ping):
                    response = dict(raw, InstanceInformationList=[dict(row, PingStatus=ping)])
                    with patch.object(self.adapter, "invoke", return_value=response):
                        self.assertIs(self.adapter.request("online", {"iid": iid}), expected)
        self.assertEqual(self.parse("hooks", "describe-lifecycle-hooks.json"),
                         dict(name="example-launch", timeout=900, default="ABANDON",
                              transition="autoscaling:EC2_INSTANCE_LAUNCHING"))
        hook = live.load("describe-lifecycle-hooks.json")["LifecycleHooks"][0]
        self.assertIs(type(hook["HeartbeatTimeout"]), int)

    def test_live_activities_are_launches_only(self):
        raw = live.load("describe-scaling-activities.json")
        self.assertEqual(len(raw["Activities"]), 2)
        for row in raw["Activities"]:
            self.assertTrue(row["Description"].startswith("Launching a new EC2 instance: "))
            self.assertEqual(row["StatusCode"], "Successful")
            self.assertNotIn("ActivityStatusCode", row)
        self.assertEqual(self.parse("activities", "describe-scaling-activities.json", iid=IID), [])

    def test_documented_standby_activity_descriptions(self):
        for wording, kind in (("to Standby", "enter"), ("into Standby", "enter"),
                              ("out of Standby", "exit")):
            for status in ("InProgress", "PreInService", "Successful"):
                with self.subTest(wording=wording, status=status):
                    raw = live.load("describe-scaling-activities.json")
                    row = raw["Activities"][0]
                    row.update(Description="Moving EC2 instance " + wording + ": " + IID,
                               StatusCode=status)
                    other = dict(row, Description="Moving EC2 instance " + wording + ": " + PEER)
                    raw["Activities"] = [row, other, raw["Activities"][1]]
                    with patch.object(self.adapter, "invoke", return_value=raw):
                        result = self.adapter.request("activities", dict(iid=IID))
                    self.assertEqual(result, [dict(id=row["ActivityId"], iid=IID,
                        time=1793891898.824, kind=kind, status=status)])

    def test_live_edges_and_root_frame(self):
        for box in (live.BOX, live.PEER_BOX):
            name = "edges-" + box + ".json"
            result = self.parse("edges", name, box_ref=box)
            self.assertEqual(result, live.load(name))
            self.assertEqual((result["v"], result["box"], result["box_role"]), (1, box, "serve"))
            self.assertIs(result["admitted"], True)
            self.assertGreater(roll.instant(result["generation"]), 0)
        with patch.object(roll.uuid, "uuid4", return_value=types.SimpleNamespace(hex=live.NONCE)), \
                patch.object(self.adapter, "invoke", return_value=live.frame()):
            status = self.adapter.request("session", dict(iid=IID, verb="status"))
        self.assertEqual(status, live.status())
        self.assertIsNone(status["permit"]["accepted"])
        self.assertIsNone(status["edge"]["error"])
        self.assertIs(type(status["edge"]["pid"]), int)
        self.assertIs(type(status["edge"]["start_time"]), str)
        operator = roll.Operator(self.config, self.adapter, None, clock=lambda: 0, output=io.StringIO())
        edges = live.load("edges-" + live.BOX + ".json")
        with patch.object(self.adapter, "request", side_effect=[status, edges, status]):
            observation = operator.readiness(IID)
        self.assertEqual(observation["status"], status)

    def test_fake_status_preserves_live_permit_shape(self):
        fake = Fake(self.config)
        fake.states[IID], fake.tg[IID] = "Standby", "unused"
        fake.minimum = fake.desired = 1
        permit = dict(v=1, transaction="example", action="apply", expires=int(fake.now) + 3600,
                      old_sha256=OLD, new_sha256=NEW, phase="mutation", allow_rollback=True)
        expected = live.status()["permit"]
        for verb, args in (("permit", dict(permit=permit)), ("apply", {}), ("revoke", {})):
            with self.subTest(verb=verb):
                fake.perform("session", dict(iid=IID, verb=verb, **args))
                status = fake.perform("session", dict(iid=IID, verb="status"))
                self.assertEqual(list(status["permit"]), list(expected))

    def test_fixtures_contain_no_live_identifiers(self):
        # Allow-list the placeholder shapes instead of naming real identifiers here.
        forbidden = ("640012953448", "carlos-dev", "oncarlos.com", "172.31.", "fe80::")
        instances = {"i-0123456789abcdef0", "i-0fedcba9876543210",
                     "i-11111111111111111", "i-22222222222222222"}
        boxes = {"g-00000000000000000000", "g-11111111111111111111"}
        documentation = ("192.0.2.", "198.51.100.", "203.0.113.")
        for path in live.DIRECTORY.rglob("*"):
            if path.is_file():
                body = path.name + path.read_text()
                for value in forbidden:
                    with self.subTest(file=path.name, forbidden=value):
                        self.assertNotIn(value, body)
                with self.subTest(file=path.name, kind="identifiers"):
                    self.assertLessEqual(set(re.findall(r"\bi-[0-9a-f]{8,17}\b", body)), instances)
                    self.assertLessEqual(set(re.findall(r"\bg-[0-9a-f]{20}\b", body)), boxes)
                    for address in re.findall(r"\b(?:[0-9]{1,3}\.){3}[0-9]{1,3}\b", body):
                        self.assertTrue(address.startswith(documentation), address)


class AdapterTests(unittest.TestCase):
    setUp = StandbyTests.setUp

    def test_apply_verb_and_session_bounds(self):
        adapter = roll.AWS(self.config)
        for verb in ("prepare", "apply", "rollback"):
            command = adapter.remote_command(dict(verb=verb, sha256=NEW), "nonce")
            self.assertIn("system group-maintenance " + verb, command)
            self.assertNotIn(". /etc/carlos/host.env", command)
            self.assertNotIn(" system apply", command)
            with patch.object(adapter, "invoke", return_value="") as invoke:
                with self.assertRaises(roll.Refusal):
                    adapter.request("session", dict(iid=IID, verb=verb, sha256=NEW))
            bound = invoke.call_args.kwargs["timeout"]
            self.assertGreaterEqual(bound, 360)
            if verb != "prepare":
                self.assertIn("timeout", command)
                self.assertGreater(bound, 930)

    def test_timeout_session_id_and_termination_are_journaled(self):
        adapter = roll.AWS(self.config)
        def invoke(service, verb, args, **kwargs):
            if verb == "terminate-session":
                return {}
            return adapter.session_output(
                [sys.executable, "-c", "import time; print('Starting session with SessionId: owned-session', flush=True); time.sleep(10)"],
                dict(os.environ), 0.1, on_session=adapter.session_started)
        with self.store.lock():
            j = self.store.create(dict(transaction="test", config=self.config, iid=IID, new=NEW))
            try:
                op = roll.Operator(self.config, adapter, self.store, j, output=self.output)
                with patch.object(adapter, "invoke", side_effect=invoke) as calls:
                    with self.assertRaises(roll.Uncertain):
                        op.box(IID, "apply")
                self.assertEqual(calls.call_args.args[:3],
                                 ("ssm", "terminate-session", ["--session-id", "owned-session"]))
                self.assertEqual(j.last("error", op="session")["session_id"], "owned-session")
                self.assertEqual(j.last("intent", op="terminate_session")["args"]["session_id"], "owned-session")
                self.assertIsNotNone(j.last("response", op="terminate_session"))
            finally:
                j.close()

    def test_timeout_termination_failure_preserves_timeout_and_journals_both(self):
        adapter = roll.AWS(self.config)
        timeout = roll.Uncertain('original timeout', timeout=True)
        terminate = roll.Uncertain('ValidationException: Session is not in a valid state')
        def invoke(service, verb, args, **kwargs):
            if verb == 'terminate-session':
                raise terminate
            adapter.session_started('owned-session')
            raise timeout
        with self.store.lock():
            j = self.store.create(dict(transaction='test', config=self.config, iid=IID, new=NEW))
            try:
                op = roll.Operator(self.config, adapter, self.store, j, output=self.output)
                with patch.object(adapter, 'invoke', side_effect=invoke) as calls:
                    with self.assertRaises(roll.Uncertain) as caught:
                        op.box(IID, 'apply')
                self.assertIs(caught.exception, timeout)
                self.assertEqual(calls.call_count, 2)
                self.assertEqual(j.last('error', op='session')['reason'], str(timeout))
                self.assertEqual(j.last('error', op='terminate_session')['reason'], str(terminate))
                self.assertIsNone(adapter.session_observer)
                self.assertIn(roll.TEXT['session_cleanup'], self.output.getvalue())
            finally:
                j.close()

    def test_unexpected_exit_success_is_uncertain_success(self):
        adapter = roll.AWS(self.config)
        with patch.object(adapter, "invoke", return_value={}):
            result = adapter.request("exit", dict(iid=IID))
        self.assertEqual(result["outcome"], "uncertain-success")

    def test_config_strict_and_no_real_defaults(self):
        self.assertEqual(roll.validate_config(self.config), self.config)
        for key, value in (("account", "wrong"), ("group_arn", "arn:wrong"),
                           ("state_dir", "relative"), ("document", "SSM-SessionManagerRunShell"),
                           ("profile", "a;touch invalid"), ("unknown", True)):
            with self.subTest(key=key):
                with self.assertRaises(roll.Refusal):
                    roll.validate_config(dict(self.config, **{key: value}))
        with self.assertRaises(roll.Refusal):
            roll.decode('{"account":"a","account":"b"}')

    def test_api_shapes_match_policy_and_remote_verbs(self):
        adapter = roll.AWS(self.config)
        calls = []

        def invoke(service, verb, args, **kwargs):
            calls.append((service, verb, args, kwargs))
            if verb == "exit-standby":
                result = live.load("describe-scaling-activities.json")
                row = result["Activities"][0]
                row.update(ActivityId="activity", Description="Moving EC2 instance out of Standby: " + IID)
                result["Activities"] = [row]
                return result
            if verb == "get-object":
                return live.load("edges-" + live.BOX + ".json")
            if verb == "start-session":
                params = json.loads(args[args.index("--parameters") + 1])
                command = params["command"][0]
                self.assertTrue(command.startswith("/usr/bin/env -i "))
                self.assertIn("/bin/sh -c ", command)
                self.assertIn("/opt/carlos/carlos system", command)
                self.assertNotIn("systemctl", command)
                nonce = roll.re.search(r"([0-9a-f]{32}):BEGIN", command)[1]
                return "Starting session\n" + live.frame().replace(live.NONCE, nonce) + "Exiting session\n"
            return {}

        with patch.object(adapter, "invoke", side_effect=invoke):
            adapter.request("minimum", {"value": 1})
            adapter.request("enter", {"iid": IID, "decrement": True})
            adapter.request("exit", {"iid": IID})
            for result in ("CONTINUE", "ABANDON"):
                with self.assertRaises(roll.Refusal):
                    adapter.request("complete", {"iid": IID, "hook": self.config["hook"], "result": result})
            adapter.request("edges", {"box_ref": "g-example"})
            for verb in ("status", "prepare", "permit", "revoke", "apply", "rollback"):
                adapter.request("session", dict(iid=IID, verb=verb, sha256=NEW, permit={"v": 1}))
        self.assertEqual([(s, v) for s, v, _, _ in calls[:4]], [
            ("autoscaling", "update-auto-scaling-group"), ("autoscaling", "enter-standby"),
            ("autoscaling", "exit-standby"),
            ("s3api", "get-object")])
        self.assertNotIn("--desired-capacity", calls[0][2])
        self.assertFalse(any(v == "complete-lifecycle-action" for _, v, _, _ in calls))
        self.assertIn("control/edges/g-example.json", calls[3][2])
        self.assertTrue(calls[3][3]["object_body"])

    def test_remote_frame_and_root_failure_refuse(self):
        adapter = roll.AWS(self.config)
        for body in ("", "{}", "session closed", "wrong:BEGIN\n{}\nwrong:END:0\n"):
            with patch.object(adapter, "invoke", return_value=body):
                with self.assertRaises(roll.Refusal):
                    adapter.request("session", dict(iid=IID, verb="status"))
        command = roll.AWS.remote_command(dict(verb="status"), "nonce")
        self.assertIn('id -u', command)
        self.assertIn('exit 77', command)
        self.assertNotIn('sudo', command)

    def test_remote_shell_preserves_permit_bytes(self):
        root = Path(self.tmp.name)
        # Execute the generated framing shell against fixture executables only.
        # No root verb, live account, or /opt file is opened by this test.
        fake_id, fake_binary = root / "id", root / "carlos"
        fake_id.write_text("#!/bin/sh\nprintf '0\\n'\n")
        fake_binary.write_text("#!/bin/sh\ncat\n")
        fake_id.chmod(0o700)
        fake_binary.chmod(0o700)
        permit = {"transaction": "example", "old_sha256": OLD, "new_sha256": NEW}
        command = roll.AWS.remote_command(dict(verb="permit", permit=permit), "nonce")
        argv = shlex.split(command)
        script = argv[argv.index("-c") + 1].replace("/opt/carlos/carlos", shlex.quote(str(fake_binary)))
        result = subprocess.run(["/bin/sh", "-c", script], capture_output=True, text=True,
                                env=dict(os.environ, PATH=str(root) + ":/usr/bin:/bin"), timeout=5)
        self.assertEqual(result.returncode, 0)
        self.assertIn(roll.encoded(permit).decode(), result.stdout)
        self.assertIn("nonce:END:0", result.stdout)

    def test_cli_flags_and_retry_environment(self):
        seen = []

        class Process:
            pid = 123456

            def __init__(self, command, **kwargs):
                seen.append((command, kwargs))
                kwargs["stdout"].write(b'{}')

            def wait(self, timeout=None):
                return 0

        adapter = roll.AWS(self.config)
        config_env = dict(AWS_CA_BUNDLE="example-ca", AWS_CONFIG_FILE="example-config",
                          AWS_SHARED_CREDENTIALS_FILE="example-credentials")
        ambient = dict(config_env, AWS_ACCESS_KEY_ID="fixture", AWS_SECRET_ACCESS_KEY="fixture",
                       AWS_SESSION_TOKEN="fixture", AWS_ENDPOINT_URL="https://example.com")
        with patch.dict(os.environ, ambient), patch.object(roll.subprocess, "Popen", Process):
            adapter.invoke("autoscaling", "describe-lifecycle-hooks", [])
        command, kwargs = seen[0]
        for flag in ("--profile", "--region", "--output", "--no-cli-pager", "--no-paginate",
                     "--cli-read-timeout", "--cli-connect-timeout"):
            self.assertIn(flag, command)
        self.assertEqual(kwargs["env"]["AWS_MAX_ATTEMPTS"], "1")
        self.assertTrue(kwargs["start_new_session"])
        self.assertEqual(kwargs["stdin"], subprocess.DEVNULL)
        for key, value in config_env.items():
            self.assertEqual(kwargs["env"][key], value)
        for key in ambient.keys() - config_env.keys():
            self.assertNotIn(key, kwargs["env"])

    def test_api_keyboard_interrupt_propagates(self):
        class Process:
            pid = 123456
            calls = 0
            def wait(self, timeout=None):
                self.calls += 1
                if self.calls == 1:
                    raise KeyboardInterrupt()
                return 0
        adapter = roll.AWS(self.config)
        with patch.object(roll.subprocess, "Popen", return_value=Process()), \
                patch.object(roll.os, "killpg") as kill:
            with self.assertRaises(KeyboardInterrupt):
                adapter.invoke("autoscaling", "describe-lifecycle-hooks", [])
        kill.assert_called_once_with(123456, roll.signal.SIGKILL)

    def test_session_pty_captures_noninteractive_output(self):
        result = roll.AWS.session_output(
            [sys.executable, "-c", "import os; print('terminal=' + str(os.isatty(1))); print('complete')"],
            dict(os.environ), 5)
        self.assertIn("terminal=True", result)
        self.assertIn("complete", result)

    def test_session_pty_stdin_is_terminal_without_eof(self):
        script = """import os
print('terminal=' + str(os.isatty(0)))
os.set_blocking(0, False)
try:
    print('stdin=' + repr(os.read(0, 1)))
except BlockingIOError:
    print('stdin=open and silent')
"""
        result = roll.AWS.session_output([sys.executable, "-c", script], dict(os.environ), 5)
        self.assertIn("terminal=True", result)
        self.assertIn("stdin=open and silent", result)

    def test_session_pty_plugin_returns_frames_without_stdin_eof(self):
        plugin = Path(self.tmp.name) / "session-manager-plugin"
        plugin.write_text("#!" + sys.executable + "\n" + """import os
os.set_blocking(0, False)
try:
    eof = os.read(0, 1) == b''
except BlockingIOError:
    eof = False
if eof:
    print('Cannot perform start session: EOF')
else:
    print('nonce:BEGIN')
    print('{}')
    print('nonce:END:0')
""")
        plugin.chmod(0o700)
        result = roll.AWS.session_output(
            [plugin.name], dict(os.environ, PATH=self.tmp.name), 5)
        self.assertEqual(result, "nonce:BEGIN\n{}\nnonce:END:0\n")

    def test_session_pty_timeout(self):
        with self.assertRaises(roll.Uncertain):
            roll.AWS.session_output([sys.executable, "-c", "import time; time.sleep(10)"], dict(os.environ), 0.1)

    def test_fsync_precedes_provider_write(self):
        trace = []
        original_fsync = roll.os.fsync
        request = self.fake.request

        def sync(fd):
            trace.append("sync")
            return original_fsync(fd)

        def call(op, a):
            self.assertEqual(trace[-1], "sync")
            trace.append("api")
            return request(op, a)

        self.fake.request = call
        with patch.object(roll.os, "fsync", side_effect=sync):
            with self.store.lock():
                op = roll.Operator(self.config, self.fake, self.store,
                                   clock=lambda: self.fake.now, sleep=self.fake.sleep, output=self.output)
                try:
                    op.roll(IID, NEW)
                    sessions = [r for r in op.j.events if r["kind"] == "intent" and r["op"] == "session"]
                    self.assertEqual([r["session"] for r in sessions], list(range(1, len(sessions) + 1)))
                finally:
                    op.j.close()


class RoundThreeTests(unittest.TestCase):
    setUp = StandbyTests.setUp
    engine = StandbyTests.engine
    run_roll = StandbyTests.run_roll
    resume = StandbyTests.resume
    assert_retained = StandbyTests.assert_retained
    journal = RoundTwoTests.journal

    def test_box_action_time_does_not_consume_readiness_wait(self):
        self.fake.after = lambda name: self.fake.sleep(901) if name == "apply" else None
        self.run_roll()
        self.assertIsNone(self.store.active_id())
        self.assert_retained()


    def test_rollback_waits_for_cut_apply_lock_before_inspecting_digest(self):
        self.fake.fault, self.fake.fault_at = "death", 5
        with self.assertRaises(Death):
            self.run_roll()
        self.fake.boxes[IID]["binary_sha256"] = OLD
        request = self.fake.request
        reads = 0
        def busy(op, args):
            nonlocal reads
            if op == "session" and args["verb"] == "status":
                reads += 1
                if reads < 3:
                    raise roll.Refusal("apply lock busy")
                if reads == 3:
                    self.fake.boxes[IID]["binary_sha256"] = NEW
            if reads < 3:
                self.assertEqual((op, args["verb"]), ("session", "status"))
            return request(op, args)
        self.fake.request = busy
        with self.store.lock():
            j = self.journal()
            start = self.fake.now
            self.engine(j).rollback(IID)
            self.assertFalse(j.last("rollback-requested")["already_restored"])
            self.assertGreaterEqual(self.fake.now - start, 10)
        self.assertEqual(self.fake.writes.count("rollback"), 1)
        self.assert_retained()


class ClassifyTests(unittest.TestCase):
    pass


# Each row becomes a separate unittest case so failures identify the table cell.
CLASSIFY_BASE = dict(context="return", observed=True, n=2, minimum=1, desired=2,
    maximum=2, members_match=True, template_match=True, phase="InService",
    exit_intent=True, exit_state="acknowledged", targets_healthy=True,
    readiness="ok", deregistered=True, prepared=True, pending_checked=True,
    peers_checked=True, action_verified=True)
CLASSIFY_ROWS = [
    ("hook_record_cut", dict(hook=True, divergence_recorded=False), "diverged"),
    ("hook_targets_failed", dict(hook=True, divergence_recorded=False, describe_error=True, observed=False), "diverged"),
    ("wait_ready", dict(phase="Pending:Wait"), "diverged"),
    ("wait_unready", dict(phase="Pending:Wait", readiness="dropped"), "diverged"),
    ("wait_unknown", dict(phase="Pending:Wait", readiness="unknown"), "diverged"),
    ("wait_wrong_capacity", dict(phase="Pending:Wait", desired=1), "diverged"),
    ("wait_already_journaled", dict(phase="Pending:Wait", hook=True), "diverged"),
    ("hook_terminated", dict(hook=True, phase="Terminated"), "failed"),
    ("hook_replaced", dict(hook=True, members_match=False), "failed"),
    ("hook_unknown", dict(hook=True, phase="Unknown"), "failed"),
    ("hook_provider_return", dict(hook=True, readiness="dropped", targets_healthy=False), "hold"),
    ("hook_pending", dict(hook=True, phase="Pending"), "resumable"),
    ("hook_preinservice", dict(hook=True, phase="PreInService"), "resumable"),
    ("hook_proceed", dict(hook=True, phase="Pending:Proceed"), "resumable"),
    ("hook_standby_no_hold", dict(hook=True, phase="Standby", desired=1), "resumable"),
    ("hook_wrong_capacity", dict(hook=True, minimum=2), "resumable"),
    ("hook_timeout", dict(hook=True, timed_out=True), "resumable"),
    ("rollback_observe", dict(context="rollback"), "observe-status"),
    ("rollback_busy", dict(context="rollback", status_error=True), "wait"),
    ("rollback_observed", dict(context="rollback", status_checked=True), "inspect-rollback"),
    ("rollback_timeout", dict(context="rollback", status_error=True, timed_out=True), "resumable"),
    ("describe", dict(observed=False), "describe"),
    ("ordinary_describe_error", dict(describe_error=True), "resumable"),
    ("hook_describe_error", dict(hook=True, describe_error=True), "resumable"),
    ("discover_hook_before_missing_intent", dict(phase="Pending:Wait", exit_intent=False), "diverged"),
    ("hold_still_draining", dict(hold_started=True, phase="Standby", desired=1, deregistered=False), "wait"),
    ("hold_entering", dict(hold_started=True, phase="EnteringStandby", desired=1), "wait"),
    ("hold_verified", dict(hold_started=True, phase="Standby", desired=1), "held"),
    ("hold_capacity_wrong", dict(hold_started=True, phase="Standby", desired=2), "resumable"),
    ("terminated_before_ack", dict(phase="Terminated"), "failed"),
    ("absent_before_ack", dict(phase=None), "failed"),
    ("replaced_before_ack", dict(members_match=False), "failed"),
    ("unknown_before_ack", dict(phase="Unknown"), "failed"),
    ("unsent_unknown", dict(phase="Unknown", exit_state="none"), "resumable"),
    ("wrong_template", dict(template_match=False), "resumable"),
    ("standby_unobserved", dict(phase="Standby", desired=1, readiness="unknown"), "observe-ready"),
    ("standby_unready", dict(phase="Standby", desired=1, readiness="dropped"), "wait"),
    ("standby_ready", dict(phase="Standby", desired=1), "exit"),
    ("standby_not_drained", dict(phase="Standby", desired=1, deregistered=False), "wait"),
    ("standby_wrong_minimum", dict(phase="Standby", desired=1, minimum=2), "resumable"),
    ("pending", dict(phase="Pending"), "wait"),
    ("proceed", dict(phase="Pending:Proceed"), "wait"),
    ("preinservice", dict(phase="PreInService"), "wait"),
    ("inservice_warming", dict(targets_healthy=False), "wait"),
    ("inservice_unknown_readiness", dict(readiness="unknown"), "observe-ready"),
    ("inservice_drop", dict(readiness="dropped"), "wait"),
    ("inservice_restore", {}, "restore-minimum"),
    ("inservice_finish", dict(minimum=2), "finish-return"),
    ("no_intent", dict(exit_intent=False), "resumable"),
    ("resume_return", dict(context="resume"), "return"),
    ("resume_done", dict(context="resume", done=True), "finish"),
    ("resume_observe_cut_action", dict(context="resume", exit_intent=False, pending_checked=False), "observe-action"),
    ("resume_prepare", dict(context="resume", exit_intent=False, prepared=False), "prepare"),
    ("resume_peers", dict(context="resume", exit_intent=False, minimum=2, peers_checked=False), "check-peers"),
    ("resume_lower", dict(context="resume", exit_intent=False, minimum=2), "lower-minimum"),
    ("resume_unexplained_minimum", dict(context="resume", exit_intent=False), "resumable"),
    ("resume_enter", dict(context="resume", exit_intent=False, minimum_intent=True), "enter"),
    ("resume_mutate", dict(context="resume", exit_intent=False, phase="Standby", desired=1, action_verified=False), "mutate"),
    ("resume_readiness", dict(context="resume", exit_intent=False, phase="Standby", desired=1, readiness="unknown"), "observe-ready"),
    ("resume_verified", dict(context="resume", exit_intent=False, phase="Standby", desired=1), "return"),
    ("resume_entering", dict(context="resume", exit_intent=False, phase="EnteringStandby", desired=1), "wait"),
]


def classify_row(changes, expected):
    def test(self):
        facts = dict(CLASSIFY_BASE, **changes)
        before = copy.deepcopy(facts)
        decision = roll.classify(facts)
        self.assertEqual(decision.action, expected)
        self.assertEqual(facts, before)
        self.assertEqual(roll.classify(facts), decision)
    return test


for row_name, row_changes, row_expected in CLASSIFY_ROWS:
    setattr(ClassifyTests, "test_table_" + row_name, classify_row(row_changes, row_expected))


class SimulationJournal:
    # Persistence/fcntl/fsync are exercised by the filesystem tests. Here each
    # load makes a new object from durable rows, with death before/after append.
    last = roll.Journal.last

    def __init__(self, state):
        self.state = state
        self.path = Path(state.tx + ".jsonl")
        self.events = copy.deepcopy(state.rows)

    def add(self, kind, **data):
        self.state.sim.journal_step("before", kind, data)
        row = dict(seq=len(self.events), kind=kind, **copy.deepcopy(data))
        self.events.append(row)
        self.state.rows.append(copy.deepcopy(row))
        self.state.sim.journal_step("after", kind, data)
        return row

    def close(self):
        pass


class SimulationFlag:
    def __init__(self):
        self.present = False

    def exists(self):
        return self.present


class SimulationState:
    def __init__(self, sim):
        self.sim, self.held = sim, True
        self.rows, self.tx, self.active = [], None, False
        self.blocked = SimulationFlag()
        self.observation = object()

    def read(self, path):
        assert path is self.observation
        c = self.sim.c
        return dict(v=1, group_arn=c["group_arn"], hook=c["hook"],
                    template=self.sim.fake.perform("group", {})["template"], documented_no_hook=True)

    def write(self, path, value):
        assert path is self.blocked
        self.blocked.present = True

    def active_id(self):
        return self.tx if self.active else None

    def create(self, header):
        self.tx, self.active = header["transaction"], True
        journal = SimulationJournal(self)
        journal.add("begin", **header)
        return journal

    def finish(self):
        self.active = False


class SimulationFake(Fake):
    def __init__(self, sim):
        super().__init__(sim.c)
        self.sim = sim
        self.hook = sim.rng.choice((False, True))
        self.target_warmup = sim.rng.randint(1, 80)
        self.transitions = []
        self.provider_returns = sim.rng.choice((False, True))

    def advance(self, seconds):
        self.sleep_base(seconds)
        while self.transitions and self.transitions[0][0] <= self.now:
            _, phase = self.transitions.pop(0)
            self.states[IID] = phase
            self.sim.coverage["phase:" + phase] += 1
            self.sim.trace.append(("transition", phase))

    def sleep_base(self, seconds):
        super().sleep(seconds)

    def sleep(self, seconds):
        self.advance(seconds)
        self.sim.environment("sleep")
        self.sim.audit("sleep")
        self.sim.maybe_die("sleep")

    def schedule(self, phases):
        at = self.now
        self.transitions = []
        for phase in phases:
            at += self.sim.rng.randint(1, 8)
            self.transitions.append((at, phase))

    def request(self, op, args):
        sim = self.sim
        write = op in {"minimum", "enter", "exit", "complete", "desired"} or (
            op == "session" and args["verb"] != "status")
        self.calls.append((op, copy.deepcopy(args)))
        self.advance(0.05)
        # Admission changes at reads and waits, including both status reads.
        # A confirmed observation is stable through its immediate dispatch;
        # the operator cannot atomically fence a later independent box failure.
        if not write:
            sim.environment(op)
        sim.maybe_die("before-api:" + op)
        sim.audit("before-api:" + op)
        if sim.chaos and op in {"group", "targets"} and sim.rng.random() < 0.04:
            sim.coverage["describe-error"] += 1
            if sim.last("return-hook"):
                sim.coverage["describe-error-after-hook"] += 1
            sim.trace.append(("describe-error", op))
            raise roll.Uncertain("simulation describe failure")
        if op == "minimum" and args["value"] == 2:
            assert not sim.last("return-hook") and not sim.last("divergence-hold"), "minimum restored in hold"
            assert self.states[IID] == "InService" and self.tg[IID] == "healthy" and self.admitted, "minimum restored before readiness"
            assert self.desired == 2, "minimum raised desired"
        assert op != "complete", "lifecycle completion attempted"
        assert op not in {"desired", "terminate"}, "forbidden provider write"
        old_desired = self.desired
        result = self.perform(op, args)
        if op == "minimum":
            assert self.desired == old_desired, "minimum raised desired"
        if write:
            name = args["verb"] if op == "session" else op
            self.writes.append(name)
            sim.trace.append(("write", name, self.states[IID], self.minimum, self.desired))
            sim.coverage["write:" + name] += 1
        if op == "exit":
            if self.hook:
                self.states[IID] = "Pending"
                self.schedule(["Pending:Wait"])
            else:
                self.states[IID] = "PreInService"
                self.schedule(["Pending", "InService"])
        if op == "enter":
            self.transitions = []
        sim.audit("after-api:" + op)
        sim.maybe_die("after-api:" + op)
        if write and sim.chaos and sim.rng.random() < 0.12:
            sim.trace.append(("response-loss", op))
            sim.coverage["loss:" + (args["verb"] if op == "session" else op)] += 1
            raise roll.Uncertain("simulation lost write response")
        return copy.deepcopy(result)


class Simulation:
    def __init__(self, seed, classifier=None):
        self.seed, self.rng = seed, random.Random(seed)
        self.c = test_config("/simulation")
        self.coverage, self.trace = Counter(), []
        self.store = SimulationState(self)
        self.fake = SimulationFake(self)
        self.classifier = classifier or roll.classify
        self.deaths = 0
        self.chaos = False
        self.output = io.StringIO()

    def last(self, kind):
        return next((r for r in reversed(self.store.rows) if r["kind"] == kind), None)

    def journal_step(self, when, kind, data):
        if kind == "validated" and when == "after":
            self.chaos = True
        if when == "after" and kind in {"failed-probe", "return-hook", "divergence-held", "done"}:
            self.trace.append(("journal", kind))
        self.audit(when + ":journal:" + kind)
        self.maybe_die(when + ":journal:" + kind)

    def maybe_die(self, boundary):
        if self.chaos and self.deaths < 3 and self.rng.random() < 0.007:
            self.deaths += 1
            self.trace.append(("death", boundary))
            self.coverage["death"] += 1
            self.coverage["death:" + boundary] += 1
            raise Death(boundary)

    def environment(self, boundary):
        if self.chaos and self.rng.random() < 0.08:
            self.fake.admitted = not self.fake.admitted
            self.fake.boxes[IID]["health"] = dict(
                state="healthy" if self.fake.admitted else "unhealthy", code=200 if self.fake.admitted else 503)
            self.trace.append(("admission", self.fake.admitted, boundary))
            self.coverage["admission-recovery" if self.fake.admitted else "admission-drop"] += 1

    def audit(self, boundary):
        f = self.fake
        assert f.continues == 0 and not any(op == "complete" for op, _ in f.calls), "lifecycle completion attempted"
        assert f.exits <= 1, "duplicate accepted return write"
        assert not any(op in {"desired", "terminate"} for op, _ in f.calls), "forbidden provider write"
        if f.abandons:
            assert f.hook and f.states[IID] == "Terminated" and f.launches == 1, "unexpected replacement"
            assert not self.last("done"), "terminated member recorded as pass"
        else:
            assert set(f.states) == {IID, PEER} and f.states[IID] != "Terminated", "same iid lost"
        if self.last("return-hook"):
            assert self.store.blocked.exists(), "divergence not flagged"
            assert not self.last("done"), "hook recorded as pass"
        if self.last("divergence-hold"):
            assert f.minimum == 1, "minimum restored in hold"
        if self.last("divergence-held"):
            assert f.states[IID] == "Standby" and f.tg[IID] == "unused" and f.desired == f.minimum == 1, "hold not verified"
            assert self.store.blocked.exists(), "held group not blocked"
        self.coverage["steps"] += 1

    def decide(self, facts):
        decision = self.classifier(facts)
        self.trace.append(("decision", facts.get("phase"), decision.action,
                           facts.get("hook"), facts.get("readiness", "unknown")))
        assert decision.action not in {"complete", "abandon"}, "lifecycle completion decision"
        if facts.get("context") == "return" and facts.get("observed") and not facts.get("describe_error") and not facts.get("operation_error"):
            if facts.get("phase") == "Pending:Wait":
                assert decision.action == "diverged", "divergence decision bypassed"
            if facts.get("phase") is None or str(facts.get("phase")).startswith("Terminat") or not facts.get("members_match"):
                if facts.get("exit_state") != "none" or facts.get("hook"):
                    assert decision.action == "failed", "terminated member recorded as pass"
        if decision.action == "restore-minimum":
            assert not facts.get("hook") and not facts.get("hold_started"), "minimum decision in hold"
            assert facts.get("phase") == "InService" and facts.get("targets_healthy") and facts.get("readiness") == "ok", "minimum decision before readiness"
        self.audit("classify")
        return decision

    def run(self):
        try:
            with patch.object(roll, "classify", self.decide):
                for turn in range(40):
                    if turn >= 20:
                        self.chaos = False
                        self.fake.admitted = True
                        self.fake.boxes[IID]["health"] = dict(state="healthy", code=200)
                    journal = SimulationJournal(self.store) if self.store.rows else None
                    op = roll.Operator(self.c, self.fake, self.store, journal=journal,
                        clock=lambda: self.fake.now, sleep=self.fake.sleep, output=self.output, attended_by="simulation")
                    try:
                        op.resume() if journal else op.roll(IID, NEW)
                    except roll.DivergenceHeld:
                        assert self.last("divergence-held")
                        break
                    except (Death, roll.Refusal, roll.Uncertain):
                        self.coverage["resume"] += 1
                    self.audit("operator-return")
                    if not self.store.active:
                        break
                    if self.last("return-hook") and not self.last("divergence-hold"):
                        assert self.store.blocked.exists(), "divergence not flagged"
                        if self.fake.states[IID] == "Pending:Wait":
                            self.coverage["diverged"] += 1
                            # The tool stopped. Only the provider moves next.
                            if self.fake.provider_returns:
                                self.fake.deadline = None
                                self.fake.states[IID] = "Pending:Proceed"
                                self.fake.schedule(["Pending", "InService"])
                                self.coverage["provider-return"] += 1
                            else:
                                self.fake.advance(901)
                                self.coverage["provider-abandon"] += 1
                        if self.last("failed-probe"):
                            assert self.fake.states[IID] == "Terminated", "unexpected failed probe"
                            self.coverage["failed"] += 1
                            break
                    self.fake.advance(3)
                else:
                    raise AssertionError("did not converge after fault injection stopped")
            self.audit("end")
            if self.fake.hook:
                if self.fake.provider_returns:
                    assert self.last("divergence-held") and self.fake.states[IID] == "Standby", "hook return did not hold"
                else:
                    assert self.last("failed-probe") and self.fake.states[IID] == "Terminated", "provider loss not failed"
                assert self.store.blocked.exists(), "divergence not flagged"
                assert not self.last("done"), "hook recorded as pass"
            else:
                assert not self.store.active and self.fake.states[IID] == "InService", "ordinary return not finished"
                assert self.fake.minimum == self.fake.desired == self.fake.maximum == 2
            return self.coverage
        except Exception as exc:
            raise AssertionError(f"seed={self.seed}: {exc}\ntrace={self.trace!r}") from exc


class SimulationTests(unittest.TestCase):
    def test_seeded_return_simulation(self):
        count = int(os.environ.get("REGION_GROUP_ROLL_SIM_SEEDS", "50"))
        start = int(os.environ.get("REGION_GROUP_ROLL_SIM_START", "0"))
        began, coverage = time.monotonic(), Counter()
        for seed in range(start, start + count):
            coverage.update(Simulation(seed).run())
        summary = {k: v for k, v in sorted(coverage.items()) if not k.startswith("death:")}
        print(f"simulation seeds={start}..{start + count - 1} wall={time.monotonic() - began:.3f}s coverage={summary}", file=sys.stderr)
        if count >= 50:
            for event in ("describe-error", "diverged", "failed", "provider-return", "death", "resume",
                          "admission-drop", "admission-recovery", "loss:exit",
                          "phase:Pending:Wait", "phase:Pending", "phase:InService"):
                self.assertGreater(coverage[event], 0, event)

    def test_simulation_mutations(self):
        original = roll.classify
        def completion(f):
            return roll.Decision("complete") if original(f).action == "diverged" else original(f)
        def abandon(f):
            return roll.Decision("abandon") if original(f).action == "diverged" else original(f)
        def ignore_hook(f):
            return roll.Decision("wait", delay=5) if original(f).action == "diverged" else original(f)
        def loss_passes(f):
            return roll.Decision("finish-return") if original(f).action == "failed" else original(f)
        def minimum_in_hold(f):
            return roll.Decision("restore-minimum") if original(f).action == "hold" else original(f)
        for name, mutant in (("continue", completion), ("abandon", abandon),
                             ("divergence-not-flagged", ignore_hook), ("terminated-pass", loss_passes),
                             ("minimum-in-hold", minimum_in_hold)):
            with self.subTest(mutation=name):
                for seed in range(50):
                    try:
                        Simulation(seed, classifier=mutant).run()
                    except AssertionError as exc:
                        self.assertRegex(str(exc).splitlines()[0],
                            "lifecycle completion decision|divergence decision bypassed|terminated member recorded as pass|minimum decision in hold")
                        print(f"simulation mutation caught: {name}: {str(exc).splitlines()[0]}", file=sys.stderr)
                        break
                else:
                    self.fail(name + " survived simulation")


class MutationTests(unittest.TestCase):
    def test_ten_required_mutations(self):
        source = Path(roll.__file__).read_text()
        cases = [
            ("decrement=false", [("decrement=True)", "decrement=False)")], "test_standby_roll_order"),
            ("permit-before-Standby", [
                ('result = self.call("enter", iid=h["iid"], decrement=True)',
                 'self.box(h["iid"], "permit", permit={})\n                    result = self.call("enter", iid=h["iid"], decrement=True)')],
             "test_standby_roll_order"),
            ("blind desired reset", [
                ('result = self.call("exit", iid=iid, freshness=ready["observed"])',
                 'result = self.call("exit", iid=iid, freshness=ready["observed"])\n                        self.call("desired", value=h["n"])')],
             "test_standby_roll_order"),
            ("exit-on-timeout", [
                ('self.alert(decision.reason)',
                 'self.call("exit", iid=self.header["iid"])\n        self.alert(decision.reason)')],
             "test_standby_shared_outage"),
            ("ignored transaction lock", [
                ('fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)', 'pass')], "test_lock_refuses_second_writer"),
            ("tool sends CONTINUE on Pending:Wait", [
                ('if action == "diverged":', 'if action == "diverged":\n                self.call("complete", iid=iid, hook=self.c["hook"], result="CONTINUE")')],
             "test_standby_exit_pending_wait"),
            ("tool sends ABANDON", [
                ('if action == "diverged":', 'if action == "diverged":\n                self.call("complete", iid=iid, hook=self.c["hook"], result="ABANDON")')],
             "test_standby_exit_pending_wait"),
            ("divergence not flagged", [
                ('self.state.write(self.state.blocked, dict(transaction=h["transaction"], phase="Pending:Wait"))', 'pass')],
             "test_standby_exit_pending_wait"),
            ("terminated member recorded as pass", [
                ('return Decision("failed", "lost_member")', 'return Decision("finish-return")')],
             "test_standby_exit_pending_wait_admission_loss"),
            ("PreInService as InService", [
                ('context, phase = f.get("context", "return"), f.get("phase")',
                 'context, phase = f.get("context", "return"), f.get("phase")\n    if phase == "PreInService":\n        phase = "InService"'),
                ('== "InService"', 'in {"InService", "PreInService"}')],
             "test_standby_preinservice_is_not_inservice"),
        ]
        for name, replacements, test in cases:
            with self.subTest(mutation=name):
                changed = source
                for old, new in replacements:
                    self.assertIn(old, changed)
                    changed = changed.replace(old, new)
                mutant = types.ModuleType("region_roll_mutant")
                mutant.__file__ = roll.__file__
                exec(compile(changed, roll.__file__, "exec"), mutant.__dict__)
                output = io.StringIO()
                with patch.object(sys.modules[__name__], "roll", mutant):
                    result = unittest.TextTestRunner(stream=output).run(unittest.TestSuite([StandbyTests(test)]))
                self.assertFalse(result.wasSuccessful(), name + " survived\n" + output.getvalue())
                print("mutation caught: " + name, file=sys.stderr)


if __name__ == "__main__":
    unittest.main()
