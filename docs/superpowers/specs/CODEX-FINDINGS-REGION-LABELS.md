Reviewed the spec and brief at `7af0ff4e` against `origin/main` (`542ad2c1`) and `console-remote-instances` (`e448024d`, also checking its current tip). Code citations below refer to main unless stated otherwise. “Spec” means [2026-10-25-region-labels-design.md](/home/paulca/amadan.net/carlos/platform-member-moves/docs/superpowers/specs/2026-10-25-region-labels-design.md).

Round-one disposition:

| Earlier finding | Disposition |
|---|---|
| 13: wrong apps endpoint | Closed: `/list` objects are extended; `/api/cli/apps` stays unchanged. |
| 14: everywhere-serving records | Partial: fleet and pool boundaries remain missing. |
| 15: label request budget | Partial: existing eligibility reads are acknowledged, but new summaries lack a read-free data source. |
| 16: database-moving labels | Closed for labels: both endpoints are conditional, with the generic late-refusal fallback preserved. |
| 18: self-serve dependency | Closed: the named helpers and move surfaces can be implemented from main plus `console-remote-instances`. |
| 20: selection switch versus stored region | Closed: stored non-home values are retained regardless of the switch. |

1. **P2 — “Every region” ignores fleet and pool boundaries.**  
   **§3.3, [spec:85](/home/paulca/amadan.net/carlos/platform-member-moves/docs/superpowers/specs/2026-10-25-region-labels-design.md:85).** `everywhereClass` identifies a route shape; it does not establish unrestricted placement. [`internal/provision/reconcile.go:401`](/home/paulca/amadan.net/carlos/platform-member-moves/internal/provision/reconcile.go:401) checks the pool first and explicitly prevents cross-fleet widening. A static record in `fleet/private` therefore gets “every region” under this design despite being confined to that fleet. A named-pool static record can similarly serve only eligible pool boxes.  
   **Fix:** Apply fleet and pool scope before the everywhere label. Define the equivalent behavior for registry-only rows, using the existing `everywhereRoute` classification rather than labeling every such row from `Region` alone.

2. **P2 — The app-region explanation promises a default that create does not always use.**  
   **§§3.3–3.4 and §5 RC-18, [spec:87](/home/paulca/amadan.net/carlos/platform-member-moves/docs/superpowers/specs/2026-10-25-region-labels-design.md:87), [spec:175](/home/paulca/amadan.net/carlos/platform-member-moves/docs/superpowers/specs/2026-10-25-region-labels-design.md:175).** [`internal/console/apiinstances.go:1221`](/home/paulca/amadan.net/carlos/platform-member-moves/internal/console/apiinstances.go:1221) inherits `apps.region` only for an unpooled, non-replica, socket-backed instance without fleet placement. A pooled app storing `uk` creates an unspecified-region instance at home; Settings would incorrectly say new instances start in London. Fleet placement also comes from a separate source, [`fleets.go:490`](/home/paulca/amadan.net/carlos/platform-member-moves/internal/console/fleets.go:490), not `AppRegion`.  
   **Fix:** Specify stored-region and effective-placement labels separately, following `appDefault`’s existing distinction. Qualify the explanatory sentence for pooled and other non-inheriting shapes, and name the fleet-placement lookup explicitly.

3. **P2 — `/list` cannot supply “elsewhere” counts within the stated request budget.**  
   **§§3.5 and 6, [spec:103](/home/paulca/amadan.net/carlos/platform-member-moves/docs/superpowers/specs/2026-10-25-region-labels-design.md:103), [spec:185](/home/paulca/amadan.net/carlos/platform-member-moves/docs/superpowers/specs/2026-10-25-region-labels-design.md:185).** [`internal/console/apitemporary.go:379`](/home/paulca/amadan.net/carlos/platform-member-moves/internal/console/apitemporary.go:379) reads lifecycle rows and performs no instance-record reads. The remote-instances branch does not change that handler. Its `pageRecords` helper falls back to a LIST and GETs when the record view is unavailable (`e448024d internal/console/remoteinstances.go:290`). Calling it from `/list` adds precisely the request-time reads §6 forbids.  
   **Fix:** Specify a background, change-index-fed summary with completeness/freshness metadata, or explicitly allow and budget these reads. An unavailable summary must not become a zero elsewhere count.

4. **P2 — The cache discards the box-to-placement mapping required by several surfaces.**  
   **§§3.1–3.2 and §4 rows 9, 20–23, [spec:40](/home/paulca/amadan.net/carlos/platform-member-moves/docs/superpowers/specs/2026-10-25-region-labels-design.md:40), [spec:129](/home/paulca/amadan.net/carlos/platform-member-moves/docs/superpowers/specs/2026-10-25-region-labels-design.md:129).** `Names` retains only code → AWS region. The account-fleet reader has box labels and free-text regions ([`accountfleet.go:102`](/home/paulca/amadan.net/carlos/platform-member-moves/internal/console/accountfleet.go:102)); layout rows likewise lack placement ([`apistatuslayout.go:112`](/home/paulca/amadan.net/carlos/platform-member-moves/internal/console/apistatuslayout.go:112)). Neither can recover a placement code from the proposed cache. Reading edges during rendering would violate §6.  
   **Fix:** Retain box → placement alongside code → place in the same cached snapshot. Distinguish a missing box entry from a known empty placement: empty placement legitimately means home.

5. **P2 — Completed moves do not retain the endpoints needed for the promised labels.**  
   **§3.5 and §10, [spec:107](/home/paulca/amadan.net/carlos/platform-member-moves/docs/superpowers/specs/2026-10-25-region-labels-design.md:107).** [`internal/provision/provision.go:1163`](/home/paulca/amadan.net/carlos/platform-member-moves/internal/provision/provision.go:1163) defines `MoveOutcome` with only ID, outcome, timestamp and offline duration. Both `MoveClose` (`:2026`) and [`OfflineFinish`, `offline_move.go:406`](/home/paulca/amadan.net/carlos/platform-member-moves/internal/provision/offline_move.go:406) discard the move journal without retaining its endpoints. A fresh status request cannot derive `last.from_name` and `last.to_name`.  
   **Fix:** Either add optional endpoint persistence to every closing path, with legacy-outcome fallbacks and the necessary census review, or retain endpoint-free terminal output. Do not infer historical endpoints from the instance’s current region.

6. **P2 — The active-move wire additions do not cover the fields the CLI prints.**  
   **§3.5 and §4 row 22, [spec:107](/home/paulca/amadan.net/carlos/platform-member-moves/docs/superpowers/specs/2026-10-25-region-labels-design.md:107), [spec:142](/home/paulca/amadan.net/carlos/platform-member-moves/docs/superpowers/specs/2026-10-25-region-labels-design.md:142).** Phase 1 obtains its source from `detail.from` ([`move.go:684`](/home/paulca/amadan.net/carlos/platform-member-moves/move.go:684)). The offline view has top-level `from` and `to`, with no `target` field ([`apiinstancemove_offline.go:1268`](/home/paulca/amadan.net/carlos/platform-member-moves/internal/console/apiinstancemove_offline.go:1268)). Adding only `target_name` and terminal labels leaves active source labels unavailable. The cited `offlineOutcomeLine` also currently prints no region at all (`move.go:1391`).  
   **Fix:** Enumerate label companions for each actual response shape, including Phase 1 detail and offline `from`/`to`. Keep raw codes separate for generated `--to` commands; display labels must never replace command arguments.

7. **P2 — Every non-nil move is incorrectly described as moving toward its original target.**  
   **§3.3, [spec:86](/home/paulca/amadan.net/carlos/platform-member-moves/docs/superpowers/specs/2026-10-25-region-labels-design.md:86).** After `OfflineFlip`, `Region` already equals `Move.To` ([`offline_move.go:311`](/home/paulca/amadan.net/carlos/platform-member-moves/internal/provision/offline_move.go:311)), so the proposed text becomes “London (uk), moving to London (uk).” After an abort, the region returns to the source while `Move.To` remains the abandoned target (`:385`), producing a direction opposite to recovery. Open and finishing moves also retain `Move`.  
   **Fix:** Define phase-aware display rules for staging, forward movement, landing, serving/cleanup and return. Preserve the record’s placement label without treating it as proof that the target is serving.

8. **P2 — The surface inventory omits real instance views and misidentifies the platform fleet page.**  
   **§4, [spec:117](/home/paulca/amadan.net/carlos/platform-member-moves/docs/superpowers/specs/2026-10-25-region-labels-design.md:117), [spec:130](/home/paulca/amadan.net/carlos/platform-member-moves/docs/superpowers/specs/2026-10-25-region-labels-design.md:130).** `fleet.html` is the platform fleet page, not a customer-fleet page. Its box regions remain free text and its app table has no region ([`templates/fleet.html:48`](/home/paulca/amadan.net/carlos/platform-member-moves/internal/console/templates/fleet.html:48), `:68`). `fleetdetail.html` does not currently display the claimed customer-box region word. Other omitted surfaces include `carlos routes` ([`routes_cli.go:61`](/home/paulca/amadan.net/carlos/platform-member-moves/routes_cli.go:61)) and the overview’s instance-address flow (`templates/flow.html:37`).  
   **Fix:** Correct the page identities and extend the inventory, wire contracts and A1/A2 tasks to these surfaces. Record any intended exclusions explicitly against the “everywhere” requirement.

9. **P2 — Single-region cases still suppress labels.**  
   **§4 rows 7 and 16, [spec:127](/home/paulca/amadan.net/carlos/platform-member-moves/docs/superpowers/specs/2026-10-25-region-labels-design.md:127), [spec:136](/home/paulca/amadan.net/carlos/platform-member-moves/docs/superpowers/specs/2026-10-25-region-labels-design.md:136).** Deployments explicitly gains labels only when there is more than one region, leaving the ordinary one-region case as an unlabeled count. App creation currently prints its region only when `RegionsAvailable >= 2` ([`apps_region.go:37`](/home/paulca/amadan.net/carlos/platform-member-moves/apps_region.go:37)); replacing the place text alone does not change that suppression. Switch-off consoles deliberately return one available region.  
   **Fix:** Require a label for single-region deployment groups and successful creates whenever placement is known. Specify the revised visibility conditions and test single-region and selection-disabled consoles.

10. **P3 — RC-7 and RC-8 reverse the approved copy IDs.**  
    **§5, [spec:164](/home/paulca/amadan.net/carlos/platform-member-moves/docs/superpowers/specs/2026-10-25-region-labels-design.md:164).** The approved copy record identifies C11 as the platform-default sentence and C12 as the chosen-region sentence ([`2026-10-02-nearest-region-copy.json:248`](/home/paulca/amadan.net/carlos/platform-member-moves/docs/superpowers/plans/2026-10-02-nearest-region-copy.json:248)). The spec assigns those replacements in reverse.  
    **Fix:** Mark RC-7 as replacing C12 and RC-8 as replacing C11, retaining the existing source dispatch.

What is sound: the `/list` contract correction, additive preservation of existing full-place fields, claims-aware home translation available on main, separation of display names from eligibility, the C23 suffix rule, and the DB-moving fallback. The proposed copy rows contain no em dashes. A1 followed by A2 remains a viable ordering after the missing data sources and surfaces are specified; no self-serve branch is required.

---

**FIRST PROMPT:**  
Review the region-labels design at `7af0ff4e` against main plus console-remote-instances.

**WHAT:**  
Verify code claims, dependencies, surfaces and rollout.

**STATUS:**  
Review complete: ten findings. Read-only workspace prevented writing the requested findings file. No tests run.

**NEEDED:**  
Nothing for this review.

**RECOMMENDED:**  
Resolve the data contracts and placement semantics before writing A1/A2.

**SESSION:**  
Safe to close. No files changed or background processes started.

REVISE