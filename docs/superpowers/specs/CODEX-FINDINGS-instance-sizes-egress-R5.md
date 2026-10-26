R1-1: **RESOLVED** — Populated-slice skips and resize serialization remain.
R1-2: **RESOLVED** — Growth updates generation limits and captured tier.
R1-3: **RESOLVED** — Memory reductions require an empty slice.
R1-4: **RESOLVED** — Failed writes are retried against read-back.
R1-5: **RESOLVED** — Superseded by ruling 8.
R1-6: **RESOLVED** — All claim validators use the shared size table.
R1-7: **RESOLVED** — Separate storage protects policy from older manifest writers.
R1-8: **RESOLVED** — The declined finding matches the retained size trust model.
R1-9: **RESOLVED** — `HighOf` remains authoritative.
R2-1: **RESOLVED** — Memory reductions wait for an empty slice.
R2-2: **RESOLVED** — Publication changes explicitly cover region HA being off.
R2-3: **RESOLVED** — Instance overrides are bound to `CreatedAt`.
R3-1: **RESOLVED** — Pending reductions preserve the incumbent’s size through swaps.
R3-2: **RESOLVED** — Superseded by ruling 8.
R3-3: **RESOLVED** — Account-scoped policy reads through the fleet door are specified.
R4-1: **RESOLVED** — Missing publishers are explicitly accepted and reported under ruling 8.
R4-2: **RESOLVED** — Root no longer depends on cached fleet completeness.

1. **P1 — A replacement app inherits its predecessor’s operator policy.** [§3:106](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-egress-sizes-328-329/docs/superpowers/specs/2026-10-21-instance-sizes-and-egress-design.md:106) keys policy only by account and app name. Purge deletes the app prefix and explicitly listed auxiliary prefixes, leaving `control/app-policy/` untouched ([trash.go:272](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-egress-sizes-328-329/internal/release/trash.go:272), [trash.go:284](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-egress-sizes-328-329/internal/release/trash.go:284)). It then frees the name and revokes existing name-bound credentials so a replacement app starts clean ([store.go:1738](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-egress-sizes-328-329/internal/console/store.go:1738)). A non-operator account owner can recreate that name and inherit its old egress grant and default size without another operator decision. The instance `CreatedAt` check does not protect these app-wide fields. **Smallest fix:** bind the policy to a verified app incarnation, or require policy retirement before name reuse across manual purges, automatic purges and mixed-version consoles.

2. **P2 — A test still requires the enforcement ruling 8 removed.** [§11:534](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-egress-sizes-328-329/docs/superpowers/specs/2026-10-21-instance-sizes-and-egress-design.md:534) requires root to drop an address subsequently acquired by “a box.” [§4.2:195](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/instance-egress-sizes-328-329/docs/superpowers/specs/2026-10-21-instance-sizes-and-egress-design.md:195) instead requires an alert while retaining the allow. **Smallest fix:** distinguish local acquisition, which root drops, from acquisition by another box, which produces an alert and preserves the allow. Qualify §2’s blanket fleet-address anti-goal accordingly.

REJECT