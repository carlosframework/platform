R1-1: **RESOLVED** — Keeping populated-slice skips and serializing resizing with swaps addresses the reported overlap overwrite.

R1-2: **PARTLY (P1)** — Generation limits now grow, but §5.4 still omits updating the activator’s captured `Gen.Tier`. The next swap uses that cached value ([swap.go:498](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-egress-sizes-328-329/internal/activator/swap.go:498)). After growth from 512 MiB to 2 GiB, a 256 MiB successor could therefore “raise” the parent to only 768 MiB. Require captured-tier updates under the same serialization, including recovery from partial writes.

R1-3: **PARTLY (P1)** — The usage-sampling race is removed, but shrinking at the next generation still endangers the old sidecar; new finding 1 below.

R1-4: **RESOLVED** — Startup reconciliation and periodic read-back retries address failed revocation writes.

R1-5: **PARTLY (P1)** — §4.2 makes only the console fail closed on incomplete inventory. Root excludes addresses from **fresh** edges files only. An existing grant dropped because another box acquired its address becomes eligible again when that box’s file expires. Require root to fail closed on incomplete inventory and retain known box-address exclusions until their removal is verified.

R1-6: **RESOLVED** — §5.3 explicitly includes all three claim validators and complete-launch tests.

R1-7: **RESOLVED** — A separate policy object prevents older manifest writers from erasing policy. Lifecycle compatibility remains a separate issue below.

R1-8: **RESOLVED** — The declined finding matches the revised trust model and the existing agent-supplied tier mechanism.

R1-9: **RESOLVED** — Keeping `HighOf` authoritative preserves existing memory-high values.

1. **P1 — Next-generation shrinking lowers the limit beneath an old sidecar.** §5.4 permits applying a smaller parent after generation retirement. The swap calls `dropMember`, which restores the parent, **before** `replaceSidecar` ([swap.go:678](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-egress-sizes-328-329/internal/activator/swap.go:678)). That old sidecar shares the host slice ([carlos-instance-sidecar@.service:33](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-egress-sizes-328-329/internal/host/units/carlos-instance-sidecar@.service:33)); its termination is checked only during replacement ([activator.go:2928](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-egress-sizes-328-329/internal/activator/activator.go:2928)). A sidecar using more than the new cap can therefore trigger OOM killing when the parent shrinks. [Kernel memory-limit documentation](https://docs.kernel.org/admin-guide/cgroup-v2.html). **Smallest fix:** retain the overlap allowance until the old sidecar and its descendants are proven stopped; include that proof in restore retries.

2. **P2 — The inventory freshness and capacity requirements depend on optional region HA.** §4.2 requires edges files younger than 15 minutes, and §5.5 requires their memory totals. However, `headroomFor` returns nil without region HA ([headroom.go:10](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-egress-sizes-328-329/internal/host/headroom.go:10)), and timed publication skips unchanged files unless headroom exists ([edgesfile.go:665](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-egress-sizes-328-329/internal/host/edgesfile.go:665)). Adding an unchanged `addrs` field does not fix this: healthy single-box deployments eventually fail the freshness check and lack capacity evidence. **Smallest fix:** require periodic address-inventory publication and memory totals independently of region HA, with explicit handling of unreadable totals.

3. **P2 — Older-console deletion lets a replacement instance inherit the previous instance’s override.** §3 requires deleting `sizes[host]` during instance deletion, while §7 permits older consoles that never write the policy object. Their deletion path retires the instance record without touching that object ([apiinstances.go:2245](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-egress-sizes-328-329/internal/console/apiinstances.go:2245)). Recreating the hostname then matches the retained override under §5.2, violating the explicit no-inheritance requirement. **Smallest fix:** bind overrides to the instance’s creation identity and ignore mismatches; the record already carries `CreatedAt` ([provision.go:53](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-egress-sizes-328-329/internal/provision/provision.go:53)).

REJECT