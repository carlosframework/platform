# Review brief: census for branch rootfs-apps-3-lifecycle, round 2 of 3

Repo carlos/platform, branch `rootfs-apps-3-lifecycle`, commit 46cd42f22bf070b5a2cf547157c999fbdf6abda4.
Under review: the census card `docs/superpowers/notes/census-proposal-rootfs-apps-3.md` (141 units: 29 body, 41 sites, 53 new, 17 reads, 1 quiet; 17 envelopes re-pinned, including `internal/hostops`), its overlay `internal/provision/testdata/plan14-root-reads-rootfs-apps-3.tsv`, the claims `docs/superpowers/notes/census-rootfs-apps-3-claims.md`, and the card's hand-added section "Record-write re-pins" (10 sites in `rootfsApps4WriteCensusInventory`, `internal/provision/plan9_b8_census_test.go`). Read them against the branch's diff `origin/main...46cd42f22bf070b5a2cf547157c999fbdf6abda4` (merge base bf55f29e) on the amadan.net remote.
Authorities: AGENTS.md "The census: the reviewer decides" and "Stopping rules"; docs/superpowers/specs/2026-10-24-rootfs-apps-design.md (rev 5) and the rootfs plans index on main. The branch holds rootfs apps Plan 3 Group A (lifecycle) and Plan 4's console first slice; its plans are on the branch (docs/superpowers/plans/2026-10-24-rootfs-apps-3-lifecycle.md, -4-console-and-docs.md) and describe intent only.

You are the independent census reviewer (the code was written by Claude models). Paul no longer rules on census units: you decide every class.

## Fixed: do not re-argue

- Paul's rulings R1-R11 (spec), and the build rulings in the plans' amendment sections: unknown non-empty runtime is fixed and inert; Task 12 (carlos run on rootfs) cut; Task 13 placement immutability; Task 15 rollback floor at the console with a hand-run box refusal only.

## What to check

1. For every unit and envelope on the card: approve or reject per AGENTS.md step 4. Reject if the change lets root open, run, query or follow anything it did not before, from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment root relies on; if a new unit's disposition is wrong for its reads; if a quiet unit is not really quiet; or if the diff cannot settle it.
2. The `internal/hostops` envelope: Task 5a's fleet owner classifier (`internal/hostops/fleetowner_classifier.go`, routed in `mutation_classifier.go`). It admits only a create-only Put of `accounts/<acct>/fleets/<fleet>.json` naming its own account and fleet. Confirm no other key or op reaches it, and that it loosens nothing.
3. The rootfs box surfaces root reads: `internal/host` (rootfs placement, fleet owner check, system apply's hand-run floor refusal), `internal/activator` (rootfs starts, resident lease watch, swaps), `internal/registry` (runtime column guards, SetPlacement/Upsert), and `internal/provision` (WriteRecord runtimeFixed beside main's checkKindUnchanged). Data a box agent or tenant writes must never steer root.
4. The 10 record-write re-pins: is each one only a guard or refusal added before or inside an existing write, as the card says? Does any change a write's target, kind or class?

## Round 2

Earlier rounds: `docs/superpowers/notes/census-review-rootfs-apps-3-r1.md`. The card now has 153 units (31 body, 41 sites, 65 new, 17 reads, 1 quiet) and a section "Changes since round 1 (fix wave 1)": focus there (spawnRootfs, startRootfs, startStagedRootfs, doWake, the 12 rootfsmarker.go units, Reconcile, the release promotion units, and the new record-write site ExecBackend.SettleRootfsFirstBoot classed nonrecord sel:Put). Units approved in round 1 and unchanged since keep their verdict; say so in one line rather than re-tabling them.

First give one line per P1 and P2 from round 1: resolved, partly, or not. Carry every unresolved or partly resolved finding forward at its current severity, then add new findings. The verdict covers everything outstanding, earlier rounds included.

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
