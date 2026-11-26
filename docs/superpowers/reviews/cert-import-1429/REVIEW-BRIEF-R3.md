# Review brief: imported certificates (#1429), round 3 of 3 (spec AND code)

Repo carlos/platform, branch `cert-import-1429`, commit named in your prompt.
Under review: the spec `docs/superpowers/specs/2026-11-25-cert-import-1429-design.md`
(rev 3) AND the code diff `ce9fb958cd1f86b9a4cbc868080bff7534ec2c6b..HEAD` (git diff ce9fb958cd1f86b9a4cbc868080bff7534ec2c6b HEAD -- . ':!docs/superpowers/reviews'),
which is the whole branch against the main it merged. Authorities: everything on main.

This is the LAST round allowed (AGENTS.md stopping rules). A P1 here goes to
Paul with cut options; do not hold back a real P1, and do not raise a P2 to P1.

## Round history (read the findings files in docs/superpowers/reviews/cert-import-1429/)
- Spec R1: Astra NOT READY (ASTRA-FINDINGS-SPEC-R1.md), Fable READY AFTER FIXES (FABLE-FINDINGS-SPEC-R1.md).
- Spec R2: Astra NOT READY, rule 2 triggered for two families (ASTRA-FINDINGS-SPEC-R2.md); Fable READY AFTER FIXES (FABLE-FINDINGS-SPEC-R2.md).
- Paul chose option A (2026-11-26): one invariant per family, each enforced in one function, with a randomized test. The spec's "Dispositions, round 2" maps each finding.

First give one line per round-2 P1/P2 from BOTH reviewers: resolved, partly, not. Then new findings.

## Fixed: do not re-argue
- Operator-only, inside an account the operator belongs to; storage protection equal to CARLOS-issued keys (SSE-S3, 0600); no revocation checking; no early retirement; created_at as the acquisition stamp (acq is host-claim only, and those consoles are closed); the same-second re-attach consequence stated in the spec.

## What to check
1. Invariant 1 (internal/domains/certimport_invariant.go + certimport_sim_test.go; callers internal/console/apidomaincert.go and internal/edge/certimport.go reconcile): does the code hold the stated invariant on every path (write, remove, reconcile, attach/detach, failures, unsupported conditional delete)? Is the simulation able to find a violation (are its operations and checks strong enough), and is anything that writes or deletes control/certs/*+import outside these functions?
2. Invariant 2 (chooseCert, wrapImported in internal/edge/certimport.go; chain in edge.go): does every hello for an imported name get a supported certificate whenever one exists; are names without an import unchanged; ACME tls-alpn-01 untouched; the warm still reaches autocert; HostPolicy refusal before pointing (issuer as home included).
3. Console door: gates, validation (internal/console/apidomaincert.go), no key bytes in logs/answers/audit, body limits, route registration and linked/host-claim refusals.
4. Mirror: identity disk reconcile, prune only on a successful listing, memory-only serving, backfill skip, sweep skip.
5. Host early publication (internal/host/edgesfile.go, edgesfile_import.go): account AND app binding, file-swap handling, fleet forward rows on a hub.
6. Census (Astra only): give a verdict for every unit and envelope on docs/superpowers/notes/census-proposal-cert-import-1429.md per AGENTS.md "The census: the reviewer decides", and on the record-write census re-pins in internal/provision/cert_import_1429_census_test.go (routeDecls, linkedPolicies, WriteImport, reconcileLocalImport).

## Severity
- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Follow-up list; never a reason for another round.

A P1 states its failure scenario and evidence (file:line).

## Output
Findings ranked P1, P2, P3, each with section, problem, evidence (file:line, verified), failure scenario, fix, fault family. In round 3 a NOT READY also says whether the P1s share one cause, and whether refusing the case up front or cutting would remove them. End with exactly one verdict: READY / READY AFTER FIXES / NOT READY. Astra: also a census verdict line per unit/envelope, then one overall census verdict (APPROVED / REJECTED).

Do not edit files. Do not spawn reviewers or subagents. You may run targeted go tests (go test ./internal/domains/ -run Import, ./internal/edge/ -run Import, ./internal/console/ -run 'Cert|Import'); not the full suites.
