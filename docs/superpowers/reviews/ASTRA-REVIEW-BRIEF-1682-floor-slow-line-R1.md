# Review brief: branch fix/1682-floor-slow-line, round 1 of 3

Repo carlos/platform, branch `fix/1682-floor-slow-line`, base 0ed99fd883ea8b369e1dbb4b592edf4f2cddf578 (main).
Under review: the diff `0ed99fd88..HEAD`, plus the census card `docs/superpowers/notes/census-proposal-1682-floor-slow-line.md`.
Authorities on main: `internal/host/agent.go` (instancesLoop), `internal/host/changeindex.go` (passLegs.run, the fast loop's slow-pass line this mirrors), AGENTS.md ("The census", "Stopping rules", "Writing Go here").

You are an independent reviewer. Read the diff, then the code it names, and check every claim against that code.

## Context

Discussion #1682, follow-up (a) agreed with Tito: the 5-minute instances floor runs the same reconcile + moves as the fast loop's serial pass, but logs nothing about its time. On Tito's fleet it ran ~55 s every 5 minutes, invisibly. This branch moves instancesLoop's per-pass body, unchanged in order and calls, into instancesFloorPass (new file, because agent.go is over the file-lines ratchet), and times each stage with a small stageTimes helper. A pass over slowLegAfter (5 s) logs one line: "agent: instances floor stages took <d> (<stage> <d>, ...)".

## What to check

1. **Behaviour preserved.** The floor pass makes exactly the same calls in the same order with the same arguments and error handling as before (backfill, reconcileSerialized, bs.refreshAll, telemetryPass, plansPass, runMovesPass, runRunsPass, runInteractivePass, aliasPassReporting, ReconcileFleetBindings on the hub). Nothing moved out of or into the loop beyond that.
2. **The line.** Correct durations per stage (each mark closes the stage since the previous mark), logged once per pass and only when slow, no log per pass otherwise. Conditional stages (build states, fleet bindings) are marked only when they ran.
3. **Census.** Envelope re-pinned: internal/host; no unit changed class. Verdict per AGENTS.md "The census".
4. **Ratchets and tests.** The code-health record lowered one line; the tests use an injected clock, not sleeps.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3, each with evidence (file:line), failure scenario, fix and fault family. Then the census verdict for internal/host. End with exactly one verdict: **READY**, **READY AFTER FIXES**, or **NOT READY**.

Do not edit files. Do not spawn reviewers or subagents of your own. Do not run the full test suites.
