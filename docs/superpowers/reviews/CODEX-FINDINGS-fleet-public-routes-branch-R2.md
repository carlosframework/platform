R1 P1 — **resolved**: route identity and forward inertness now invalidate the fingerprint.
R1 P2 — **partly**: C08 uses the shared decision, but that decision omits the destination changes made by platform-alias folding.

Reviewed `c000f28ba35ed7860aa8d45f3a95aab264cff08c`, round 2 of 3. **No P1; one P2.**

1. **P2 — C08’s shared destination can disagree with Reload after platform-alias folding.**

   **Evidence:** [FleetArmVerdict](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-public-routes/internal/edge/fleetforward.go:175) records each row’s own fleet at lines 175–176. Its platform-alias handling at lines 179–185 propagates refusals but never inherits the source’s served destination. [Reload](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-public-routes/internal/edge/edge.go:1163), however, replaces a platform alias’s entry with its source’s entry at lines 1163–1175. [forwardHeldReason](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-public-routes/internal/console/apiinstances.go:305) trusts the earlier destination.

   **Failure scenario, source-verified:** Account `bah` owns fleets `home` and `away`. Two ready `shop` rows share socket `/s`: a non-platform source placed on `away`, and a platform alias placed on `home`. Both pass eligibility. `Served[alias]` names `home`, but Reload’s platform fold copies the source’s `away` entry. For a record at the alias hostname placed on `home`, C08 is suppressed although requests go toward `away`. Conversely, an unplaced platform alias folded onto a `home` source gets a false C08.

   The [parity test](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-public-routes/internal/edge/fleetverdict_test.go:170) excludes aliases from its positive dispatch comparison, so it does not establish the claimed equivalence for these cases.

   **Concrete fix:** Derive C08’s effective destination through the same platform-fold resolution that Reload uses. Keep dispatch-arm membership distinct from the destination after folding. Add production-wired regressions for both scenarios, checking the selected fleet and C08.

   **Invariant / fault family:** C08 must describe the destination actually served. This continues R1 P2’s shared-decision-consistency family. Stopping rule 2 applies; recommend enforcing this invariant in one shared resolver with a guard test.

The dispatch-switch replacement itself remains equivalent: readiness and refusals are unchanged, explicit tunnels retain precedence, and admitted non-forward fleet rows take the same fleet arm. The subsequent platform fold also behaves as before. The defect is the destination reported to C08.

The fix report’s four concerns:

| Concern | Judgment |
|---|---|
| Missing fleet produces loosely fitting C08 copy | **follow-up**; the destination is unavailable, and the approved copy remains unchanged. |
| Three fingerprint goldens re-pinned | **legitimate**; independent recomputation matched both old and new values, with identity fields alone explaining each change. Snapshot goldens are unchanged. |
| Unhashed `Runtime` outside fleet admission | **follow-up**; the pre-existing `ActivatorOwned` dependency remains. The fingerprint is complete for fleet admission, not every Reload behavior. |
| Reload dispatch equivalence | **confirmed**, with the C08 folding defect above. |

Fingerprint request cost is unchanged: no additional query, connection, bucket read or timer. Local work increases by six selected values and the forbidden-column CASE; CPU cost was not measured.

Deferred-minor triage:

| Item | Disposition |
|---|---|
| Task 1: isolated fleet-membership subquery witness | follow-up |
| Task 2: kept-column update-list coverage | follow-up |
| Task 2: `dns_checked_at` preservation test | follow-up |
| Task 2: empty Host/non-fleet Region validation | follow-up |
| Task 2: non-forward-input sentinel | follow-up |
| Task 2: forbidden-field count typo | follow-up |
| Task 5: upgrade-context cancellation assertion | follow-up |
| Task 5: upgrade assertions and box exemption | follow-up |
| Task 5: plain HTTP throttle integration | follow-up |
| Task 5: box-side exemption mutation tests | follow-up |
| Task 5: rate-limit comment | follow-up |
| Task 11: partial C08 dispatch decision | **must fix before merge** — finding above |
| Task 11: mismatched forward rows suppress C08 | **resolved** |
| Task 11: stale comment, duplicate loop, long comment | follow-up |
| Task 11: test-report noise | follow-up |
| Task 12: independently read owner-map comments | follow-up |
| Task 12: edges-file removal PUT budget witness | follow-up |
| Task 12: counting-store optional interfaces | follow-up |
| Task 12: baseline wording | follow-up |
| Task 12: old census-basis function spelling | resolved |
| Task 13: certificates surviving retirement | follow-up |
| Task 13: catch-all retirement, alias inputs, rate bound, noise, gate-origin assertions | follow-up |
| Task 13: foreign-account publication exclusion | follow-up; R1 coverage assessment stands |
| Reload’s inline owner-map construction | follow-up |

Census verdicts below approve the root-input dispositions at this commit. They do not clear the C08 correctness finding. R1 verdicts stand for unchanged entries.

| Unit / envelope | Verdict | Lines read and basis |
|---|---|---|
| `Registry.Fingerprint` | **APPROVE** | `internal/registry/registry.go:3815–4074`. Same registry path, remote operation and query set; additional values affect only the digest. |
| `var fingerprintForwardInert` | **APPROVE** | `internal/registry/forward.go:128–253`. SQL derives solely from compiled column metadata and matches the forbidden-field zero checks. No caller-controlled SQL fragment. |
| `FleetArmVerdict` | **APPROVE** | `internal/edge/fleetforward.go:57–188`; `platformalias.go:43–67`. Refusal authority is unchanged; new destination metadata adds no root input authority. C08 remains subject to the P2. |
| `Edge.Reload` | **APPROVE** | `internal/edge/edge.go:730–999,1119–1225`. Same admitted rows, tunnel precedence and fleet destinations; forward rows cannot fall through. No new root path or command. |
| Envelope `internal/edge` | **APPROVE** | Changed production bodies above, including the platform-fold interaction at `edge.go:1155–1175`. No authority expansion. |
| Envelope `internal/registry` | **APPROVE** | `forward.go:239–253`, `registry.go:3815–4074`. Metadata-built read expression and digest encoding only; writer guards remain intact. |
| 9B8 `Server.handleAPIInstanceList` re-pin | **APPROVE** | `internal/console/apiinstances.go:1307–1336`; `internal/provision/fleet_public_routes_census_test.go:75–101`. Same record-key scope and response assembly; no new bucket writer or write authority. |

No files changed. GOCACHE remained unset. Focused Go tests could not start because the read-only sandbox prevented creation of Go’s work directory under the existing TMPDIR. No full suites ran. Source checks and independent golden recomputation completed; `git diff --check` was clean.

With no P1, stopping rule 1 ends review here. Apply the P2 within the existing budget, including the required census and newly changed security-behavior checks.

READY AFTER FIXES