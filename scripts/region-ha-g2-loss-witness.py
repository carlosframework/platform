#!/usr/bin/env python3
"""Task 11 controller; --dry-run makes zero AWS calls."""
import sys

sys.dont_write_bytecode = True

import json
import region_ha_g2_witness as shared

PASS = "PASS TestRootG2LostLeaseResponses"
REQUIRED_CASES = ("slow-post-once", "cancel-does-not-confirm", "one-reread-per-window",
                  "renewal-budget", "direct-loss-refusal", "forwarded-loss-refusal",
                  "holder-none-cache-drop", "pending-stop-refusal", "no-second-writer",
                  "no-demand-no-s3", "recovery-or-g5-boundary", "lb-health")
MUTATION_FAILURES = {"mutant-stop": "G2_LOSS_LATENCY", "mutant-cancel": "G2_CANCEL_CONFIRMED"}


def verify_result(result, log, phase):
    shared.verify_environment(log)
    if phase in MUTATION_FAILURES:
        if result["Status"] != "Failed" or MUTATION_FAILURES[phase] not in log or "--- SKIP:" in log:
            raise RuntimeError("mutation did not fail its specific assertion: " + phase)
        return
    missing = [name for name in REQUIRED_CASES if f"CASE {name} PASS" not in log]
    if result["Status"] != "Success" or "--- PASS: TestRootG2LostLeaseResponses " not in log or "--- SKIP:" in log or missing:
        raise RuntimeError(f"{phase} did not pass without skips; missing cases: {missing}")


def replace_once(body, before, after):
    if body.count(before) != 1:
        raise ValueError("loss mutation anchor changed; inspect before running")
    return body.replace(before, after)


def mutant_overlays(worktree, scratch):
    variants = {}
    for name in ("stop", "cancel"):
        directory = scratch / name
        directory.mkdir()
        replacements = {}
        if name == "stop":
            files = {
                "internal/activator/haleaseloss.go": [(
                    "func (a *Service) haLeaseRefusalLocked(rt registry.Route) error {",
                    "func (a *Service) haLeaseRefusalLocked(rt registry.Route) error {\nreturn nil // witness mutation")],
                "internal/activator/activator.go": [],
            }
        else:
            files = {
                "internal/edge/forwardha.go": [("res.Outcome = ForwardCanceled", "res.Outcome = ForwardDone")],
                "internal/activator/hacache.go": [(
                    'case res.Status != 0 && res.Ref != "":', 'case res.Ref != "":')],
            }
        for relative, changes in files.items():
            source = worktree / relative
            body = source.read_text()
            for before, after in changes:
                body = replace_once(body, before, after)
            if relative.endswith("/activator.go"):
                anchor = "refused := e.haRefused"
                if body.count(anchor) != 1:
                    raise ValueError("stopping-wait mutation anchor changed")
                body = body.replace(anchor, "var refused <-chan struct{} // old stop wait")
            if relative.endswith("/hacache.go"):
                anchor = ' || (res.Holder == "" && res.Status == 0)'
                if body.count(anchor) != 2:
                    raise ValueError("cancellation mutation anchor changed")
                body = body.replace(anchor, "")
            target = directory / source.name
            target.write_text(body)
            replacements[str(source)] = str(target)
        overlay = directory / "overlay.json"
        overlay.write_text(json.dumps({"Replace": replacements}))
        variants[f"carlos-{name}-mutant"] = overlay
    return variants


class Run(shared.Run):
    test_name = "TestRootG2LostLeaseResponses"
    pass_line = PASS
    work_minutes = 45
    witness_timeout = 900
    peer_minutes = 17
    test_minutes = 14
    mutation_names = ("carlos-stop-mutant", "carlos-cancel-mutant")
    mutation_failures = MUTATION_FAILURES
    phases = (("baseline", "carlos", "all"), ("mutant-stop", "carlos-stop-mutant", "loss"),
              ("mutant-cancel", "carlos-cancel-mutant", "slow"), ("restored", "carlos", "all"))

    def build_mutants(self, worktree, scratch):
        return mutant_overlays(worktree, scratch)

    def verify(self, result, log, phase):
        verify_result(result, log, phase)


if __name__ == "__main__":
    sys.exit(shared.main(Run))
