"""Offline witnesses for planned handovers: replace, remove and the drained roll
(region HA spec sections 25.6, 25.9 and 25.15; H4 and H5)."""
import base64
import copy
from contextlib import closing
import gzip
import io
import json
from collections import Counter
import os
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

from scripts import region_group_roll_test as base

roll, live = base.roll, base.live
IID, PEER, OLD, NEW = base.IID, base.PEER, base.OLD, base.NEW
THIRD = "i-0aaaaaaaaaaaaaaaa"
REPLACEMENT = "i-0bbbbbbbbbbbbbbbb"
REF = "g-" + IID[2:]
PEER_REF = "g-" + PEER[2:]
INCARNATION, RESTARTED = "1" * 32, "2" * 32
DATA_BUCKET = "example-bucket"


def held_config(state_dir):
    config = base.test_config(state_dir)
    config.update(ha_floor="v0.35.0", data_prefix="instances", data_bucket=DATA_BUCKET)
    return config


def marker(box):
    return dict(generation=3, expires_at="1970-01-01T00:00:00Z", owner="released/v1;ref=" + box,
                carlos_release=dict(box=box, lifetime="l1", clean=True))


def held_lock(ref, iid):
    return dict(generation=4, expires_at="2030-01-01T00:00:00Z",
                owner="box/v1;ref=%s;iid=%s;pid=7;ha=1" % (ref, iid))


class HeldFake(base.Fake):
    """The roll Fake, with every group write sent through the real AWS adapter
    (and so through its H4 guards) to a CLI-level provider. That provider
    terminates a different instance whenever desired capacity is lowered in
    any way other than the member's EnterStandby with decrement."""
    activity_response = staticmethod(roll.AWS.activity_response)
    data_prefix = staticmethod(roll.AWS.data_prefix)
    list_objects = roll.AWS.list_objects
    template_release = roll.AWS.template_release

    def __init__(self, config, members=2):
        super().__init__(config)
        self.version = "v0.35.0"
        if members == 3:
            self.add_member(THIRD, "InService")
            self.minimum = self.desired = self.maximum = 3
        self.ha_take = {}
        self.pools = {}
        self.fixed = {"adi": dict(ha_take=1, age=5)}
        self.template_rel = "v0.35.0"
        self.locks = {"shop": marker(PEER_REF), "blog": held_lock(PEER_REF, PEER), "idle": None}
        self.drain_mode = "ok"
        self.after_drain = None
        self.incarnation = INCARNATION
        self.drain_state = dict(state="known", incarnation=INCARNATION, transaction=None, step=None,
                                result="none", error=None)
        self.fence = None
        self.edge_stops = True
        self.h4_violations = []
        self.departure_delay = 120
        self.departure_at = None
        self.terminated_at = None
        self.departed = set()
        self.launch_delay = 60
        self.launched_at = None
        self.s3 = Counter()
        self.entering_polls = 0
        self.cancel_ok = True
        self.starts = []
        self.terminate_outcomes = []

    def add_member(self, iid, state):
        self.states[iid] = state
        self.tg[iid] = "healthy" if state == "InService" else "initial"
        self.boxes[iid] = self.box(iid)
        self.published[iid] = self.now - 5

    def restart_agent(self):
        """A restarted edge: a new process and incarnation, not draining."""
        s = self.boxes[IID]
        s["edge"].update(state="known", pid=s["edge"]["pid"] + 1 if s["edge"]["pid"] else 300,
                         identity="restarted-%d" % len(self.starts), started_at=roll.stamp(self.now))
        s["health"].update(state="healthy", code=200)
        self.incarnation = RESTARTED
        self.drain_state = dict(state="known", incarnation=RESTARTED, transaction=None, step=None,
                                result="none", error=None)

    def tenant_start(self):
        """The agent's start gate (Task 5: fixedAdmission.startAllowed reads
        the fence at every start decision)."""
        allowed = self.fence is None
        self.starts.append(allowed)
        return allowed

    def violate(self, how):
        self.h4_violations.append(how)
        self.states[PEER] = "Terminated"
        self.tg.pop(PEER, None)

    def perform(self, op, a):
        if op in {"minimum", "enter", "exit", "terminate", "desired",
                  "edges_list", "edges_key", "lock_hosts", "lock", "template_release"}:
            return roll.AWS.request(self, op, a)
        if op == "session":
            return self.session(a)
        return super().perform(op, a)

    def session(self, a):
        verb, iid = a["verb"], a["iid"]
        s = self.boxes[iid]
        if verb == "status":
            mine = iid == IID
            s["fence"] = dict(state="present" if mine and self.fence else "absent",
                              transaction=self.fence if mine else None, error=None)
            s["drain"] = copy.deepcopy(self.drain_state) if mine else dict(
                state="known", incarnation="9" * 32, transaction=None, step=None, result="none", error=None)
            return super().perform("session", a)
        assert iid == IID, (verb, iid)
        if verb == "drain":
            assert self.states[IID] == "Standby" and self.tg[IID] == "unused"
            assert self.desired == self.minimum == self.maximum - 1
            if self.drain_mode == "uncertain":
                raise roll.Uncertain("drain")
            if self.drain_mode == "remote-timeout" and not getattr(self, "drain_calls", 0):
                # The first session's remote bound kills the verb (framed exit
                # 124, through the real parser); the agent's move goes on.
                self.drain_calls = 1
                self.fence = a["transaction"]
                self.drain_state = dict(state="known", incarnation=self.incarnation, transaction=a["transaction"],
                                        step="move", result="running", error=None)
                return roll.AWS.drain_output("", "124")
            self.drain_calls = getattr(self, "drain_calls", 0) + 1
            if self.drain_mode in ("drop-once", "drop-running", "drop-done"):
                # The session drops; the agent's move step goes on.
                tx = a["transaction"]
                self.fence = tx
                result = "ok" if self.drain_mode == "drop-done" else "running"
                self.drain_state = dict(state="known", incarnation=self.incarnation, transaction=tx,
                                        step="move", result=result, error=None)
                if self.drain_mode != "drop-once" or self.drain_calls == 1:
                    raise roll.Uncertain("drain")
            tx, ok = a["transaction"], self.drain_mode in ("ok", "drop-once", "remote-timeout")
            assert self.fence in (None, tx)
            self.fence = tx
            self.drain_state = dict(state="known", incarnation=self.incarnation, transaction=tx, step="move",
                                    result="ok" if ok else "failed", error=None)
            report = dict(v=1, transaction=tx, incarnation=self.incarnation, step="move",
                          result="ok" if ok else "failed",
                          reasons=[] if ok else ["the connections did not drain"], fence=tx,
                          moved=[dict(host="blog", holder=PEER_REF, gen=4, confirmed="take")],
                          released=[], unclean=[], left=[],
                          holds=dict(longest_ms=1500, todays_answer=0, refused_at_once=0),
                          connections_closed_at_bound=0)
            if self.after_drain:
                self.after_drain()
            return dict(exit=0 if ok else 1, report=report)
        if verb == "drain-cancel":
            if not self.cancel_ok:
                return dict(exit=1, detail="group-maintenance: the edge runs but its drain socket does not answer; the fence stays")
            assert self.fence in (None, a["transaction"])
            if self.cancel_ok != "status-disagrees":
                self.fence = None
            self.drain_state = dict(state="known", incarnation=self.incarnation, transaction=None, step=None,
                                    result="none", error=None)
            return self.session(dict(a, verb="status"))
        if verb == "fence-clear":
            assert self.fence in (None, a["transaction"])
            self.fence = None
            return self.session(dict(a, verb="status"))
        if verb == "edge-stop":
            if not self.edge_stops:
                return dict(main_pid=4242, active_state="active")
            s["edge"].update(state="unknown", pid=None, identity=None)
            s["health"].update(state="unhealthy", code=None)
            # The drain socket went with the agent.
            self.drain_state = dict(state="unknown", incarnation=None, transaction=None, step=None,
                                    result=None, error="dial")
            return dict(main_pid=0, active_state="inactive")
        if verb == "apply":
            result = super().perform("session", a)
            # A restarted agent: a new incarnation that is not draining.
            self.incarnation = RESTARTED
            self.drain_state = dict(state="known", incarnation=RESTARTED, transaction=None, step=None,
                                    result="none", error=None)
            return result
        return super().perform("session", a)

    def edge_refs(self):
        refs = [s["box_ref"] for i, s in self.boxes.items() if s["box_ref"] not in self.departed]
        return sorted(refs) + sorted(self.fixed)

    def edges_body(self, ref):
        if ref in self.fixed:
            body = live.load("edges-" + live.PEER_BOX + ".json")
            spec = self.fixed[ref]
            body.update(box=ref, box_id=ref, generation=roll.stamp(self.now - spec["age"]))
            if spec["ha_take"] is not None:
                body["ha_take"] = spec["ha_take"]
            return body
        body = super().invoke("s3api", "get-object", ["--bucket", self.c["bucket"], "--key",
                                                      "control/edges/" + ref + ".json"])
        take = self.ha_take.get(ref, 1)
        if take is not None:
            body["ha_take"] = take
        if ref in self.pools:
            body["served_pools"] = self.pools[ref]
        return body

    def invoke(self, service, verb, args, **kwargs):
        def value(flag):
            return args[args.index(flag) + 1]
        if verb in {"list-objects-v2", "get-object"}:
            key = value("--prefix") if verb == "list-objects-v2" else value("--key")
            self.s3[(verb, "data" if value("--bucket") == DATA_BUCKET else
                     "edges" if key.startswith("control/edges/") else "other")] += 1
        if verb == "list-objects-v2":
            bucket, prefix = value("--bucket"), value("--prefix")
            if bucket == self.c["bucket"]:
                assert prefix == "control/edges/" and "--delimiter" not in args
                return dict(Contents=[dict(Key="control/edges/%s.json" % r) for r in self.edge_refs()] +
                            [dict(Key="control/edges/index/v1")], IsTruncated=False)
            assert bucket == DATA_BUCKET, bucket
            if "--delimiter" in args:
                assert prefix == "instances/"
                hosts = sorted(self.locks)
                # One host per page, to walk the continuation token.
                page = int(value("--continuation-token")) if "--continuation-token" in args else 0
                more = page + 1 < len(hosts)
                return dict(CommonPrefixes=[dict(Prefix="instances/%s/" % hosts[page])], IsTruncated=more,
                            **(dict(NextContinuationToken=str(page + 1)) if more else {}))
            host = prefix[len("instances/"):-len("/lock.json")]
            assert prefix == "instances/" + host + "/lock.json"
            return dict(Contents=[dict(Key=prefix)] if self.locks.get(host) is not None else [],
                        IsTruncated=False)
        if verb == "get-object":
            key = value("--key")
            match = roll.EDGES_KEY.fullmatch(key)
            if match:
                return self.edges_body(match[1])
            assert value("--bucket") == DATA_BUCKET and key.startswith("instances/")
            return copy.deepcopy(self.locks[key[len("instances/"):-len("/lock.json")]])
        if verb == "describe-launch-template-versions":
            script = "#!/bin/sh\nCARLOS_DEPLOYMENT='example'\nCARLOS_RELEASE='%s'\nexport CARLOS_RELEASE\n" % (
                self.template_rel)
            return dict(LaunchTemplateVersions=[dict(VersionNumber=int(value("--versions")), LaunchTemplateData=dict(
                UserData=base64.b64encode(gzip.compress(script.encode())).decode()))])
        if verb == "update-auto-scaling-group":
            if "--min-size" in args:
                return super().perform("minimum", dict(value=int(value("--min-size"))))
            wanted = int(value("--desired-capacity"))
            if wanted < self.desired:
                self.violate("update-auto-scaling-group --desired-capacity")
            self.desired = wanted
            return {}
        if verb == "set-desired-capacity":
            wanted = int(value("--desired-capacity"))
            if wanted < self.desired:
                self.violate("set-desired-capacity")
            self.desired = wanted
            return {}
        if verb == "enter-standby":
            iid = value("--instance-ids")
            decrement = "--should-decrement-desired-capacity" in args
            assert iid == IID
            result = super().perform("enter", dict(iid=iid, decrement=decrement))
            if self.entering_polls:
                # Entry is asynchronous: still registered while it settles.
                self.states[IID] = "EnteringStandby"
                self.tg[IID] = "draining"
            return dict(Activities=[dict(ActivityId=result["activity"])])
        if verb == "exit-standby":
            result = super().perform("exit", dict(iid=value("--instance-ids")))
            return dict(Activities=[dict(ActivityId=result["activity"])])
        if verb == "terminate-instance-in-auto-scaling-group":
            iid = value("--instance-id")
            if "--should-decrement-desired-capacity" in args:
                self.violate("terminate with decrement")
                self.desired -= 1
            if self.terminate_outcomes and self.terminate_outcomes[0] == "lagging":
                # Accepted, but the activity and the group lag for 20 s.
                self.terminate_outcomes.pop(0)
                self.lagging_until = self.now + 20
                return dict(Activity=dict(ActivityId="terminate-lagging"))
            if self.terminate_outcomes:
                # The provider accepts the request, and its activity then ends
                # Failed or Cancelled: the member stays in Standby.
                status = self.terminate_outcomes.pop(0)
                self.activity.append(dict(id="terminate-%d" % len(self.activity), iid=iid, time=self.now,
                                          kind="terminate", status=status))
                return dict(Activity=dict(ActivityId=self.activity[-1]["id"]))
            self.states[iid] = "Terminating"
            self.tg.pop(iid, None)
            self.terminated_at = self.now
            self.departure_at = self.now + self.departure_delay
            return dict(Activity=dict(ActivityId="terminate-ok-%d" % len(self.activity)))
        if verb == "describe-scaling-activities":
            result = super().invoke(service, verb, args, **kwargs)
            for row, a in zip(result["Activities"], self.activity):
                if a["kind"] == "terminate":
                    row["Description"] = "Terminating EC2 instance: " + a["iid"]
                row["StatusCode"] = a.get("status", "Successful")
            return result
        if verb == "describe-instance-information":
            iid = json.loads(value("--filters"))[0]["Values"][0]
            if iid in (THIRD, REPLACEMENT):
                result = super().invoke(service, verb, ["--filters", json.dumps(
                    [{"Key": "InstanceIds", "Values": [IID]}])])
                for row in result["InstanceInformationList"]:
                    row["InstanceId"] = iid
                return result
        return super().invoke(service, verb, args, **kwargs)

    def sleep(self, seconds):
        super().sleep(seconds)
        if self.states.get(IID) == "EnteringStandby":
            self.entering_polls -= 1
            if self.entering_polls <= 0:
                self.states[IID], self.tg[IID] = "Standby", "unused"
        if getattr(self, "lagging_until", None) is not None and self.now >= self.lagging_until:
            # The provider's view catches up with a terminate it received.
            self.lagging_until = None
            self.states[IID] = "Terminating"
            self.terminated_at = self.now
            self.departure_at = self.now + self.departure_delay
        if self.terminated_at is not None and self.now >= self.terminated_at + 30:
            self.states[IID] = "Terminated"
        if self.departure_at is not None and self.now >= self.departure_at:
            self.departed.add(REF)
        serving = [i for i, s in self.states.items() if s in {"InService", "Pending", "PreInService"}]
        if REPLACEMENT not in self.states and len(serving) < self.desired:
            self.add_member(REPLACEMENT, "Pending")
            self.boxes[REPLACEMENT]["edge"]["started_at"] = roll.stamp(self.now)
            self.published[REPLACEMENT] = self.now + 2
            self.launched_at = self.now
        if self.states.get(REPLACEMENT) == "Pending" and self.now >= self.launched_at + self.launch_delay:
            self.states[REPLACEMENT] = "InService"
        if self.states.get(REPLACEMENT) == "InService" and self.now >= self.launched_at + self.launch_delay + 20:
            self.tg[REPLACEMENT] = "healthy"


class HeldBase(unittest.TestCase):
    members = 2

    def setUp(self):
        directory = os.environ.get("TMPDIR") or str(Path.home() / ".cache")
        self.tmp = tempfile.TemporaryDirectory(prefix="region-held-test-", dir=directory)
        self.addCleanup(self.tmp.cleanup)
        self.config = held_config(self.tmp.name)
        self.fake = HeldFake(self.config, self.members)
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

    def depart(self, kind="replace", transaction="t6-held"):
        with self.store.lock():
            op = self.engine()
            try:
                return op.start_depart(IID, kind, transaction=transaction)
            finally:
                if op.j:
                    op.j.close()

    def run_roll(self):
        with self.store.lock():
            op = self.engine()
            try:
                return op.roll(IID, NEW, transaction="t6-roll")
            finally:
                if op.j:
                    op.j.close()

    def resume(self):
        with self.store.lock():
            journal = self.store.load(self.store.active_id())
            try:
                return self.engine(journal).resume()
            finally:
                journal.close()

    def journal(self, tx="t6-held"):
        return closing(self.store.load(tx, readonly=True))

    def verbs(self):
        return [a["verb"] if op == "session" else op for op, a in self.fake.calls
                if op in {"minimum", "enter", "exit", "terminate", "desired"} or
                (op == "session" and a["verb"] != "status")]

    def assert_h4(self):
        self.assertEqual(self.fake.h4_violations, [])
        self.assertNotEqual(self.fake.states[PEER], "Terminated")

    def assert_returned(self, tx="t6-held"):
        """A failed drain: the member is back in service with the shape restored,
        nothing was terminated, and the fence stays for drain --cancel."""
        self.assertEqual(self.fake.states[IID], "InService")
        n = self.fake.maximum
        self.assertEqual((self.fake.minimum, self.fake.desired), (n, n))
        self.assertNotIn("terminate", self.verbs())
        self.assertNotIn("edge-stop", self.verbs())
        self.assertNotIn("fence-clear", self.verbs())
        self.assertEqual(self.fake.fence, tx)
        self.assertIsNone(self.store.active_id())
        self.assertIn(roll.TEXT["drain_cancel"].format(iid=IID, transaction=tx), self.output.getvalue())
        with self.journal(tx) as journal:
            self.assertEqual(journal.last("done")["outcome"], "drain-failed")
        self.assert_h4()


class ReplaceTests(HeldBase):
    def test_replace_order_restores_shape_and_watches(self):
        self.depart()
        self.assertEqual(self.verbs(), ["minimum", "enter", "drain", "edge-stop", "terminate",
                                        "desired", "minimum"])
        self.assertEqual((self.fake.minimum, self.fake.desired, self.fake.maximum), (2, 2, 2))
        self.assertEqual(self.fake.states[IID], "Terminated")
        self.assertEqual(self.fake.states[REPLACEMENT], "InService")
        self.assertEqual(self.fake.launches, 0)
        self.assertIn(REF, self.fake.departed)
        self.assert_h4()
        self.assertIsNone(self.store.active_id())
        with self.journal() as journal:
            kinds = [r["kind"] for r in journal.events]
            # The H5 check is the last thing before the stop, and the stop is
            # proven before the provider call.
            self.assertLess(kinds.index("drained"), kinds.index("pre-action-checked"))
            self.assertLess(kinds.index("pre-action-checked"), kinds.index("edge-stopped"))
            terminate = journal.last("intent", op="terminate")
            self.assertLess(journal.last("edge-stopped")["seq"], terminate["seq"])
            self.assertEqual(terminate["args"], dict(iid=IID, decrement=False))
            self.assertEqual(journal.last("floor")["rule"], "drain")
            self.assertEqual(sorted(journal.last("floor")["live"]), sorted([REF, PEER_REF, "adi"]))
            self.assertIsNotNone(journal.last("fence-moot"))
            self.assertIsNotNone(journal.last("replacement-admitted"))
            report = journal.last("report")
            self.assertEqual((report["hosts_moved"], report["longest_hold_ms"], report["todays_answer"]),
                             (1, 1500, 0))
            self.assertEqual(report["replacement"], REPLACEMENT)
            self.assertEqual(journal.last("done")["outcome"], "replaced")
        self.assertIn(roll.TEXT["rule_drain"], self.output.getvalue())
        self.assertIn(roll.TEXT["fence_moot"], self.output.getvalue())
        # Store calls, counted: each lock sweep is one listing page per host
        # (3 here), one exact-key listing per host and one GET per lock that
        # exists (idle has none). It runs twice per transaction, before and
        # after the edge stop, never on a timer.
        self.assertEqual(self.fake.s3[("list-objects-v2", "data")], 2 * (3 + 3))
        self.assertEqual(self.fake.s3[("get-object", "data")], 2 * 2)

    def test_replace_resumes_after_every_write(self):
        for before in (False, True):
            for boundary in range(1, 8):
                with self.subTest(before=before, boundary=boundary):
                    self.setUp()
                    self.fake.fail_before = before
                    self.fake.fault, self.fake.fault_at = "death", boundary
                    with self.assertRaises(base.Death):
                        self.depart()
                    self.resume()
                    self.assertEqual((self.fake.minimum, self.fake.desired), (2, 2))
                    self.assertEqual(self.fake.states[IID], "Terminated")
                    self.assertEqual(self.fake.states[REPLACEMENT], "InService")
                    # A terminate cut before it reached the provider is sent again.
                    self.assertEqual(self.fake.writes.count("terminate"), 1)
                    self.assertIsNone(self.store.active_id())
                    self.assert_h4()

    def test_failed_drain_returns_member_and_prints_cancel(self):
        self.fake.drain_mode = "fail"
        with self.assertRaises(roll.Refusal) as caught:
            self.depart()
        self.assertEqual(str(caught.exception), roll.TEXT["drain_failed"])
        self.assertEqual(self.verbs(), ["minimum", "enter", "drain", "exit", "minimum"])
        self.assert_returned()
        self.assertIn(roll.TEXT["drain_reason"].format(reason="the connections did not drain"),
                      self.output.getvalue())

    def test_uncertain_drain_session_is_a_failed_drain(self):
        self.fake.drain_mode = "uncertain"
        self.fake.fence = None
        with self.assertRaises(roll.Refusal):
            self.depart()
        self.assertEqual(self.fake.states[IID], "InService")
        self.assertEqual((self.fake.minimum, self.fake.desired), (2, 2))
        self.assertNotIn("terminate", self.verbs())
        self.assertIn(roll.TEXT["drain_cancel"].format(iid=IID, transaction="t6-held"), self.output.getvalue())

    def test_dropped_drain_session_rerun_joins_the_move(self):
        # Fable B1.2 b: the session drops once mid-move; the rerun joins it.
        self.fake.drain_mode = "drop-once"
        self.depart()
        self.assertEqual(self.fake.states[IID], "Terminated")
        self.assertEqual(self.fake.drain_calls, 2)
        with self.journal() as journal:
            self.assertEqual(journal.last("drain-uncertain")["attempt"], 1)
            self.assertIsNone(journal.last("drain-failed"))

    def test_failed_drain_never_returns_a_member_still_moving(self):
        # Fable B1.2 c: every session drops while the agent's move runs: the
        # member stays in Standby; cancel-drain works on the stopped
        # transaction; the return then completes.
        for mode in ("drop-running",):
            with self.subTest(mode=mode):
                self.setUp()
                self.fake.drain_mode = mode
                with self.assertRaises(roll.DrainMoving):
                    self.depart()
                self.assertEqual(self.fake.drain_calls, roll.DRAIN_TRIES)
                self.assertEqual(self.fake.states[IID], "Standby")
                self.assertNotIn("exit", self.verbs())
                self.assertNotIn("terminate", self.verbs())
                self.assertEqual(self.store.active_id(), "t6-held")
                with self.store.lock():
                    op = self.engine()
                    try:
                        op.cancel_drain(IID, "t6-held")
                    finally:
                        op.j.close()
                self.assertIsNone(self.fake.fence)
                with self.assertRaises(roll.Refusal) as caught:
                    self.resume()
                self.assertEqual(str(caught.exception), roll.TEXT["drain_failed"])
                self.assertEqual(self.fake.states[IID], "InService")
                self.assertEqual((self.fake.minimum, self.fake.desired), (2, 2))
                self.assertNotIn("terminate", self.verbs())
                self.assertIsNone(self.fake.fence)
                self.assertIsNone(self.store.active_id())

    def test_remote_timeout_reruns_and_joins(self):
        # Astra r2 B2.2: the remote bound's exit 124 is not a failed drain.
        self.fake.drain_mode = "remote-timeout"
        self.depart()
        self.assertEqual(self.fake.states[IID], "Terminated")
        self.assertEqual(self.fake.drain_calls, 2)
        with self.journal() as journal:
            self.assertEqual(journal.last("drain-uncertain")["attempt"], 1)
            self.assertIsNone(journal.last("drain-failed"))

    def test_unknown_drain_status_never_returns_the_member(self):
        # Astra r2 B2.1: every session drops while the move runs, and status
        # cannot reach the agent: unknown is not proof the move ended.
        self.fake.drain_mode = "drop-running"
        status = self.fake.session

        def unknown(a):
            r = status(a)
            if a["verb"] == "status" and a["iid"] == IID:
                r = dict(r, drain=dict(state="unknown", incarnation=None, transaction=None, step=None,
                                       result=None, error="context deadline exceeded"))
            return r
        self.fake.session = unknown
        with self.assertRaises(roll.DrainMoving):
            self.depart()
        self.assertEqual(self.fake.states[IID], "Standby")
        self.assertNotIn("exit", self.verbs())
        self.assertEqual(self.store.active_id(), "t6-held")
        with self.journal() as journal:
            self.assertEqual(journal.last("return-refused-moving")["drain"]["state"], "unknown")
        # cancel-drain is admitted on the stopped transaction; then return.
        self.fake.session = status
        with self.store.lock():
            op = self.engine()
            try:
                op.cancel_drain(IID, "t6-held")
            finally:
                op.j.close()
        with self.assertRaises(roll.Refusal) as caught:
            self.resume()
        self.assertEqual(str(caught.exception), roll.TEXT["drain_failed"])
        self.assertEqual(self.fake.states[IID], "InService")
        self.assertIsNone(self.store.active_id())

    def test_dropped_sessions_after_a_finished_move_return_fenced(self):
        # The move finished but no session brought its report back: the
        # member returns fenced and draining, as after any failed drain.
        self.fake.drain_mode = "drop-done"
        with self.assertRaises(roll.Refusal) as caught:
            self.depart()
        self.assertEqual(str(caught.exception), roll.TEXT["drain_failed"])
        self.assertEqual(self.fake.drain_calls, roll.DRAIN_TRIES)
        self.assert_returned()

    def test_lock_still_naming_member_refuses_action(self):
        for owner in ("box/v1;ref=%s;iid=%s;pid=9;ha=1" % (REF, IID), "box/v1;ref=other;iid=%s;pid=9;ha=1" % IID,
                      "%s:4242" % REF):
            with self.subTest(owner=owner):
                self.setUp()
                self.fake.locks["blog"] = dict(held_lock(PEER_REF, PEER), owner=owner)
                with self.assertRaises(roll.Refusal):
                    self.depart()
                self.assert_returned()
                with self.journal() as journal:
                    self.assertEqual(journal.last("drain-failed")["reasons"],
                                     [roll.TEXT["lock_held"].format(hosts="blog")])

    def test_marker_and_other_owner_locks_pass(self):
        self.fake.locks.update(a=marker(REF), b=held_lock("g-" + IID[2:] + "x", PEER))
        self.depart()
        self.assertEqual(self.fake.states[IID], "Terminated")
        # Every host page was walked: shop, blog, idle, a and b.
        with self.journal() as journal:
            hosts = journal.last("response", op="lock_hosts")["result"]
        self.assertEqual(hosts, ["a", "b", "blog", "idle", "shop"])

    def test_stale_incarnation_refuses_action(self):
        def restart():
            self.fake.drain_state = dict(state="known", incarnation=RESTARTED, transaction=None, step=None,
                                         result="none", error=None)
        self.fake.after_drain = restart
        with self.assertRaises(roll.Refusal):
            self.depart()
        self.assert_returned()
        with self.journal() as journal:
            self.assertEqual(journal.last("drain-failed")["reasons"], [roll.TEXT["drain_void"]])

    def test_failed_drain_after_agent_restart_still_returns(self):
        # The drain fails because the agent restarted: a new process and
        # incarnation. Recovery must still return the member (fenced).
        self.fake.after_drain = self.fake.restart_agent
        with self.assertRaises(roll.Refusal):
            self.depart()
        self.assert_returned()
        self.assertNotEqual(self.fake.boxes[IID]["edge"]["identity"], "boot-" + IID + ":100:100")
        self.assertFalse(self.fake.tenant_start())

    def test_lock_sweep_bucket_is_the_config(self):
        # The member's edges file names another bucket: refuse, never sweep it.
        edges_body = self.fake.edges_body

        def other(ref):
            body = edges_body(ref)
            if ref == REF:
                body["data_bucket"] = "other-bucket"
            return body

        self.fake.edges_body = other
        with self.assertRaises(roll.Refusal):
            self.depart()
        self.assert_returned()
        self.assertEqual(self.fake.s3[("list-objects-v2", "data")], 0)
        with self.journal() as journal:
            self.assertEqual(journal.last("drain-failed")["reasons"],
                             [roll.TEXT["data_bucket_mismatch"].format(bucket="other-bucket")])

    def test_lock_sweep_must_see_moved_hosts(self):
        # The drain moved blog; a sweep that finds no blog lock looked in the
        # wrong place and must not pass vacuously.
        self.fake.locks["blog"] = None
        with self.assertRaises(roll.Refusal):
            self.depart()
        self.assert_returned()
        with self.journal() as journal:
            self.assertEqual(journal.last("drain-failed")["reasons"],
                             [roll.TEXT["lock_sweep_missed"].format(host="blog")])

    def test_changed_incarnation_with_finished_drain_refuses(self):
        # A second agent that reports the same finished drain is still void.
        def restart():
            self.fake.drain_state = dict(self.fake.drain_state, incarnation=RESTARTED)
        self.fake.after_drain = restart
        with self.assertRaises(roll.Refusal):
            self.depart()
        self.assert_returned()
        with self.journal() as journal:
            self.assertEqual(journal.last("drain-failed")["reasons"], [roll.TEXT["incarnation"]])

    def test_missing_fence_refuses_action(self):
        self.fake.after_drain = lambda: setattr(self.fake, "fence", None)
        with self.assertRaises(roll.Refusal):
            self.depart()
        self.assertEqual(self.fake.states[IID], "InService")
        self.assertNotIn("terminate", self.verbs())
        with self.journal() as journal:
            self.assertEqual(journal.last("drain-failed")["reasons"], [roll.TEXT["fence_missing"]])

    def test_edge_still_running_holds_standby_until_proven(self):
        self.fake.edge_stops = False
        with self.assertRaises(roll.Refusal) as caught:
            self.depart()
        self.assertEqual(str(caught.exception), roll.TEXT["edge_running"])
        self.assertEqual(self.fake.states[IID], "Standby")
        self.assertEqual((self.fake.minimum, self.fake.desired), (1, 1))
        self.assertNotIn("terminate", self.verbs())
        self.assertEqual(self.store.active_id(), "t6-held")
        self.fake.edge_stops = True
        self.resume()
        self.assertEqual(self.fake.states[IID], "Terminated")
        self.assertEqual(self.verbs().count("edge-stop"), 2)
        # The resumed stop read the locks again after the edge was gone.
        with self.journal() as journal:
            stops = [r["seq"] for r in journal.events if r["kind"] == "edge-stopped"]
            lock_reads = [r["seq"] for r in journal.events if r["kind"] == "intent" and r["op"] == "lock_hosts"]
        self.assertTrue(any(seq > stops[-1] for seq in lock_reads))
        self.assert_h4()

    def test_restart_after_last_check_is_fenced_and_stopped(self):
        # R3.1 witness, offline. The provider call is delayed by 30 s, and the
        # agent restarts after the tool's final check (the stop proof and the
        # fence read). The restarted agent tries a tenant start, which the
        # fence refuses, and the fence is still this transaction's when the
        # provider acts. The Go start gate itself is witnessed by Task 5's
        # TestStartFenceRefusesStartsAcrossRestart and
        # TestDrainAgentRestartVoidsTheReport (internal/host).
        request = self.fake.request
        seen = {}

        def delayed(op, a):
            if op == "terminate":
                with self.journal() as journal:
                    seen["final_check"] = journal.last("edge-stopped")["seq"]
                self.fake.sleep(30)
                self.fake.restart_agent()
                seen["start"] = self.fake.tenant_start()
                seen["fence"] = self.fake.fence
            return request(op, a)

        self.fake.request = delayed
        self.depart()
        self.assertIsNotNone(seen["final_check"])
        self.assertFalse(seen["start"])
        self.assertEqual(seen["fence"], "t6-held")
        self.assertEqual(self.fake.states[IID], "Terminated")
        self.assert_h4()

    def test_entering_standby_is_waited_for(self):
        self.fake.entering_polls = 3
        polls = []
        request = self.fake.request

        def observe(op, a):
            result = request(op, a)
            if op == "group":
                polls.append(result["members"].get(IID))
            return result

        self.fake.request = observe
        self.depart()
        self.assertIn("EnteringStandby", polls)
        self.assertEqual(self.fake.states[IID], "Terminated")
        # Nothing ran against the member before the settled Standby state.
        self.assertEqual(self.verbs(), ["minimum", "enter", "drain", "edge-stop", "terminate",
                                        "desired", "minimum"])

    def test_hard_cut_after_terminate_intent_resumes(self):
        # The process dies after the durable terminate intent and before any
        # error or response row: the journal holds only the intent.
        self.fake.fail_before, self.fake.fault, self.fake.fault_at = True, "death", 5
        add = roll.Journal.add

        def cut(journal, kind, **data):
            if kind == "error" and data.get("op") == "terminate":
                raise base.Death("cut")
            return add(journal, kind, **data)

        with patch.object(roll.Journal, "add", cut):
            with self.assertRaises(base.Death):
                self.depart()
        with self.journal() as journal:
            self.assertIsNotNone(journal.last("intent", op="terminate"))
            self.assertIsNone(journal.last("error", op="terminate"))
            self.assertIsNone(journal.last("response", op="terminate"))
        self.assertEqual(self.fake.states[IID], "Standby")
        self.resume()
        self.assertEqual(self.fake.writes.count("terminate"), 1)
        self.assertEqual(self.fake.states[IID], "Terminated")
        self.assertEqual((self.fake.minimum, self.fake.desired), (2, 2))
        self.assertIsNone(self.store.active_id())
        self.assert_h4()

    def test_sent_terminate_is_not_repeated(self):
        # A cut after the provider received the terminate, before any row:
        # the member still reads Standby for a while, but the provider's
        # activity shows the terminate, so resume waits instead of resending.
        self.fake.fault, self.fake.fault_at = "death", 5
        add = roll.Journal.add

        def cut(journal, kind, **data):
            if kind == "error" and data.get("op") == "terminate":
                raise base.Death("cut")
            return add(journal, kind, **data)

        with patch.object(roll.Journal, "add", cut):
            with self.assertRaises(base.Death):
                self.depart()
        self.assertEqual(self.fake.writes.count("terminate"), 1)
        self.fake.states[IID] = "Standby"
        self.fake.terminated_at = None
        self.fake.activity.append(dict(id="terminate-1", iid=IID, time=self.fake.now, kind="terminate",
                                       status="InProgress"))
        self.fake.lagging_until = self.fake.now + 20
        self.resume()
        self.assertEqual(self.fake.writes.count("terminate"), 1)
        self.assertEqual(self.fake.states[IID], "Terminated")
        self.assertIsNone(self.store.active_id())

    def cut_terminate_rows(self):
        add = roll.Journal.add

        def cut(journal, kind, **data):
            if kind == "error" and data.get("op") == "terminate":
                raise base.Death("cut")
            return add(journal, kind, **data)
        return patch.object(roll.Journal, "add", cut)

    def test_failed_or_cancelled_activity_after_unanswered_intent_is_retried(self):
        for status in ("Failed", "Cancelled"):
            with self.subTest(status=status):
                self.setUp()
                self.fake.terminate_outcomes = [status]
                self.fake.fault, self.fake.fault_at = "death", 5
                with self.cut_terminate_rows(), self.assertRaises(base.Death):
                    self.depart()
                with self.journal() as journal:
                    self.assertIsNone(journal.last("response", op="terminate"))
                    self.assertIsNone(journal.last("error", op="terminate"))
                self.assertEqual(self.fake.states[IID], "Standby")
                start = len(self.fake.calls)
                self.resume()
                self.assertEqual(self.fake.states[IID], "Terminated")
                self.assertEqual(self.fake.writes.count("terminate"), 2)
                # The retry re-ran the stop proof, the fence read and the lock
                # sweep before the provider call.
                after = [(op, a.get("verb")) for op, a in self.fake.calls[start:]]
                second = after.index(("terminate", None))
                self.assertIn(("session", "edge-stop"), after[:second])
                self.assertIn(("session", "status"), after[after.index(("session", "edge-stop")):second])
                self.assertIn(("lock_hosts", None), after[after.index(("session", "edge-stop")):second])
                self.assertEqual((self.fake.minimum, self.fake.desired), (2, 2))
                with self.journal() as journal:
                    self.assertEqual(journal.last("terminate-decision", action="retry")["facts"]["activities"][-1]
                                     ["status"], status)
                self.assert_h4()

    def test_quick_failure_then_accepted_retry_is_not_resent(self):
        # N2 in the flow: the first attempt fails at once; the retry, inside
        # the 5 s skew allowance, is accepted but its activity is not listed
        # for 20 s. The old Failed activity must not resend or stop it.
        self.fake.terminate_outcomes = ["Failed", "lagging"]
        self.depart()
        self.assertEqual(self.fake.writes.count("terminate"), 2)
        self.assertEqual(self.fake.states[IID], "Terminated")
        with self.journal() as journal:
            intents = [r for r in journal.events if r["kind"] == "intent" and r["op"] == "terminate"]
            self.assertLess(intents[1]["at"] - intents[0]["at"], 5)
            waits = [r for r in journal.events if r["kind"] == "terminate-decision" and r["action"] == "wait"]
            self.assertTrue(waits)
            self.assertEqual(waits[0]["facts"]["activity_id"], "terminate-lagging")
            # The first attempt's Failed activity is known as a previous one.
            failed = journal.last("terminate-decision", action="retry")["facts"]["activities"][-1]
            self.assertEqual(failed["status"], "Failed")
            self.assertIn(failed["id"], waits[0]["facts"]["previous_ids"])
            self.assertEqual(journal.last("response", op="terminate")["result"]["activity"], "terminate-lagging")
        self.assert_h4()

    def test_persistent_failure_is_an_explicit_recoverable_fail(self):
        self.fake.terminate_outcomes = ["Failed"] * (1 + roll.TERMINATE_RETRIES)
        with self.assertRaises(roll.Refusal) as caught:
            self.depart()
        self.assertEqual(str(caught.exception), roll.TEXT["terminate_failed"])
        self.assertEqual(self.fake.writes.count("terminate"), 1 + roll.TERMINATE_RETRIES)
        self.assertEqual(self.fake.states[IID], "Standby")
        self.assertEqual(self.store.active_id(), "t6-held")
        self.assertLess(self.fake.now, 1800000000.0 + roll.WAIT)
        # The provider is fixed: resume decides afresh and completes.
        self.resume()
        self.assertEqual(self.fake.states[IID], "Terminated")
        self.assertEqual((self.fake.minimum, self.fake.desired), (2, 2))
        self.assertIsNone(self.store.active_id())

    def test_provider_changing_desired_on_terminate_fails(self):
        invoke = self.fake.invoke

        def launching(service, verb, args, **kwargs):
            result = invoke(service, verb, args, **kwargs)
            if verb == "terminate-instance-in-auto-scaling-group":
                self.fake.desired += 1
            return result

        self.fake.invoke = launching
        with self.assertRaises(roll.FailedProbe):
            self.depart()
        self.assertTrue(self.store.blocked.exists())
        self.assertNotIn("desired", self.verbs())


class CancelDrainTests(HeldBase):
    def cancel(self, tx="t6-held", iid=IID):
        with self.store.lock():
            op = self.engine()
            try:
                return op.cancel_drain(iid, tx)
            finally:
                if op.j:
                    op.j.close()

    def failed(self):
        self.fake.drain_mode = "fail"
        with self.assertRaises(roll.Refusal):
            self.depart()
        self.assertEqual(self.fake.fence, "t6-held")

    def test_cancel_lifts_fence_after_failed_drain(self):
        self.failed()
        self.cancel()
        self.assertIsNone(self.fake.fence)
        self.assertTrue(self.fake.tenant_start())
        self.assertIn(roll.TEXT["cancelled"], self.output.getvalue())
        with self.journal() as journal:
            self.assertIsNotNone(journal.last("drain-cancelled"))
            self.assertEqual(journal.last("intent", op="session")["args"],
                             dict(iid=IID, verb="drain-cancel", transaction="t6-held"))
        self.assertIsNone(self.store.active_id())

    def test_refused_cancel_keeps_fence(self):
        self.failed()
        self.fake.cancel_ok = False
        with self.assertRaises(roll.Refusal) as caught:
            self.cancel()
        self.assertIn("the fence stays", str(caught.exception))
        self.assertEqual(self.fake.fence, "t6-held")

    def test_cancel_proven_by_status(self):
        # The verb exits 0 but status still shows the fence: not cancelled.
        self.failed()
        self.fake.cancel_ok = "status-disagrees"
        with self.assertRaises(roll.Refusal):
            self.cancel()
        self.assertNotIn(roll.TEXT["cancelled"], self.output.getvalue())
        with self.journal() as journal:
            self.assertIsNone(journal.last("drain-cancelled"))

    def test_cancel_only_for_a_failed_drain_of_this_member(self):
        self.failed()
        for tx, iid in (("t6-held", PEER), ("missing", IID)):
            with self.subTest(tx=tx, iid=iid):
                with self.assertRaises((roll.Refusal, OSError)):
                    self.cancel(tx, iid)
        self.setUp()
        self.depart()
        with self.assertRaises(roll.Refusal) as caught:
            self.cancel()
        self.assertEqual(str(caught.exception), roll.TEXT["cancel_refused"])
        self.assertNotIn("drain-cancel", self.verbs())


class FloorTests(HeldBase):
    def assert_floor_refused(self, reason):
        with self.assertRaises(roll.Refusal) as caught:
            self.depart()
        self.assertEqual(str(caught.exception), roll.TEXT["floor_refused"])
        self.assertEqual(self.verbs(), [])
        self.assertIsNone(self.store.active_id())
        out = self.output.getvalue()
        self.assertIn(roll.TEXT["rule_dr4"], out)
        self.assertIn(reason, out)
        with self.journal() as journal:
            self.assertEqual(journal.last("done")["outcome"], "floor-refused")
            self.assertEqual(journal.last("floor")["rule"], "dr4")

    def test_member_without_ha_take(self):
        self.fake.ha_take[PEER_REF] = None
        self.assert_floor_refused(roll.TEXT["floor_box"].format(box=PEER_REF))

    def test_member_with_other_ha_take(self):
        for take in (0, 2, True, "1"):
            with self.subTest(take=take):
                self.setUp()
                self.fake.ha_take[REF] = take
                self.assert_floor_refused(roll.TEXT["floor_box"].format(box=REF))

    def test_fixed_forwarder_without_ha_take(self):
        self.fake.fixed["adi"]["ha_take"] = None
        self.assert_floor_refused(roll.TEXT["floor_box"].format(box="adi"))

    def test_stale_box_is_not_live(self):
        self.fake.fixed["old"] = dict(ha_take=None, age=16 * 60)
        self.depart()
        self.assertEqual(self.fake.states[IID], "Terminated")
        with self.journal() as journal:
            self.assertNotIn("old", journal.last("floor")["live"])

    def assert_floor_error(self, reason):
        """A floor that cannot be read refuses the transaction before any
        write and records no rule: never a fallback to DR-4."""
        with self.assertRaises(roll.Refusal) as caught:
            self.depart()
        self.assertEqual(str(caught.exception), roll.TEXT["floor_error"])
        self.assertEqual(self.verbs(), [])
        self.assertNotIn(roll.TEXT["rule_dr4"], self.output.getvalue())
        self.assertIn(reason, self.output.getvalue())
        with self.journal() as journal:
            self.assertIsNone(journal.last("floor"))
            self.assertIsNotNone(journal.last("floor-error"))

    def test_old_pinned_template(self):
        self.fake.template_rel = "v0.34.9"
        self.assert_floor_refused(roll.TEXT["floor_template"].format(release="v0.34.9"))

    def test_uncomparable_pinned_template_is_an_error(self):
        for release in ("v0.35.0-rc1", "a" * 64):
            with self.subTest(release=release):
                self.setUp()
                self.fake.template_rel = release
                self.assert_floor_error(roll.TEXT["floor_template"].format(release=release))

    def test_no_floor_config(self):
        for key in ("ha_floor", "data_prefix", "data_bucket"):
            with self.subTest(key=key):
                self.setUp()
                del self.config[key]
                self.assert_floor_refused(roll.TEXT["floor_config"])

    def test_unreadable_edges_file(self):
        invoke = self.fake.invoke

        def failing(service, verb, args, **kwargs):
            if verb == "get-object" and "control/edges/adi.json" in args:
                raise roll.Uncertain(roll.TEXT["api"])
            return invoke(service, verb, args, **kwargs)

        self.fake.invoke = failing
        self.assert_floor_error(roll.TEXT["floor_unreadable"].format(key="control/edges/adi.json"))

    def test_listing_error_refuses_roll_without_dr4(self):
        invoke = self.fake.invoke

        def failing(service, verb, args, **kwargs):
            if verb == "list-objects-v2":
                raise roll.Uncertain(roll.TEXT["api"])
            return invoke(service, verb, args, **kwargs)

        self.fake.invoke = failing
        with self.assertRaises((roll.Refusal, roll.Uncertain)):
            self.run_roll()
        self.assertEqual(self.fake.writes, ["prepare"])
        self.assertNotIn(roll.TEXT["rule_dr4"], self.output.getvalue())
        self.assertEqual(self.store.active_id(), "t6-roll")
        with self.journal("t6-roll") as journal:
            self.assertIsNone(journal.last("floor"))
        # Once the store answers, resume chooses the rule and drains.
        self.fake.invoke = invoke
        self.resume()
        self.assertIn("drain", self.fake.writes)
        self.assertIsNone(self.store.active_id())


class RemoveTests(HeldBase):
    members = 3

    def test_remove_leaves_n_minus_one_and_names_box_count(self):
        self.fake.pools = {REF: ["shop"], PEER_REF: ["shop"], "g-" + THIRD[2:]: ["blog"]}
        self.depart("remove")
        self.assertEqual(self.verbs(), ["minimum", "enter", "drain", "edge-stop", "terminate"])
        self.assertEqual((self.fake.minimum, self.fake.desired, self.fake.maximum), (2, 2, 3))
        self.assertEqual(self.fake.states[IID], "Terminated")
        self.assertNotIn(REPLACEMENT, self.fake.states)
        self.assert_h4()
        self.assertIn(roll.TEXT["removed"].format(n=2), self.output.getvalue())
        with self.journal() as journal:
            self.assertEqual(journal.last("done")["outcome"], "removed")

    def test_remove_refuses_an_unserved_pool(self):
        self.fake.pools = {REF: ["shop", "blog"], PEER_REF: ["shop"], "g-" + THIRD[2:]: None}
        with self.assertRaises(roll.Refusal) as caught:
            self.depart("remove")
        self.assertEqual(str(caught.exception), roll.TEXT["remove_pools"].format(pool="blog"))
        self.assertEqual(self.verbs(), [])
        with self.journal() as journal:
            self.assertEqual(journal.last("done")["outcome"], "preflight-refused")

    def test_remove_refuses_unknown_member_pools(self):
        self.fake.pools = {REF: "shop"}
        with self.assertRaises(roll.Refusal) as caught:
            self.depart("remove")
        self.assertEqual(str(caught.exception), roll.TEXT["remove_pools_unknown"])
        self.assertEqual(self.verbs(), [])


class RemoveMinimumTests(HeldBase):
    def test_remove_needs_two_survivors(self):
        with self.assertRaises(roll.Refusal) as caught:
            self.depart("remove")
        self.assertEqual(str(caught.exception), roll.TEXT["remove_minimum"])
        self.assertEqual(self.verbs(), [])


class DrainedRollTests(HeldBase):
    def test_roll_drains_before_apply_and_lifts_fence_after_exit(self):
        seen = {}
        request = self.fake.request

        def observe(op, a):
            if op == "session" and a["verb"] == "fence-clear":
                seen["fence-clear"] = (self.fake.states[IID], self.fake.minimum, self.fake.desired)
            if op == "session" and a["verb"] == "apply":
                seen["apply"] = self.fake.fence
            return request(op, a)

        self.fake.request = observe
        self.run_roll()
        self.assertEqual(self.fake.writes, ["prepare", "minimum", "enter", "drain", "permit", "apply",
                                            "exit", "fence-clear", "minimum", "revoke"])
        # apply restarted the edge behind the fence; the fence is lifted only
        # after ExitStandby, and before minimum is restored.
        self.assertEqual(seen["apply"], "t6-roll")
        self.assertEqual(seen["fence-clear"], ("InService", 1, 2))
        self.assertIsNone(self.fake.fence)
        self.assertEqual((self.fake.minimum, self.fake.desired, self.fake.maximum), (2, 2, 2))
        self.assertEqual(self.fake.boxes[IID]["binary_sha256"], NEW)
        self.assertIsNone(self.store.active_id())
        summary = json.loads(next(line for line in self.output.getvalue().splitlines() if line.startswith("{")))
        self.assertEqual(summary, dict(transaction="t6-roll", transaction_kind="roll", member=IID, hosts_moved=1,
                                       hosts_released=0, longest_hold_ms=1500, todays_answer=0,
                                       connections_closed_at_bound=0))
        with self.journal("t6-roll") as journal:
            self.assertEqual(journal.last("report")["hosts_moved"], 1)
            self.assertEqual(journal.last("floor")["rule"], "drain")
            self.assertLess(journal.last("pre-action-checked")["seq"],
                            journal.last("intent", op="session", args=dict(iid=IID, verb="apply"))["seq"])
        self.assert_h4()

    def test_roll_failed_drain_returns_unchanged(self):
        self.fake.drain_mode = "fail"
        with self.assertRaises(roll.Refusal):
            self.run_roll()
        self.assertEqual(self.fake.writes, ["prepare", "minimum", "enter", "drain", "exit", "minimum"])
        self.assertEqual(self.fake.boxes[IID]["binary_sha256"], OLD)
        self.assert_returned("t6-roll")

    def test_roll_lock_after_permit_returns_and_revokes(self):
        self.fake.locks["blog"] = held_lock(REF, IID)
        with self.assertRaises(roll.Refusal):
            self.run_roll()
        self.assertEqual(self.fake.writes, ["prepare", "minimum", "enter", "drain", "permit", "exit",
                                            "minimum", "revoke"])
        self.assertEqual(self.fake.boxes[IID]["binary_sha256"], OLD)
        self.assert_returned("t6-roll")

    def test_roll_below_floor_uses_dr4_and_says_so(self):
        self.fake.ha_take[PEER_REF] = None
        self.run_roll()
        self.assertEqual(self.fake.writes, ["prepare", "minimum", "enter", "permit", "apply", "exit",
                                            "minimum", "revoke"])
        self.assertIn(roll.TEXT["rule_dr4"], self.output.getvalue())
        self.assertIn(roll.TEXT["floor_box"].format(box=PEER_REF), self.output.getvalue())

    def test_roll_to_release_below_floor_uses_dr4(self):
        self.fake.version = "v0.34.0"
        self.run_roll()
        self.assertNotIn("drain", self.fake.writes)
        self.assertIn(roll.TEXT["floor_version"].format(release="v0.34.0"), self.output.getvalue())

    def test_drained_roll_resumes_after_every_write(self):
        for boundary in range(1, 11):
            with self.subTest(boundary=boundary):
                self.setUp()
                self.fake.fault, self.fake.fault_at = "death", boundary
                with self.assertRaises(base.Death):
                    self.run_roll()
                self.resume()
                self.assertEqual((self.fake.minimum, self.fake.desired), (2, 2))
                self.assertEqual(self.fake.states[IID], "InService")
                self.assertIsNone(self.fake.fence)
                self.assertIsNone(self.store.active_id())
                self.assert_h4()


class TerminateDecisionTests(unittest.TestCase):
    """The one terminate recovery decision, over every combination."""
    # None stands for an activity whose StatusCode is missing.
    STATUSES = sorted(roll.ACTIVITY_FAILED | roll.ACTIVITY_PENDING | {"Successful", "Unexpected"}) + ["missing"]
    PHASES = (None, "Terminating", "Terminating:Wait", "Terminating:Proceed", "Terminated", "Standby",
              "EnteringStandby", "InService", "Pending", "Pending:Wait", "Detaching")

    @staticmethod
    def expected(phase, answered, current, age, retries):
        """current is the status of the activity that decides (None: none)."""
        retry = ("retry", "") if retries < roll.TERMINATE_RETRIES else ("fail", "terminate_failed")
        if phase is None or phase.startswith("Terminat"):
            return ("done", "")
        if phase != "Standby":
            return ("fail", "terminate_left_standby")
        if current is not None:
            if current in ("Failed", "Cancelled"):
                return retry
            if current == "Successful":
                return ("wait", "") if age < 120 else ("fail", "terminate_unsettled")
            if current in roll.ACTIVITY_PENDING:
                return ("wait", "") if age < 600 else ("fail", "terminate_stuck")
            return ("fail", "terminate_status")
        if answered and age < 120:
            return ("wait", "")
        return retry

    def test_every_combination(self):
        intent = 1000.0
        rows = 0
        for phase in self.PHASES:
            for answered, named in ((False, False), (True, False), (True, True)):
                for current in [None] + self.STATUSES:
                    # An earlier attempt's activity: none, or one at 60 s or at
                    # 1 s before the intent (inside the 5 s skew allowance),
                    # with its ID known to the journal or not.
                    for old, old_at, known in ((None, None, False), ("Failed", -60, True), ("Failed", -1, True),
                                               ("Cancelled", -1, True), ("InProgress", -1, True),
                                               ("Failed", -60, False), ("Failed", -1, False)):
                        for age in (0, 1, 119, 120, 599, 600, 3600):
                            for retries in range(roll.TERMINATE_RETRIES + 1):
                                activities = []
                                if old:
                                    activities.append(dict(id="old", time=intent + old_at, status=old))
                                if current is not None:
                                    activities.append(dict(id="new", time=intent + 1,
                                                           status=None if current == "missing" else current))
                                got = roll.terminate_decision(dict(
                                    phase=phase, answered=answered, activity_id="new" if named else None,
                                    previous_ids=["old"] if known else [], activities=activities,
                                    intent_at=intent, now=intent + age, retries=retries))
                                deciding = current
                                if current is None and old and not named and not known and old_at >= -5:
                                    # An unowned activity inside the skew allowance
                                    # may be this attempt's: it decides.
                                    deciding = old
                                want = self.expected(phase, answered, deciding, age, retries)
                                with self.subTest(phase=phase, answered=answered, named=named, current=current,
                                                  old=old, old_at=old_at, known=known, age=age, retries=retries):
                                    self.assertEqual((got.action, got.reason), want)
                                    self.assertIn(got.action, {"done", "wait", "retry", "fail"})
                                    if got.action == "fail":
                                        self.assertIn(got.reason, roll.TEXT)
                                rows += 1
        self.assertGreater(rows, 30000)

    def test_previous_failure_never_decides_an_answered_attempt(self):
        # N2: answered at 1000, now 1001, only the previous attempt's Failed
        # activity (999) is listed. The new attempt gets its settlement time.
        for facts in (dict(activity_id="new", previous_ids=[]), dict(activity_id="new", previous_ids=["old"]),
                      dict(activity_id=None, previous_ids=["old"])):
            with self.subTest(**facts):
                d = roll.terminate_decision(dict(phase="Standby", answered=True, intent_at=1000, now=1001,
                                                 retries=0, activities=[dict(id="old", time=999, status="Failed")],
                                                 **facts))
                self.assertEqual(d.action, "wait")

    def test_activity_status_none_is_not_a_veto_of_its_own(self):
        # An activity row whose status could not be read is an explicit fail,
        # never an endless wait.
        d = roll.terminate_decision(dict(phase="Standby", answered=False, activities=[dict(time=5, status=None)],
                                         intent_at=0, now=10, retries=0))
        self.assertEqual((d.action, d.reason), ("fail", "terminate_status"))

    def test_adapter_keeps_status_code(self):
        fake = HeldFake(held_config("/state"))
        fake.activity.append(dict(id="t-1", iid=IID, time=fake.now, kind="terminate", status="Cancelled"))
        rows = roll.AWS.request(fake, "activities", dict(iid=IID))
        self.assertEqual([(r["kind"], r["status"]) for r in rows if r["kind"] == "terminate"],
                         [("terminate", "Cancelled")])


class AdapterH4Tests(unittest.TestCase):
    """H4 at the adapter: the real AWS adapter, with its CLI calls answered by
    the provider that punishes any other desired-lowering call."""

    def setUp(self):
        directory = os.environ.get("TMPDIR") or str(Path.home() / ".cache")
        tmp = tempfile.TemporaryDirectory(prefix="region-held-h4-", dir=directory)
        self.addCleanup(tmp.cleanup)
        self.config = held_config(tmp.name)
        self.fake = HeldFake(self.config)
        self.adapter = roll.AWS(self.config)
        self.cli = []

        def invoke(adapter, service, verb, args, **kwargs):
            self.cli.append(verb)
            return self.fake.invoke(service, verb, args, **kwargs)

        patcher = patch.object(roll.AWS, "invoke", autospec=True, side_effect=invoke)
        patcher.start()
        self.addCleanup(patcher.stop)

    def test_trap_fires_on_any_other_lowering(self):
        # The control: the provider really does punish a direct lowering.
        self.fake.invoke("autoscaling", "set-desired-capacity", ["--desired-capacity", "1"])
        self.assertEqual(self.fake.h4_violations, ["set-desired-capacity"])
        self.assertEqual(self.fake.states[PEER], "Terminated")

    def test_adapter_refuses_every_other_lowering(self):
        self.fake.states[IID] = "Standby"
        self.fake.minimum = self.fake.desired = 1
        for op, args in (("desired", dict(value=0)), ("desired", dict(value=3)), ("desired", dict(value="2")),
                         ("terminate", dict(iid=IID, decrement=True)), ("terminate", dict(iid=IID)),
                         ("terminate", dict(iid=PEER, decrement=False)),
                         ("enter", dict(iid=IID, decrement=False))):
            with self.subTest(op=op, args=args):
                self.cli.clear()
                with self.assertRaises(roll.Refusal) as caught:
                    self.adapter.request(op, args)
                self.assertIn(str(caught.exception), {roll.TEXT["h4"], roll.TEXT["held"]})
                self.assertNotIn("terminate-instance-in-auto-scaling-group", self.cli)
                self.assertNotIn("update-auto-scaling-group", self.cli)
                self.assertNotIn("enter-standby", self.cli)
        self.assertEqual(self.fake.h4_violations, [])
        self.assertEqual(self.fake.states[PEER], "InService")

    def test_terminate_of_standby_member_without_decrement(self):
        self.fake.states[IID] = "Standby"
        self.fake.minimum = self.fake.desired = 1
        self.assertEqual(self.adapter.request("terminate", dict(iid=IID, decrement=False)),
                         {"activity": "terminate-ok-0"})
        self.assertEqual(self.cli[-1], "terminate-instance-in-auto-scaling-group")
        self.assertEqual(self.fake.desired, 1)
        self.assertEqual(self.fake.h4_violations, [])

    def test_desired_only_raises(self):
        self.fake.minimum = self.fake.desired = 1
        self.adapter.request("desired", dict(value=2))
        self.assertEqual(self.fake.desired, 2)
        self.assertEqual(self.fake.h4_violations, [])

    def test_operator_enters_only_its_member(self):
        state = roll.State(self.config, owner=os.geteuid())
        op = roll.Operator(self.config, self.fake, state)
        op.header = dict(iid=IID)
        for args in (dict(iid=PEER, decrement=True), dict(iid=IID, decrement=False)):
            with self.assertRaises(roll.Refusal):
                op.call("enter", **args)
        self.assertEqual(self.fake.calls, [])


class RemoteCommandTests(unittest.TestCase):
    def test_commands(self):
        drain = roll.AWS.remote_command(dict(verb="drain", transaction="t6"), "n" * 32)
        self.assertIn("/usr/bin/timeout --signal=TERM --kill-after=30s 3600s /opt/carlos/carlos "
                      "system group-maintenance drain t6", drain)
        clear = roll.AWS.remote_command(dict(verb="fence-clear", transaction="t6"), "n" * 32)
        self.assertIn("group-maintenance fence-clear t6 && /opt/carlos/carlos system group-maintenance status",
                      clear)
        cancel = roll.AWS.remote_command(dict(verb="drain-cancel", transaction="t6"), "n" * 32)
        self.assertIn("/usr/bin/timeout --signal=TERM --kill-after=30s 300s /opt/carlos/carlos system "
                      "group-maintenance drain --cancel t6 && /opt/carlos/carlos system group-maintenance status",
                      cancel)
        stop = roll.AWS.remote_command(dict(verb="edge-stop"), "n" * 32)
        self.assertIn("systemctl stop carlos-edge.service; /usr/bin/systemctl show --property=MainPID "
                      "--property=ActiveState carlos-edge.service", stop)
        for tx in ("-x", "a b", "", "x" * 81, None):
            with self.subTest(tx=tx):
                with self.assertRaises(roll.Refusal):
                    roll.AWS.remote_command(dict(verb="drain", transaction=tx), "n" * 32)
        with self.assertRaises(roll.Refusal):
            roll.AWS.remote_command(dict(verb="drain-cancel", transaction="-t6"), "n" * 32)

    def test_drain_output(self):
        report = dict(v=1, transaction="t6", result="ok")
        body = "\n".join(["noise", json.dumps(report)])
        self.assertEqual(roll.AWS.drain_output(body, "0"), dict(exit=0, report=report))
        failed = "\n".join([json.dumps(dict(report, result="failed")), "group-maintenance: drain failed"])
        self.assertEqual(roll.AWS.drain_output(failed, "1")["report"]["result"], "failed")
        self.assertEqual(roll.AWS.drain_output("group-maintenance: fence of another transaction", "1"),
                         dict(exit=1, report=None))
        for code in ("2", "77"):
            with self.assertRaises(roll.Refusal):
                roll.AWS.drain_output(body, code)
        # The remote timeout killed the verb, not the drain: unknown.
        with self.assertRaises(roll.Uncertain):
            roll.AWS.drain_output(body, "124")

    def test_edge_stop_output(self):
        self.assertEqual(roll.AWS.edge_stop_output("MainPID=0\r\nActiveState=inactive\r\n"),
                         dict(main_pid=0, active_state="inactive"))
        for body in ("MainPID=0\n", "MainPID=x\nActiveState=inactive\n",
                     "MainPID=0\nMainPID=0\nActiveState=inactive\n", "MainPID=0\nActiveState=inactive\nOther=1\n"):
            with self.subTest(body=body):
                with self.assertRaises(roll.Refusal):
                    roll.AWS.edge_stop_output(body)


class ConfigTests(unittest.TestCase):
    def test_optional_keys(self):
        config = held_config("/state")
        self.assertEqual(roll.validate_config(dict(config)), config)
        self.assertEqual(roll.validate_config(dict(config, data_prefix="")), dict(config, data_prefix=""))
        base_config = base.test_config("/state")
        self.assertEqual(roll.validate_config(dict(base_config)), base_config)
        for bad in (dict(ha_floor="next"), dict(data_prefix="/x"), dict(data_prefix="a/../b"),
                    dict(data_prefix="a/"), dict(data_bucket="Bad_Bucket"), dict(other="x")):
            with self.subTest(bad=bad):
                with self.assertRaises(roll.Refusal):
                    roll.validate_config(dict(config, **bad))


class DepartArgvTests(base.CLIHarness, unittest.TestCase):
    roll_module = entry = roll

    def setUp(self):
        super().setUp()
        with self.store.lock():
            self.store.write(self.store.observation, dict(v=1, group_arn=self.config["group_arn"],
                hook=self.config["hook"], template=self.template, documented_no_hook=True))

    def test_replace_without_floor_config_refuses_read_only(self):
        self.assertEqual(self.cli("replace", "--member", IID, "--transaction", "argv-replace"), 1)
        self.assert_first_group()
        self.assert_refusal("floor_refused")
        self.assertTrue(all(verb.startswith("describe-") or verb in {"start-session", "get-object"}
                            for _, verb, _, _ in self.calls), self.calls)
        self.assertIsNone(self.store.active_id())
        with closing(self.store.load("argv-replace", readonly=True)) as journal:
            self.assertEqual(journal.events[0]["header"], dict(kind="replace"))
            self.assertEqual(journal.last("done")["outcome"], "floor-refused")
        self.assertIn(self.roll_module.TEXT["rule_dr4"], self.stdout.getvalue())

    def test_remove_with_two_members_refuses(self):
        self.assertEqual(self.cli("remove", "--member", IID), 1)
        self.assert_refusal("remove_minimum")

    def test_cancel_drain_without_journal_refuses(self):
        self.assertEqual(self.cli("cancel-drain", "--member", IID, "--transaction", "nothing-here"), 1)
        self.assertFalse(any(verb == "start-session" for _, verb, _, _ in self.calls))

    def test_transaction_ids(self):
        for tx in ("-leading", "probe-x"):
            with self.subTest(tx=tx):
                self.calls.clear()
                self.assertEqual(self.cli("replace", "--member", IID, "--transaction=" + tx), 1)
                self.assertEqual(self.calls, [])
        self.assertEqual(self.cli("roll", "--member", IID, "--to-sha256", NEW, "--transaction=-x"), 1)


if __name__ == "__main__":
    unittest.main()
