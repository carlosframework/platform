# Astra review, egress names (#1732), round 2

Reviewer: Astra (codex exec -m gpt-6-astra, effort high, read-only), brief CODEX-REVIEW-BRIEF-egress-names-1732-R2.md, tip 8e3ba23a6. Final answer verbatim below.

- **Astra P1-1 — resolved:** ordinary entries are counted before names; repeated name tokens share the per-name cap.
- **Astra P1-2 — partly:** store retries and incomplete-inventory handling improved; unchecked DNS-derived grants remain possible.
- **Astra P1-3 — partly:** all-refused answers preserve last-good state, but incomplete answers can still evict held addresses.
- **Astra P2-4 — resolved:** `SetPolicy` merges against the current column with compare-and-swap.
- **Astra P2-5 — partly:** linger now starts at disappearance, but restart seeding preserves only the first row’s addresses for each name.
- **Fable P2-1 — resolved:** import swaps preserve name addresses; the existing transactional whole-row comparison rejects concurrent changes.
- **Fable P2-2 — resolved by ruling:** design §6 explicitly accepts the existing revoke/restart behavior.

Reviewed `8e3ba23a644032757103f4ddb01a42e2a5a7dedb` using `git diff origin/main...HEAD`. No files edited. Targeted tests could not start because the sandbox prevented Go from creating its work directory; the outside-sandbox retry was rejected. Conclusions below are from source and test inspection.

1. **P1 — Fleet isolation: the grant-time lookup does not cover the addresses subsequently opened.**  
   **Carried forward: Astra P1-2. Design §§4–5; brief item 2.**

   The console checks only the answer obtained when adding a name. Lookup failures contribute no addresses and do not refuse the grant. On a fleet box, `ErrRefused` clears the inventory and permits resolution; `fleetCheck` then accepts every address. Root checks the local box’s addresses, not another box’s published addresses.

   **Failure scenario:** grant a name answering `10.0.3.17`, then change its answer to `10.0.1.5`, an already-published platform box address. A fleet agent writes the new address and root accepts it unless it belongs to that local box. Split-horizon DNS or a console lookup failure permits the same bypass immediately. A direct grant of `10.0.1.5` would be refused. This exceeds the existing `not_checked` exception: the destination here has a published address.

   **Evidence:** [apipolicy.go:1505–1521](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/console/apipolicy.go:1505), [egressfleet.go:270–293](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/console/egressfleet.go:270), [egress_names.go:139–147](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/host/egress_names.go:139), [egress_names.go:249–258](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/host/egress_names.go:249), [egress.go:986–1015](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/instancectl/egress.go:986).

   **Concrete fix:** gate new DNS-derived addresses when the published-address check cannot be performed, with an operator-visible reason. Supporting that case requires an authorized checking path or inventory delivery before opening those addresses; it does not require granting fleet boxes direct bucket access.

   **Fault family:** every newly opened DNS-derived address must meet the fleet-isolation check applied to an address grant.

2. **P1 — Failure retention: an incomplete answer can evict working addresses through the cap.**  
   **Carried forward: Astra P1-3. Design §4; brief item 4.**

   An AAAA failure produces `Answer{Incomplete:true}` with a nil error. `Cache.apply` still inserts the successful A answer, prioritizes its addresses, truncates the held set to eight, and clears failure state. `Incomplete` skips only linger expiry; it does not prevent cap-driven removals.

   **Failure scenario:** a successful answer establishes one IPv4 and seven IPv6 addresses. The next A answer contains eight IPv4 addresses while AAAA returns SERVFAIL. The eight IPv4 addresses occupy the entire cap, immediately removing every working IPv6 address despite that family’s failed lookup. The name is reported successful. The existing incomplete-answer test uses two unchanged addresses and never reaches the cap.

   **Evidence:** [lookup.go:125–153](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/egressname/lookup.go:125), [cache.go:247–270](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/egressname/cache.go:247), [cache.go:317–339](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/egressname/cache.go:317), [cache_test.go:428–440](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/egressname/cache_test.go:428).

   **Concrete fix:** enforce the design’s incomplete-answer rule before changing the held set: preserve last-good safe addresses and record the lookup failure/backoff. Add a guard test combining partial-family failure with a full cap and changed A addresses.

   **Fault family:** lookup failure must not become an implicit revoke.

3. **P2 — Restart linger: only the first row seeds a shared name.**  
   **Carried forward: Astra P2-5. Design §4; brief item 4.**

   `egressNames.seed` visits every row, but `Cache.Seed` returns once the name exists. Consequently, later rows contribute none of their held addresses.

   **Failure scenario:** after restart, alphabetically first row `a` holds `cache.example.com=` while row `b` holds `cache.example.com=10.0.3.17`. This can occur when a new copy was minted before the restart. Row `a` seeds an empty entry; row `b` is ignored. A first successful answer of `10.0.4.9` immediately replaces row `b`’s old address, without the promised five-minute linger. Different populated tokens have the same problem.

   **Evidence:** [egress_names.go:207–215](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/host/egress_names.go:207), [cache.go:290–312](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/egressname/cache.go:290), [egress_names.go:267–275](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/host/egress_names.go:267). Registry listing orders rows by host: [registry.go:1231](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/registry/registry.go:1231).

   **Concrete fix:** collect and validate the union of row-held addresses for each name before its initial seed, preserving the cap rules. Test both row orders, including an empty token followed by a populated token.

   **Fault family:** address rotation must preserve the promised draining interval across restart.

No additional P3 findings. Existing P3 follow-ups remain follow-ups.

The fleet-isolation and failure-retention families remain outstanding in consecutive rounds. **Stopping rule 2 applies before another fix cycle:** the choices are to gate the unsupported case, cut the feature producing it, or enforce the invariant in one place with guard tests. I recommend gating unchecked resolution and centralizing incomplete-answer retention.

Census decisions below concern the recorded authority/read boundaries; approvals do not waive functional findings.

| Census unit | Verdict and verified evidence |
|---|---|
| `runAgent` | **APPROVE** — agent-side loop wiring; existing authority retained. [agent.go:645–656](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/host/agent.go:645). |
| `Registry.SetPolicy` | **APPROVE** — dispatches name-bearing writes through the bounded CAS loop; ordinary writes retain their guard. [registry.go:2657–2678](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/registry/registry.go:2657). |
| `egressStatusProbe` | **APPROVE** — status projection; tenant attribution checks retained. [egress_status.go:61–104](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/host/egress_status.go:61). |
| `policyPass.forRow` | **APPROVE** — existing-column merge; expiry fallback remains restrictive. [apppolicy_reconcile.go:240–260](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/provision/apppolicy_reconcile.go:240). |
| `swapImport` | **APPROVE** — preserves same-name tokens; ownership predicates and transactional stale-row refusal remain. [seedswap.go:192–199](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/provision/seedswap.go:192), [seedswap.go:75–102](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/provision/seedswap.go:75), [importjournal.go:323–347](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/registry/importjournal.go:323). |
| `Resolver.servers` | **APPROVE** — configuration-file read remains agent-only; accepted-legacy disposition fits. [lookup.go:105–122](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/egressname/lookup.go:105). |
| `exchange` | **APPROVE** — bounded, deadline-limited DNS connection reads in the agent. [lookup.go:327–365](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/egressname/lookup.go:327). |
| `egressNames.pass` | **REJECT** — writes DNS-derived grants without the required published-fleet-address check; finding 1. [egress_names.go:175–201](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/host/egress_names.go:175), [egress_names.go:236–262](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/host/egress_names.go:236). |
| `egressNames.seed` | **APPROVE** — agent-owned row reads into memory; disposition fits. Functional defect remains in finding 3. [egress_names.go:207–218](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/host/egress_names.go:207). |
| `egressNames.tick` | **APPROVE** — agent registry listing and scheduling. [egress_names.go:152–170](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/host/egress_names.go:152). |
| `nameRow` | **APPROVE** — pure classification; demo and sidecar exclusions retained. [egress_names.go:284–294](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/host/egress_names.go:284). |
| `rowNames` | **APPROVE** — pure collection with stored-name validation. [egress_names.go:297–310](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/host/egress_names.go:297). |
| `rowEgressNames` | **APPROVE** — status-only projection. [egress_status.go:125–145](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/host/egress_status.go:125). |
| `Registry.SetEgressAllowIf` | **APPROVE** — conditional existing-column update; forward rows excluded. [registry.go:2718–2729](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/registry/registry.go:2718). |
| `Registry.setPolicyMergingNames` | **APPROVE** — current-column read and guarded update; no new root authority. [registry.go:2687–2708](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/registry/registry.go:2687). |
| `Registry.dispatchRemoteMore` | **APPROVE** — dispatches the same operation; read-only worker still refuses writes. [remote_dispatch.go:547–556](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/registry/remote_dispatch.go:547), [remote.go:295–304](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/registry/remote.go:295). |
| Registry schema field inventory | **APPROVE** — `ExpectEgressAllow` is a request field; no database-column change. [remote_dispatch.go:121–127](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/registry/remote_dispatch.go:121). |

| Re-pinned envelope | Verdict and verified evidence |
|---|---|
| `.` | **APPROVE** — CLI normalization and reporting add no root reads. [apps_policy.go:245–295](/home/paulca/amadan.net/carlos/egress-dns-1732/apps_policy.go:245), [apps_policy.go:468–481](/home/paulca/amadan.net/carlos/egress-dns-1732/apps_policy.go:468), [apps_policy.go:558–574](/home/paulca/amadan.net/carlos/egress-dns-1732/apps_policy.go:558), [instances_cli.go:520–641](/home/paulca/amadan.net/carlos/egress-dns-1732/instances_cli.go:520), [apps_swap.go:28](/home/paulca/amadan.net/carlos/egress-dns-1732/apps_swap.go:28). |
| `internal/apppolicy` | **APPROVE** — additive field, combined entry limit, name validation and demo refusal. [apppolicy.go:66–175](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/apppolicy/apppolicy.go:66), [apppolicy.go:196–205](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/apppolicy/apppolicy.go:196). |
| `internal/egressaddr` | **APPROVE** — pure parsing, normalization and merging; no new reads. [names.go:48–246](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/egressaddr/names.go:48). |
| `internal/egressname` | **APPROVE** — new external reads remain agent-only; root independently validates output. Functional findings 2–3 remain. [lookup.go:79–365](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/egressname/lookup.go:79), [cache.go:143–353](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/egressname/cache.go:143). |
| `internal/host` | **REJECT** — unchecked resolution weakens fleet isolation; finding 1. [egress_names.go:114–278](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/host/egress_names.go:114). |
| `internal/instancectl` | **APPROVE** — ordinary-entry cap restored; repeated names aggregated; address-class, local-address and total caps retained. [egress.go:978–1074](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/instancectl/egress.go:978). |
| `internal/provision` | **APPROVE** — policy authority, expiry refusals and import transaction guards retained. [apppolicy_reconcile.go:240–260](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/provision/apppolicy_reconcile.go:240), [seedswap.go:163–262](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/provision/seedswap.go:163). |
| `internal/registry` | **APPROVE** — existing-column CAS operations preserve forward-row and read-only-worker boundaries. [registry.go:2657–2729](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/registry/registry.go:2657), [remote_dispatch.go:547–556](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/registry/remote_dispatch.go:547). |
| `internal/release` | **APPROVE** — version-floor declaration only. [layoutintent.go:261–267](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/release/layoutintent.go:261). |
| `internal/status` | **APPROVE** — additive reporting fields; no root decision or read. [snapshot.go:328–350](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/status/snapshot.go:328). |

**NOT READY**