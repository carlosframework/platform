R1-1: **RESOLVED** — Populated-slice skips remain; resizing waits for swap completion.

R1-2: **RESOLVED** — Captured `Gen.Tier` follows read-back, and partial changes block swaps until settled.

R1-3: **PARTLY (P1)** — The old-sidecar case is addressed; commands remain exposed to a lowering restore. See new finding 1.

R1-4: **RESOLVED** — Startup reconciliation and periodic read-back retries cover failed revocations.

R1-5: **PARTLY (P1)** — Expiry no longer removes exclusions, but [§4.2:184](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-egress-sizes-328-329/docs/superpowers/specs/2026-10-21-instance-sizes-and-egress-design.md:184) explicitly retains previously checked allows during incomplete reads. If another box subsequently acquires an allowed address and its edges file cannot be read, that address stays open indefinitely. A past complete read cannot establish current safety. **Smallest fix:** clear effective app allows when inventory completeness cannot be established, retain known exclusions, and report the refusal until completeness returns.

R1-6: **RESOLVED** — All three claim validators and complete-launch tests are explicitly included.

R1-7: **RESOLVED** — Separate policy storage prevents older manifest writers from erasing it.

R1-8: **RESOLVED** — The declined finding matches the explicitly retained size trust model.

R1-9: **RESOLVED** — `HighOf` remains authoritative.

R2-1: **RESOLVED** — Lowering restores now require proof that the old sidecar and its descendants stopped.

R2-2: **RESOLVED** — Address changes and memory totals publish independently of region HA.

R2-3: **RESOLVED** — Overrides are bound to the instance record’s `CreatedAt`.

1. **P1 — The shrinking-swap proof still omits command units.** Commands share the host slice and have no separate memory cap ([carlos-instance-cmd@.service:30](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-egress-sizes-328-329/internal/host/units/carlos-instance-cmd@.service:30)). Retiring-generation commands are stopped asynchronously, without joining their termination before parent restoration ([cmd.go:377](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-egress-sizes-328-329/internal/activator/cmd.go:377)). Furthermore, command admission waits only for a spawning successor, so a new command can start after the switch while retirement still holds the overlap allowance ([cmd.go:336](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-egress-sizes-328-329/internal/activator/cmd.go:336)). Its start preserves that raised limit ([instancectl/cmd.go:78](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-egress-sizes-328-329/internal/instancectl/cmd.go:78)). During an `xlarge` → `small` swap, such a command can hold more than 256 MiB when the parent shrinks, allowing the resize to trigger OOM killing. [Kernel documentation](https://docs.kernel.org/admin-guide/cgroup-v2.html). **Smallest fix:** require retiring commands and descendants to be proven stopped, and hold new command starts until the smaller parent limit is successfully restored; preserve both requirements across restore retries.

2. **P2 — `BoxesComplete` does not provide the inventory guarantee claimed in §4.2.** Unreadable edges files set `Snapshot.Complete=false` separately ([snapshot.go:233](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-egress-sizes-328-329/internal/edgesfile/snapshot.go:233)); missing counterparts are checked only for **fresh** status snapshots ([snapshot.go:173](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-egress-sizes-328-329/internal/edgesfile/snapshot.go:173)). Thus `BoxesComplete` can remain true with an unreadable edges file and stale status. Conversely, status objects older than 24 hours disappear from the listing ([fleet.go:268](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-egress-sizes-328-329/internal/status/fleet.go:268)), making a deliberately retained retired-box edges file fail the reverse join and block unrelated grants. **Smallest fix:** specify an inventory completeness check independent of liveness and the status listing horizon, checking every edges read and preserving retired-box exclusions.

3. **P2 — Fleet boxes using the store API cannot read the new policy.** Bucketless fleet boxes obtain their deployment store through `openFleetDoorStore` ([agent.go:4366](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-egress-sizes-328-329/internal/host/agent.go:4366)). Its read ACL excludes `control/app-policy/<sqid>/<app>.json` ([storedoor.go:431](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-egress-sizes-328-329/internal/edge/storedoor.go:431)), and the client treats the resulting 404 as an absent object ([fleetapi.go:127](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-egress-sizes-328-329/internal/fleetapi/fleetapi.go:127)). These instances therefore silently retain build-default sizes and receive no allow. The required edges-prefix listing is also refused. **Smallest fix:** specify account-scoped policy reads and an authorized inventory transport through the fleet API, with tests proving policy delivery while policy writes remain forbidden.

REJECT