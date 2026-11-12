Found **one P1 and four P2s** in `e8a36b14..862837ca`. The ownership race blocks merge.

1. **P1 — Namespace permission can outlive removal and reassignment.**  
   **Family:** namespace ownership throughout a write; spec §4.2, Tasks 5–6.

   A placements request loads its namespace view [before reading its body](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/console/apiplacements.go:484), then uses that same view for the [write decision](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/console/apiplacements.go:545).

   Reproducible ordering:

   - Account A holds `harbour`. Start a placements request for `x.api.harbour.apps.test`, pausing its body after the namespace read.
   - Remove A’s name, then assign `harbour` to B. Both assignment scans finish before the pending request writes anything.
   - Complete A’s request with valid placements targeting A’s instances. Its saved view still authorizes A, so it writes a foreign claim beneath B’s name.

   The regional overlap check only examines the immediate parent, `api.harbour.apps.test`, so the namespace claim at `*.harbour.apps.test` does not prevent this deeper-host case. Ordinary attaches have the same underlying gap: [an owned namespace returns no pin](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/console/subdomains.go:310). The pin protects an existing *host claim*, not the namespace ownership that authorized a new claim.

   **Required:** fence namespace removal/reassignment against every authorized host write, across supported console writers. Another scan or an unlocked final ownership read does not close the race. Add an interleaving test covering admission → removal → reassignment → delayed write.

2. **P2 — A namespace claim blocks its owner’s regional placements.**  
   **Family:** distinguishing namespace ownership from catch-all coverage; spec §§4.2–4.4, Task 5.

   [regionalOverlapRefusal](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/console/apiplacements.go:902) rejects any object at `*.parent`. After assigning `harbour`, creating regional `shop.harbour.apps.test` therefore returns 409 even for the owner. Assigning the name over an existing same-account regional claim also prevents subsequent placement updates.

   **Required:** recognize a valid, same-account namespace claim separately from an overlapping catch-all. Preserve refusal for foreign, malformed and unread claims. Test both creation and updating a regional claim that predates assignment.

3. **P2 — Rollback can delete a later successful assignment.**  
   **Family:** rollback owns only its original write; Task 6 deferred item.

   [subdomainRollBack](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/console/apisubdomain.go:438) obtains a fresh ETag and deletes whichever namespace claim now belongs to that account. If an earlier set encounters a read failure, another console can remove and successfully recreate the same assignment before the first request rolls back. The first request then deletes the successor.

   **Required:** retain the ETag returned by the original namespace `Put` and condition rollback on that revision. Test replacement between the failed reread and rollback.

4. **P2 — TLS readiness is skipped for accounts with only platform routes.**  
   **Family:** readiness covers every supported serving route; spec §4.8, Task 7 deferred item.

   [subdomainCheckHost](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/console/apisubdomain.go:216) searches only instance records. Eligible console-registry `Platform` routes derive name aliases too, but an account containing only those routes gets no `check_host`; `set` skips the required TLS check.

   **Required:** include eligible platform routes when selecting a real check host. Test an account with a platform route and no instance records.

5. **P2 — API search cannot find the host it displays.**  
   **Family:** canonical display and human search agree; Task 6 deferred item.

   The instance API [filters only `rec.Host`](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/console/apiinstances.go:1325), although its response and CLI table display `public_host`. Searching for `shop.harbour.apps.test` returns no result for the displayed instance; the browser filter already handles both forms.

   **Required:** match the identity host and eligible public host, using the request’s existing canonical view.

The deferred ledger items are triaged as follows:

| Disposition | Items |
|---|---|
| **Fix before merge** | Rollback ETag, record-only TLS selection, API query matching: findings 3–5. |
| **P3 follow-up** | Primitive CAS-interleaving coverage and invalid-account test; attach documentation mismatch; `ValidAccount` tightening; non-HA zeroing; shape-only not-found classification; duplicate lookups/policy calls; multiple-name wildcard fallback; settings unknown state; namespace-view caching; host-claims wording; removal audit row; per-host deployment’s wildcard timeout wording. The specific interleaving tests required by findings 1 and 3 are mandatory. |
| **No fix required here** | Worker allow-list deferral: the edge reads its local registry directly. |
| **Verification outstanding** | Reported Darwin vet and lifecycle-test failures. Their cited source files are unchanged by this branch, but that does not establish a green gate on this tip. |

**Census ruling — APPROVE**, for the root-read overlay at `862837caa994ae848040992398a0aee0f1ac599b`.

The approval covers every proposed unit: `runDeploy`; `newWildcardFromEnv`; `aliasPassReportingComplete`; `ReconcileAliasesReport`; `deriveInstanceAliases`; `StampHealth`; all four namespace-alias census units; registry `ListAccountNamespaces`, `SetAccountNamespaces`, `Fingerprint`, `migrate` and `dispatchRemote`; the registry-field inventory; and all six envelopes (`.`, `internal/domains`, `internal/edge`, `internal/host`, `internal/provision`, `internal/registry`). The changes retain the stated dispositions: display-only CLI changes, agent/edge routing work, and queries against the existing registry, with no new root-controlled path or execution input.

The merge changes only the repository-root and edge envelope fingerprints. Every unit row is unchanged from the first parent. Independently recomputing the accumulated legacy seal gives **`8a98d030b98e58bba5940e5549ed477ae5be581953c68e89c86f2831513ff091`**, matching the chain tip.

**Write-census ruling — APPROVE** for `accountSubdomainsWriteCensusInventory` on `memberBackups1WriteCensusInventory`. The classifications and narrowed `RecordHostDeclared` kinds match the changes. The merged instance-page and route-declaration pins preserve both branches’ additions. These census approvals do not approve the namespace lifecycle behavior identified above.

Identity separation is preserved in the reviewed changes: watch origins, record hosts, detail paths and form actions retain the sqid host. All 37 approved-copy entries are present in their recorded files.

The targeted Go tests could not start because the read-only sandbox prevented creation of Go’s build directory. No files were edited, no subagents were spawned, and no full suites ran. `git diff --check` reports documentation whitespace.

The P1 belongs to the previously reviewed **namespace-ownership** family; its review history must not reset. Under the stopping rule, resolve the mechanism before another patch cycle: gate reuse, cut removal/reassignment, or enforce ownership through one shared fencing mechanism. I recommend the shared mechanism with bounded interleaving tests.

**NOT READY**