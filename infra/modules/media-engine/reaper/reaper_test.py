"""Tests for the media engine's reaper, on a stub ECS client."""

import os
import unittest
from datetime import datetime, timedelta, timezone
from unittest import mock

import reaper

NOW = datetime(2026, 11, 18, 12, 0, tzinfo=timezone.utc)
CLUSTER = "arn:aws:ecs:eu-west-1:123456789012:cluster/media"


def task(arn, age_minutes):
    return {"taskArn": arn, "createdAt": NOW - timedelta(minutes=age_minutes)}


class StubECS:
    def __init__(self, pages, tasks, describe_error=None, failures=None, stop_errors=()):
        self.pages = pages
        self.tasks = {t["taskArn"]: t for t in tasks}
        self.describe_error = describe_error
        self.failures = failures or []
        self.stop_errors = set(stop_errors)
        self.list_calls = []
        self.describe_calls = []
        self.stopped = []

    def list_tasks(self, **kwargs):
        self.list_calls.append(kwargs)
        return self.pages[len(self.list_calls) - 1]

    def describe_tasks(self, **kwargs):
        self.describe_calls.append(kwargs)
        if self.describe_error is not None:
            raise self.describe_error
        return {
            "tasks": [self.tasks[a] for a in kwargs["tasks"] if a in self.tasks],
            "failures": self.failures,
        }

    def stop_task(self, **kwargs):
        if kwargs["task"] in self.stop_errors:
            raise RuntimeError("refused")
        self.stopped.append(kwargs)
        return {}


def run(stub, event=None):
    env = {"CLUSTER": CLUSTER, "MAX_AGE_MINUTES": "70"}
    with mock.patch.dict(os.environ, env, clear=True), \
            mock.patch.object(reaper, "_client", return_value=stub), \
            mock.patch.object(reaper, "_now", return_value=NOW):
        return reaper.handler(event if event is not None else {}, None)


class ReaperTest(unittest.TestCase):
    def test_an_old_task_is_stopped(self):
        stub = StubECS([{"taskArns": ["old"]}], [task("old", 71)])
        run(stub)
        self.assertEqual(stub.stopped, [{
            "cluster": CLUSTER,
            "task": "old",
            "reason": "carlos media reaper: older than 70 minutes",
        }])

    def test_a_young_task_is_not_stopped(self):
        stub = StubECS([{"taskArns": ["young"]}], [task("young", 69)])
        run(stub)
        self.assertEqual(stub.stopped, [])

    def test_a_task_exactly_at_the_limit_is_not_stopped(self):
        stub = StubECS([{"taskArns": ["edge"]}], [task("edge", 70)])
        run(stub)
        self.assertEqual(stub.stopped, [])

    def test_a_task_with_no_creation_time_is_not_stopped(self):
        stub = StubECS([{"taskArns": ["unknown"]}], [{"taskArn": "unknown"}])
        run(stub)
        self.assertEqual(stub.stopped, [])

    def test_only_running_tasks_of_the_cluster_are_listed(self):
        stub = StubECS([{"taskArns": []}], [])
        run(stub)
        self.assertEqual(stub.list_calls, [{"cluster": CLUSTER, "desiredStatus": "RUNNING"}])
        self.assertEqual(stub.describe_calls, [])

    def test_pagination_across_two_pages(self):
        stub = StubECS(
            [{"taskArns": ["a"], "nextToken": "more"}, {"taskArns": ["b"]}],
            [task("a", 80), task("b", 90)],
        )
        run(stub)
        self.assertEqual(stub.list_calls[1], {
            "cluster": CLUSTER, "desiredStatus": "RUNNING", "nextToken": "more",
        })
        self.assertEqual([s["task"] for s in stub.stopped], ["a", "b"])

    def test_describes_in_batches_of_100(self):
        arns = [f"t{i}" for i in range(250)]
        stub = StubECS([{"taskArns": arns}], [task(a, 1) for a in arns])
        run(stub)
        self.assertEqual([len(c["tasks"]) for c in stub.describe_calls], [100, 100, 50])

    def test_a_describe_failure_stops_nothing(self):
        stub = StubECS([{"taskArns": ["old"]}], [task("old", 500)], describe_error=RuntimeError("throttled"))
        with self.assertRaises(RuntimeError):
            run(stub)
        self.assertEqual(stub.stopped, [])

    def test_a_failure_in_a_later_batch_stops_nothing(self):
        arns = [f"t{i}" for i in range(101)]
        stub = StubECS([{"taskArns": arns}], [task(a, 500) for a in arns])
        real = stub.describe_tasks

        def second_batch_fails(**kwargs):
            if stub.describe_calls:
                raise RuntimeError("throttled")
            return real(**kwargs)

        stub.describe_tasks = second_batch_fails
        with self.assertRaises(RuntimeError):
            run(stub)
        self.assertEqual(stub.stopped, [])

    def test_a_reported_describe_failure_stops_nothing(self):
        stub = StubECS(
            [{"taskArns": ["old", "odd"]}], [task("old", 500)],
            failures=[{"arn": "odd", "reason": "INTERNAL"}],
        )
        with self.assertRaises(RuntimeError):
            run(stub)
        self.assertEqual(stub.stopped, [])

    def test_a_missing_task_is_not_a_failure(self):
        stub = StubECS(
            [{"taskArns": ["old", "gone"]}], [task("old", 500)],
            failures=[{"arn": "gone", "reason": "MISSING"}],
        )
        run(stub)
        self.assertEqual([s["task"] for s in stub.stopped], ["old"])

    def test_one_refused_stop_does_not_spare_the_rest(self):
        stub = StubECS(
            [{"taskArns": ["a", "b"]}], [task("a", 500), task("b", 500)],
            stop_errors=["a"],
        )
        with self.assertRaises(RuntimeError):
            run(stub)
        self.assertEqual([s["task"] for s in stub.stopped], ["b"])

    def test_the_event_is_not_read(self):
        stub = StubECS([{"taskArns": ["young"]}], [task("young", 1)])
        run(stub, event={"cluster": "other", "MAX_AGE_MINUTES": "0", "tasks": ["young"]})
        self.assertEqual(stub.stopped, [])
        self.assertEqual(stub.list_calls[0]["cluster"], CLUSTER)


if __name__ == "__main__":
    unittest.main()
