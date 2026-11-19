"""The media engine's reaper: a backstop that stops tasks past their age.

Every minute it stops each running task of one cluster that is older than
MAX_AGE_MINUTES. It reads the cluster and the age from its environment and
nothing from the event, so it handles no tenant input. No bound in the design
rests on its timing.
"""

import os
from datetime import datetime, timedelta, timezone

DESCRIBE_BATCH = 100


def _client():
    import boto3

    return boto3.client("ecs")


def _now():
    return datetime.now(timezone.utc)


def _running(ecs, cluster):
    arns = []
    args = {"cluster": cluster, "desiredStatus": "RUNNING"}
    while True:
        page = ecs.list_tasks(**args)
        arns.extend(page.get("taskArns", []))
        token = page.get("nextToken")
        if not token:
            return arns
        args["nextToken"] = token


def _described(ecs, cluster, arns):
    """Every task in arns, or an exception: a partial answer stops nothing."""
    tasks = []
    for start in range(0, len(arns), DESCRIBE_BATCH):
        answer = ecs.describe_tasks(cluster=cluster, tasks=arns[start:start + DESCRIBE_BATCH])
        # MISSING is a task that has already gone. Anything else says nothing
        # about the task, so this run decides nothing.
        if any(f.get("reason") != "MISSING" for f in answer.get("failures", [])):
            raise RuntimeError("carlos media reaper: a task could not be described")
        tasks.extend(answer.get("tasks", []))
    return tasks


def handler(event, context):
    cluster = os.environ["CLUSTER"]
    minutes = int(os.environ["MAX_AGE_MINUTES"])
    ecs = _client()
    oldest_allowed = _now() - timedelta(minutes=minutes)

    tasks = _described(ecs, cluster, _running(ecs, cluster))
    old = [t for t in tasks if "createdAt" in t and t["createdAt"] < oldest_allowed]

    refused = 0
    for t in old:
        try:
            ecs.stop_task(
                cluster=cluster,
                task=t["taskArn"],
                reason=f"carlos media reaper: older than {minutes} minutes",
            )
        except Exception:
            # The rest are still stopped; the run is reported failed below.
            refused += 1
    if refused:
        raise RuntimeError(f"carlos media reaper: {refused} of {len(old)} tasks were not stopped")
    return {"stopped": len(old)}
