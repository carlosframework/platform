# Review brief: member backups slice 2b, whole branch, round 1 of 3

Repo carlos/platform, branch `member-backups-2b`, tip named in your prompt.
Under review: the diff `origin/main..member-backups-2b` (base 4f95eb30 on main).
Authorities: `docs/superpowers/specs/2026-11-11-member-backups-design.md` (on main, rev 6.1, §2 layout, §11 rulings, §12 dev check); the slice 2b plan `docs/superpowers/plans/2026-11-12-member-backups-slice2b.md` (rev 4 final, carried IN this branch; its round history and dispositions are at its end); the approved copy record `docs/superpowers/plans/member-backups-slice2b-copy.json` (in this branch). AGENTS.md, including "Every UI change gets a UX pass", "The census" and "Stopping rules".

You are an independent reviewer. Read the plan, then the code, and check every claim against the code.

## Fixed: do not re-argue

- Paul's rulings in the spec §11 (D1-D9) and the plan's dispositions tables (plan rounds 1 and 2 Astra NOT READY, round 3 Fable READY AFTER FIXES, applied). Report only mechanisms that fail to honour them.
- Copy is Paul-approved verbatim (46 strings 2026-11-12, plus fleetbackups.banner.failed 2026-11-13). Do not propose wording changes; report only text shown that is NOT in the copy record.
- Controller rulings in the ledger (accepted costs): failures back off to the 6 h maximum age; the operator page walks every instance record on demand with a 5-minute memo when the record view isn't armed; older writers drop region_changed_at until every box runs this release (transitional window); empty cells render nothing; one banner at a time.

## History

Per-task reviews (Astra) all ended clean: Task 2 (reader, 1 fix round), Task 3 (acceptance, copy_since, path inventory; 1 fix round, P1 RegionChangedAt), Task 4 (door/tile/words), Task 5 (CLI row), Task 6 (operator view data; 1 fix round), Task 7 (/fleet/backups and the system door; 1 fix round: failure banner). The branch was then re-based onto main as one commit 4094ee01 (per-task history not on the remote; the patch applied without conflicts, census artifacts regenerated), plus 391d96af classifying three record sites main gained (stateless replicas) in the copySince path inventory.

## What to check

1. Bounded background requests: the VerifyReader's reads per change-index generation, relist, failure backoff and gone refs. No polling beyond what the plan states.
2. Acceptance: identity equality (empty home region exact), the bracket after copySince (later of LastMove.At and RegionChangedAt), newest-wins selection, and that a move or re-home hides an old verdict until the next night's test on every surface (door, tile, CLI, /fleet/backups).
3. RegionChangedAt writes (SetRecordRegion, MoveComplete): stamped only on a real region change, same record, key and CAS, refusals unchanged.
4. Access: /fleet/backups and GET /api/cli/system/backups: 401 anonymous, 403 service credential, 404 non-operator person, 200 operator. No tenant data crosses accounts.
5. Copy boundary: every visible string is in the copy record; the partial-data banner uses the error (red) tone for "counts may be low": say whether that tone misleads (P3 unless it hides a real state).
6. Concurrency: s.verify publication (atomic.Pointer) and the door-level race test.
7. The rebase: 4094ee01 plus 391d96af against the plan's tasks. Is anything a task delivered missing, and are the three new pins in internal/console/copysince_paths_test.go right (none of them writes a record or starts a copy)?
8. Census (AGENTS.md "The census"): the root-read overlay `internal/provision/testdata/plan14-root-reads-member-backups-2b.tsv` and card `docs/superpowers/notes/census-proposal-member-backups-2b.md` (envelopes `.`, `internal/backupswords`, `internal/provision` re-pinned; claims in `docs/superpowers/notes/census-claims-member-backups-2b.tsv`), and the record-write layer `internal/provision/member_backups_2b_census_test.go` (re-pins SetRecordRegion and var routeDecls; classes and kinds unchanged). Give a verdict per unit and envelope: APPROVE or NOT APPROVE.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review. (The census, and review of any newly changed security, root, termination or production-storage behaviour, still check the fix; see AGENTS.md, "Stopping rules".)
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the section or task, the problem, the evidence (file:line, verified), the failure scenario, a concrete fix and the invariant or trust boundary it breaks (that is its fault family). Then the census verdict. End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test suites.
