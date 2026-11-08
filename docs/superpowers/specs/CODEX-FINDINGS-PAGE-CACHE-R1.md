Reviewed commit `82e62c099a7715f76bd4e8bd24cb62eda717307f`, round 1 of 3, against the merged authorities. No files changed, subagents spawned, or tests run.

1. **P1 — §6: the clear fence ends before publication.**

   **Problem and evidence:** The design checks whether a clear happened before the response arrived, then permits storage ([design:274](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/specs/2026-11-08-edge-page-cache-design.md:274)). Arrival and publication are separate: the existing disk store compresses, syncs and renames files before indexing the entry ([fill.go:474](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/assetcache/fill.go:474)). The existing purge code explicitly documents this resurrection race ([purge_header.go:266](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/edge/purge_header.go:266)).

   **Failure scenario:** A response arrives at sequence 0 and passes the check. A clear increments the sequence to 1 and removes existing entries. The pending response then commits. Its epoch still matches, so §6 permits subsequent home hits, potentially for a year.

   **Fix:** Make publication conditional on the captured epoch and sequence still being current, atomically with respect to clearing. Include single-flight waiter delivery in the same validity rules. Checking immediately before an independently synchronized `Commit` is insufficient.

   **Fault family:** I1 — a clear must fence pending publications.

2. **P1 — §§2, 6, 8.3 and 9: an old HA holder can answer the fallback from its cache.**

   **Problem and evidence:** The design assumes non-holders forward before caching, but verified hops and door calls explicitly bypass `frontForwardHA` ([forwardha.go:175](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/edge/forwardha.go:175)). The proposed home-hit predicate checks expiry and epoch, without checking current serving authority ([design:270](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/specs/2026-11-08-edge-page-cache-design.md:270)). Starting a new epoch is specified on acquisition, not on losing authority.

   **Failure scenario:** A retains a page after B becomes holder. B clears the page. A far edge still routes to A; its page lease expires or is refused, so §8.3 sends a plain backhaul. That verified hop bypasses HA forwarding at A and reaches A’s page hit before the activator. A returns the old page after B’s clear plus L.

   **Fix:** Require current serving authority for every home hit, fill acknowledgement and lease grant, including ordinary backhaul and door paths. Retire the old authority’s cache eligibility when ownership ends. Specify how this works while the app sleeps, without introducing bucket polling.

   **Fault family:** I1 — cached responses must not bypass ownership fencing.

3. **P1 — §§4.1, 5.1 and 6: the privacy guarantee does not close the LRU path.**

   **Problem and evidence:** The design promises cookie/authorization bypass while retaining today’s unmarked-response behaviour and putting page lookup before the LRU ([design:138](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/specs/2026-11-08-edge-page-cache-design.md:138), [design:205](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/specs/2026-11-08-edge-page-cache-design.md:205)). Today’s LRU lookup checks neither credential type ([edge.go:2673](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/edge/edge.go:2673)); storage ignores request cookies and allows authorization when the response says `public` ([edge.go:2914](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/edge/edge.go:2914)).

   **Failure scenario:** A cookie-bearing request bypasses the page store and follows the existing pipeline. Its personalized 200, with positive shared lifetime and no `Set-Cookie` or `Vary: Cookie`, enters the LRU. A later anonymous page-store miss receives that response. A marked response rejected by page admission also needs an explicit prohibition against falling into this path.

   **Fix:** Define bypass across both caches for the protected request classes. Explicitly prohibit marked responses from falling back to LRU storage, including when page admission fails. Resolve the compatibility promise for unmarked responses and existing LRU entries.

   **Fault family:** I2 — page-cache rejection must not expose a second shared-cache path.

4. **P1 — §§5.1, 7 and 8.3: leases can keep a password-protected page publicly readable.**

   **Problem and evidence:** Page eligibility excludes `ImportGate`, but not `Route.Gate`. Lease permission checks list the instance switch, lapse, throttle and whether the home serves the app ([design:210](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/specs/2026-11-08-edge-page-cache-design.md:210), [design:363](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/specs/2026-11-08-edge-page-cache-design.md:363)). The existing asset policy explicitly refuses password gates and hosts with path-routing rows ([assetpolicy.go:299](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/host/assetpolicy.go:299)). Ordinary requests enforce the password gate before cache lookup ([edge.go:2499](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/edge/edge.go:2499)).

   **Failure scenario:** A public page warms a far cache. The operator enables its password gate. Ownership and home remain unchanged, and the listed lease checks still allow serving. Anonymous far hits continue bypassing the gate, even through renewed leases.

   **Fix:** Derive lease host eligibility from an explicit route-policy predicate. For v1, refuse password-gated hosts and path-routed hosts unless their protection can be represented safely. Policy changes must revoke eligibility for retained entries as well as prevent new fills.

   **Fault family:** Access control — far hits must enforce the protections of the resolved route.

5. **P2 — §7 steps 3–4: an unrelated clear prevents refilling an unchanged page.**

   **Problem and evidence:** The acknowledgement carries the sequence **at render**, and far storage requires equality with the lease’s **current** sequence ([design:299](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/specs/2026-11-08-edge-page-cache-design.md:299)). Every clear increments that app-wide sequence, regardless of target ([design:323](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/specs/2026-11-08-edge-page-cache-design.md:323)).

   **Failure scenario:** `/about` is cached at sequence 0. Clearing `/news` advances the app to 1 but correctly retains `/about`. A new far reader fills `/about` from the home’s retained entry. Its acknowledgement says 0, its lease says 1, and it cannot store the page. Repeated requests keep backhauling until that otherwise-valid home entry expires or is removed.

   **Fix:** Distinguish render sequence from a sequence through which the home has validated the entry. A retained entry may be acknowledged against the current clear state only after an atomic validity check. Preserve its original expiry.

   **Fault family:** Clear sequencing — selective invalidation must preserve refillability of unaffected entries.

6. **P2 — §§7–8: the control-message authentication and replay contract is incomplete.**

   **Problem and evidence:** The fill acknowledgement’s listed claims omit binding to its initiating assertion; lease request/response bindings and replay rules are unspecified ([design:293](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/specs/2026-11-08-edge-page-cache-design.md:293), [design:359](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/docs/superpowers/specs/2026-11-08-edge-page-cache-design.md:359)). Existing asset acknowledgements explicitly MAC the originating assertion ([assetfill.go:120](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/edge/assetfill.go:120)). Burst notices additionally enforce bounded reads, receiver-bound authentication, replay rejection and acceptance limits ([burst_notice.go:503](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/edge/burst_notice.go:503)). Ordinary hop authentication binds only host and timestamp.

   **Failure scenario:** An implementation following only the listed acknowledgement fields cannot cryptographically distinguish acknowledgements for different URLs with otherwise matching claims. Likewise, accepting an old lease answer against a new renewal’s send time would invalidate the freshness proof. A bounded sender queue does not bound receiver work or subscription state.

   **Fix:** Specify request-bound acknowledgements and lease answers, authenticated scope and peer identity, duplicate/out-of-order handling, receiver size/time limits, and bounded subscription state. Define inherited asset/burst protections explicitly; leave numerical tuning to the builder.

   **Fault family:** Mesh trust — authenticated messages must authorize one bounded, correctly scoped operation.

No P3 findings.

**Builder questions, ranked**

1. **HA authority while sleeping:** Who may grant page leases after hibernation releases the serving lease? The current stop path releases it ([activator.go:5253](/home/paulca/amadan.net/carlos/platform-design-edge-page-cache/internal/activator/activator.go:5253)). This needs a defined answer that preserves both no-wake caching and the ownership fence.

2. **Cookie-policy scope and lifetime:** Is `ignore-cookies` one host-wide policy or a property of each cached representation? Entries record individual lists, while far boxes learn one list per host. What resolves conflicting declarations, and what invalidates learned lists on clears, releases, owner changes and epoch changes? A stale or broader list must not authorize a different entry.

3. **Instance switches versus app-wide leases:** If two instances of one app share a home and only one has page caching disabled, which hosts remain allowed? The record switch is per instance, but the lease has one app-wide permission and §10 describes dropping the app’s entries. Define whether permission is per host/instance or disabling one deliberately disables all.

**NOT READY**