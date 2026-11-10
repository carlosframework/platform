#!/usr/bin/env python3
# SUPERSEDED: do not use this script for live rolls. Use `carlos system group`
# (docs/superpowers/specs/2026-11-09-group-roll-verb-design.md). Agent manager
# 8a3d302, 2026-11-10. Two known defects in its depart watch, fixed in the Go
# verb (spec V10, V11): (1) once a replacement is admitted, a different
# replacement can later pass without its own readiness and ha_take check;
# (2) after the terminate check, a desired or minimum below N is raised again,
# so an outside capacity reduction after the restore launches capacity.
# Its floor is also stale: the Go verb counts every edges file by ha_handover, no age test.
"""Attended, serialized maintenance of one Auto Scaling group member.

Run as root on the shared operator host. All operators must use the same
state_dir. Keep that directory and its journals when reconnecting. A missing
or damaged record refuses recovery. No service, timer or cron may run this tool.

The JSON config has exactly these keys: deployment, account, region, group,
group_arn, hook, target_groups (two ARNs), bucket, document, state_dir, profile,
min_release (the deployment's required reader release, for example v0.34.0).
The document must accept a command parameter and run it as root. The command
checks its uid; it never assumes that Session Manager preferences grant root.
Use an approved NonInteractiveCommands document with runAsElevated=true.

Before the first roll, place a root-owned 0600 provider-observation.json in the
printed group directory. Its exact fields are v=1, group_arn, hook, template
(the described LaunchTemplate object), and documented_no_hook=true. This is
the controller's record of the approved, unchanged-member Standby observation.
It is not made by this command. A provider-divergence.json file blocks further
rolls until the controller resolves the provider contract and removes the file.

plan reads cloud and root status without preparing artifacts or changing the
group. roll prepares the signed artifact, enters Standby, applies, verifies and
returns. resume reconstructs the transaction from its journal and fresh reads.
rollback restores the recorded old artifact in Standby, using a new rollback
permit in the same transaction. return performs only the return and cleanup
steps. status prints the saved transaction without contacting AWS. abandon
closes a transaction only before any group write intent was recorded.
close-lost closes an active transaction after fresh group and EC2 reads confirm
that the member is gone. It records failure and preserves any divergence flag.

An uncertain consumed box action stays in Standby for operator investigation.
The command never replays it, restarts a unit by hand, terminates a member,
sends ABANDON, or sets desired capacity. A Standby wait alerts after 15 minutes.

The tool never sends CompleteLifecycleAction or ABANDON. Pending:Wait after
ExitStandby is provider divergence: journal it, alert, block further rolls and
stop. Resume observes the outcome. A terminated or replaced member is FAIL,
never a pass. If the provider returns the member to InService on its own,
retain the R16 Standby hold with decrement and verified deregistration.
classify() owns these decisions for return and resume. Only return_member
sends ExitStandby. Never restore minimum in a hold or raise desired.

Sessions can be cut during apply or rollback. Both remote commands have a
15-minute transport bound, with 30 seconds for TERM before KILL. Their local
session bound is 990 seconds. Prepare has a five-minute box bound and a
six-minute local bound. A timeout terminates the owned session; the next box
operation reads status. A consumed incomplete action needs operator recovery.
Verify interruption behavior with the approved document on the live card.

The operator's AWS_CONFIG_FILE, AWS_SHARED_CREDENTIALS_FILE and AWS_CA_BUNDLE
pass through for profile and trust configuration. Ambient access keys, profile
selection and AWS_ENDPOINT_URL overrides are removed. --profile is explicit.

Planned handovers (region HA spec section 25). Three optional config keys enable
them: ha_floor, the first release with held requests; data_bucket, the region's
data bucket (CARLOS_HIBERNATE_BUCKET); and data_prefix, the region's
CARLOS_HIBERNATE_PREFIX ("" for none). The H5 lock sweep reads only these,
never the member's own edges file. replace and remove share one
shape: preflight and the floor, lower minimum, EnterStandby with decrement,
verify deregistration, drain, re-read every lock that names the member, check
the start fence and the agent's incarnation, stop carlos-edge.service and prove
MainPID 0, terminate without decrement, then restore and watch. replace raises
desired, then minimum, back to N and watches the replacement and the departure.
remove leaves desired and minimum at N-1; set box_count in tofu afterwards.
roll drains before apply when the floor holds; after ExitStandby it lifts the
fence with fence-clear, then restores minimum. Without the floor, roll uses
DR-4's lock-free rule and says so; replace and remove refuse. Desired capacity
is lowered only by the member's EnterStandby with decrement (H4). A failed
drain returns the member and restores the shape; the member stays fenced and
draining until the operator runs cancel-drain with the member and transaction.
A floor that cannot be read refuses the transaction; it never falls back to DR-4.
"""
import argparse
import base64
from contextlib import contextmanager
from datetime import datetime, timezone
import fcntl
import getpass
import gzip
import hashlib
import json
import os
from pathlib import Path
import pty
import re
import select
import shlex
import signal
import stat
import subprocess
import sys
import tempfile
import time
from typing import NamedTuple
import tty
import uuid


# All operator copy lives here; the controller owns the final copy pass.
TEXT = {
    "help": __doc__,
    "config": "Path to the deployment JSON config.",
    "attended": "Name the person attending this run when no terminal is attached.",
    "member": "Exact instance ID to maintain.",
    "sha": "Verified release artifact SHA256 for this architecture.",
    "transaction": "Transaction ID from the saved journal.",
    "roll_transaction": "Choose an unused transaction ID before arming the fault harness. The `probe-` prefix is reserved.",
    "plan": "Read readiness and list refusals. Change no group or box state.",
    "roll": "Roll one member to the named artifact.",
    "rollback": "Restore this transaction's old artifact while in Standby.",
    "resume": "Resume from the durable journal and current provider state.",
    "return": "Return an already restarted and admitted member.",
    "status": "Read the saved journal without contacting AWS.",
    "abandon": "Close a transaction that has no group write intent.",
    "close-lost": "Close an active transaction after confirming that its member is gone. Record failure.",
    "close_lost_refused": "The member must be absent from the exact group and either terminated or absent from EC2.",
    "lost_closed": "Transaction closed with outcome failed-member-lost. This does not record recovery.",
    "divergence_retained": "Provider divergence flag retained: {path}",
    "abandoned": "Transaction abandoned before any group write intent.",
    "abandon_refused": "A write intent exists. Use resume, rollback or return.",
    "line": "{phase}: {detail}",
    "journal": "Journal: {path}",
    "ready": "Ready for attended maintenance.",
    "sequence": "Prepare, lower minimum, enter Standby, verify deregistration, permit, apply, verify, return, restore minimum, revoke.",
    "refused": "Refused: {reason}",
    "session_cleanup": "Session cleanup failed. The original session error is retained.",
    "alert": "ALERT: {reason}. Keep the member and transaction for the operator.",
    "fail": "FAIL: {reason}. Stop further rolls and resolve the provider contract.",
    "done": "Member returned and permit revoked.",
    "config_invalid": "Invalid deployment config",
    "root": "Run on the authorized root operator host",
    "attended_required": "A terminal or --attended-by is required",
    "unsafe_state": "State storage is missing, unsafe or damaged",
    "busy": "Another operator holds the group lock",
    "active": "An unfinished transaction already exists",
    "record": "The transaction record is missing or corrupt",
    "journal_kind": "This command cannot operate on this journal kind",
    "scope": "The configured group, account, region or target groups do not match",
    "observation": "A matching approved no-hook provider observation is required",
    "blocked": "Provider divergence blocks new rolls",
    "shape": "The group must have min=desired=max=N and N must be at least two",
    "members": "The member set or capacity changed outside this transaction",
    "offline": "A required member is not Online in Session Manager",
    "peer": "Every peer must be InService and healthy in both target groups",
    "identity": "Root status identity does not match this transaction",
    "admission": "Current-process health, admission or role publication is incomplete",
    "process": "The expected artifact and a new edge process are required",
    "permit": "The permit is not accepted, unconsumed and bound to this action",
    "prepare": "Signed artifact preparation or preserved configuration verification failed",
    "already_applied": "The pointer was already applied",
    "already_rolled_back": "The pointer was already rolled back",
    "rollback_failed": "The pointer's previous rollback failed",
    "release_floor": "The pointer version is below the configured min_release",
    "release_version": "The pointer version is not a supported release version",
    "held": "The member must remain in Standby with both target groups deregistered",
    "timeout": "The 15-minute Standby wait expired",
    "uncertain_action": "The consumed box action has no verified completion",
    "return_intent": "A durable current-process return intent is required",
    "return_hook": "The provider used a return hook. No lifecycle action will be completed; further rolls are blocked",
    "return_phase": "The provider has not completed this member's return",
    "lost_member": "member terminated or replaced: failed probe",
    "unknown_phase": "The member's return phase is unknown: failed probe",
    "hook": "The immutable launch hook must have a 900-second ABANDON default",
    "remote": "The Session Manager command has no successful framed result",
    "api": "An AWS response is unavailable or invalid",
    "rollback_refused": "Rollback requires this transaction's consumed apply in Standby",
    "rollback_digest": "The installed artifact does not match the recorded old or new digest",
    "unsupported": "Unsupported operation",
    "divergence": "The provider used a return hook. The member is held in Standby; further rolls are blocked.",
    # Planned handovers (spec section 25). Pending the controller's copy pass.
    "replace": "Drain one member, terminate it and let the group launch its replacement.",
    "remove": "Drain one member and terminate it without a replacement (scale-in).",
    "depart_transaction": "Transaction ID to use. It may not start with - or probe-.",
    "rule_drain": "Floor met: drain before the provider action (section 25).",
    "rule_dr4": "Floor not met: DR-4's lock-free rule applies. Replace only lock-free members.",
    "floor_refused": "The held-requests floor is not met, so this member cannot be drained. DR-4's lock-free rule applies",
    "floor_config": "The config has no ha_floor, data_bucket or data_prefix",
    "floor_error": "The held-requests floor could not be read, so the rule cannot be chosen. Nothing was changed",
    "lock_sweep_missed": "The lock sweep did not find the lock of moved host {host}",
    "data_bucket_mismatch": "The member's edges file names data bucket {bucket}, not the configured one",
    "cancel_drain": "End a failed drain of this member: drain --cancel on the box, which lifts the fence.",
    "cancel_refused": "cancel-drain needs this member's transaction, closed after a failed drain",
    "cancel_failed": "drain --cancel did not finish. The fence stays: {detail}",
    "cancelled": "The drain was cancelled and the start fence removed.",
    "floor_box": "Live box {box} does not publish ha_take: 1",
    "floor_unreadable": "The edges file {key} cannot be read",
    "floor_template": "The pinned launch template boots release {release}, below ha_floor",
    "floor_version": "The roll's release {release} is below ha_floor",
    "drain_failed": "The drain failed. The member was returned to service and the group shape restored",
    "drain_cancel": "The member stays fenced and draining. To end it, run: region-group-roll.py cancel-drain --member {iid} --transaction {transaction}",
    "drain_reason": "drain: {reason}",
    "drain_report": "The drain printed no valid report for this transaction",
    "drain_moving": "The member's agent still runs this transaction's drain, or did not say whether it does. The member stays in Standby. Run: region-group-roll.py cancel-drain --member {iid} --transaction {transaction}, then: region-group-roll.py return --transaction {transaction}",
    "fence_missing": "The start fence of this transaction is not in place",
    "drain_void": "The agent does not report a finished drain of this transaction",
    "incarnation": "The agent's incarnation changed after the drain",
    "lock_held": "A lock still names the member: {hosts}",
    "data_bucket": "The member's edges file names no data bucket in this region",
    "edge_running": "carlos-edge.service is still running after the stop. The member is held in Standby",
    "h4": "Desired capacity may only be lowered by the member's EnterStandby with decrement",
    "desired_changed": "Desired capacity or membership changed when the member was terminated",
    "remove_minimum": "remove must leave at least 2 members",
    "remove_pools": "The survivors would leave pool {pool} with no server",
    "remove_pools_unknown": "The member's served_pools are unknown",
    "watch_timeout": "The replacement or the departure did not finish in time",
    "lock_held_after_stop": "A lock still names the member after its edge stopped. The member is held in Standby",
    "terminate_failed": "The member's termination failed, was cancelled or never arrived, and was retried. It stays in Standby with its edge stopped and its fence in place. Resolve the provider error, then run resume to try again",
    "terminate_left_standby": "The member left Standby without being terminated. Its edge is stopped and its fence is in place. Investigate before running resume or close-lost",
    "terminate_unsettled": "The termination activity succeeded but the group still shows the member in Standby. Check the group, then run resume",
    "terminate_stuck": "The termination activity is still running after 10 minutes. Check it in the console, then run resume",
    "terminate_status": "The termination activity has an unknown status. Check it in the console, then run resume",
    "fence_moot": "The member is gone, so its start fence went with it. No fence-clear is needed.",
    "replaced": "Member replaced.",
    "removed": "Member removed. Set box_count to {n} in the region's tofu and apply; the plan should show no instance change.",
}

SHA = re.compile(r"[0-9a-f]{64}\Z")
IID = re.compile(r"i-(?:[0-9a-f]{8}|[0-9a-f]{17})\Z")
TX = re.compile(r"[a-zA-Z0-9_-]{1,80}\Z")
WAIT = 900
DRAIN_TRIES = 3  # drain sessions per transaction; a rerun joins the move
# The drain's own deadline is 15 min + 1 min per 20 awake hosts; this box bound
# covers 900 awake hosts. The local bound adds the 30 s TERM grace and a margin.
DRAIN_BOUND = 3600
EDGE_STOP_BOUND = 120
CANCEL_BOUND = 300
SESSION_TIMEOUTS = {"prepare": 360, "apply": 990, "rollback": 990,
                    "drain": DRAIN_BOUND + 90, "edge-stop": EDGE_STOP_BOUND + 90, "fence-clear": 60,
                    "drain-cancel": CANCEL_BOUND + 90}
DEPART_KINDS = ("replace", "remove")
# boxchoice.MaxEdgesAge and maxEdgesSkew: an edges file is live while its
# generation is at most 15 minutes old and at most 1 minute in the future.
EDGES_MAX_AGE, EDGES_SKEW = 15 * 60, 60
EDGES_KEY = re.compile(r"control/edges/([A-Za-z0-9][A-Za-z0-9._-]{0,127})\.json\Z")
BUCKET = re.compile(r"[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]\Z")
HOST_NAME = re.compile(r"[A-Za-z0-9][A-Za-z0-9._-]{0,252}\Z")


class Decision(NamedTuple):
    action: str
    reason: str = ""
    delay: float = 0


def classify(facts) -> Decision:
    """The tool never sends CompleteLifecycleAction or ABANDON.

    A return hook blocks success. A terminated or replaced member is FAIL.
    Provider-driven InService goes to the R16 hold, even without readiness.
    """
    f = facts
    context, phase = f.get("context", "return"), f.get("phase")
    n = f.get("n", 0)
    minimum, desired = f.get("minimum"), f.get("desired")
    ready = f.get("readiness", "unknown")
    if context == "rollback":
        if f.get("timed_out"):
            return Decision("resumable", "uncertain_action")
        if f.get("status_error"):
            return Decision("wait", delay=5)
        return Decision("inspect-rollback" if f.get("status_checked") else "observe-status")
    if context == "resume":
        if f.get("done"):
            return Decision("finish")
        # A failed drain stops the transaction: return the member and the shape.
        if f.get("exit_intent") or f.get("hook") or f.get("hold_started") or f.get("drain_failed"):
            return Decision("return")
        if f.get("operation_error") or f.get("describe_error"):
            return Decision("resumable", f.get("error_reason", "api"))
        if not f.get("pending_checked"):
            return Decision("observe-action")
        if not f.get("prepared"):
            return Decision("prepare")
    if context == "return" and f.get("hook") and not f.get("divergence_recorded", True):
        return Decision("diverged", "return_hook")
    if f.get("describe_error") or f.get("operation_error"):
        return Decision("resumable", f.get("error_reason", "api"))
    if not f.get("observed"):
        return Decision("describe")
    if context == "return" and phase == "Pending:Wait":
        return Decision("diverged", "return_hook")

    sent = f.get("exit_state", "none") != "none"
    if context == "return" and (sent or f.get("hook")):
        if phase is None or phase.startswith("Terminat") or not f.get("members_match"):
            return Decision("failed", "lost_member")
        if phase not in {"Standby", "EnteringStandby", "Pending", "PreInService",
                         "Pending:Wait", "Pending:Proceed", "InService"}:
            return Decision("failed", "unknown_phase")
    shape = (f.get("members_match") and f.get("template_match") and
             f.get("maximum") == n and n >= 2)
    if context == "return" and (f.get("hook") or f.get("hold_started")):
        if not shape or phase is None or phase.startswith("Terminat"):
            return Decision("resumable", "members")
        if f.get("timed_out"):
            return Decision("resumable", "return_phase")
        if phase in {"Standby", "EnteringStandby"} and f.get("hold_started"):
            if minimum != n - 1 or desired != n - 1:
                return Decision("resumable", "held")
            if phase == "Standby" and f.get("deregistered"):
                return Decision("held")
            return Decision("wait", delay=5)
        if phase == "InService":
            if minimum == n - 1 and desired == n:
                return Decision("hold")
            return Decision("resumable", "held")
        return Decision("resumable", "return_phase")

    if not shape:
        return Decision("resumable", "members")
    if f.get("timed_out"):
        return Decision("resumable", "timeout" if phase == "Standby" else "return_phase")

    if context == "resume":
        if phase == "InService":
            if (desired != n or minimum not in (n - 1, n) or
                    (minimum == n - 1 and not f.get("minimum_intent"))):
                return Decision("resumable", "shape")
            if not f.get("peers_checked"):
                return Decision("check-peers")
            # The floor decides the rule (drain or DR-4) before any group write.
            if not f.get("floor_checked", True):
                return Decision("floor")
            return Decision("lower-minimum" if minimum == n else "enter")
        if phase in {"Standby", "EnteringStandby"}:
            if minimum != n - 1 or desired != n - 1:
                return Decision("resumable", "held")
            if phase != "Standby" or not f.get("deregistered"):
                return Decision("wait", delay=5)
            if not f.get("action_verified") and not f.get("already_restored"):
                return Decision("mutate")
            if ready == "unknown":
                return Decision("observe-ready")
            return Decision("return") if ready == "ok" else Decision("wait", delay=5)
        return Decision("resumable", "held")

    if phase == "Standby":
        if minimum != n - 1 or desired != n - 1:
            return Decision("resumable", "held")
        if not f.get("deregistered"):
            return Decision("wait", delay=5)
        if ready == "unknown":
            return Decision("observe-ready")
        return Decision("exit") if ready == "ok" else Decision("wait", delay=5)
    if not f.get("exit_intent"):
        return Decision("resumable", "return_intent")
    if desired != n or minimum not in (n - 1, n):
        return Decision("resumable", "members")
    if phase in {"Pending", "PreInService", "Pending:Proceed"}:
        return Decision("wait", delay=5)
    if phase == "InService":
        if not f.get("targets_healthy"):
            return Decision("wait", delay=5)
        if ready == "unknown":
            return Decision("observe-ready")
        if ready != "ok":
            return Decision("wait", delay=5)
        return Decision("restore-minimum" if minimum != n else "finish-return")
    return Decision("resumable", "return_phase")


# The terminate recovery decision (replace and remove, after the intent).
# AWS ScalingActivityStatusCode values (API_Activity.html): three terminal,
# the rest still running.
ACTIVITY_FAILED = {"Failed", "Cancelled"}
ACTIVITY_PENDING = {"PendingSpotBidPlacement", "WaitingForSpotInstanceRequestId", "WaitingForSpotInstanceId",
                    "WaitingForInstanceId", "PreInService", "InProgress", "WaitingForELBConnectionDraining",
                    "MidLifecycleAction", "WaitingForInstanceWarmup", "WaitingForConnectionDraining",
                    "WaitingForInPlaceUpdateToStart", "WaitingForInPlaceUpdateToFinalize",
                    "InPlaceUpdateInProgress"}
TERMINATE_RETRIES = 2      # resends per tool run; a later resume starts again
TERMINATE_SETTLE = 120     # seconds for the group to show a received terminate
TERMINATE_PENDING = 600    # seconds a running terminate activity may take


def terminate_decision(f) -> Decision:
    """The one decision for a terminate after its durable intent.

    Facts: phase (A's lifecycle state in the group, None when absent);
    answered (the latest intent got a response); activity_id (the activity
    that response named, or None); previous_ids (activity IDs known from
    earlier attempts); activities (A's terminate activities, each with id,
    time and status); intent_at; now; retries (resends in this run). Returns
    exactly one of done, wait, retry, or fail with the TEXT key of an
    explicit, recoverable instruction.

    Which activity decides: for an answered attempt that named its
    activity, only that activity (until it is listed, the attempt gets its
    settlement allowance). Otherwise an activity that started no earlier
    than 5 s before the latest intent (clock skew) and whose ID no earlier
    attempt owns. So an old attempt's failure never decides a new one. A
    retry re-runs the stop, fence and lock checks before the provider call
    (Operator.stop_and_terminate)."""
    phase = f["phase"]
    if phase is None or phase.startswith("Terminat"):
        return Decision("done")
    if phase != "Standby":
        return Decision("fail", "terminate_left_standby")
    age = f["now"] - f["intent_at"]
    retry = Decision("retry") if f["retries"] < TERMINATE_RETRIES else Decision("fail", "terminate_failed")
    previous = set(f.get("previous_ids") or ())
    if f.get("activity_id"):
        mine = [a for a in f["activities"] if a.get("id") == f["activity_id"]]
    else:
        mine = [a for a in f["activities"] if a.get("time", 0) >= f["intent_at"] - 5 and
                a.get("id") not in previous]
    current = sorted(mine, key=lambda a: a.get("time", 0))
    if current:
        status = current[-1].get("status")
        if status in ACTIVITY_FAILED:
            return retry
        if status == "Successful":
            return Decision("wait", delay=5) if age < TERMINATE_SETTLE else Decision("fail", "terminate_unsettled")
        if status in ACTIVITY_PENDING:
            return Decision("wait", delay=5) if age < TERMINATE_PENDING else Decision("fail", "terminate_stuck")
        return Decision("fail", "terminate_status")
    if f["answered"] and age < TERMINATE_SETTLE:
        return Decision("wait", delay=5)
    return retry


class Refusal(Exception):
    pass


class FailedProbe(Refusal):
    pass


class ObservationExpired(Refusal):
    pass


class DivergenceHeld(Refusal):
    pass


class DrainFailed(Refusal):
    """The drain or the pre-action check failed: return the member (no override)."""


class DrainMoving(Refusal):
    """A failed drain's member still moves hosts under this transaction: it
    stays in Standby until the operator cancels the drain."""


class Uncertain(Exception):
    def __init__(self, message, **details):
        super().__init__(message)
        self.details = details


def require(condition, key):
    if not condition:
        raise Refusal(TEXT[key])


def stamp(seconds):
    return datetime.fromtimestamp(seconds, timezone.utc).isoformat().replace("+00:00", "Z")


def instant(value):
    require(isinstance(value, str) and value.endswith("Z"), "admission")
    try:
        return datetime.fromisoformat(value[:-1] + "+00:00").timestamp()
    except ValueError as exc:
        raise Refusal(TEXT["admission"]) from exc


def unique_object(pairs):
    result = {}
    for key, value in pairs:
        require(key not in result, "record")
        result[key] = value
    return result


def decode(raw):
    try:
        return json.loads(raw, object_pairs_hook=unique_object,
                          parse_constant=lambda _: require(False, "record"))
    except (ValueError, UnicodeError) as exc:
        raise Refusal(TEXT["record"]) from exc


def encoded(value):
    return json.dumps(value, sort_keys=True, separators=(",", ":"), allow_nan=False).encode()


def release_version(value):
    # release.ParseReleaseVersion/ParseSemVer: optional single v, exactly
    # three ASCII decimal components, no leading zeros, at most nine digits.
    if not isinstance(value, str):
        return None
    match = re.fullmatch(r"v?((?:0|[1-9][0-9]{0,8})\.(?:0|[1-9][0-9]{0,8})\.(?:0|[1-9][0-9]{0,8}))", value)
    return tuple(map(int, match[1].split("."))) if match else None


def below_floor(version, floor):
    parsed = release_version(version)
    # Like release.BelowFloor, unparseable pointer versions are not below.
    return parsed is not None and parsed < release_version(floor)


def validate_config(c):
    keys = {"deployment", "account", "region", "group", "group_arn", "hook",
            "target_groups", "bucket", "document", "state_dir", "profile", "min_release"}
    # Optional: the held-requests floor release and the hibernate prefix.
    optional = {"ha_floor", "data_prefix", "data_bucket"}
    require(isinstance(c, dict) and keys <= set(c) <= keys | optional, "config_invalid")
    if "ha_floor" in c:
        require(release_version(c["ha_floor"]) is not None, "config_invalid")
    if "data_bucket" in c:
        require(isinstance(c["data_bucket"], str) and BUCKET.fullmatch(c["data_bucket"]), "config_invalid")
    if "data_prefix" in c:
        require(isinstance(c["data_prefix"], str) and len(c["data_prefix"]) <= 1024 and
                (c["data_prefix"] == "" or
                 re.fullmatch(r"[A-Za-z0-9._-]+(?:/[A-Za-z0-9._-]+)*", c["data_prefix"])) and
                ".." not in c["data_prefix"].split("/"), "config_invalid")
    for key in keys - {"target_groups"}:
        require(isinstance(c[key], str) and 0 < len(c[key]) <= 1024, "config_invalid")
    require(release_version(c["min_release"]) is not None, "config_invalid")
    for key in ("deployment", "group", "hook", "profile", "document"):
        require(re.fullmatch(r"[A-Za-z0-9][A-Za-z0-9_.-]{0,127}", c[key]), "config_invalid")
    require(re.fullmatch(r"[0-9]{12}", c["account"]), "config_invalid")
    require(re.fullmatch(r"[a-z]{2}(?:-[a-z]+)+-[0-9]", c["region"]), "config_invalid")
    require(re.fullmatch(r"[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]", c["bucket"]), "config_invalid")
    require(Path(c["state_dir"]).is_absolute() and ".." not in Path(c["state_dir"]).parts,
            "config_invalid")
    require(c["document"] != "SSM-SessionManagerRunShell" and
            (not c["document"].startswith("AWS-") or c["document"] == "AWS-StartNonInteractiveCommand"),
            "config_invalid")
    region_account = re.escape(c["region"] + ":" + c["account"])
    require(re.fullmatch(r"arn:aws(?:-[a-z]+)*:autoscaling:" + region_account +
                        r":autoScalingGroup:[A-Za-z0-9-]+:autoScalingGroupName/" + re.escape(c["group"]),
                        c["group_arn"]), "config_invalid")
    require(isinstance(c["target_groups"], list) and len(c["target_groups"]) == 2 and
            len(set(c["target_groups"])) == 2, "config_invalid")
    partition = c["group_arn"].split(":")[1]
    for arn in c["target_groups"]:
        require(isinstance(arn, str) and re.fullmatch(
            "arn:" + partition + ":elasticloadbalancing:" + region_account +
            r":targetgroup/[A-Za-z0-9-]+/[0-9a-f]{16}", arn), "config_invalid")
    return c


def sync_directory(path):
    fd = os.open(path, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    try:
        os.fsync(fd)
    finally:
        os.close(fd)


def private_file(path, flags, owner):
    fd = os.open(path, flags | os.O_NOFOLLOW, 0o600)
    s = os.fstat(fd)
    if not (stat.S_ISREG(s.st_mode) and s.st_uid == owner and
            stat.S_IMODE(s.st_mode) == 0o600 and s.st_nlink == 1):
        os.close(fd)
        raise Refusal(TEXT["unsafe_state"])
    return fd


class Journal:
    def __init__(self, path, owner, create=False, readonly=False):
        self.path, self.owner = path, owner
        self.readonly = readonly
        require(not (readonly and create), "record")
        flags = os.O_RDONLY if readonly else os.O_RDWR | os.O_APPEND
        self.fd = private_file(path, flags | (os.O_CREAT | os.O_EXCL if create else 0), owner)
        self.events = []
        try:
            with os.fdopen(os.dup(self.fd), "rb") as reader:
                raw = reader.read(64 * 1024 * 1024 + 1)
            require(len(raw) <= 64 * 1024 * 1024 and (not raw or raw.endswith(b"\n")), "record")
            previous = "0" * 64
            for line in raw.splitlines():
                row = decode(line)
                digest = row.pop("hash")
                require(row["seq"] == len(self.events) and row["previous"] == previous and
                        hashlib.sha256(encoded(row)).hexdigest() == digest, "record")
                row["hash"] = digest
                self.events.append(row)
                previous = digest
            require(create or (self.events and self.events[0]["kind"] == "begin"), "record")
        except BaseException:
            self.close()
            raise

    def close(self):
        if self.fd is not None:
            os.close(self.fd)
            self.fd = None

    def add(self, kind, **data):
        require(not self.readonly, "record")
        row = dict(seq=len(self.events), previous=self.events[-1]["hash"] if self.events else "0" * 64,
                   kind=kind, **data)
        row["hash"] = hashlib.sha256(encoded(row)).hexdigest()
        raw = encoded(row) + b"\n"
        while raw:
            raw = raw[os.write(self.fd, raw):]
        os.fsync(self.fd)
        self.events.append(row)
        return row

    def last(self, kind, **fields):
        return next((r for r in reversed(self.events) if r["kind"] == kind and
                     all(r.get(k) == v for k, v in fields.items())), None)


class State:
    def __init__(self, config, owner=0, readonly=False):
        self.owner, self.config = owner, config
        root = Path(config["state_dir"])
        # Do not follow even an ancestor symlink. The directory is provisioned
        # by the operator; silently recreating a missing state root loses history.
        for part in (root, *root.parents):
            s = part.lstat()
            require(stat.S_ISDIR(s.st_mode) and not stat.S_ISLNK(s.st_mode), "unsafe_state")
            if owner == 0:
                require(s.st_uid == 0 and not s.st_mode & 0o022, "unsafe_state")
        s = root.stat()
        require(s.st_uid == owner and stat.S_IMODE(s.st_mode) == 0o700, "unsafe_state")
        self.directory = root / hashlib.sha256(config["group_arn"].encode()).hexdigest()[:32]
        if not readonly:
            try:
                self.directory.mkdir(mode=0o700)
                sync_directory(root)
            except FileExistsError:
                pass
        s = self.directory.lstat()
        require(stat.S_ISDIR(s.st_mode) and s.st_uid == owner and
                stat.S_IMODE(s.st_mode) == 0o700, "unsafe_state")
        self.active = self.directory / "active.json"
        self.observation = self.directory / "provider-observation.json"
        self.blocked = self.directory / "provider-divergence.json"
        self.held = False

    @contextmanager
    def lock(self):
        fd = private_file(self.directory / "group.lock", os.O_RDWR | os.O_CREAT, self.owner)
        try:
            try:
                fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
            except BlockingIOError as exc:
                raise Refusal(TEXT["busy"]) from exc
            self.held = True
            yield
        finally:
            self.held = False
            os.close(fd)

    def read(self, path):
        fd = private_file(path, os.O_RDONLY, self.owner)
        with os.fdopen(fd, "rb") as reader:
            raw = reader.read(65537)
        require(len(raw) <= 65536, "record")
        return decode(raw)

    def write(self, path, value):
        require(self.held, "busy")
        temp = self.directory / (".write-" + uuid.uuid4().hex)
        try:
            fd = private_file(temp, os.O_WRONLY | os.O_CREAT | os.O_EXCL, self.owner)
            with os.fdopen(fd, "wb") as writer:
                writer.write(encoded(value) + b"\n")
                writer.flush()
                os.fsync(writer.fileno())
            os.replace(temp, path)
            sync_directory(self.directory)
        finally:
            if temp.exists():
                temp.unlink()

    def active_id(self):
        current = self.read(self.active)["transaction"] if os.path.lexists(self.active) else None
        require(current is None or TX.fullmatch(current), "record")
        unfinished = []
        for path in self.directory.glob("*.jsonl"):
            j = Journal(path, self.owner)
            try:
                if not j.last("done"):
                    unfinished.append(path.stem)
            finally:
                j.close()
        require((not unfinished and current is None) or
                (current is not None and (unfinished == [current] or not unfinished) and
                 (self.directory / (current + ".jsonl")).exists()), "record")
        return current

    def create(self, header):
        require(self.held and self.active_id() is None, "active")
        try:
            j = Journal(self.directory / (header["transaction"] + ".jsonl"), self.owner, create=True)
        except FileExistsError as exc:
            raise Refusal(TEXT["record"]) from exc
        header = dict(header)
        if "kind" in header:
            header["header"] = {"kind": header.pop("kind")}
        j.add("begin", **header)
        sync_directory(self.directory)
        self.write(self.active, {"transaction": header["transaction"]})
        return j

    def load(self, tx, readonly=False):
        require(isinstance(tx, str) and TX.fullmatch(tx), "record")
        j = Journal(self.directory / (tx + ".jsonl"), self.owner, readonly=readonly)
        require(j.events[0]["config"] == self.config, "scope")
        return j

    def finish(self):
        require(self.held, "busy")
        self.active.unlink()
        sync_directory(self.directory)


class AWS:
    """Only this adapter executes AWS CLI or Session Manager commands."""
    def __init__(self, config):
        self.c = config
        self.last_session_id = None
        self.session_observer = None

    def session_started(self, session_id):
        self.last_session_id = session_id
        if self.session_observer:
            self.session_observer(session_id)

    @staticmethod
    def session_output(command, env, timeout, on_session=None):
        # The Session Manager plugin can lose buffered output without a terminal.
        # A local PTY supplies one without an external unbuffer dependency.
        # Use it for stdin too: DEVNULL makes the plugin exit on EOF. The master
        # stays open without writes, so stdin remains open and silent.
        master, slave = pty.openpty()
        proc = None
        body = bytearray()
        sessions = set()
        try:
            tty.setraw(slave)
            proc = subprocess.Popen(command, stdin=slave, stdout=slave, stderr=slave,
                                    env=env, start_new_session=True)
            os.close(slave)
            slave = None
            end = time.monotonic() + timeout
            while time.monotonic() < end:
                readable, _, _ = select.select([master], [], [], min(0.2, max(0, end - time.monotonic())))
                if readable:
                    try:
                        chunk = os.read(master, 65536)
                    except OSError:
                        chunk = b""
                    if not chunk:
                        break
                    body.extend(chunk)
                    require(len(body) <= 4 * 1024 * 1024, "remote")
                    for sid in re.findall(rb"Starting session with SessionId: ([A-Za-z0-9_-]+)\r?\n", body):
                        if sid not in sessions:
                            sessions.add(sid)
                            if on_session:
                                on_session(sid.decode())
            if time.monotonic() >= end:
                raise Uncertain(TEXT["remote"], timeout=True)
            require(proc.wait(timeout=max(0.01, end - time.monotonic())) == 0, "remote")
            return bytes(body).decode()
        except subprocess.TimeoutExpired as exc:
            raise Uncertain(TEXT["remote"], timeout=True) from exc
        except OSError as exc:
            raise Uncertain(TEXT["remote"]) from exc
        finally:
            if proc is not None and proc.returncode is None:
                # Kill the owned process group before reaping its leader, so
                # its PID cannot be reused for another operator's process.
                try:
                    os.killpg(proc.pid, signal.SIGKILL)
                except ProcessLookupError:
                    pass
                proc.wait()
            os.close(master)
            if slave is not None:
                os.close(slave)

    def invoke(self, service, verb, args, timeout=15, raw=False, object_body=False):
        command = ["aws", "--profile", self.c["profile"], "--region", self.c["region"],
                   "--output", "json", "--no-cli-pager", "--no-paginate", "--cli-connect-timeout", "2",
                   "--cli-read-timeout", "2", service, verb, *args]
        env = dict(os.environ, AWS_MAX_ATTEMPTS="1", AWS_RETRY_MODE="standard", AWS_PAGER="")
        # Do not let ambient endpoint overrides redirect a privileged operator.
        for key in list(env):
            if key.startswith("AWS_ENDPOINT_URL") or key in {
                    "AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN",
                    "AWS_SECURITY_TOKEN", "AWS_PROFILE", "AWS_DEFAULT_PROFILE"}:
                del env[key]
        if service == "ssm" and verb == "start-session":
            return self.session_output(command, env, timeout, on_session=self.session_started)
        base = os.environ.get("TMPDIR") or str(Path.home() / ".cache")
        with tempfile.TemporaryDirectory(prefix="region-roll-", dir=base) as scratch:
            if object_body:
                command.append(str(Path(scratch) / "object"))
            with open(Path(scratch) / "output", "w+b") as out:
                proc = subprocess.Popen(command, stdin=subprocess.DEVNULL, stdout=out,
                                        stderr=subprocess.DEVNULL, env=env, start_new_session=True)
                try:
                    rc = proc.wait(timeout=timeout)
                except BaseException as exc:
                    os.killpg(proc.pid, signal.SIGKILL)
                    proc.wait()
                    if isinstance(exc, subprocess.TimeoutExpired):
                        raise Uncertain(TEXT["api"], timeout=True) from None
                    raise
                out.seek(0)
                body = out.read(4 * 1024 * 1024 + 1)
                if rc != 0 or len(body) > 4 * 1024 * 1024:
                    raise Uncertain(TEXT["api"], exit_code=rc, output_too_large=len(body) > 4 * 1024 * 1024)
            if object_body:
                with open(Path(scratch) / "object", "rb") as obj:
                    body = obj.read(4 * 1024 * 1024 + 1)
                require(len(body) <= 4 * 1024 * 1024, "api")
        return body.decode() if raw else (decode(body) if body.strip() else {})

    @staticmethod
    def remote_command(a, nonce):
        verb = a["verb"]
        require(verb in {"status", "prepare", "permit", "revoke", "apply", "rollback",
                         "drain", "drain-cancel", "fence-clear", "edge-stop"}, "unsupported")
        binary = "/opt/carlos/carlos"
        command = binary + " system group-maintenance " + verb
        if verb in {"drain", "drain-cancel", "fence-clear"}:
            # groupTransactionID, and never a leading "-" (the verb's own rule).
            tx = a["transaction"]
            require(isinstance(tx, str) and TX.fullmatch(tx) and not tx.startswith("-"), "record")
            command += " " + tx
            if verb == "drain-cancel":
                # The root verb removes the fence whatever the agent says and
                # fails unless the agent confirmed or the edge is stopped
                # (internal/host/group_maintenance_drain.go); status shows it.
                command = ("/usr/bin/timeout --signal=TERM --kill-after=30s %ds %s system group-maintenance "
                           "drain --cancel %s && %s system group-maintenance status" % (CANCEL_BOUND, binary, tx, binary))
            elif verb == "drain":
                command = "/usr/bin/timeout --signal=TERM --kill-after=30s %ds %s" % (DRAIN_BOUND, command)
            else:
                command += " && " + binary + " system group-maintenance status"
        elif verb == "edge-stop":
            # Prove the process gone with systemd's own answer: MainPID 0.
            command = ("/usr/bin/timeout --signal=TERM --kill-after=10s %ds "
                       "/usr/bin/systemctl stop carlos-edge.service; "
                       "/usr/bin/systemctl show --property=MainPID --property=ActiveState "
                       "carlos-edge.service" % EDGE_STOP_BOUND)
        elif verb == "prepare":
            require(SHA.fullmatch(a["sha256"]), "prepare")
            command += " --sha256 " + a["sha256"]
        elif verb == "permit":
            payload = base64.b64encode(encoded(a["permit"])).decode()
            command = ("printf %s " + shlex.quote(payload) + " | base64 -d | " + command +
                       " && " + binary + " system group-maintenance status")
        elif verb in {"apply", "rollback"}:
            command = "/usr/bin/timeout --signal=TERM --kill-after=30s 900s " + command
        # NonInteractiveCommands has no stdin. Carry only the permit in base64
        # and frame both output and status, independent of the plugin exit code.
        script = ("[ \"$(id -u)\" = 0 ] || exit 77; "
                  "printf '\\n" + nonce + ":BEGIN\\n'; (" + command +
                  "); result=$?; printf '\\n" + nonce + ":END:%s\\n' \"$result\"")
        return ("/usr/bin/env -i PATH=/usr/sbin:/usr/bin:/sbin:/bin HOME=/root /bin/sh -c " +
                shlex.quote(script))

    def request(self, op, a):
        group = ["--auto-scaling-group-name", self.c["group"]]
        if op == "group":
            r = self.invoke("autoscaling", "describe-auto-scaling-groups",
                            ["--auto-scaling-group-names", self.c["group"]])["AutoScalingGroups"]
            require(len(r) == 1, "scope")
            g = r[0]
            tags = {t["Key"]: t["Value"] for t in g["Tags"]}
            return dict(name=g["AutoScalingGroupName"], arn=g["AutoScalingGroupARN"],
                        deployment=tags.get("carlos:deployment"), region=self.c["region"],
                        minimum=g["MinSize"], desired=g["DesiredCapacity"], maximum=g["MaxSize"],
                        members={i["InstanceId"]: i["LifecycleState"] for i in g["Instances"]},
                        healthy={i["InstanceId"]: i["HealthStatus"] == "Healthy" for i in g["Instances"]},
                        target_groups=g["TargetGroupARNs"], template=g.get("LaunchTemplate"))
        if op == "instance":
            return self.invoke("autoscaling", "describe-auto-scaling-instances",
                               ["--instance-ids", a["iid"]])["AutoScalingInstances"]
        if op == "ec2_instance":
            require(isinstance(a["iid"], str) and IID.fullmatch(a["iid"]), "record")
            # Filtering returns an empty successful response for an expired ID.
            # Never interpret a CLI error as proof that an instance is absent.
            r = self.invoke("ec2", "describe-instances",
                            ["--filters", "Name=instance-id,Values=" + a["iid"]])
            require(isinstance(r, dict) and not r.get("NextToken") and
                    isinstance(r.get("Reservations"), list), "api")
            instances = []
            for reservation in r["Reservations"]:
                require(isinstance(reservation, dict) and
                        reservation.get("OwnerId") == self.c["account"] and
                        isinstance(reservation.get("Instances"), list), "api")
                instances.extend(reservation["Instances"])
            require(len(instances) <= 1, "api")
            state = "not-found"
            if instances:
                instance = instances[0]
                require(isinstance(instance, dict) and instance.get("InstanceId") == a["iid"] and
                        isinstance(instance.get("State"), dict) and
                        isinstance(instance["State"].get("Name"), str), "api")
                state = instance["State"]["Name"]
                require(state in {"pending", "running", "shutting-down", "terminated", "stopping", "stopped"},
                        "api")
            return dict(iid=a["iid"], state=state, describe=r)
        if op == "targets":
            r = self.invoke("elbv2", "describe-target-health", ["--target-group-arn", a["arn"]])
            result = {}
            for t in r["TargetHealthDescriptions"]:
                iid, state = t["Target"]["Id"], t["TargetHealth"]["State"]
                # A duplicate registration on another port must not hide draining.
                result[iid] = state if iid not in result or result[iid] == state else "unknown"
            return result
        if op == "online":
            r = self.invoke("ssm", "describe-instance-information", ["--filters", json.dumps(
                [{"Key": "InstanceIds", "Values": [a["iid"]]}])])["InstanceInformationList"]
            return len(r) == 1 and r[0]["InstanceId"] == a["iid"] and r[0]["PingStatus"] == "Online"
        if op == "hooks":
            r = self.invoke("autoscaling", "describe-lifecycle-hooks", group +
                            ["--lifecycle-hook-names", self.c["hook"]])["LifecycleHooks"]
            require(len(r) == 1, "hook")
            h = r[0]
            return dict(name=h["LifecycleHookName"], timeout=h["HeartbeatTimeout"],
                        default=h["DefaultResult"], transition=h["LifecycleTransition"])
        if op == "activities":
            rows = self.invoke("autoscaling", "describe-scaling-activities", group)["Activities"]
            result = []
            for row in rows:
                description = row.get("Description", "")
                # AWS documents "to Standby"; keep accepting "into Standby" too.
                kind = "exit" if "out of Standby" in description else (
                    "enter" if any(s in description for s in ("to Standby", "into Standby")) else
                    "terminate" if description.startswith("Terminating EC2 instance") else None)
                if re.search(r"\b" + re.escape(a["iid"]) + r"\b", description) and kind:
                    dt = datetime.fromisoformat(row["StartTime"].replace("Z", "+00:00"))
                    # StatusCode tells an activity still running from a
                    # terminal one (Successful, Failed, Cancelled).
                    result.append(dict(id=row["ActivityId"], iid=a["iid"], time=dt.timestamp(), kind=kind,
                                       status=row.get("StatusCode")))
            return result
        if op == "edges":
            require(re.fullmatch(r"g-[a-z0-9-]+", a["box_ref"]), "identity")
            return self.invoke("s3api", "get-object", ["--bucket", self.c["bucket"], "--key",
                               "control/edges/" + a["box_ref"] + ".json"], object_body=True)
        if op == "minimum":
            return self.invoke("autoscaling", "update-auto-scaling-group", group + ["--min-size", str(a["value"])])
        if op == "enter":
            require(a["decrement"] is True, "held")
            result = self.invoke("autoscaling", "enter-standby", group +
                                 ["--instance-ids", a["iid"], "--should-decrement-desired-capacity"])
            return self.activity_response(result)
        if op == "exit":
            result = self.invoke("autoscaling", "exit-standby", group + ["--instance-ids", a["iid"]])
            return self.activity_response(result)
        if op == "terminate_session":
            require(re.fullmatch(r"[A-Za-z0-9_-]+", a["session_id"]), "remote")
            return self.invoke("ssm", "terminate-session", ["--session-id", a["session_id"]])
        if op == "session":
            self.last_session_id = None
            nonce = uuid.uuid4().hex
            command = self.remote_command(a, nonce)
            text = self.invoke("ssm", "start-session", ["--target", a["iid"],
                               "--document-name", self.c["document"], "--parameters",
                               json.dumps({"command": [command]})],
                               timeout=SESSION_TIMEOUTS.get(a["verb"], 15), raw=True)
            session_ids = re.findall(r"Starting session with SessionId: ([A-Za-z0-9_-]+)", text)
            if len(session_ids) == 1:
                if self.last_session_id != session_ids[0]:
                    self.session_started(session_ids[0])
            match = re.findall(re.escape(nonce) + r":BEGIN\r?\n(.*?)\r?\n" +
                               re.escape(nonce) + r":END:([0-9]+)(?:\r?\n|$)", text, re.S)
            require(len(match) == 1, "remote")
            if a["verb"] == "drain":
                return self.drain_output(*match[0])
            if a["verb"] == "drain-cancel" and match[0][1] == "1":
                # A refused cancel keeps the fence; carry the verb's reason.
                return dict(exit=1, detail=match[0][0].strip()[-512:])
            require(match[0][1] == "0", "remote")
            if a["verb"] == "edge-stop":
                return self.edge_stop_output(match[0][0])
            if a["verb"] in {"status", "prepare", "permit", "fence-clear", "drain-cancel"}:
                require(len(match[0][0].encode()) <= 8192, "remote")
                return decode(match[0][0])
            return {}
        if op == "edges_list":
            keys, _ = self.list_objects(self.c["bucket"], "control/edges/")
            return sorted(keys)
        if op == "edges_key":
            require(isinstance(a["key"], str) and EDGES_KEY.fullmatch(a["key"]), "api")
            return self.invoke("s3api", "get-object", ["--bucket", self.c["bucket"], "--key", a["key"]],
                               object_body=True)
        if op == "lock_hosts":
            prefix = self.data_prefix(a)
            _, prefixes = self.list_objects(a["bucket"], prefix, delimiter=True)
            hosts = []
            for entry in prefixes:
                require(entry.startswith(prefix) and entry.endswith("/"), "api")
                hosts.append(entry[len(prefix):-1])
            return sorted(hosts)
        if op == "lock":
            prefix = self.data_prefix(a)
            require(isinstance(a["host"], str) and HOST_NAME.fullmatch(a["host"]), "api")
            key = prefix + a["host"] + "/lock.json"
            # An absent lock is only ever S3's listing answer, never a failed GET.
            keys, _ = self.list_objects(a["bucket"], key)
            if key not in keys:
                return dict(absent=True)
            return dict(absent=False, lock=self.invoke("s3api", "get-object", [
                "--bucket", a["bucket"], "--key", key], object_body=True))
        if op == "template_release":
            return self.template_release(a["template"])
        if op == "terminate":
            # H4. Terminating a Standby member without decrement leaves desired
            # unchanged. TerminateInstanceInAutoScalingGroup: "If you do not
            # specify the option to decrement the desired capacity, Amazon EC2
            # Auto Scaling launches instances to replace the ones that are
            # terminated", and ShouldDecrementDesiredCapacity "indicates whether
            # terminating the instance also decrements the size of the Auto
            # Scaling group" (docs.aws.amazon.com/autoscaling/ec2/APIReference/
            # API_TerminateInstanceInAutoScalingGroup.html). A Standby member
            # entered with decrement is already outside desired ("If you choose
            # to decrement the desired capacity ... this prevents the launch of
            # an instance to replace the one on standby", userguide/
            # as-enter-exit-standby.html), so with desired = N-1 and N-1 members
            # in service nothing launches. The docs do not state the Standby case
            # outright: the operator checks it on dev, and the tool FAILs if a
            # later describe shows desired or membership moved.
            require(a.get("decrement") is False and isinstance(a.get("iid"), str) and
                    IID.fullmatch(a["iid"]), "h4")
            g = self.request("group", {})
            require(g["members"].get(a["iid"]) == "Standby" and g["desired"] == g["minimum"], "h4")
            result = self.invoke("autoscaling", "terminate-instance-in-auto-scaling-group", [
                "--instance-id", a["iid"], "--no-should-decrement-desired-capacity"])
            activity = result.get("Activity") if isinstance(result, dict) else None
            if isinstance(activity, dict) and activity.get("ActivityId"):
                return {"activity": activity["ActivityId"]}
            return {"outcome": "uncertain-success", "response": result}
        if op == "desired":
            # H4: this call only raises desired, for the transaction's restore.
            g = self.request("group", {})
            require(type(a.get("value")) is int and g["desired"] <= a["value"] <= g["maximum"], "h4")
            return self.invoke("autoscaling", "update-auto-scaling-group",
                               group + ["--desired-capacity", str(a["value"])])
        raise Refusal(TEXT["unsupported"])

    @staticmethod
    def data_prefix(a):
        require(isinstance(a.get("bucket"), str) and BUCKET.fullmatch(a["bucket"]), "data_bucket")
        prefix = a.get("prefix")
        require(isinstance(prefix, str), "config_invalid")
        return prefix + "/" if prefix else ""

    def list_objects(self, bucket, prefix, delimiter=False):
        keys, prefixes, token = [], [], None
        for _ in range(1000):
            args = ["--bucket", bucket, "--prefix", prefix]
            if delimiter:
                args += ["--delimiter", "/"]
            if token:
                args += ["--continuation-token", token]
            r = self.invoke("s3api", "list-objects-v2", args)
            require(isinstance(r, dict) and isinstance(r.get("Contents", []), list) and
                    isinstance(r.get("CommonPrefixes", []), list), "api")
            for row in r.get("Contents", []):
                require(isinstance(row, dict) and isinstance(row.get("Key"), str), "api")
                keys.append(row["Key"])
            for row in r.get("CommonPrefixes", []):
                require(isinstance(row, dict) and isinstance(row.get("Prefix"), str), "api")
                prefixes.append(row["Prefix"])
            if not r.get("IsTruncated"):
                return keys, prefixes
            token = r.get("NextContinuationToken")
            require(isinstance(token, str) and token, "api")
        raise Refusal(TEXT["api"])

    def template_release(self, template):
        # The pinned template's CARLOS_RELEASE (group_config.release), from the
        # init script in its user data (infra/modules/region-host/group.tf).
        require(isinstance(template, dict) and isinstance(template.get("Version"), str), "scope")
        ref = (["--launch-template-id", template["LaunchTemplateId"]] if template.get("LaunchTemplateId")
               else ["--launch-template-name", template.get("LaunchTemplateName", "")])
        r = self.invoke("ec2", "describe-launch-template-versions", ref + ["--versions", template["Version"]])
        rows = r.get("LaunchTemplateVersions") if isinstance(r, dict) else None
        require(isinstance(rows, list) and len(rows) == 1 and isinstance(rows[0], dict) and
                str(rows[0].get("VersionNumber")) == template["Version"], "api")
        try:
            raw = base64.b64decode(rows[0]["LaunchTemplateData"]["UserData"], validate=True)
            if raw[:2] == b"\x1f\x8b":
                raw = gzip.decompress(raw)
            script = raw.decode()
        except (KeyError, TypeError, ValueError, OSError, EOFError, UnicodeError) as exc:
            raise Refusal(TEXT["api"]) from exc
        found = re.findall(r"^CARLOS_RELEASE='([^']*)'$", script, re.M)
        require(len(found) == 1, "api")
        return found[0]

    @staticmethod
    def drain_output(body, code):
        # The verb prints its report as one JSON line, and exits 0 only when
        # the report's result is ok. A refusal prints no report. 124 is the
        # remote timeout's: the verb was killed, the agent's drain goes on,
        # so the outcome is unknown and a rerun joins it (Astra r2 B2.2).
        if code == "124":
            raise Uncertain(TEXT["remote"], timeout=True)
        require(code in ("0", "1") and len(body.encode()) <= 1024 * 1024, "remote")
        report = None
        for line in body.splitlines():
            line = line.strip()
            if line.startswith("{"):
                try:
                    candidate = decode(line)
                except Refusal:
                    continue
                if isinstance(candidate, dict) and candidate.get("v") == 1:
                    report = candidate
        return dict(exit=int(code), report=report)

    @staticmethod
    def edge_stop_output(body):
        props = {}
        for line in body.splitlines():
            line = line.strip()
            if not line:
                continue
            key, sep, value = line.partition("=")
            require(sep and key in {"MainPID", "ActiveState"} and key not in props, "remote")
            props[key] = value
        require(set(props) == {"MainPID", "ActiveState"} and re.fullmatch(r"[0-9]{1,10}", props["MainPID"]),
                "remote")
        return dict(main_pid=int(props["MainPID"]), active_state=props["ActiveState"])

    @staticmethod
    def activity_response(result):
        rows = result.get("Activities", []) if isinstance(result, dict) else []
        if len(rows) == 1 and isinstance(rows[0], dict) and rows[0].get("ActivityId"):
            return {"activity": rows[0]["ActivityId"]}
        # The API returned success. Preserve it even when activity extraction
        # fails; a describe must settle the outcome before another write.
        return {"outcome": "uncertain-success", "response": result}


class Operator:
    # The roll operator also owns the planned-handover kinds (DEPART_KINDS).
    journal_kind = "roll"

    def __init__(self, config, adapter, state, journal=None, clock=time.time,
                 sleep=time.sleep, output=sys.stdout, attended_by=None):
        self.c, self.api, self.state, self.j = config, adapter, state, journal
        self.clock, self.sleep, self.output = clock, sleep, output
        self.attended = attended_by or os.environ.get("SUDO_USER") or getpass.getuser()
        self.header = journal.events[0] if journal else None

    def say(self, phase, detail):
        try:
            print(TEXT["line"].format(phase=phase, detail=detail), file=self.output, flush=True)
        except (BrokenPipeError, OSError):
            pass

    def event(self, kind, **data):
        if self.j:
            if kind == "phase":
                self.say(data["phase"], self.header["iid"])
            return self.j.add(kind, at=self.clock(), **data)

    def call(self, op, freshness=None, **args):
        # H4: only this transaction's member may enter Standby with decrement.
        if op == "enter":
            require(self.header is not None and args.get("iid") == self.header.get("iid") and
                    args.get("decrement") is True, "h4")
        session = sum(r.get("op") == "session" and r["kind"] == "intent" for r in self.j.events) + 1 if self.j else 1
        intent = self.event("intent", op=op, args=args, session=session if op == "session" else None)
        dispatched = False
        dispatch_evidence = {}
        if op == "session":
            self.api.session_observer = lambda sid: self.event(
                "session-opened", session_id=sid, intent=intent["seq"] if intent else None)
        try:
            # Include the durable intent's fsync in the age at the write.
            if freshness is not None:
                age = self.clock() - freshness
                dispatch_evidence["exit_observation_age"] = age
                if not 0 <= age <= 5:
                    raise ObservationExpired(TEXT["admission"])
            dispatched = True
            result = self.api.request(op, args)
            received_at = self.clock()
        except BaseException as exc:
            self.event("error", intent=intent["seq"] if intent else None, op=op, error=type(exc).__name__,
                       reason=str(exc), details=getattr(exc, "details", {}), dispatched=dispatched,
                       **dispatch_evidence,
                       session_id=getattr(self.api, "last_session_id", None) if op == "session" else None)
            if (op == "session" and isinstance(exc, Uncertain) and exc.details.get("timeout") and
                    getattr(self.api, "last_session_id", None)):
                try:
                    self.call("terminate_session", session_id=self.api.last_session_id)
                except BaseException:
                    self.say("ALERT", TEXT["session_cleanup"])
            raise
        finally:
            if op == "session":
                self.api.session_observer = None
        self.event("response", intent=intent["seq"] if intent else None, op=op, result=result,
                   received_at=received_at, **dispatch_evidence,
                   session_id=getattr(self.api, "last_session_id", None) if op == "session" else None)
        self.last_response_at = received_at
        return result

    def box(self, iid, verb="status", **args):
        return self.call("session", iid=iid, verb=verb, **args)

    def snapshot(self):
        g = self.call("group")
        require(g["name"] == self.c["group"] and g["arn"] == self.c["group_arn"] and
                g["deployment"] == self.c["deployment"] and g["region"] == self.c["region"] and
                set(g["target_groups"]) == set(self.c["target_groups"]), "scope")
        require(isinstance(g.get("template"), dict) and
                re.fullmatch(r"[1-9][0-9]*", g["template"].get("Version", "")), "scope")
        g["targets"] = [self.call("targets", arn=arn) for arn in self.c["target_groups"]]
        self.event("snapshot", group=g)
        return g

    def identity(self, s, iid):
        require(s.get("v") == 1 and s.get("iid") == iid and s.get("account") == self.c["account"] and
                s.get("region") == self.c["region"] and s.get("group") == self.c["group"] and
                isinstance(s.get("boot_id"), str) and s["boot_id"] and
                isinstance(s.get("config_digest"), str) and SHA.fullmatch(s["config_digest"]) and
                isinstance(s.get("binary_sha256"), str) and SHA.fullmatch(s["binary_sha256"]), "identity")
        if self.header and self.header.get("identity") and iid == self.header["iid"]:
            require(all(s.get(k) == v for k, v in self.header["identity"].items()), "identity")

    def readiness(self, iid, maintenance=False):
        s = self.box(iid)
        # Session startup before the first response is not observation age.
        observed = self.last_response_at
        self.identity(s, iid)
        e = self.call("edges", box_ref=s["box_ref"])
        after = self.box(iid)
        self.identity(after, iid)
        require(s.get("edge", {}).get("identity") and s["edge"] == after["edge"] and
                s["binary_sha256"] == after["binary_sha256"] and
                all(x.get("health", {}).get("state") == "healthy" and
                    x["health"].get("code") == 200 and x["edge"].get("state") == "known" for x in (s, after)) and
                e.get("v") == 1 and e.get("box") == s["box_ref"] and
                e.get("admitted") is True and e.get("box_role") == "serve" and
                instant(e.get("generation")) >= instant(s["edge"].get("started_at")) + 2 and
                0 <= self.clock() - observed <= 60, "admission")
        if maintenance and self.unchanged():
            # A failed drain returns the member with no action run: the same
            # binary on the same boot (identity() checks it). The process may
            # be a restarted agent, which is why the drain failed; the fence
            # keeps it from starting anything until cancel-drain.
            require(s["binary_sha256"] == self.header["old"], "process")
        elif maintenance:
            action = self.action()
            restored = self.j.last("rollback-requested", already_restored=True)
            expected = self.header["old"] if action == "rollback" else self.header["new"]
            require(s["binary_sha256"] == expected and
                    (restored or s["edge"]["identity"] != self.before_process()), "process")
            p = s["permit"]
            require(p.get("transaction") == self.header["transaction"] and
                    p.get("action") == ("apply" if restored else action) and p.get("consumed") is True, "permit")
        observation = dict(observed=observed, status=s, generation=e["generation"])
        self.event("readiness", iid=iid, **observation)
        return dict(observation, edges=e)

    def preflight(self, iid, digest=None):
        require(IID.fullmatch(iid) and (digest is None or SHA.fullmatch(digest)), "config_invalid")
        require(not self.state.blocked.exists(), "blocked")
        g = self.snapshot()
        n = g["desired"]
        require(type(n) is int and n >= 2 and g["minimum"] == g["maximum"] == n and
                len(g["members"]) == n and iid in g["members"], "shape")
        hook = self.call("hooks")
        require(hook == dict(name=self.c["hook"], timeout=900, default="ABANDON",
                             transition="autoscaling:EC2_INSTANCE_LAUNCHING"), "hook")
        try:
            obs = self.state.read(self.state.observation)
        except (FileNotFoundError, Refusal):
            raise Refusal(TEXT["observation"]) from None
        require(obs == dict(v=1, group_arn=self.c["group_arn"], hook=self.c["hook"],
                            template=g["template"], documented_no_hook=True), "observation")
        self.member_edges = {}
        for member in sorted(g["members"]):
            require(self.call("online", iid=member) is True, "offline")
            require(g["members"][member] == "InService" and g["healthy"].get(member) is True and
                    all(t.get(member) == "healthy" for t in g["targets"]), "peer")
            self.member_edges[member] = self.readiness(member)["edges"]
        s = self.box(iid)
        self.identity(s, iid)
        require(s["permit"].get("state") == "absent", "permit")
        require(digest is None or s["binary_sha256"] != digest, "process")
        return g, s

    def plan(self, iid, digest):
        require(self.state.held, "busy")
        inspection = self.state.directory / ("plan-" + uuid.uuid4().hex + ".log")
        self.j = Journal(inspection, self.state.owner, create=True)
        self.event("begin", config=self.c, attended_by=self.attended, command="plan")
        refusals = []

        def check(function):
            try:
                return function()
            except (Refusal, Uncertain, OSError, KeyError, TypeError, ValueError) as exc:
                reason = str(exc) if isinstance(exc, (Refusal, Uncertain)) else TEXT["record"]
                refusals.append(reason)
                return None

        self.say("state", str(self.state.directory))
        check(lambda: require(IID.fullmatch(iid) and SHA.fullmatch(digest), "config_invalid"))
        check(lambda: require(self.state.active_id() is None, "active"))
        check(lambda: require(not self.state.blocked.exists(), "blocked"))
        g = check(self.snapshot)
        h = check(lambda: self.call("hooks"))
        check(lambda: require(h == dict(name=self.c["hook"], timeout=900, default="ABANDON",
                                       transition="autoscaling:EC2_INSTANCE_LAUNCHING"), "hook"))
        if g:
            n = g["desired"]
            check(lambda: require(type(n) is int and n >= 2 and g["minimum"] == g["maximum"] == n and
                                  len(g["members"]) == n and iid in g["members"], "shape"))
            check(lambda: require(self.state.read(self.state.observation) == dict(
                v=1, group_arn=self.c["group_arn"], hook=self.c["hook"], template=g["template"],
                documented_no_hook=True), "observation"))
            for member in sorted(g["members"]):
                online = check(lambda: self.call("online", iid=member))
                check(lambda: require(online is True, "offline"))
                check(lambda: require(g["members"][member] == "InService" and g["healthy"].get(member) is True and
                                      all(t.get(member) == "healthy" for t in g["targets"]), "peer"))
                if online:
                    ready = check(lambda: self.readiness(member))
                    if member == iid and ready:
                        check(lambda: require(ready["status"]["permit"].get("state") == "absent", "permit"))
                        check(lambda: require(ready["status"]["binary_sha256"] != digest, "process"))
        self.event("done", outcome="plan", refusals=refusals)
        for reason in dict.fromkeys(refusals):
            self.say("refused", reason)
        self.say("plan", TEXT["sequence"])
        self.say("journal", str(inspection))
        return not refusals

    def roll(self, iid, digest, transaction=None):
        if transaction is not None:
            # The drain and fence-clear verbs refuse a leading "-".
            require(isinstance(transaction, str) and TX.fullmatch(transaction) and
                    not transaction.startswith(("probe-", "-")), "record")
        require(self.state.held and self.state.active_id() is None, "active")
        # Journal even preflight sessions; a failed preflight has no AWS group
        # writes, but its session count and evidence must still survive.
        tx = uuid.uuid4().hex if transaction is None else transaction
        self.j = self.state.create(dict(transaction=tx, config=self.c, iid=iid, new=digest,
                                        attended_by=self.attended))
        self.header = self.j.events[0]
        self.say("journal", str(self.j.path))
        try:
            g, s = self.preflight(iid, digest)
        except Exception:
            self.event("done", outcome="preflight-refused")
            self.state.finish()
            raise
        details = dict(old=s["binary_sha256"], n=g["desired"], members=sorted(g["members"]),
                       identity={k: s[k] for k in ("iid", "boot_id", "account", "region", "group", "config_digest", "box_ref")},
                       original_process=s["edge"]["identity"], template=g["template"])
        self.event("validated", **details)
        self.header = dict(self.header, **details)
        return self.resume()

    def saved_status(self):
        header = self.j.events[0]
        valid = self.j.last("validated") or {}
        phase = self.j.last("phase") or {}
        observed = self.j.last("snapshot") or {}
        return dict(transaction=header["transaction"], iid=header["iid"],
                    old_sha256=valid.get("old"), new_sha256=valid.get("new", header.get("new")),
                    phase=phase.get("phase", "preflight"), done=self.j.last("done"),
                    last_observed_at=observed.get("at"), last_observed_group=observed.get("group"),
                    sessions=sum(r["kind"] == "intent" and r.get("op") == "session" for r in self.j.events),
                    last_event=self.j.events[-1], journal=str(self.j.path))

    def check_journal_kind(self):
        # A subclass with its own kind (the probe) owns only that kind.
        kinds = (self.journal_kind,) + (DEPART_KINDS if self.journal_kind == "roll" else ())
        require(self.j and self.kind() in kinds, "journal_kind")

    def kind(self):
        return self.j.events[0].get("header", {}).get("kind", "roll")

    def abandon(self):
        self.check_journal_kind()
        require(self.j and self.state.held and self.state.active_id() == self.j.path.stem, "record")
        # Prepare sessions may stage an artifact, but cannot change the group
        # or a running binary. Even an unsent group write intent blocks closure.
        for row in self.j.events:
            if row["kind"] == "intent":
                require(row.get("op") not in {"minimum", "enter", "exit", "complete", "desired", "terminate"} and
                        not (row.get("op") == "session" and row["args"].get("verb") in
                             {"permit", "revoke", "apply", "rollback", "drain", "edge-stop", "fence-clear"}),
                        "abandon_refused")
        require(not self.j.last("exit-intent"), "abandon_refused")
        if not self.j.last("done"):
            self.event("abandoned", attended_by=self.attended)
            self.event("done", outcome="abandoned")
        self.state.finish()
        self.say("abandon", TEXT["abandoned"])

    def close_lost(self):
        self.check_journal_kind()
        require(self.state.held and self.state.active_id() == self.j.path.stem and
                not self.j.last("done"), "record")
        self.header = self.j.events[0]
        iid = self.header["iid"]
        require(isinstance(iid, str) and IID.fullmatch(iid), "record")
        # Probe.call reconciles group membership against another ASG read.
        # Closure must check the group's own Instances, without that override.
        group = Operator.call(self, "group")
        require(group["name"] == self.c["group"] and group["arn"] == self.c["group_arn"], "scope")
        require(iid not in group["members"], "close_lost_refused")
        evidence = Operator.call(self, "ec2_instance", iid=iid)
        require(evidence["iid"] == iid and evidence["state"] in {"terminated", "not-found"},
                "close_lost_refused")
        self.event("lost-member-closed", iid=iid, group=group, describe=evidence,
                   attended_by=self.attended)
        self.event("done", outcome="failed-member-lost")
        self.state.finish()
        self.say("close-lost", TEXT["lost_closed"])
        if os.path.lexists(self.state.blocked):
            self.say("close-lost", TEXT["divergence_retained"].format(path=self.state.blocked))

    def restore_header(self):
        self.check_journal_kind()
        require(self.j and self.state.held and self.state.active_id() == self.j.path.stem, "record")
        self.header = dict(self.j.events[0])
        valid = self.j.last("validated")
        if valid:
            self.header.update({k: v for k, v in valid.items() if k not in {"seq", "previous", "hash", "kind", "at"}})
        require(valid is not None, "record")

    def action(self):
        return "rollback" if self.j.last("rollback-requested") else "apply"

    def before_process(self):
        rollback = self.j.last("rollback-requested")
        return rollback["process"] if rollback else self.header["original_process"]

    def invariant(self, g):
        h = self.header
        require(sorted(g["members"]) == h["members"] and g["maximum"] == h["n"] and
                g["template"] == h["template"], "members")

    def standby(self, g, deregistered=True):
        self.invariant(g)
        require(g["members"][self.header["iid"]] == "Standby" and
                g["minimum"] == g["desired"] == self.header["n"] - 1, "held")
        if deregistered:
            require(all(t.get(self.header["iid"], "unused") == "unused" for t in g["targets"]), "held")

    def alert(self, key, failed=False):
        intent = self.j.last("exit-intent")
        self.event("failed-probe" if failed else "alert", reason=TEXT[key],
                   iid=self.header["iid"], hook=self.c["hook"], transaction=self.header["transaction"],
                   deadline=intent["at"] + 900 if failed and intent else None)
        self.say("FAIL" if failed else "ALERT", TEXT[key])
        if failed:
            self.state.write(self.state.blocked, dict(transaction=self.header["transaction"], reason=TEXT[key]))
            raise FailedProbe(TEXT[key])
        if key == "divergence":
            raise DivergenceHeld(TEXT[key])
        raise Refusal(TEXT[key])

    def prepare(self):
        if self.j.last("prepared"):
            return
        h = self.header
        self.event("phase", phase="prepare")
        p = self.box(h["iid"], "prepare", sha256=h["new"])
        previous = p.get("previous_result")
        if previous is not None:
            raise Refusal(TEXT[{"applied": "already_applied", "rolled-back": "already_rolled_back",
                                "rollback-failed": "rollback_failed"}.get(previous, "prepare")])
        require(p.get("v") == 1 and p.get("artifact_sha256") == h["new"] and
                p.get("old_binary_sha256") == h["old"] and p.get("cache_state") == "verified" and
                p.get("request_written") is True and p.get("config_check") == "valid", "prepare")
        # R20 is stricter than BelowFloor: this tool has no digest allow-list
        # to authorize a pointer whose version cannot be compared to the floor.
        require(release_version(p.get("version")) is not None, "release_version")
        require(not below_floor(p["version"], h["config"]["min_release"]), "release_floor")
        self.event("prepared", result=p)

    def verify_action(self, status):
        self.identity(status, self.header["iid"])
        expected = self.header["old"] if self.action() == "rollback" else self.header["new"]
        if (status["binary_sha256"] != expected or not status["edge"].get("identity") or
                status["edge"]["identity"] == self.before_process()):
            self.alert("process")
        intent = self.j.last("intent", op="session")
        self.event("box-action-verified", action=self.action(), process=status["edge"]["identity"],
                   binary_sha256=status["binary_sha256"], status_intent=intent["seq"])

    def observe_pending_action(self):
        # A cut session may have consumed its permit before losing the reply.
        # Status is the first provider call on resume, even before ASG describes.
        action = self.action()
        intents = [r for r in self.j.events if r["kind"] == "intent" and r.get("op") == "session"
                   and r["args"].get("verb") == action]
        verified = self.j.last("box-action-verified", action=action)
        if intents and (not verified or verified["seq"] < intents[-1]["seq"]):
            s = self.box(self.header["iid"])
            self.identity(s, self.header["iid"])
            p = s["permit"]
            if (p.get("transaction") == self.header["transaction"] and
                    p.get("action") == action and p.get("consumed") is True):
                self.verify_action(s)

    def mutation(self):
        h, action = self.header, self.action()
        g = self.snapshot()
        self.standby(g)
        for member in h["members"]:
            if member != h["iid"]:
                require(g["members"][member] == "InService" and g["healthy"].get(member) is True and
                        all(t.get(member) == "healthy" for t in g["targets"]), "peer")
                self.readiness(member)
        s = self.box(h["iid"])
        self.identity(s, h["iid"])
        p = s["permit"]
        if p.get("transaction") == h["transaction"] and p.get("action") == action and p.get("consumed") is True:
            self.verify_action(s)
            return
        if action == "rollback" and p.get("state") != "absent" and p.get("action") == "apply":
            require(p.get("transaction") == h["transaction"], "permit")
            self.box(h["iid"], "revoke")
            s = self.box(h["iid"])
            p = s["permit"]
        permit = self.j.last("permit-body", action=action)
        if p.get("state") == "absent":
            body = dict(v=1, **{k: h["identity"][k] for k in
                               ("account", "region", "group", "iid", "boot_id", "config_digest")},
                        transaction=h["transaction"], phase="mutation", action=action,
                        old_sha256=h["old"], new_sha256=h["new"],
                        expires=int(self.clock()) + 3600, allow_rollback=action == "apply")
            permit = self.event("permit-body", action=action, body=body)
            s = self.box(h["iid"], "permit", permit=body)
            self.identity(s, h["iid"])
            p = s["permit"]
        require(permit and p.get("state") == "present" and p.get("accepted") is True and
                p.get("consumed") is False and p.get("action") == action and
                p.get("transaction") == h["transaction"] and
                p.get("expires") == permit["body"]["expires"], "permit")
        self.standby(self.snapshot())
        if action == "apply" and self.rule() == "drain":
            # H5, immediately before the action: locks, fence and incarnation.
            self.pre_action()
        self.event("phase", phase="mutation", action=action)
        try:
            self.box(h["iid"], action)
        except (Uncertain, Refusal):
            # After timeout cleanup, make no other provider call before status.
            self.verify_action(self.box(h["iid"]))
            raise
        self.verify_action(self.box(h["iid"]))

    def decision_facts(self, context, group=None, **observation):
        h = self.header
        intent = self.j.last("exit-intent")
        exit_call = self.j.last("intent", op="exit")
        exit_error = self.j.last("error", op="exit")
        exit_response = self.j.last("response", op="exit")
        exit_state = "none"
        if exit_call:
            exit_state = "dispatched"
            if exit_response and exit_response["intent"] == exit_call["seq"]:
                exit_state = "acknowledged"
            elif exit_error and exit_error["intent"] == exit_call["seq"]:
                exit_state = "ambiguous" if exit_error.get("dispatched") else "none"
        hook = self.j.last("return-hook")
        # Group responses are durable before target reads and decisions. Keep
        # the hook evidence even if target reads fail or journaling is cut.
        groups = (r.get("result") for r in self.j.events
                  if r["kind"] == "response" and r.get("op") == "group")
        hook_observed = bool(hook) or any(isinstance(g, dict) and
            g.get("arn") == self.c["group_arn"] and g.get("name") == self.c["group"] and
            isinstance(g.get("members"), dict) and g["members"].get(h["iid"]) == "Pending:Wait"
            for g in groups)
        facts = dict(context=context, done=bool(self.j.last("done")),
                     exit_intent=bool(intent), exit_state=exit_state,
                     hook=hook_observed,
                     divergence_recorded=bool(hook and self.state.blocked.exists()),
                     hold_started=bool(self.j.last("divergence-hold")),
                     prepared=bool(self.j.last("prepared")),
                     minimum_intent=bool(self.j.last("intent", op="minimum")),
                     action_verified=bool(self.j.last("box-action-verified", action=self.action())),
                     already_restored=bool(self.j.last("rollback-requested", already_restored=True)),
                     floor_checked=self.kind() != "roll" or bool(self.j.last("floor")),
                     drain_failed=bool(self.j.last("drain-failed")),
                     observed=group is not None, n=h["n"])
        if group is not None:
            facts.update(phase=group["members"].get(h["iid"]),
                         minimum=group["minimum"], desired=group["desired"], maximum=group["maximum"],
                         members_match=sorted(group["members"]) == h["members"],
                         template_match=group["template"] == h["template"],
                         deregistered=all(t.get(h["iid"], "unused") == "unused" for t in group["targets"]),
                         targets_healthy=all(group["members"].get(m) == "InService" and
                             group["healthy"].get(m) is True and
                             all(t.get(m) == "healthy" for t in group["targets"]) for m in h["members"]))
        facts.update(observation)
        return facts

    def stop_decision(self, decision, error=None):
        if decision.action == "failed":
            self.alert(decision.reason, failed=True)
        if error is not None:
            self.event("alert", reason=TEXT[decision.reason])
            self.say("ALERT", TEXT[decision.reason])
            raise error
        self.alert(decision.reason)

    def resume(self):
        self.restore_header()
        if self.kind() in DEPART_KINDS:
            return self.depart()
        h = self.header
        end = self.clock() + WAIT
        group, error = None, None
        observed = dict(pending_checked=False, peers_checked=False)
        while True:
            facts = self.decision_facts("resume", group, timed_out=self.clock() >= end, **observed)
            decision = classify(facts)
            action = decision.action
            if action in {"failed", "resumable"}:
                self.stop_decision(decision, error)
            if action == "finish":
                self.state.finish()
                return
            if action == "return":
                return self.return_member()
            try:
                if action == "observe-action":
                    self.observe_pending_action()
                    observed["pending_checked"] = True
                elif action == "prepare":
                    self.prepare()
                elif action == "describe":
                    group = self.snapshot()
                elif action == "check-peers":
                    for member in h["members"]:
                        require(self.call("online", iid=member) is True, "offline")
                        require(group["members"][member] == "InService" and
                                group["healthy"].get(member) is True and
                                all(t.get(member) == "healthy" for t in group["targets"]), "peer")
                        self.readiness(member)
                    observed["peers_checked"] = True
                elif action == "floor":
                    prepared = self.j.last("prepared")
                    self.floor("roll", version=prepared["result"].get("version") if prepared else None)
                    group = None
                elif action == "lower-minimum":
                    self.event("phase", phase="lower-minimum")
                    self.call("minimum", value=h["n"] - 1)
                    group = None
                elif action == "enter":
                    self.event("phase", phase="enter-standby")
                    if not self.j.last("enter-activity-baseline"):
                        self.event("enter-activity-baseline", activities=self.call("activities", iid=h["iid"]))
                    result = self.call("enter", iid=h["iid"], decrement=True)
                    if result.get("activity"):
                        self.event("enter-activity", activity=result["activity"])
                    group = None
                    end = self.clock() + WAIT
                elif action == "mutate":
                    if self.rule() == "drain" and self.action() == "apply" and not self.j.last("drained"):
                        self.drain()
                    self.mutation()
                    self.event("phase", phase="local-verification", action=self.action())
                    group = None
                    # Bound the readiness wait, not time spent running apply.
                    end = self.clock() + WAIT
                elif action == "observe-ready":
                    try:
                        self.readiness(h["iid"], maintenance=True)
                        observed["readiness"] = "ok"
                    except (Refusal, Uncertain):
                        observed["readiness"] = "dropped"
                elif action == "wait":
                    self.sleep(max(0, min(decision.delay, end - self.clock())))
                    group = None
                    observed.pop("readiness", None)
                else:
                    raise AssertionError(decision)
            except DrainFailed:
                # Recorded as drain-failed; classify() now chooses the return.
                group = None
            except (Refusal, Uncertain) as exc:
                error = exc
                observed["operation_error"] = True

    def rollback(self, iid):
        self.restore_header()
        require(self.kind() == "roll" and iid == self.header["iid"] and not self.j.last("exit-intent") and
                not self.j.last("drain-failed"), "rollback_refused")
        # Failed apply verification is a reason to roll back. Read installed
        # state first instead of demanding that the failed apply verify again.
        # The root status verb refuses while apply holds its lock. A cut
        # session is not proof that apply stopped; wait for a successful read.
        end, status_checked, status_error = self.clock() + WAIT, False, False
        while True:
            decision = classify(dict(context="rollback", status_checked=status_checked,
                                     status_error=status_error, timed_out=self.clock() >= end))
            if decision.action == "resumable":
                self.stop_decision(decision)
            if decision.action == "inspect-rollback":
                break
            if decision.action == "wait":
                self.sleep(max(0, min(decision.delay, end - self.clock())))
                status_error = False
            elif decision.action == "observe-status":
                try:
                    s = self.box(iid)
                    status_checked = True
                except (Refusal, Uncertain):
                    status_error = True
        self.identity(s, iid)
        self.standby(self.snapshot())
        if not self.j.last("rollback-requested"):
            require(s["binary_sha256"] in (self.header["old"], self.header["new"]), "rollback_digest")
            require(s["permit"].get("transaction") == self.header["transaction"] and
                    s["permit"].get("action") == "apply" and s["permit"].get("consumed") is True,
                    "rollback_refused")
            self.event("rollback-requested", process=s["edge"]["identity"],
                       already_restored=s["binary_sha256"] == self.header["old"],
                       binary_sha256=s["binary_sha256"])
        return self.resume()

    def return_member(self):
        """Execute classify() decisions. Sole owner of ExitStandby."""
        self.restore_header()
        h, iid = self.header, self.header["iid"]
        # replace and remove return a member only after a failed drain.
        require(self.kind() not in DEPART_KINDS or self.unchanged(), "journal_kind")
        self.event("phase", phase="return")
        end = self.clock() + WAIT
        group, ready, error = None, None, None
        observed = {}
        while True:
            facts = self.decision_facts("return", group, timed_out=self.clock() >= end, **observed)
            decision = classify(facts)
            action = decision.action
            if action in {"failed", "resumable"}:
                self.stop_decision(decision, error)
            if action == "diverged":
                intent = self.j.last("exit-intent")
                self.state.write(self.state.blocked, dict(transaction=h["transaction"], phase="Pending:Wait"))
                if not self.j.last("return-hook"):
                    self.event("return-hook", iid=iid, hook=self.c["hook"],
                               transaction=h["transaction"], deadline=intent["at"] + 900 if intent else None)
                self.alert("return_hook")
            if action == "held":
                self.event("divergence-held", iid=iid)
                self.alert("divergence")
            try:
                if action == "describe":
                    group = self.snapshot()
                elif action == "observe-ready":
                    try:
                        ready = self.readiness(iid, maintenance=not bool(self.j.last("returned")))
                        intent = self.j.last("exit-intent")
                        if intent and group["members"][iid] != "Standby":
                            require(ready["status"]["edge"]["identity"] == intent["process"], "admission")
                        expected = h["old"] if self.action() == "rollback" or self.unchanged() else h["new"]
                        require(ready["status"]["binary_sha256"] == expected, "process")
                        self.refuse_while_moving(ready["status"])
                        observed["readiness"] = "ok"
                    except DrainMoving:
                        raise
                    except (Refusal, Uncertain):
                        observed["readiness"] = "dropped"
                elif action == "exit":
                    self.event("exit-intent", transaction=h["transaction"], iid=iid,
                               boot_id=h["identity"]["boot_id"], process=ready["status"]["edge"]["identity"],
                               observed=ready["observed"], generation=ready["generation"])
                    try:
                        result = self.call("exit", iid=iid, freshness=ready["observed"])
                        if result.get("activity"):
                            self.event("exit-activity", activity=result["activity"])
                    except Uncertain:
                        pass
                    group, observed = None, {}
                elif action == "hold":
                    self.event("divergence-hold", iid=iid)
                    try:
                        self.call("enter", iid=iid, decrement=True)
                    except Uncertain:
                        pass
                    group, observed = None, {}
                elif action == "wait":
                    self.sleep(max(0, min(decision.delay, end - self.clock())))
                    group, observed = None, {}
                elif action == "restore-minimum":
                    # Roll after a drain: ExitStandby, then lift the fence, then minimum.
                    self.lift_fence()
                    self.event("returned", process=self.j.last("exit-intent")["process"])
                    self.event("phase", phase="restore-minimum")
                    self.call("minimum", value=h["n"])
                    group, observed = None, {}
                elif action == "finish-return":
                    self.finish_return(ready)
                    return
                else:
                    raise AssertionError(decision)
            except DrainMoving:
                raise
            except (Refusal, Uncertain) as exc:
                error = exc
                observed["describe_error" if action == "describe" else "operation_error"] = True

    def refuse_while_moving(self, status):
        """Never ExitStandby a failed drain's member unless its agent shows
        that no move step of this drain runs: a running move would finish
        InService, publish ha_drained and refuse its traffic. Unknown or
        malformed drain status proves nothing, so it refuses too (Fable r1
        B1.2 c; Astra r2 B2.1). The operator cancels the drain, then resumes
        the return. A move known to have ended, ok or not, returns fenced
        and draining as before (section 25.4 failures)."""
        h = self.header
        if not self.unchanged() or self.j.last("exit-intent"):
            return
        d = status.get("drain") if isinstance(status.get("drain"), dict) else {}
        running = d.get("transaction") == h["transaction"] and d.get("step") == "move" and \
            d.get("result") == "running"
        if d.get("state") == "known" and not running:
            return
        self.event("return-refused-moving", drain=d)
        message = TEXT["drain_moving"].format(iid=h["iid"], transaction=h["transaction"])
        self.say("ALERT", message)
        raise DrainMoving(message)

    def finish_return(self, ready):
        h, iid = self.header, self.header["iid"]
        self.lift_fence()
        s = ready["status"]
        if s["permit"].get("state") != "absent":
            require(s["permit"].get("transaction") == h["transaction"], "permit")
            self.event("phase", phase="revocation")
            self.box(iid, "revoke")
            require(self.box(iid)["permit"].get("state") == "absent", "permit")
        failed_drain = self.unchanged()
        if self.j.last("drained") and not failed_drain:
            self.drain_summary()
        self.event("done", outcome="drain-failed" if failed_drain else
                   "failed-probe-recovered" if self.j.last("failed-probe") else "returned",
                   provider_divergence=self.state.blocked.exists())
        self.state.finish()
        if failed_drain:
            self.say("ALERT", TEXT["drain_cancel"].format(iid=iid, transaction=h["transaction"]))
            raise Refusal(TEXT["drain_failed"])
        self.say("done", TEXT["done"])

    # Planned handovers (region HA spec section 25).

    def unchanged(self):
        """A failed drain: the member returns as it was, with no action run."""
        return bool(self.j and self.j.last("drain-failed"))

    def rule(self):
        floor = self.j.last("floor") if self.j else None
        return floor["rule"] if floor else "dr4"

    def floor(self, kind, version=None):
        """Section 25.9. Drain only if every live box publishes ha_take: 1 and
        the release the transaction leaves running is at or above ha_floor."""
        # reasons are definite findings below the floor, so DR-4 applies.
        # errors mean the floor could not be read: refuse, never fall back.
        reasons, errors, live = [], [], []
        floor = self.c.get("ha_floor")
        if floor is None or "data_prefix" not in self.c or "data_bucket" not in self.c:
            reasons.append(TEXT["floor_config"])
        else:
            try:
                for key in self.call("edges_list"):
                    match = EDGES_KEY.fullmatch(key)
                    if not match:
                        continue
                    try:
                        e = self.call("edges_key", key=key)
                    except (Refusal, Uncertain):
                        errors.append(TEXT["floor_unreadable"].format(key=key))
                        continue
                    try:
                        age = self.clock() - instant(e.get("generation") if isinstance(e, dict) else None)
                    except Refusal:
                        continue
                    # DrainAckPeers' liveness: a file outside it is not a live box.
                    if not -EDGES_SKEW <= age <= EDGES_MAX_AGE:
                        continue
                    live.append(match[1])
                    take = e.get("ha_take")
                    if not (type(take) is int and take == 1):
                        reasons.append(TEXT["floor_box"].format(box=match[1]))
                if kind == "replace":
                    release = self.call("template_release", template=self.header["template"])
                    if release_version(release) is None:
                        # A SHA or suffixed release cannot be compared.
                        errors.append(TEXT["floor_template"].format(release=release))
                    elif below_floor(release, floor):
                        reasons.append(TEXT["floor_template"].format(release=release))
                if kind == "roll":
                    if release_version(version) is None:
                        errors.append(TEXT["floor_version"].format(release=version))
                    elif below_floor(version, floor):
                        reasons.append(TEXT["floor_version"].format(release=version))
            except (Refusal, Uncertain) as exc:
                errors.append(str(exc))
        if errors:
            self.event("floor-error", errors=errors, reasons=reasons)
            for reason in errors:
                self.say("floor", reason)
            raise Refusal(TEXT["floor_error"])
        rule = "dr4" if reasons else "drain"
        self.event("floor", rule=rule, reasons=reasons, live=live, ha_floor=floor)
        self.say("rule", TEXT["rule_drain"] if rule == "drain" else TEXT["rule_dr4"])
        for reason in reasons:
            self.say("floor", reason)
        return rule

    def drain_failed(self, reasons, report=None):
        self.event("drain-failed", reasons=reasons, report=report)
        for reason in reasons:
            self.say("ALERT", TEXT["drain_reason"].format(reason=reason))
        raise DrainFailed(TEXT["drain_failed"])

    def drain(self):
        h = self.header
        tx = h["transaction"]
        self.event("phase", phase="drain")
        # A dropped session leaves the agent's move step running; the verb
        # run again joins it (Fable B1.2 b). Bounded: DRAIN_TRIES sessions.
        for attempt in range(1, DRAIN_TRIES + 1):
            try:
                r = self.box(h["iid"], "drain", transaction=tx)
                break
            except Uncertain as exc:
                self.event("drain-uncertain", attempt=attempt, reason=str(exc))
                if attempt == DRAIN_TRIES:
                    self.drain_failed([str(exc)])
            except Refusal as exc:
                self.drain_failed([str(exc)])
        report = r.get("report") if isinstance(r, dict) else None
        if not isinstance(report, dict):
            self.drain_failed([TEXT["drain_report"]])
        if not (r.get("exit") == 0 and report.get("transaction") == tx and report.get("step") == "move" and
                report.get("result") == "ok" and report.get("fence") == tx and
                isinstance(report.get("incarnation"), str) and
                re.fullmatch(r"[0-9a-f]{32}", report["incarnation"])):
            reasons = report.get("reasons")
            if (report.get("transaction") != tx or not isinstance(reasons, list) or not reasons or
                    not all(isinstance(x, str) for x in reasons)):
                reasons = [TEXT["drain_report"]]
            self.drain_failed(reasons[:32], report)
        self.event("drained", incarnation=report["incarnation"], report=report)
        return report

    def locks_naming_member(self):
        """Every lock in the region's data bucket that names the member and is
        neither a release marker nor another box's (section 25.6 step 4).
        The bucket and prefix are the tool's own config, never the member's
        word. Each host the drain moved must be found with a lock, or the
        sweep looked in the wrong place."""
        ident = self.header["identity"]
        ref, iid = ident["box_ref"], self.header["iid"]
        bucket, prefix = self.c["data_bucket"], self.c["data_prefix"]
        # A cross-check only: a member naming another bucket is misconfigured.
        e = self.call("edges", box_ref=ref)
        named = e.get("data_bucket") if isinstance(e, dict) else None
        if named != bucket:
            raise Refusal(TEXT["data_bucket_mismatch"].format(bucket=named))
        report = (self.j.last("drained") or {}).get("report") or {}
        moved = {m.get("host") for m in report.get("moved") or [] if isinstance(m, dict)}
        held, seen = [], set()
        for host in self.call("lock_hosts", bucket=bucket, prefix=prefix):
            if not HOST_NAME.fullmatch(host):
                continue
            v = self.call("lock", bucket=bucket, prefix=prefix, host=host)
            if v.get("absent") is True:
                continue
            seen.add(host)
            lock = v.get("lock")
            owner = lock.get("owner") if isinstance(lock, dict) else None
            if isinstance(lock, dict) and (lock.get("carlos_release") is not None or
                                           (isinstance(owner, str) and owner.startswith("released/v1;"))):
                continue
            if not isinstance(owner, str):
                held.append(host)
            elif owner.startswith("box/v1;"):
                fields = owner[len("box/v1;"):].split(";")
                if "ref=" + ref in fields or "iid=" + iid in fields:
                    held.append(host)
            elif ref in owner or iid in owner:
                held.append(host)
        for host in sorted(moved - seen):
            raise Refusal(TEXT["lock_sweep_missed"].format(host=host))
        return held

    def pre_action(self):
        """H5 and R3.1: the locks, then the fence, the drain and the
        incarnation, read once more right before the provider action."""
        h, tx = self.header, self.header["transaction"]
        drained = self.j.last("drained")
        try:
            held = self.locks_naming_member()
            s = self.box(h["iid"])
            self.identity(s, h["iid"])
        except (Refusal, Uncertain) as exc:
            self.drain_failed([str(exc)])
        if held:
            self.drain_failed([TEXT["lock_held"].format(hosts=", ".join(held[:20]))])
        fence, d = s.get("fence") or {}, s.get("drain") or {}
        if not (fence.get("state") == "present" and fence.get("transaction") == tx):
            self.drain_failed([TEXT["fence_missing"]])
        if not (d.get("state") == "known" and d.get("transaction") == tx and d.get("step") == "move" and
                d.get("result") == "ok"):
            self.drain_failed([TEXT["drain_void"]])
        if not drained or d.get("incarnation") != drained["incarnation"]:
            self.drain_failed([TEXT["incarnation"]])
        self.event("pre-action-checked", fence=fence, drain=d)

    def stop_edge(self):
        """R3.1: stop carlos-edge.service under the fence and prove it gone."""
        h, tx = self.header, self.header["transaction"]
        self.event("phase", phase="edge-stop")
        r = self.box(h["iid"], "edge-stop")
        if not (r.get("main_pid") == 0 and r.get("active_state") in {"inactive", "failed"}):
            self.alert("edge_running")
        s = self.box(h["iid"])
        self.identity(s, h["iid"])
        fence = s.get("fence") or {}
        if not (fence.get("state") == "present" and fence.get("transaction") == tx):
            self.alert("fence_missing")
        self.event("edge-stopped", systemd=r, fence=fence)

    def fence_clear(self):
        h = self.header
        s = self.box(h["iid"], "fence-clear", transaction=h["transaction"])
        self.identity(s, h["iid"])
        require((s.get("fence") or {}).get("state") == "absent", "fence_missing")
        self.event("fence-cleared", fence=s["fence"])

    def lift_fence(self):
        if self.j.last("drained") and not self.unchanged() and not self.j.last("fence-cleared"):
            self.fence_clear()

    def start_depart(self, iid, kind, transaction=None):
        require(kind in DEPART_KINDS, "unsupported")
        require(transaction is None or (isinstance(transaction, str) and TX.fullmatch(transaction) and
                                        not transaction.startswith(("probe-", "-"))), "record")
        require(self.state.held and self.state.active_id() is None, "active")
        tx = uuid.uuid4().hex if transaction is None else transaction
        self.j = self.state.create(dict(kind=kind, transaction=tx, config=self.c, iid=iid,
                                        attended_by=self.attended))
        self.header = self.j.events[0]
        self.say("journal", str(self.j.path))
        try:
            g, s = self.preflight(iid)
            if kind == "remove":
                self.check_remove(g, iid)
        except Exception:
            self.event("done", outcome="preflight-refused")
            self.state.finish()
            raise
        details = dict(old=s["binary_sha256"], new=s["binary_sha256"], n=g["desired"],
                       members=sorted(g["members"]),
                       identity={k: s[k] for k in ("iid", "boot_id", "account", "region", "group",
                                                   "config_digest", "box_ref")},
                       original_process=s["edge"]["identity"], template=g["template"])
        self.event("validated", **details)
        self.header = dict(self.header, **details)
        return self.depart()

    def check_remove(self, g, iid):
        require(g["desired"] - 1 >= 2, "remove_minimum")
        pools = self.member_edges[iid].get("served_pools")
        require(isinstance(pools, list) and all(isinstance(p, str) for p in pools), "remove_pools_unknown")
        served = set()
        for member, e in self.member_edges.items():
            theirs = e.get("served_pools")
            # Unknown served_pools prove nothing, so they serve nothing here.
            if member != iid and isinstance(theirs, list) and all(isinstance(p, str) for p in theirs):
                served.update(theirs)
        for pool in pools:
            if pool not in served:
                raise Refusal(TEXT["remove_pools"].format(pool=pool))

    def depart(self):
        """replace and remove: the shared shape, then the action and the watch.
        Each step is decided from the journal and a fresh group read, so
        resume continues where a cut left off."""
        self.restore_header()
        h, iid, kind, n = self.header, self.header["iid"], self.kind(), self.header["n"]
        if self.j.last("done"):
            self.state.finish()
            return
        if self.unchanged():
            return self.return_member()
        if not self.j.last("floor"):
            if self.floor(kind) != "drain":
                self.event("done", outcome="floor-refused")
                self.state.finish()
                raise Refusal(TEXT["floor_refused"])
        require(self.rule() == "drain", "record")
        # The H5 check passed before the first edge-stop was sent. A stopped
        # agent cannot answer it again, so after a cut re-prove the stop and
        # read the locks again instead (stop_and_terminate).
        end = self.clock() + WAIT
        peers_checked = False
        while not self.j.last("intent", op="terminate"):
            if self.clock() >= end:
                self.alert("timeout")
            g = self.snapshot()
            self.invariant(g)
            phase = g["members"].get(iid)
            if phase == "InService":
                require(not self.j.last("drained"), "held")
                if not peers_checked:
                    for member in h["members"]:
                        require(self.call("online", iid=member) is True, "offline")
                        require(g["members"][member] == "InService" and g["healthy"].get(member) is True and
                                all(t.get(member) == "healthy" for t in g["targets"]), "peer")
                        self.readiness(member)
                    peers_checked = True
                if g["minimum"] == g["desired"] == n:
                    self.event("phase", phase="lower-minimum")
                    self.call("minimum", value=n - 1)
                elif g["minimum"] == n - 1 and g["desired"] == n:
                    self.event("phase", phase="enter-standby")
                    if not self.j.last("enter-activity-baseline"):
                        self.event("enter-activity-baseline", activities=self.call("activities", iid=iid))
                    result = self.call("enter", iid=iid, decrement=True)
                    if result.get("activity"):
                        self.event("enter-activity", activity=result["activity"])
                    end = self.clock() + WAIT
                else:
                    self.alert("members")
                continue
            if phase not in {"Standby", "EnteringStandby"}:
                self.alert("members")
            # EnterStandby is asynchronous: while entry is pending check the
            # capacity only, then wait for the settled Standby state.
            require(g["minimum"] == g["desired"] == n - 1, "held")
            if phase != "Standby" or not all(t.get(iid, "unused") == "unused" for t in g["targets"]):
                self.sleep(max(0, min(5, end - self.clock())))
                continue
            self.standby(g)
            for member in h["members"]:
                if member != iid:
                    require(g["members"][member] == "InService" and g["healthy"].get(member) is True and
                            all(t.get(member) == "healthy" for t in g["targets"]), "peer")
            if not self.stop_sent():
                try:
                    if not self.j.last("drained"):
                        self.drain()
                    self.pre_action()
                except DrainFailed:
                    return self.return_member()
            self.stop_and_terminate()
        return self.depart_watch()

    def stop_and_terminate(self):
        """Prove the edge stopped, read the locks once more now that the
        member can change nothing, then make the provider call."""
        iid = self.header["iid"]
        self.stop_edge()
        if self.locks_naming_member():
            self.alert("lock_held_after_stop")
        self.event("phase", phase="terminate")
        try:
            result = self.call("terminate", iid=iid, decrement=False)
            if result.get("activity"):
                self.event("terminate-activity", activity=result["activity"])
        except Uncertain:
            pass

    def previous_terminate_activities(self, seq):
        """Activity IDs earlier terminate attempts own: those their responses
        named, and those listed when an earlier attempt was decided."""
        ids = set()
        for r in self.j.events:
            if r.get("seq", 0) >= seq:
                break
            if r["kind"] == "response" and r.get("op") == "terminate" and isinstance(r.get("result"), dict):
                if r["result"].get("activity"):
                    ids.add(r["result"]["activity"])
            if r["kind"] == "terminate-decision":
                ids.update(a.get("id") for a in r["facts"].get("activities", []) if a.get("id"))
        return sorted(ids)

    def stop_sent(self):
        return any(r["kind"] == "intent" and r.get("op") == "session" and
                   r["args"].get("verb") == "edge-stop" for r in self.j.events)

    def depart_watch(self):
        h, iid, kind, n = self.header, self.header["iid"], self.kind(), self.header["n"]
        survivors = [m for m in h["members"] if m != iid]
        start = self.j.last("intent", op="terminate")["at"]
        end = self.clock() + WAIT
        departed_at = replacement = None
        retries = 0
        while True:
            if self.clock() >= end:
                self.alert("watch_timeout")
            g = self.snapshot()
            require(g["maximum"] == n and g["template"] == h["template"], "members")
            phase = g["members"].get(iid)
            # Every pass, a fresh start or a resume, asks terminate_decision.
            intent = self.j.last("intent", op="terminate")
            settled = phase is None or phase.startswith("Terminat")
            response = next((r for r in self.j.events if r["kind"] == "response" and
                             r.get("intent") == intent["seq"]), None)
            result = response.get("result") if response else None
            facts = dict(phase=phase, intent_at=intent["at"], intent_seq=intent["seq"], now=self.clock(),
                         retries=retries, answered=response is not None,
                         activity_id=result.get("activity") if isinstance(result, dict) else None,
                         previous_ids=self.previous_terminate_activities(intent["seq"]),
                         activities=[] if settled or phase != "Standby" else
                         [a for a in self.call("activities", iid=iid) if a.get("kind") == "terminate"])
            decision = terminate_decision(facts)
            if not settled:
                self.event("terminate-decision", action=decision.action, reason=decision.reason, facts=facts)
            if decision.action == "fail":
                # An explicit, recoverable stop; the journal stays for resume.
                self.alert(decision.reason or "terminate_status")
            if decision.action == "retry":
                retries += 1
                self.stop_and_terminate()
                continue
            if decision.action == "wait":
                self.sleep(max(0, min(decision.delay, end - self.clock())))
                continue
            require(decision.action == "done", "record")
            others = sorted(m for m in g["members"] if m != iid)
            if not self.j.last("terminate-checked"):
                # The provider check behind H4: terminating the Standby member
                # changed neither desired nor membership.
                if not (g["desired"] == g["minimum"] == n - 1 and others == survivors):
                    self.alert("desired_changed", failed=True)
                self.event("terminate-checked", desired=g["desired"], members=sorted(g["members"]))
            if kind == "replace" and g["desired"] < n:
                self.event("phase", phase="restore-desired")
                self.call("desired", value=n)
                continue
            if kind == "replace" and g["minimum"] < n:
                self.event("phase", phase="restore-minimum")
                self.call("minimum", value=n)
                continue
            if departed_at is None:
                if h["identity"]["box_ref"] not in [EDGES_KEY.fullmatch(k)[1] for k in self.call("edges_list")
                                                    if EDGES_KEY.fullmatch(k)]:
                    departed_at = self.clock()
                    self.event("departure-finished", seconds=departed_at - start)
            healthy = lambda m: (g["members"].get(m) == "InService" and g["healthy"].get(m) is True and
                                 all(t.get(m) == "healthy" for t in g["targets"]))
            ready = all(healthy(m) for m in survivors)
            if kind == "replace":
                new = [m for m in others if m not in h["members"]]
                require(len(new) <= 1 and g["desired"] == g["minimum"] == n, "members")
                ready = ready and len(new) == 1 and healthy(new[0])
                if ready and replacement is None:
                    try:
                        require(self.call("online", iid=new[0]) is True, "offline")
                        e = self.readiness(new[0])["edges"]
                        # Section 25.9: the replacement is at the floor too.
                        require(type(e.get("ha_take")) is int and e["ha_take"] == 1, "admission")
                        replacement = new[0]
                        self.event("replacement-admitted", iid=replacement, seconds=self.clock() - start)
                    except (Refusal, Uncertain):
                        ready = False
                ready = ready and replacement is not None
            elif not (g["desired"] == g["minimum"] == n - 1 and others == survivors):
                self.alert("desired_changed", failed=True)
            if ready and departed_at is not None:
                return self.finish_depart(start, departed_at, replacement)
            self.sleep(max(0, min(5, end - self.clock())))

    def drain_summary(self, **extra):
        """The drain's outcome for the operator: one JSON line, journaled."""
        h = self.header
        report = (self.j.last("drained") or {}).get("report") or {}
        holds = report.get("holds") if isinstance(report.get("holds"), dict) else {}
        summary = dict(transaction=h["transaction"], transaction_kind=self.kind(), member=h["iid"],
                       hosts_moved=len(report.get("moved") or []),
                       hosts_released=len(report.get("released") or []),
                       longest_hold_ms=holds.get("longest_ms"), todays_answer=holds.get("todays_answer"),
                       connections_closed_at_bound=report.get("connections_closed_at_bound"), **extra)
        self.event("report", **summary)
        print(json.dumps(summary, sort_keys=True), file=self.output, flush=True)

    def cancel_drain(self, iid, transaction):
        """drain --cancel for a transaction closed after a failed drain. The
        root verb removes the fence and fails unless the agent or systemd
        confirmed the stop; status proves it."""
        require(self.state.held and isinstance(transaction, str) and TX.fullmatch(transaction) and
                not transaction.startswith("-"), "record")
        self.j = self.state.load(transaction)
        self.header = self.j.events[0]
        done = self.j.last("done")
        # A closed failed drain, or one whose return stopped because the
        # agent still moved hosts (refuse_while_moving).
        stopped = not done and self.j.last("return-refused-moving")
        require(self.kind() in (self.journal_kind,) + DEPART_KINDS and self.header["iid"] == iid and
                (stopped or done and done.get("outcome") == "drain-failed") and self.j.last("drain-failed"),
                "cancel_refused")
        self.header = dict(self.header, **{k: v for k, v in (self.j.last("validated") or {}).items()
                                           if k not in {"seq", "previous", "hash", "kind", "at"}})
        r = self.box(iid, "drain-cancel", transaction=transaction)
        if r.get("exit") == 1:
            self.event("drain-cancel-failed", detail=r.get("detail"))
            raise Refusal(TEXT["cancel_failed"].format(detail=r.get("detail")))
        self.identity(r, iid)
        fence = r.get("fence") or {}
        drain = r.get("drain") or {}
        if fence.get("state") != "absent" or drain.get("transaction") == transaction:
            self.event("drain-cancel-failed", fence=fence, drain=drain)
            raise Refusal(TEXT["cancel_failed"].format(detail=json.dumps(dict(fence=fence, drain=drain))))
        self.event("drain-cancelled", fence=fence, drain=drain, attended_by=self.attended)
        self.say("cancel-drain", TEXT["cancelled"])

    def finish_depart(self, start, departed_at, replacement):
        h, kind, n = self.header, self.kind(), self.header["n"]
        # R3.1: the fence lived on the member's disk, which went with it.
        self.event("fence-moot", reason=TEXT["fence_moot"])
        self.say("fence", TEXT["fence_moot"])
        self.drain_summary(replacement=replacement, departure_seconds=departed_at - start)
        self.event("done", outcome="replaced" if kind == "replace" else "removed")
        self.state.finish()
        self.say("done", TEXT["replaced"] if kind == "replace" else TEXT["removed"].format(n=n - 1))



def main(argv=None):
    parser = argparse.ArgumentParser(description=TEXT["help"], formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument("--config", required=True, help=TEXT["config"])
    parser.add_argument("--attended-by", help=TEXT["attended"])
    sub = parser.add_subparsers(dest="command", required=True)
    for verb in ("plan", "roll", "replace", "remove", "rollback", "resume", "status", "return", "abandon",
                 "close-lost", "cancel-drain"):
        p = sub.add_parser(verb, help=TEXT["cancel_drain" if verb == "cancel-drain" else verb])
        if verb == "cancel-drain":
            p.add_argument("--member", required=True, help=TEXT["member"])
            p.add_argument("--transaction", required=True, help=TEXT["transaction"])
            continue
        if verb in {"replace", "remove"}:
            p.add_argument("--member", required=True, help=TEXT["member"])
            p.add_argument("--transaction", help=TEXT["depart_transaction"])
        if verb in {"plan", "roll", "rollback"}:
            p.add_argument("--member", required=True, help=TEXT["member"])
        if verb in {"plan", "roll"}:
            p.add_argument("--to-sha256", required=True, help=TEXT["sha"])
        if verb == "roll":
            p.add_argument("--transaction", help=TEXT["roll_transaction"])
        if verb in {"rollback", "resume", "status", "return", "abandon", "close-lost"}:
            p.add_argument("--transaction", required=True, help=TEXT["transaction"])
    args = parser.parse_args(argv)
    journal = None
    try:
        if args.command in {"roll", "replace", "remove"} and args.transaction is not None:
            require(TX.fullmatch(args.transaction) and
                    not args.transaction.startswith(("probe-", "-")), "record")
        require(os.geteuid() == 0, "root")
        require(sys.stdin.isatty() or bool(args.attended_by and args.attended_by.strip()), "attended_required")
        config = validate_config(decode(Path(args.config).read_bytes()))
        state = State(config, readonly=args.command == "status")
        if args.command == "status":
            journal = state.load(args.transaction, readonly=True)
            op = Operator(config, None, state, journal=journal)
            print(json.dumps(op.saved_status(), sort_keys=True))
            return 0
        with state.lock():
            op = Operator(config, AWS(config), state, attended_by=args.attended_by, output=sys.stdout)
            if args.command == "plan":
                try:
                    return 0 if op.plan(args.member, args.to_sha256) else 1
                finally:
                    journal = op.j
            elif args.command == "roll":
                try:
                    op.roll(args.member, args.to_sha256, transaction=args.transaction)
                finally:
                    journal = op.j
            elif args.command in {"replace", "remove"}:
                try:
                    op.start_depart(args.member, args.command, transaction=args.transaction)
                finally:
                    journal = op.j
            elif args.command == "cancel-drain":
                try:
                    op.cancel_drain(args.member, args.transaction)
                finally:
                    journal = op.j
            else:
                journal = state.load(args.transaction)
                op.j = journal
                if args.command == "rollback":
                    op.rollback(args.member)
                elif args.command == "return":
                    op.return_member()
                elif args.command == "abandon":
                    op.abandon()
                elif args.command == "close-lost":
                    op.close_lost()
                else:
                    op.resume()
        return 0
    except (Refusal, Uncertain, OSError, KeyError, TypeError, ValueError) as exc:
        reason = str(exc) if isinstance(exc, (Refusal, Uncertain)) else TEXT["record"]
        print(TEXT["refused"].format(reason=reason), file=sys.stderr)
        return 1
    finally:
        if journal:
            journal.close()


if __name__ == "__main__":
    sys.exit(main())
