"""Record the roll script's deciders as golden fixtures (spec §10.1).

Wraps classify() and terminate_decision() in scripts/region-group-roll.py
while the roll, held and probe test suites run, the seeded simulation
included, and writes every distinct (facts, decision) pair to
classify.jsonl and terminate.jsonl. The Go deciders in internal/grouproll
must give the same answer for each case; the golden is the script's own
answer, never the Go code's.

Run from the repository root, with TMPDIR set to a fresh scratch directory:

    REGION_GROUP_ROLL_SIM_SEEDS=3000 python3 scripts/grouproll-golden/record.py \\
        --out internal/grouproll/testdata/golden

Facts keep the raw Auto Scaling lifecycle states. Calls made while the
simulation's mutation test swaps the classifier are not recorded, and a
mutated classify() never passes through the wrappers. Nor are the calls of
the held suite's exhaustive terminate grid (test_every_combination, about
92,000 rows): the Go tests port that grid with its oracle instead
(TestTerminateEveryCombination), which keeps the fixture small. It makes no
AWS call.
"""

import sys

sys.dont_write_bytecode = True

import argparse  # noqa: E402
from collections import Counter  # noqa: E402
import functools  # noqa: E402
import json  # noqa: E402
import os  # noqa: E402
from pathlib import Path  # noqa: E402
import time  # noqa: E402
import unittest  # noqa: E402

ROOT = Path(__file__).resolve().parents[2]


def canonical(value):
    return json.dumps(value, sort_keys=True, separators=(",", ":"), ensure_ascii=True)


class Recorder:
    def __init__(self):
        self.cases = {"classify": {}, "terminate": {}}
        self.calls = Counter()
        self.suspended = 0

    def wrap(self, name, fn):
        @functools.wraps(fn)
        def recorded(facts):
            # Canonicalise before the call: the decider must not change its facts.
            key = canonical(facts)
            decision = fn(facts)
            if self.suspended:
                self.calls[name + ":not-recorded"] += 1
                return decision
            self.calls[name] += 1
            answer = {"action": decision.action, "reason": decision.reason, "delay": decision.delay}
            seen = self.cases[name].setdefault(key, answer)
            if seen != answer:
                raise AssertionError(f"{name} is not a function of its facts: {key} -> {seen} and {answer}")
            return decision
        return recorded

    def install(self, module):
        if getattr(module.classify, "__wrapped__", None) is not None:
            return
        module.classify = self.wrap("classify", module.classify)
        module.terminate_decision = self.wrap("terminate", module.terminate_decision)

    def suspend(self, method):
        @functools.wraps(method)
        def suspended(*args, **kwargs):
            self.suspended += 1
            try:
                return method(*args, **kwargs)
            finally:
                self.suspended -= 1
        return suspended

    def write(self, out):
        out.mkdir(parents=True, exist_ok=True)
        for name, cases in self.cases.items():
            lines = sorted('{"facts":' + key + ',"decision":' + canonical(answer) + "}"
                           for key, answer in cases.items())
            (out / (name + ".jsonl")).write_text("".join(line + "\n" for line in lines))


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--out", required=True, type=Path)
    args = parser.parse_args(argv)
    out = args.out if args.out.is_absolute() else Path.cwd() / args.out
    os.environ.setdefault("REGION_GROUP_ROLL_SIM_SEEDS", "3000")
    os.chdir(ROOT)
    sys.path.insert(0, str(ROOT))

    from scripts import region_group_roll_test as roll_tests
    from scripts import region_group_held_test as held_tests
    from scripts import region_group_probe_test as probe_tests

    recorder = Recorder()
    # The roll and held suites share one loaded script; the probe loads its own.
    modules = {id(m): m for m in (roll_tests.roll, held_tests.roll, probe_tests.roll, probe_tests.probe.roll)}
    for module in modules.values():
        recorder.install(module)
    sims = roll_tests.SimulationTests
    sims.test_simulation_mutations = recorder.suspend(sims.test_simulation_mutations)
    grid = held_tests.TerminateDecisionTests
    grid.test_every_combination = recorder.suspend(grid.test_every_combination)

    loader = unittest.TestLoader()
    suite = unittest.TestSuite(loader.loadTestsFromModule(m) for m in (roll_tests, held_tests, probe_tests))
    began = time.monotonic()
    result = unittest.TextTestRunner(stream=sys.stderr, verbosity=1).run(suite)
    wall = time.monotonic() - began
    if not result.wasSuccessful():
        print("record: the suites failed; nothing written", file=sys.stderr)
        return 1
    recorder.write(out)
    print(f"record: seeds={os.environ['REGION_GROUP_ROLL_SIM_SEEDS']} wall={wall:.1f}s modules={len(modules)} "
          f"tests={result.testsRun} calls={dict(sorted(recorder.calls.items()))} "
          f"cases=classify:{len(recorder.cases['classify'])} terminate:{len(recorder.cases['terminate'])}",
          file=sys.stderr)
    return 0


if __name__ == "__main__":
    sys.exit(main())
