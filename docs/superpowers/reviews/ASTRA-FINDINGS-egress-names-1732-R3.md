# Astra review, egress names (#1732), round 3

Reviewer: Astra (codex exec -m gpt-6-astra, effort high, read-only), brief CODEX-REVIEW-BRIEF-egress-names-1732-R3.md, range 8929f4922..3af67ef42. Final answer verbatim below.

Round 2 finding 1 — **resolved by ruling**: A3’s operator-only condition is implemented.
Round 2 finding 2 — **partly**: the new helper fixes ordinary incomplete answers, but an all-refused answer bypasses it.
Round 2 finding 3 — **resolved**: restart seeding collects every row’s addresses before applying the per-name cap.

Reviewed `8929f4922592b9fd0b33ba8b14097d025a1a7725..3af67ef420aed8cbc24bf1342b65cfecc8e2187b`. No files changed.

**P1 — An incomplete answer with no usable addresses can corrupt the held set and cause a later incomplete answer to revoke access.**

**Fault family:** failure retention — lookup failure must not become an implicit revoke.

The `len(current) == 0` branch runs before the new `Incomplete` dispatch. It rebuilds `e.held` from **all** of `e.gone`, without a cap. Complete answers cap `e.held` but retain discarded addresses in `gone`. The new helper then trusts this oversized `e.held`: its cap prevents additions but does not bound the addresses it inherits.

A concrete sequence, with lookups one minute apart:

| Answer | Result |
|---|---|
| Complete: `10.0.3.1` | Holds that address. |
| Complete: `fd00::1` through `fd00::8` | Holds eight IPv6 addresses. The displaced IPv4 address remains in `gone`. |
| Incomplete: public A answer `8.8.8.8`, AAAA fails | No usable addresses. The early branch restores **nine** entries to `e.held`: eight IPv6 addresses followed by the old IPv4 address. |
| Incomplete: A answers `10.0.3.1`, AAAA fails again | The helper preserves all nine and sorts them. IPv4 moves first; root takes the first eight and **closes `fd00::8`**. |

None of the previously held IPv6 addresses became forbidden. This violates ruling B and also bypasses the intended removal of cap-discarded entries from `gone`.

Evidence:

- Uncapped early return before incomplete handling: [cache.go:243](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/egressname/cache.go:243).
- Complete answers truncate only `held`: [cache.go:266](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/egressname/cache.go:266).
- Helper inherits every held entry and subsequently sorts: [cache.go:290](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/egressname/cache.go:290).
- Token serialization preserves that order: [egress_names.go:284](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/host/egress_names.go:284).
- Root truncates before processing addresses: [egress.go:1057](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/instancectl/egress.go:1057).

**Concrete correction, subject to the stopping rule:** failure handling must preserve the existing held set, filtered only by current refusals, rather than reconstruct it from `gone`. Route incomplete answers with zero usable addresses through the same retention invariant; preserve pending state where appropriate. Add the sequence above as a guard, checking both the cache cap and root’s effective address set.

**This is a new P1 manifestation in the existing failure-retention family. The author must stop and report rather than start another fix cycle.** There is one remaining cause: retention is still enforced through two paths. Refusing incomplete answers before any address-set mutation would remove this failure path; cutting additions from incomplete answers alone would not fix the early-return bypass. No new fleet-isolation P1 was found.

A3 holds across the inspected signing paths. The policy PUT supplies the authenticated caller to the grant check; only newly added names trigger it. Non-listed callers require a successful OPS-owner role read. Listed system operators remain independently authorized, matching `apiSystemRoller`. Demo clears names; process-size and re-sign paths preserve verified policy names; seed/import does not introduce policy names. Evidence: [apipolicy.go:638](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/console/apipolicy.go:638), [egressfleet.go:213](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/console/egressfleet.go:213), [demo_policy.go:55](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/console/demo_policy.go:55), [apiprocesssize.go:733](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/console/apiprocesssize.go:733).

The tests cover the principal fixes, but miss the P1 sequence. By source comparison, the two incomplete-cap tests would fail on round 2; `TestCacheIncompleteFirstAnswerKeepsTheSeed` would already pass. The union test catches empty-first and differing-address rows, but does not exercise a union exceeding eight. The operator test pins grant/keep/drop behavior but does not simulate a failed role read. The lookup assertion pins a nonnil `Missing`. Complete-answer behavior remains unchanged.

Census approvals below concern read boundaries and dispositions; they do not waive the functional P1. Unchanged round 2 approvals carry forward. **`egressNames.pass` and the `internal/host` envelope now pass under A3.**

| Census unit | Verdict | Evidence and basis |
|---|---|---|
| `runAgent` | APPROVE | Existing agent authority; loop wiring only. [agent.go:650](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/host/agent.go:650) |
| `Registry.SetPolicy` | APPROVE | Existing-column write; name-bearing updates use CAS. [registry.go:2657](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/registry/registry.go:2657) |
| `egressStatusProbe` | APPROVE | Reporting reads; attribution checks retained. [egress_status.go:61](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/host/egress_status.go:61) |
| `policyPass.forRow` | APPROVE | Existing-column merge; expiry refusal retained. [apppolicy_reconcile.go:240](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/provision/apppolicy_reconcile.go:240) |
| `swapImport` | APPROVE | Same-name merge under existing import guards. [seedswap.go:192](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/provision/seedswap.go:192) |
| `Resolver.servers` | APPROVE | Agent-side resolver configuration read. [lookup.go:107](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/egressname/lookup.go:107) |
| `exchange` | APPROVE | Bounded DNS reads with deadlines, outside root. [lookup.go:333](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/egressname/lookup.go:333) |
| `egressNames.pass` | APPROVE under A3 | Existing-column CAS; fleet limitation expressly ruled. [egress_names.go:175](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/host/egress_names.go:175) |
| `egressNames.seed` | APPROVE | Union of existing row addresses; agent memory only. [egress_names.go:207](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/host/egress_names.go:207) |
| `egressNames.tick` | APPROVE | Agent registry listing and scheduling. [egress_names.go:152](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/host/egress_names.go:152) |
| `nameRow` | APPROVE | Classification retains demo/sidecar exclusions. [egress_names.go:301](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/host/egress_names.go:301) |
| `rowNames` | APPROVE | Pure collection with stored-name validation. [egress_names.go:314](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/host/egress_names.go:314) |
| `rowEgressNames` | APPROVE | Status projection only. [egress_status.go:125](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/host/egress_status.go:125) |
| `Registry.SetEgressAllowIf` | APPROVE | Conditional update; forward rows excluded. [registry.go:2718](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/registry/registry.go:2718) |
| `Registry.setPolicyMergingNames` | APPROVE | Bounded CAS over the existing column. [registry.go:2687](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/registry/registry.go:2687) |
| `Registry.dispatchRemoteMore` | APPROVE | Same operation; read-only worker still refuses writes. [remote_dispatch.go:547](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/registry/remote_dispatch.go:547), [remote.go:295](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/registry/remote.go:295) |
| Registry schema field inventory | APPROVE | Request field only; no database-column change. [remote_dispatch.go:123](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/registry/remote_dispatch.go:123) |

| Re-pinned envelope | Verdict | Evidence and basis |
|---|---|---|
| `.` | APPROVE | CLI normalization/reporting; no new root reads. [apps_policy.go:270](/home/paulca/amadan.net/carlos/egress-dns-1732/apps_policy.go:270) |
| `internal/apppolicy` | APPROVE | Additive field, entry cap, name validation, demo refusal. [apppolicy.go:106](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/apppolicy/apppolicy.go:106) |
| `internal/egressaddr` | APPROVE | Pure normalization and token handling. [names.go:155](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/egressaddr/names.go:155) |
| `internal/egressname` | APPROVE | Agent-only reads; root independently checks addresses and caps. Functional P1 remains. [cache.go:210](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/egressname/cache.go:210) |
| `internal/host` | APPROVE under A3 | Fleet limitation ruled; union seeding adds no root authority. [egress_names.go:207](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/host/egress_names.go:207), [egress_names.go:253](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/host/egress_names.go:253) |
| `internal/instancectl` | APPROVE | Root’s address, local-address and cap checks retained. [egress.go:978](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/instancectl/egress.go:978) |
| `internal/provision` | APPROVE | Policy, expiry and import guards retained. [apppolicy_reconcile.go:240](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/provision/apppolicy_reconcile.go:240) |
| `internal/registry` | APPROVE | Existing-column CAS; write boundaries retained. [registry.go:2687](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/registry/registry.go:2687) |
| `internal/release` | APPROVE | Version-floor declaration only. [layoutintent.go:261](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/release/layoutintent.go:261) |
| `internal/status` | APPROVE | Additive reporting fields. [snapshot.go:328](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/status/snapshot.go:328) |

Targeted tests could not start: the read-only sandbox blocked Go’s work directory, and the outside-sandbox retry was rejected with “approval request failed.” Findings and test comparisons are source-based.

**NOT READY**