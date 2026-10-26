R1-1: **RESOLVED** — Populated-slice skips and resize serialization remain.  
R1-2: **RESOLVED** — Growth updates generation limits and captured tier.  
R1-3: **RESOLVED** — Requested memory reductions require an empty slice.  
R1-4: **RESOLVED** — Failed writes are retried against read-back.  
R1-5: **RESOLVED** — Superseded by ruling 8.  
R1-6: **RESOLVED** — All claim validators use the shared size table.  
R1-7: **RESOLVED** — Separate storage protects policy from older manifest writers.  
R1-8: **RESOLVED** — The declined finding matches the retained size trust model.  
R1-9: **RESOLVED** — `HighOf` remains authoritative.  
R2-1: **RESOLVED** — Memory reductions wait for an empty slice.  
R2-2: **RESOLVED** — Publication requirements cover region HA being off.  
R2-3: **RESOLVED** — Instance overrides are bound to `CreatedAt`.  
R3-1: **RESOLVED** — Pending reductions preserve the incumbent’s size through swaps.  
R3-2: **RESOLVED** — Superseded by ruling 8.  
R3-3: **RESOLVED** — Account-scoped policy reads through the fleet door are specified.  
R4-1: **RESOLVED** — Missing publishers are explicitly accepted and reported.  
R4-2: **RESOLVED** — Root no longer depends on cached fleet completeness.

R5-1: **PARTLY (P1)** — Upgraded purge/create paths are covered, but the [downgrade-only residual](docs/superpowers/specs/2026-10-21-instance-sizes-and-egress-design.md#L134) is factually too narrow. During the permitted mixed-version rollout, a new console can grant policy while an older console still handles an account owner’s purge and recreation. The older purge calls `release.PurgeApp` and frees the name ([ownership.go:514](internal/console/ownership.go#L514), [ownership.go:544](internal/console/ownership.go#L544)); its sweep excludes `control/app-policy/` ([trash.go:272](internal/release/trash.go#L272)). The older create path checks the app prefix and recreates the row without clearing policy ([server.go:4130](internal/console/server.go#L4130), [server.go:4193](internal/console/server.go#L4193)). The replacement therefore inherits the grant without any downgrade or new operator decision. **Smallest fix:** require every console capable of purge/create to be upgraded before policy grants are enabled, or bind policy to a verified app incarnation.

R5-2: **RESOLVED** — The anti-goal and tests now distinguish local-address removal from reporting another box’s later acquisition.

No new findings.

REJECT