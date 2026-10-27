# Review brief: census for branch rootfs-apps-3-lifecycle, round 3 of 3

Repo carlos/platform, branch `rootfs-apps-3-lifecycle`, commit e7479e5b8fc034db33f2d320f04259a6a245fe61.
Under review: the census card `docs/superpowers/notes/census-proposal-rootfs-apps-3.md` (150 units: 31 body, 41 sites, 60 new, 17 reads, 1 quiet; 17 envelopes re-pinned, including `internal/hostops`), its overlay `internal/provision/testdata/plan14-root-reads-rootfs-apps-3.tsv`, the claims `docs/superpowers/notes/census-rootfs-apps-3-claims.md`, and the card's hand-added section "Record-write re-pins" (10 re-pinned sites and one new nonrecord entry in `rootfsApps4WriteCensusInventory`, `internal/provision/plan9_b8_census_test.go`). Read them against the branch's diff `origin/main...e7479e5b8fc034db33f2d320f04259a6a245fe61` (merge base bf55f29e) on the amadan.net remote.
Authorities: AGENTS.md "The census: the reviewer decides" and "Stopping rules"; docs/superpowers/specs/2026-10-24-rootfs-apps-design.md (rev 5) and the rootfs plans index on main. The branch holds rootfs apps Plan 3 Group A (lifecycle) and Plan 4's console first slice; its plans are on the branch (docs/superpowers/plans/2026-10-24-rootfs-apps-3-lifecycle.md, -4-console-and-docs.md) and describe intent only.

You are the independent census reviewer (the code was written by Claude models). Paul no longer rules on census units: you decide every class.

## Fixed: do not re-argue

- Paul's rulings R1-R11 (spec), and the build rulings in the plans' amendment sections: unknown non-empty runtime is fixed and inert; Task 12 (carlos run on rootfs) cut; Task 13 placement immutability; Task 15 rollback floor at the console with a hand-run box refusal only.

## What to check

1. For every unit and envelope on the card: approve or reject per AGENTS.md step 4. Reject if the change lets root open, run, query or follow anything it did not before, from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment root relies on; if a new unit's disposition is wrong for its reads; if a quiet unit is not really quiet; or if the diff cannot settle it.
2. The `internal/hostops` envelope: Task 5a's fleet owner classifier (`internal/hostops/fleetowner_classifier.go`, routed in `mutation_classifier.go`). It admits only a create-only Put of `accounts/<acct>/fleets/<fleet>.json` naming its own account and fleet. Confirm no other key or op reaches it, and that it loosens nothing.
3. The rootfs box surfaces root reads: `internal/host` (rootfs placement, fleet owner check, system apply's hand-run floor refusal), `internal/activator` (rootfs starts, resident lease watch, swaps), `internal/registry` (runtime column guards, SetPlacement/Upsert), and `internal/provision` (WriteRecord runtimeFixed beside main's checkKindUnchanged). Data a box agent or tenant writes must never steer root.
4. The 10 record-write re-pins: is each one only a guard or refusal added before or inside an existing write, as the card says? Does any change a write's target, kind or class?

## Round 3 (the last)

Earlier rounds: `docs/superpowers/notes/census-review-rootfs-apps-3-r1.md` and `-r2.md`. Round 2 rejected doWake, rootfsFirstBoot, the pending-record units and the activator envelope (P1-1 a CAS conflict taken as the marker; P1-2 the pending record not durable before placement), and found the card's count wrong (P3).

Paul ruled on that family (2026-10-27): refuse interrupted init. The marker is confirmed by a read back before the database is placed, and the local pending record is gone. The card's section "Changes since round 2 (fix wave 2)" lists every changed unit: doWake, rootfsFirstBoot, the two new WriteRootfsMarker units, the seven removed pending-record units (never on main: confirm deleted, not moved), Reconcile (the backstop now limited to DerivesPaths records), and the record-write entry moved to ExecBackend.WriteRootfsMarker plus Reconcile's re-pin. Focus there. Units approved in rounds 1 or 2 and unchanged since keep their verdict; say so in one line.

First give one line per P1 and P2 from rounds 1 and 2: resolved, partly, or not. Carry every unresolved or partly resolved finding forward, then add new findings. This is the last round: a P1 or a rejected unit here goes to Paul.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review (the census still checks the fix; see AGENTS.md, "Stopping rules").
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

First a table with one row per unit, envelope and record-write re-pin: unit, class/disposition, verdict (APPROVE/REJECT), lines read. Then findings ranked P1, P2, P3, each with the problem, evidence (file:line, verified), failure scenario, fix and fault family. End with exactly one verdict:

- **READY**: every unit approved, no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another round.
- **NOT READY**: one or more P1s or rejected units, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test suites.
