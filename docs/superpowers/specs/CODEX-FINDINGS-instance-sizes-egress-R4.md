R1-1: **RESOLVED** — Populated-slice skips and resize serialization remain.

R1-2: **RESOLVED** — Growth updates generation limits and captured tier from read-back.

R1-3: **RESOLVED** — Requested memory reductions now wait for an empty slice.

R1-4: **RESOLVED** — Failed writes are retried against read-back.

R1-5: **PARTLY (P1)** — Incomplete reads clear allows, but missing publishers and stale completeness verdicts remain; findings 1–2 below.

R1-6: **RESOLVED** — All claim validators use the shared size table.

R1-7: **RESOLVED** — Separate policy storage protects against older manifest writers.

R1-8: **RESOLVED** — The declined finding matches the retained size trust model.

R1-9: **RESOLVED** — `HighOf` remains authoritative.

R2-1: **RESOLVED** — Deferring memory reductions removes the below-incumbent sidecar squeeze.

R2-2: **RESOLVED** — Address and memory-total publication no longer depend on region HA.

R2-3: **RESOLVED** — Overrides are bound to `CreatedAt`.

R3-1: **RESOLVED** — A pending reduction no longer restores the parent below the incumbent’s size.

R3-2: **PARTLY (P1)** — Read failures and retained retired files are addressed, but completeness no longer detects missing reports; finding 1.

R3-3: **RESOLVED** — Policy and inventory reads through the fleet door are explicitly required.

1. **P1 — The new inventory can declare completeness while entire boxes are missing.** [§4.2:178](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-egress-sizes-328-329/docs/superpowers/specs/2026-10-21-instance-sizes-and-egress-design.md:178) checks only files present under `control/edges/`. Fleet boxes explicitly skip that publisher ([edgesfile.go:803](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-egress-sizes-328-329/internal/host/edgesfile.go:803)), and the store door forbids their writes to that prefix ([storedoor.go:529](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-egress-sizes-328-329/internal/edge/storedoor.go:529)). Adding read permissions does not supply their missing addresses. A platform box whose first publication fails is also invisible; the existing join specifically detects this case ([snapshot.go:173](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-egress-sizes-328-329/internal/edgesfile/snapshot.go:173)). Consequently, another box’s private address can pass validation with inventory marked complete. **Smallest fix:** require reports from an independently known set of boxes, without liveness expiry, and specify authenticated address publication for bucketless fleet boxes. Missing reports must make the inventory incomplete.

2. **P1 — Cached completeness can keep unsafe allows open indefinitely.** [§4.2:208](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-egress-sizes-328-329/docs/superpowers/specs/2026-10-21-instance-sizes-and-egress-design.md:208) introduces a stored aggregate refreshed on edges-file changes, but gives its `complete: true` verdict no validity deadline. Boxes publish edges files directly ([edgesfile.go:674](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-egress-sizes-328-329/internal/host/edgesfile.go:674)); the store door independently returns stored objects ([storedoor.go:158](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-egress-sizes-328-329/internal/edge/storedoor.go:158)). If aggregation stops or cannot persist its result, root can repeatedly read the old aggregate successfully after another box acquires an allowed address. Neither a read error nor `complete: false` occurs. The agent-converged registry verdict in [§4.3:239](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-egress-sizes-328-329/docs/superpowers/specs/2026-10-21-instance-sizes-and-egress-design.md:239) has the same problem when convergence stops. **Smallest fix:** compute completeness from current sources on each request, or periodically renew a bounded validity deadline that root checks independently. Expired verification must clear allows while retaining known address exclusions.

REJECT