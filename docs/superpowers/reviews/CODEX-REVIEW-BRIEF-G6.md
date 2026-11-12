# Review brief: G6 design (three short specs), round N

You are an independent reviewer (GPT-6 Astra). Read cold; the repo is checked out at the commit named in the prompt.

Specs under review (all on branch design-g6):
1. docs/superpowers/specs/2026-11-11-g6-us-capacity-design.md (capacity card for the flagship US HA group)
2. docs/superpowers/specs/2026-11-11-g6-write-fence-design.md (F-C minimal write fence)
3. docs/superpowers/specs/2026-11-11-g6-pool-path-design.md (per-account allowlist + born-HA app create option)

Parent spec: docs/superpowers/specs/2026-10-26-region-ha-without-claims-design.md (RHA). Roll verb: docs/superpowers/specs/2026-11-09-group-roll-verb-design.md. Runbook: docs/region-ha-runbook.md.

Fixed rulings (do NOT re-argue; report only mechanisms that fail to honour them):
- First customer app = a FRESH create in pool "ha" on flagship US; no migration of existing instances.
- F-C: a holder whose replica sync fails for about 30 s stops serving (503 + Retry-After) and releases UNCLEAN. Late flush, storage fencing, batched/daily classes in the pool are deferred.
- Pool creates sit behind a per-account allowlist.
- A resize adds a member first; counted applies (re-pin, pin-back, box_count with no instance change) have standing approval; first-of-kind applies need a GO.
- User-facing strings are DRAFTS for Paul's copy review; do not review wording style, only factual accuracy against the code and specs.

What to check:
- Every code citation (file:line, function names) against the tree. Litestream is github.com/benbjohnson/litestream v0.5.14 in the Go module cache (go env GOMODCACHE).
- Fence: is the trip condition (pending = DB.Pos().TXID > highest non-zero Replica.Pos().TXID seen; age = now - max(LastSuccessfulSyncAt, start) > 30 s; checked every 5 s) correct and is the stated loss bound (~35 s of acknowledged writes) true? Can it fail to trip (e.g., positions, WAL checkpoints, snapshot/compaction resetting TXIDs, restore at wake), or trip spuriously? Does latching via renewer.loseLocked actually give immediate 503 + unclean marker + owed retry through existing paths? Does the Lost() watcher race the existing stop paths? Is restricting to stream class enforceable as stated?
- Capacity: arithmetic, the rule, and whether the apply sequence is executable with the verb and module as written (min=max=desired=box_count; remove's two-member rule).
- Pool path: does the allowlist gate cover every door that can create a record in a scoped HA pool (including paths the spec does not list: seeds, demo claim seed/target, moves, sidecars, domain attach, app region set, manifest updates)? Is the app-create-plus-manifest write coherent with how manifests and the enable door work today? Any way an unlisted account lands a record in the pool?
- Cross-spec consistency and anything that would make the exit tests unable to pass or unable to fail.

Output format: a findings file. For each finding: ID (G6-<round>.<n>), severity P1 (blocks build: wrong mechanism, unsafe, or exit test cannot work) / P2 (must fix in text before build) / P3 (minor), spec + section, the claim, the evidence (file:line), and a concrete fix. Then a verdict line: READY, READY AFTER FIXES, or NOT READY. Be concise; no praise; at most 15 findings, most severe first. If a prior findings file is named in the prompt, begin with a disposition table for its findings (fixed / not fixed / partly), then only NEW findings.
