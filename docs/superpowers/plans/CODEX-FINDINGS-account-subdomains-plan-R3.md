- Astra R2-1, P1: **partly** — unmaterialized records are covered; pending allocations remain invisible.
- Astra R2-2, P1: **resolved** — cache boundaries now use `ParseNamespaceHost`.
- Astra R2-3, P1: **resolved** — HA eligibility uses the production projection’s fields.
- Astra R2-4, P1: **resolved** — infrastructure checks include descendants, console hosts and demo reservations.
- Astra R2-5, P1: **resolved** — census instructions update the active inventories and require final-diff approval.
- Astra R2-6, P1: **resolved** — runnable commands receive parity rows and CLI documentation.
- Astra R2-7, P2: **partly** — canary links and deploy announcements are covered; the routes CLI still loses `public_host`.
- Astra R2-8, P2: **partly** — serving-console responses become canonical; the linking-console fallback remains unchanged.
- Fable R2 P1-1: **resolved** — remote registry branches, dispatch and round-trip coverage are specified.
- Fable R2 P1-2: **resolved** — foreign `notFound` namespace drops no longer make unrelated fleet passes incomplete.
- Fable R2 P1-3: **resolved** — HA eligibility and unavailable entries have separate rules.
- Fable R2 P2-1: **resolved** — infrastructure overlap checks are complete as planned.
- Fable R2 P2-2: **partly** — strict record scanning and `created=false` handling are specified; pending declarations remain uncovered, overlapping Astra R2-1.
- Fable R2 P2-3: **resolved** — one request-scoped namespace view feeds pure rewriting.
- Fable R2 P2-4: **resolved** — Task 3 requires initial DNS status, preservation through `StampHealth`, and publication coverage.
- Fable R2 P2-5: **resolved** — the approved-copy test and command now use the root package.

Reviewed rev 3 at `35394c39`. Checkout HEAD adds only the review brief. No files changed, subagents spawned or tests run.

1. **P1 — Tasks 5–6: pending allocations can materialize after assignment.**  
   **Carried from Astra R2-1; also the remaining evidence gap in Fable R2 P2-2.**

   [Task 5:249](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/docs/superpowers/plans/2026-11-11-account-subdomains.md:249) concludes that claims and record keys cover foreign routes. But console creation persists an allocation **before** writing its record ([lifetimes_create.go:197](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/console/lifetimes_create.go:197)). Recovery subsequently calls `allocRecordLocked` without another create request ([lifetimes_recovery.go:233](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/console/lifetimes_recovery.go:233)); that function writes the record directly ([lifetimes_create.go:484](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/console/lifetimes_create.go:484)).

   **Failure scenario:** before rollout, B’s console request leaves a pending allocation for `shop.harbour.apps.test`, with no claim or record yet. After rollout, both assignment scans find nothing and grant `harbour` to A. Recovery later publishes B’s record. Choice B’s new-request checks never run.

   **Fix:** include pending allocation ownership in assignment evidence and the post-write reread, failing closed on query errors. Coordinate the allocation-to-record transition so the combined scan cannot miss both representations. Add a witness that pauses allocation before its record write, attempts assignment, then resumes recovery. `PendingAllocations` already provides the source ([lifetimes_store.go:196](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/console/lifetimes_store.go:196)).

   **Fault family:** held namespaces must never serve another account.

2. **P1 — Task 5: the existing-claim exemption permits new catch-all coverage.**

   [Task 5:246](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/docs/superpowers/plans/2026-11-11-account-subdomains.md:246) says changing an existing claim is never refused. That includes capability changes: an owned first-route claim reaches `setDomainCapabilities` directly ([apidomains.go:501](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/console/apidomains.go:501)). The false-to-true catch-all transition currently checks regional conflicts, then writes the capability ([apidomains.go:741](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/console/apidomains.go:741)). The box turns it into a new `*.<parent>` alias ([aliases.go:749](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/domains/aliases.go:749)).

   **Failure scenario:** on a self-hosted deployment, B holds `harbour.apps.test` with `Wildcard=true`, `Catchall=false`; `harbour` is unassigned. B re-attaches with `catchall=true`. The blanket exemption admits the change, creating service for new names beneath a label B does not own. An already-enabled wildcard avoids another wildcard-enabling DNS check.

   **Fix:** distinguish unchanged serving coverage from expanded coverage. Apply namespace ownership to false-to-true catch-all transitions inside `setDomainCapabilities`, using the current claim read under its existing lock. Preserve ordinary re-attachment and already-enabled coverage. Give the predicate the requested/current capabilities; its proposed host/account-only signature cannot express this distinction.

   **Fault family:** namespace ownership must govern newly created serving coverage.

3. **P2 — Tasks 6–7: the routes CLI discards the new canonical host.**  
   **Carried from the incomplete-display inventory finding.**

   Task 6 adds `public_host` to route answers, but [Task 7:320](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/docs/superpowers/plans/2026-11-11-account-subdomains.md:320) updates only the instance decoder. The independent route decoder has only `Host` ([apimode.go:4001](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/apimode.go:4001)), and `carlos routes` prints that field ([routes_cli.go:67](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/routes_cli.go:67)).

   **Failure scenario:** the API returns the canonical name, but the CLI silently discards it and continues presenting only the sqid host.

   **Fix:** add `PublicHost` to `apiRouteRow` and include canonical presentation in `routes_cli.go`, retaining `Host` for matching and operational identity. Add an API-backed display witness.

   **Fault family:** canonical presentation without changing operational identity.

4. **P2 — Task 6: the linking-console fallback is still noncanonical.**  
   **Carried from Astra R2-8.**

   [Task 6:274](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/docs/superpowers/plans/2026-11-11-account-subdomains.md:274) explicitly leaves the fallback unchanged. When serving-console status fails, no publication URLs populate the map; the handler falls back to `homeLinkPublicURL` ([homelink.go:467](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/console/homelink.go:467), [homelink.go:488](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/console/homelink.go:488)). That helper constructs the sqid URL ([homelink.go:152](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/console/homelink.go:152)).

   **Failure scenario:** a named account’s publication reverts to a sqid link whenever the status request fails.

   **Fix:** specify fallback behavior that preserves the canonical contract. For example, omit the public link when a current serving-console URL cannot be obtained, using the existing serving-error state. Test different home/serving domains and a failed status request.

   **Fault family:** canonical URL propagation across deployment boundaries.

5. **P2 — Task 5: the declared-host result cannot carry ownership.**

   [Task 5:248](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/docs/superpowers/plans/2026-11-11-account-subdomains.md:248) specifies `(hosts []string, err error)` while requiring each result “with its account.” Assignment must distinguish same-account from foreign records; inventory must report holders. A hostname does not encode its owning account for legacy custom names. The existing parser obtains ownership from the **record key**, returning account, app and host separately ([provision.go:434](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/internal/provision/provision.go:434)).

   **Failure scenario:** the caller receives `shop.harbour.apps.test` but cannot determine whether to allow assignment or which account to report.

   **Fix:** return structured declarations containing at least `Host`, `Account` and `App`, preserving multiple declarations of the same host. Update assignment, inventory and tests to consume them.

   **Fault family:** declared-host evidence must preserve ownership.

6. **P2 — Task 8: the pre-release inventory requires the unreleased API.**

   [Task 8:336](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-account-name-hosts/docs/superpowers/plans/2026-11-11-account-subdomains.md:336) requires running inventory against dev and flagship **before release**. Task 7’s command calls the system inventory endpoint introduced by Task 6. That endpoint is absent from the current route declarations.

   **Failure scenario:** the new local CLI calls an old deployed console and receives 404, so the required pre-release inventory cannot complete.

   **Fix:** provide an inventory path supported before rollout, or explicitly move the inventory after the approved console rollout and before assignments. State which ordering is intended.

   **Fault family:** rollout prerequisites must be executable against the deployed version.

The two P1s share the namespace-ownership fault family: existing state can authorize new serving names outside the planned admission check. Refusing assignment over pending allocations and refusing catch-all expansion under unowned labels would remove these cases. Cutting catch-all expansion removes P1-2 only; P1-1 still requires an assignment gate. This is the exhausted third round, not authorization for another review round.

**NOT READY**