#!/usr/bin/env python3
import argparse
import copy
import importlib.util
import json
import os
from pathlib import Path
import sys
import uuid

SPEC = importlib.util.spec_from_file_location(
    "region_group_roll", Path(__file__).with_name("region-group-roll.py"))
roll = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(roll)

TEXT = dict(roll.TEXT, **{
    "help": "Probe an unchanged member through Auto Scaling Standby under the group lock.",
    "probe": "Observe an unchanged member leaving and returning without a lifecycle hook.",
    "unchanged": "The probe requires the original binary and edge process",
    "read_only": "The probe permits root status reads only",
})


class Probe(roll.Operator):
    journal_kind = "probe"

    def box(self, iid, verb="status", **args):
        if verb != "status":
            raise roll.Refusal(TEXT["read_only"])
        return super().box(iid, verb, **args)

    def call(self, op, freshness=None, **args):
        if op == "session" and args.get("verb") != "status":
            raise roll.Refusal(TEXT["read_only"])
        result = super().call(op, freshness=freshness, **args)
        if op == "group":
            result = copy.deepcopy(result)
            iid = self.header["iid"]
            instances = super().call("instance", iid=iid)
            roll.require(isinstance(instances, list) and len(instances) <= 1, "api")
            if instances:
                member = instances[0]
                roll.require(member["InstanceId"] == iid and
                             member["AutoScalingGroupName"] == self.c["group"], "scope")
                roll.require(member["LaunchTemplate"] == result["template"], "members")
                # Preserve the group membership; use the actual member lifecycle.
                if iid in result["members"]:
                    result["members"][iid] = member["LifecycleState"]
                    # DescribeAutoScalingInstances uses HEALTHY; DescribeAutoScalingGroups uses Healthy.
                    result["healthy"][iid] = str(member.get("HealthStatus", "")).upper() == "HEALTHY"
            else:
                result["members"].pop(iid, None)
            super().call("activities", iid=iid)
        return result

    def identity(self, status, iid):
        super().identity(status, iid)
        if self.header and iid == self.header["iid"]:
            roll.require(status.get("permit", {}).get("state") == "absent", "permit")
            if "old" in self.header and (
                    status["binary_sha256"] != self.header["old"] or
                    status.get("edge", {}).get("identity") != self.header["original_process"]):
                raise roll.Refusal(TEXT["unchanged"])

    def readiness(self, iid, maintenance=False):
        return super().readiness(iid, maintenance=False)

    def preflight(self, iid):
        roll.require(roll.IID.fullmatch(iid), "config_invalid")
        roll.require(not self.state.blocked.exists(), "blocked")
        g = self.snapshot()
        n = g["desired"]
        roll.require(type(n) is int and n >= 2 and g["minimum"] == g["maximum"] == n and
                     len(g["members"]) == n and iid in g["members"], "shape")
        roll.require(self.call("hooks") == dict(
            name=self.c["hook"], timeout=900, default="ABANDON",
            transition="autoscaling:EC2_INSTANCE_LAUNCHING"), "hook")
        status = None
        for member in sorted(g["members"]):
            roll.require(self.call("online", iid=member) is True, "offline")
            roll.require(g["members"][member] == "InService" and g["healthy"].get(member) is True and
                         all(t.get(member) == "healthy" for t in g["targets"]), "peer")
            observation = self.readiness(member)
            if member == iid:
                status = observation["status"]
        details = dict(old=status["binary_sha256"], new=status["binary_sha256"], n=n,
                       members=sorted(g["members"]), template=g["template"],
                       original_process=status["edge"]["identity"],
                       identity={k: status[k] for k in
                                 ("iid", "boot_id", "account", "region", "group", "config_digest", "box_ref")})
        self.event("validated", **details)
        self.header = dict(self.header, **details)

    def probe(self, iid):
        roll.require(self.state.held, "busy")
        roll.require(self.state.active_id() is None, "active")
        self.j = self.state.create(dict(kind="probe", transaction="probe-" + uuid.uuid4().hex,
                                        config=self.c, iid=iid, attended_by=self.attended))
        self.header = self.j.events[0]
        self.say("journal", str(self.j.path))
        return self.resume()

    def resume(self):
        self.check_journal_kind()
        roll.require(self.state.held and self.state.active_id() == self.j.path.stem, "record")
        if not self.j.last("validated") and not self.j.last("done"):
            try:
                self.preflight(self.header["iid"])
            except Exception:
                self.event("done", outcome="preflight-refused")
                self.state.finish()
                raise
        if self.j.last("done"):
            self.state.finish()
            return
        return super().resume()

    def decision_facts(self, context, group=None, **observation):
        facts = super().decision_facts(context, group, **observation)
        # The unchanged-member probe has no software preparation or action.
        facts.update(prepared=True, pending_checked=True, action_verified=True)
        instances = (r["result"] for r in self.j.events
                     if r["kind"] == "response" and r.get("op") == "instance")
        facts["hook"] = facts["hook"] or any(
            isinstance(rows, list) and any(isinstance(row, dict) and
                row.get("InstanceId") == self.header["iid"] and
                row.get("AutoScalingGroupName") == self.c["group"] and
                row.get("LifecycleState") == "Pending:Wait" for row in rows)
            for rows in instances)
        return facts

    def finish_return(self, ready):
        self.identity(ready["status"], self.header["iid"])
        return_completions = sum(r["kind"] == "intent" and
                                 r.get("op") in {"complete", "complete_lifecycle_action", "abandon"}
                                 for r in self.j.events)
        return_hook_observed = self.decision_facts("return")["hook"]
        roll.require(return_completions == 0, "record")
        roll.require(not return_hook_observed and not self.state.blocked.exists(), "blocked")
        candidate = dict(v=1, group_arn=self.c["group_arn"], hook=self.c["hook"],
                         template=self.header["template"], documented_no_hook=True)
        self.event("probe-pass", record=candidate, return_completions=return_completions,
                   return_hook_observed=return_hook_observed)
        self.event("done", outcome="probe-pass")
        self.state.finish()
        print(json.dumps(candidate, sort_keys=True), file=self.output, flush=True)
        self.say("journal", str(self.j.path))


def main(argv=None):
    parser = argparse.ArgumentParser(description=TEXT["help"])
    parser.add_argument("--config", required=True, help=TEXT["config"])
    parser.add_argument("--attended-by", help=TEXT["attended"])
    sub = parser.add_subparsers(dest="command", required=True)
    for verb in ("probe", "resume", "status", "abandon", "close-lost"):
        p = sub.add_parser(verb, help=TEXT[verb])
        if verb == "probe":
            p.add_argument("--member", required=True, help=TEXT["member"])
        else:
            p.add_argument("--transaction", required=True, help=TEXT["transaction"])
    args = parser.parse_args(argv)
    journal = None
    try:
        roll.require(os.geteuid() == 0, "root")
        roll.require(sys.stdin.isatty() or bool(args.attended_by and args.attended_by.strip()), "attended_required")
        config = roll.validate_config(roll.decode(Path(args.config).read_bytes()))
        state = roll.State(config, readonly=args.command == "status")
        if args.command == "status":
            journal = state.load(args.transaction, readonly=True)
            op = Probe(config, None, state, journal=journal)
            op.check_journal_kind()
            print(json.dumps(op.saved_status(), sort_keys=True))
            return 0
        with state.lock():
            op = Probe(config, roll.AWS(config), state, attended_by=args.attended_by, output=sys.stdout)
            if args.command == "probe":
                try:
                    op.probe(args.member)
                finally:
                    journal = op.j
            else:
                journal = state.load(args.transaction)
                op.j = journal
                op.header = journal.events[0]
                if args.command == "abandon":
                    op.abandon()
                elif args.command == "close-lost":
                    op.close_lost()
                else:
                    op.resume()
        return 0
    except (roll.Refusal, roll.Uncertain, OSError, KeyError, TypeError, ValueError) as exc:
        reason = str(exc) if isinstance(exc, (roll.Refusal, roll.Uncertain)) else TEXT["record"]
        print(TEXT["refused"].format(reason=reason), file=sys.stderr)
        return 1
    finally:
        if journal:
            journal.close()


if __name__ == "__main__":
    sys.exit(main())
