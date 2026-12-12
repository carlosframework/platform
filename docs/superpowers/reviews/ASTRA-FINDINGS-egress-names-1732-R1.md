# Astra review, egress names (#1732), round 1

Reviewer: Astra (codex exec -m gpt-6-astra, effort high, read-only), brief CODEX-REVIEW-BRIEF-egress-names-1732.md, tip b00573697. Final answer verbatim below.

Reviewed round 1 at `b00573697fc1c6f2e19796046977872e29cf03ff` against `origin/main...HEAD`. No files edited. Targeted tests could not start: the read-only sandbox prevented Go from creating its work directory. Findings below are based on source and test inspection.

1. **P1 — Root trust boundary: cap enforcement depends on token order.**  
   `desired` shares `seen` between name addresses and ordinary entries, but increments the ordinary-entry count only when `want` grows. Put `cache.example.com=10.0.5.1` before nine ordinary entries `10.0.5.1` through `10.0.5.9`: the first ordinary entry is already seen, so `entries` reaches eight and all nine addresses remain open. Previously those nine ordinary entries closed everything. Repeating the same name in two tokens also permits sixteen distinct addresses for that name because `MaxPerName` is applied separately to each token.

   Evidence: [egress.go:983–1046](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/instancectl/egress.go:983). Existing tests cover ordinary entries before names, not this ordering.

   **Fix:** count validated ordinary entries independently of output deduplication; aggregate or reject duplicate name tokens before enforcing the per-name cap. Add permutation and duplicate-name tests. **Fault family:** root must enforce address caps independently of agent-controlled token ordering.

2. **P1 — Fleet-address property: an unavailable inventory disables the safety check.**  
   `release.ErrRefused` clears the inventory and permits resolution. Store-opening errors likewise permanently start the loop without an inventory checker. `inv.Missing` is never checked. A granted name can therefore resolve to another fleet box’s private address and reach root without that address being refused.

   This is a normal fleet-door case: its ETag listing rejects the edges prefix. It is not equivalent to the console’s `not_checked` handling: the console first checks every published address and rejects listing failures and published files lacking addresses.

   Evidence: [egress_names.go:117–143](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/host/egress_names.go:117), [egress_names.go:209–230](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/host/egress_names.go:209), [storedoor.go:515–528](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/edge/storedoor.go:515), [egressfleet.go:88–128](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/console/egressfleet.go:88).

   **Fix:** provide an authorized inventory/checking path to fleet agents; defer new grants when that check is unavailable, including refused reads and missing address fields. Retry store initialization. Correct design §4’s equivalence claim. **Fault family:** DNS-derived grants must preserve fleet isolation.

3. **P1 — Failure semantics: failed or unusable answers can remove last-good addresses.**  
   When A succeeds, `lookupOn` discards any AAAA error and returns success. After a successful dual-stack resolution, repeated AAAA SERVFAILs therefore age working IPv6 addresses out of the cache. If A contains only public addresses, the resulting allow can become empty.

   Separately, the cache checks for an empty answer **before** filtering. An answer containing only refused addresses is marked resolved with an empty set. Immediately after agent restart, that replaces a populated registry token with an empty token. Both paths can revoke working access; emptying a slice can trigger the existing restart backstop.

   Evidence: [lookup.go:126–148](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/egressname/lookup.go:126), [cache.go:205–245](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/egressname/cache.go:205), [egress_names.go:235–244](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/host/egress_names.go:235), [egress.go:15–20](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/instancectl/egress.go:15).

   **Fix:** retain last-good state when either address-family lookup fails, or track success separately per family. Treat an entirely refused answer as unusable rather than successful empty state, without retaining addresses affirmatively known to be unsafe. Test dual-stack success followed by AAAA failure, and restart followed by an entirely refused answer. **Fault family:** lookup failure must not become an implicit revoke.

4. **P2 — Two writers: convergence can overwrite a newer resolution.**  
   `forRow` merges addresses from the previously listed row. `SetPolicy` later writes that merged value unconditionally. During an expiry renewal or size change, the names loop can successfully update the column between those operations, only for convergence to restore the older token. The names loop eventually repairs it, but root can observe the intervening removal or empty allow.

   Evidence: [apppolicy_reconcile.go:240–244](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/provision/apppolicy_reconcile.go:240), [reconcile.go:1175–1184](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/provision/reconcile.go:1175), [registry.go:2656–2663](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/registry/registry.go:2656). The new race test covers only the opposite ordering.

   **Fix:** merge against the current column inside an atomic registry operation, or make convergence compare-and-swap and recompute after a conflict. Add the reverse-interleaving test. **Fault family:** policy convergence must not undo a completed resolution update.

5. **P2 — Linger: five minutes are measured from the last sighting, not disappearance.**  
   The cache deletes an absent address once five minutes have passed since its last successful answer. With a five-minute TTL, an address disappears immediately at the first changed answer, leaving no connection-draining interval. After restart, previously held row addresses are not seeded into the cache, so the first successful changed answer also drops them immediately.

   Evidence: [cache.go:146–149](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/egressname/cache.go:146), [cache.go:228–234](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/egressname/cache.go:228), [egress_names.go:242–243](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/host/egress_names.go:242). Design §4 promises five minutes after an address drops out.

   **Fix:** record when a successful answer first omits an address; retain it for five minutes from then, subject to the cap and safety refusals. Seed validated row-held addresses on restart. Test a five-minute TTL and restart followed by a changed answer. **Fault family:** address rotation must preserve the promised draining interval.

No P3 findings.

The ordinary propagation path is intact: name-token changes affect `SnapshotFingerprint`, trigger the existing egress nudge, and reach running copies and worker slices. The additive policy field preserves older readers’ address entries; signature verification operates on the original payload before decoding. I found no additional rollback blocker.

Census decisions below distinguish approval of a read/disposition boundary from functional readiness. An approval does not waive the findings above.

| Census unit | Verdict and lines read |
|---|---|
| `runAgent` | **APPROVE** — agent-side loop wiring; existing authority retained. [agent.go:645–656](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/host/agent.go:645). |
| `egressStatusProbe` | **APPROVE** — status-only reads; tenant attribution checks retained. [egress_status.go:61–104](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/host/egress_status.go:61). |
| `policyPass.forRow` | **APPROVE** — existing agent-owned column read; no new root read or disposition. Functional correction required by finding 4. [apppolicy_reconcile.go:240–260](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/provision/apppolicy_reconcile.go:240). |
| `Resolver.servers` | **APPROVE** — configuration-file read is agent-only; accepted-legacy disposition fits. [lookup.go:101–118](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/egressname/lookup.go:101). |
| `exchange` | **APPROVE** — bounded DNS connection reads with deadlines; agent-only. [lookup.go:322–360](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/egressname/lookup.go:322). |
| `egressNames.pass` | **REJECT** — permits unchecked fleet-address grants through `readFleet`; finding 2. [egress_names.go:176–230](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/host/egress_names.go:176). |
| `egressNames.tick` | **APPROVE** — agent registry listing and scheduling; accepted-legacy disposition fits. [egress_names.go:153–171](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/host/egress_names.go:153). |
| `nameRow` | **APPROVE** — pure row classification; demo and sidecar exclusions retained. [egress_names.go:252–261](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/host/egress_names.go:252). |
| `rowNames` | **APPROVE** — pure collection with stored-name validation. [egress_names.go:265–278](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/host/egress_names.go:265). |
| `rowEgressNames` | **APPROVE** — status projection only. [egress_status.go:125–145](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/host/egress_status.go:125). |
| `Registry.SetEgressAllowIf` | **APPROVE** — conditional update of the existing column; forward rows excluded; no added root authority. [registry.go:2684–2695](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/registry/registry.go:2684). |
| `Registry.dispatchRemoteMore` | **APPROVE** — dispatches that same operation; read-only worker gate remains restrictive. [remote_dispatch.go:547–556](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/registry/remote_dispatch.go:547), [remote.go:295–304](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/registry/remote.go:295). |
| Registry schema field inventory | **APPROVE** — `ExpectEgressAllow` is a request field; no database-column change. [remote_dispatch.go:121–127](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/registry/remote_dispatch.go:121). |

| Re-pinned envelope | Verdict and lines read |
|---|---|
| `.` | **APPROVE** — CLI request normalization and display changes add no root reads. [apps_policy.go:245–295](/home/paulca/amadan.net/carlos/egress-dns-1732/apps_policy.go:245), [apps_policy.go:468–481](/home/paulca/amadan.net/carlos/egress-dns-1732/apps_policy.go:468), [apps_policy.go:558–574](/home/paulca/amadan.net/carlos/egress-dns-1732/apps_policy.go:558), [instances_cli.go:520–641](/home/paulca/amadan.net/carlos/egress-dns-1732/instances_cli.go:520), [apps_swap.go:28](/home/paulca/amadan.net/carlos/egress-dns-1732/apps_swap.go:28). |
| `internal/apppolicy` | **APPROVE** — additive field, combined entry limit, stored-name validation and demo refusal. [apppolicy.go:66–175](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/apppolicy/apppolicy.go:66), [apppolicy.go:196–205](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/apppolicy/apppolicy.go:196). |
| `internal/egressaddr` | **APPROVE** — pure parsing, normalization and token merging; no new reads. [names.go:48–242](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/egressaddr/names.go:48). |
| `internal/egressname` | **APPROVE** — new external reads remain agent-only; functional findings 3 and 5 still require fixes. [lookup.go:75–361](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/egressname/lookup.go:75), [cache.go:105–323](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/egressname/cache.go:105). |
| `internal/host` | **REJECT** — fleet-check failure permits grants that the existing console check refuses; finding 2. [egress_names.go:117–230](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/host/egress_names.go:117). |
| `internal/instancectl` | **REJECT** — root’s existing cap is weakened and the per-name cap is bypassable; finding 1. [egress.go:978–1049](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/instancectl/egress.go:978). |
| `internal/provision` | **APPROVE** — existing agent-side policy authority and expiry refusals retained; finding 4 remains required. [apppolicy_reconcile.go:240–260](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/provision/apppolicy_reconcile.go:240). |
| `internal/registry` | **APPROVE** — existing-column CAS and remote dispatch preserve the read-only boundary. [registry.go:2684–2695](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/registry/registry.go:2684), [remote_dispatch.go:547–556](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/registry/remote_dispatch.go:547). |
| `internal/release` | **APPROVE** — version-floor declaration only. [layoutintent.go:261–268](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/release/layoutintent.go:261). |
| `internal/status` | **APPROVE** — additive reporting fields, no root decision or read. [snapshot.go:328–350](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/status/snapshot.go:328). |

**NOT READY**