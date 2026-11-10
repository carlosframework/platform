"""Record the roll script's classify() on raw states the suites barely reach.

The recorded golden (record.py) holds few EnteringStandby facts and no real
unlisted state. This walks a small grid around the roll suite's classify
base: EnteringStandby (the Parking phase) across the return, hold and resume
branches, and "Detaching" (a real Auto Scaling state outside the script's
list, so the Unknown phase) in the hook and resume branches. Each line is the
script's own answer, in classify.jsonl's format; the Go test maps the raw
state through the phase table before the Go decider.

Run from the repository root:

    python3 -I -B scripts/grouproll-golden/classify_phases.py \\
        > internal/grouproll/testdata/golden/classify-phases.jsonl

It makes no AWS call.
"""

import sys

sys.dont_write_bytecode = True

import importlib.util  # noqa: E402
import itertools  # noqa: E402
import json  # noqa: E402
from pathlib import Path  # noqa: E402

ROOT = Path(__file__).resolve().parents[2]

# The roll suite's CLASSIFY_BASE (scripts/region_group_roll_test.py).
BASE = dict(context="return", observed=True, n=2, minimum=1, desired=2,
            maximum=2, members_match=True, template_match=True, phase="InService",
            exit_intent=True, exit_state="acknowledged", targets_healthy=True,
            readiness="ok", deregistered=True, prepared=True, pending_checked=True,
            peers_checked=True, action_verified=True)


def canonical(value):
    return json.dumps(value, sort_keys=True, separators=(",", ":"), ensure_ascii=True)


def grid(phase, extra):
    axes = dict(
        context=("return", "resume"),
        hook=(False, True),
        hold_started=(False, True),
        sent=((False, "none"), (True, "acknowledged")),
        capacity=((1, 1), (1, 2), (2, 2)),
        timed_out=(False, True),
        **extra,
    )
    for values in itertools.product(*axes.values()):
        point = dict(zip(axes, values))
        (exit_intent, exit_state) = point.pop("sent")
        (minimum, desired) = point.pop("capacity")
        yield dict(BASE, phase=phase, exit_intent=exit_intent, exit_state=exit_state,
                   minimum=minimum, desired=desired, **point)


def main():
    spec = importlib.util.spec_from_file_location("region_group_roll", ROOT / "scripts" / "region-group-roll.py")
    roll = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(roll)
    cases = {}
    parking = grid("EnteringStandby", dict(deregistered=(True, False)))
    unknown = grid("Detaching", {})
    for facts in itertools.chain(parking, unknown):
        d = roll.classify(facts)
        cases[canonical(facts)] = canonical(dict(action=d.action, reason=d.reason, delay=d.delay))
    for key in sorted(cases):
        print('{"facts":' + key + ',"decision":' + cases[key] + "}")


if __name__ == "__main__":
    main()
