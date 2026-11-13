# Review brief: #991 round 1 P2 fixes, census and root check (same round budget)

Repo carlos/platform, branch `instance-gomemlimit-991`, commit e529ff4097366ca68d965973c000f669e4c32837.
Under review: ONLY the diff `3a28687a..e529ff4097366ca68d965973c000f669e4c32837` (fixes for round 1's P2s 1, 3 and 4 in `docs/superpowers/reviews/CODEX-FINDINGS-INSTANCE-GOMEMLIMIT-991-R1.md`). P2 2 (claim-backed launches) was declined by the controller: claims are shelved and switched off everywhere; it is a follow-up, do not re-raise it.

This is not a new review round (AGENTS.md stopping rule 1). Two checks only:

1. **Census:** the re-proposed overlay `internal/provision/testdata/plan14-root-reads-instance-gomemlimit-991.tsv` and card `docs/superpowers/notes/census-proposal-instance-gomemlimit-991.md`, which add the new unit `cgroup.Manager.Capped` and re-claim `ExecBackend.spawnChildFrom`. Give APPROVED or REFUSED per changed unit, as in round 1.
2. **Root and termination behaviour newly changed by the fix:** does building the flat child's env inside the spawn's build closure, and reading memory.max back via `Manager.Capped`, change containment, start identity, refusal or termination behaviour in any way? Any new root read of a path a tenant can write? Is the remaining gap (flat PID-move fallback failing after start leaves the default) acceptable as a P3?

Also confirm in one line each whether round 1's P2 1, 3 and 4 are resolved.

Severity as in round 1 (P1 blocks; P2 fixed without another round; P3 follow-up). End with READY, READY AFTER FIXES or NOT READY. Do not edit files, do not run full suites (targeted `go test -run` fine, GOCACHE unset), do not spawn subagents.
