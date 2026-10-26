# Region labels: every app and instance shows its region

Rev 5, 2026-10-25. Branch `design-member-moves`. Rev 5 changes no mechanism: it settles five points Astra's review of the implementation plans raised (`CODEX-FINDINGS-REGION-LABELS-PLANS.md`, findings 2, 4, 5, 6 and 7), each marked **(plan review N)**; §12.4. Rev 4, Review brief: `CODEX-REVIEW-BRIEF-REGION-LABELS.md`. Rev 4 answers Astra round 3's one P2 (`CODEX-FINDINGS-REGION-LABELS-R3.md`, #3: legacy route-only fleet placements), marked **(labels R3-3)**; §12.3. Rev 3 answered Astra round 2 (`CODEX-FINDINGS-REGION-LABELS-R2.md`: two new P2s and round 1's #8 still open), marked **(labels R2-N)**; none declined (§12.2).

History: split out of the member moves design's rev 1 (its Part A) on the coordinator's ruling of 2026-10-25, so it does not wait on the moves review. Rev 1 (8081e6be) answered member moves round 1 findings 13, 14, 15, 16, 18 and 20. Astra's round 1 on this spec (`CODEX-FINDINGS-REGION-LABELS.md`, REVISE, 10 findings, P2 and P3) is answered here; fixes are marked **(labels N)**. All 10 accepted, none declined (§12).

**Depends on:** `console-remote-instances` (e448024d) and nothing else. No self-serve move plan is needed; the self-serve views get labels in the member moves design's plan B1.

No tenant names: account `bab`, app `shop`, host `shop.example.com`.

## 1. The ask

Paul, 2026-10-25: every app and instance shows its region, as a place and a code ("London (uk)"), everywhere. Console: the app list, the overview, Running, the instance page, Deployments, Settings, the account and fleet pages. CLI: `carlos apps`, `carlos instances list`, the `carlos status` variants, deploy and create output, `move` output, `db` refusals. Paul ruled the form on 2026-10-25 (Q1): "London (uk)".

## 2. What exists

| source | where | what it is |
|---|---|---|
| placement code | `CARLOS_REGION`; the edges file's `placement` | `ie`, `uk`, `au` |
| `Record.Region`, `Record.Pool` | `internal/provision` | requested placement (`""` home, `fleet/<name>` a customer fleet); the named pool |
| registry `Route.Region` | `internal/registry/registry.go:113` | the same, on a box's row |
| `apps.region`, `apps.region_source` | `store.go:506-507`, `AppRegion` `:1582` | the stored app region (`""` home) and its source |
| `appDefault` | `internal/console/regiondefault.go:34` | stored region, effective placement for a create that names none, and why (`fleet`, `pooled`, ...) |
| app fleet placement | `appPlacement`, `internal/console/fleets.go:490` | the app's fleet, from its own source |
| `homeRegionOut` / `homeRegionIn` | `apiinstancemove.go:306-330` | `""` to the home's name and back, claims-aware |
| edges files | `internal/host/edgesfile.go` | each box's label, placement code and AWS region |
| `geo.PlaceName` | `internal/geo/awsregions.go:72`, the C23 table | AWS region to "UK · London" |
| `everywhereClass`, `everywhereRoute`, `inScope` | `internal/provision/reconcile.go:268`, `:334`, `:401` | record and row shapes every box may serve; the pool and fleet scope applied first |
| `STATUS_BOX_REGION` | `internal/host/agent.go:88` | free text for the public status page |

`console-remote-instances` gives every app page a row for every instance record of the account's apps from `pageRecords` (the record view's snapshot when armed, else the bucket listing the Logs tab already made) and one box-report read held 60 s. Labels use those rows and records and read nothing more per page.

## 3. The helper

### 3.1 The label

Package `internal/regionlabel`, pure:

```go
type Names struct {
    aws map[string]string // display code -> AWS region
    box map[string]string // box label -> placement code; present-and-"" is the home (labels 4)
}
func NamesFrom(snap edgesfile.Snapshot, home string) Names
func (n Names) BoxPlacement(label string) (code string, known bool)

type Label struct {
    Code, Place, Fleet, Pool string
    Everywhere bool
    Text string
}

// ForRecord labels an instance record; ForRoute a registry-only row;
// ForCode a bare code (an app's stored region, a box's placement).
func ForRecord(rec provision.Record, home string, n Names) Label
func ForRoute(rt registry.Route, home string, n Names) Label
func ForCode(code, home string, n Names) Label
```

`NamesFrom` folds every edges file, fresh or stale: its placement (`""` or the home's name folded to the home's name; fleets and malformed codes skipped) votes its AWS region (majority, ties to the lexically smaller), and its label maps to its placement.

`Text`, first match wins (labels 1):

| input | `Text` |
|---|---|
| fleet placement `fleet/<name>` | `fleet <name>` |
| a named pool and the everywhere class | `pool <name>` |
| the everywhere class, no pool, not a fleet (`provision.ServedEverywhere(rec)` for records; `everywhereRoute` for registry-only rows) | `every region` |
| `""` with no home named | `the home region` |
| a code whose AWS region the table knows | `<place> (<CODE>)`, the code in upper case: "London (UK)" (Paul, 2026-10-26) |
| any other code | `<code>` |

A named pool that is not of the everywhere class keeps its region label: the pool narrows which boxes, the region still says where. `<place>` is the C23 place after its last " · ", or the whole place. Pickers keep the full C23 place.

`provision.ServedEverywhere` is an exported wrapper over `everywhereClass`, so the reconciler and the labels share one predicate.

### 3.2 The console's name map

`Server.regionNames` holds the last `Names`. It is rebuilt from one `edgesfile.ReadSnapshot` when the change watch that `cmd/console/main.go:1620` creates for the record view shows `control/edges` at a new generation, at most once every 10 minutes, else on the 30-minute backstop (±10%). A failed rebuild keeps the old map; before the first success a label is its code, and a box with no entry shows its free-text word. A read that is not complete (an edges file that will not read or parse) is a failed rebuild, the first included: a partial read is never folded, since a missing file can change which AWS region wins a code's vote **(plan review 5)**. Nothing reads edges files while rendering.

### 3.3 Moves in flight (labels 7)

`rec.Move` stays on the record through landing, opening, finishing and a return, so "has a move" is not "moving forward". The label for an instance with a move is the record's current region's label plus one phrase, chosen by the move's state, every Phase 1 and offline state constant mapped by a table test:

| class | states (offline; Phase 1 maps its own the same way) | phrase |
|---|---|---|
| before the flip | queued, staging, stopping, sealing, sealed | `moving to <to label>` |
| after the flip, forward | landing, landed, open, finishing | `arriving from <from label>` |
| returning | reverting, and an abort's states | `returning from <to label>` |

The region shown is always the record's, never a guess that the target serves.

### 3.4 The app's region (labels 2)

Two facts, shown apart:

- **The stored region** (`apps.region` through `AppRegion`; `""` is the home): "This app's region is <label>." Shown as stored whatever `CONSOLE_APP_REGIONS` says. On the overview, Settings, the app lists and `/list` this comes from local state and the cached name map only. The fleet comes from `appPlacement` (`fleets.go:490`), unchanged: the `apps.placement` column first, then, for an app placed by an older build whose placement lives only in its routes, the first `fleet/<name>` among the app's rows in the console box's registry (`TestAppPlacementFallsBackToRouteWhenStoreEmpty`, `fleets_test.go:373`). Both are local reads (SQLite and the registry file), no store request **(labels R3-3)**. A page reuses the registry rows it already opened for `assemble`; `/list` and the account app list open the registry once per request and fold every app's placement from that one listing. A fleet placement shows "This app runs on your fleet <name>." instead of the region. A registry that cannot be read leaves the placement unknown: the region is not shown (a dash in lists, and Settings says the existing "Could not read where this app runs."), never the home by default. Where that shows: `/list` (it lists the registry for the placement alone), and every page when the stored region or placement cannot be read from SQLite. An app page or the account list whose registry will not open or list already fails in `Assemble` before any label ("Could not read platform state"), and labels do not change that **(plan review 2)**. They do not call `appDefault`, which reads the edges files and the instance manifest on every call (`regiondefault.go:36`, `regioncandidates.go:285`) **(labels R2-1)**.
- **Where a new instance starts**, `appDefault`'s effective placement and reason ("New instances start here.", "New pooled instances start in <home label>."), is shown only where `appDefault` is already called today: the Running tab's Placement line (C7/C8) and `/regions`' `app_default`. No new caller of `appDefault`. A pooled app's line names the home, where a pooled create lands: RC-18c when the manifest's allow-list admits the home, RC-18e when it does not **(plan review 7)**.
- Where the instances are, when it differs: "also in <label>: <n> instances", from records the page already holds (the console's app pages only; the CLI's `/list` does not carry it, labels 3).

## 4. Wire

Additive. A label goes in a `*_name` field; where `name` or `region_name` already carries the full C23 place, it goes in `label` or `region_label`. Raw codes stay where they are: a command the CLI prints (`--to uk`) uses the code, never a label (labels 6).

| door | added |
|---|---|
| `GET .../instances` (list, get) | `region_name`; `move_phrase` (§3.3) |
| `GET /api/cli/apps/{account}/list` | per app: `region`, `region_name` (SQLite, no store read). No elsewhere counts (labels 3) |
| `GET .../regions` | `label` per entry; `app_default.label` |
| `POST .../instances`, `POST /api/cli/apps/{account}/new` | `region_label` |
| Phase 1 move view (labels 6) | `target_name`; `detail.from_name`, `detail.to_name` |
| operator offline move view (labels 6) | `from_name`, `to_name` |
| terminal outcomes (labels 5) | nothing: `MoveOutcome` keeps no endpoints (`provision.go:1163`; `MoveClose` and `OfflineFinish` clear the move), so outcome lines name no regions and the instance's current label says where it is |
| the db forward marker | `region_name` |
| the db moving refusal | `from_name`, `to_name` only when the door read both from the record's move |
| `GET /api/cli/status/instances`, `.../status/layout` | `region`, `region_name`, from the cached box map (labels 4) |
| the sidecar list | `region_name` |
| `GET /api/cli/apps/{account}/{app}/routes` | per row `region`, `region_name` (labels R2, #8) |

## 5. Surfaces

Thirty-two surfaces; 27 change, 5 stay with a reason (labels 8).

| # | surface | file | today | after |
|---|---|---|---|---|
| 1 | account app list | `templates/apps.html` | no region | Region column: stored region label, "also in …" |
| 2 | overview, tiles | `templates/app_overview.html` | no region | a Region line: the stored region or the fleet, from SQLite (§3.4) |
| 3 | overview, address flow | `templates/flow.html:35-38` | host and health | the instance's label beside each address |
| 4 | Running, instance table | `templates/app_instances.html` | no region | Region column with the move phrase |
| 5 | Running, Placement | `app_instances.html:60-77`, `server.go:3703-3719` | C7/C8 only when the home has an eligible sibling | C7/C8 with the label whenever the region is read (labels 9); a pooled app RC-18c or RC-18e **(plan review 7)**; fleet button "Change fleet" |
| 6 | Running, reported by the app | `app_instances.html:82-96` | the app's word | unchanged: the app's word |
| 7 | instance page | `templates/app_instance.html` | no region | a Region fact with the move phrase |
| 8 | Deployments | `templates/app_deployments.html` | a count | the count with its regions always, one region included ("3 in Dublin (ie)") (labels 9) |
| 9 | Settings | `templates/app_settings.html` | no region | a Region section: the stored region or the fleet and its source, from SQLite, with a link to Running for where new instances start (§3.4) |
| 10 | account fleet page | `templates/account_fleet.html`, `accountfleet.go:100-108` | `STATUS_BOX_REGION` chips | chips from the box map; unknown boxes keep their word |
| 11 | platform fleet page (labels 8) | `templates/fleet.html:46-49`, `:66-69` | box Region free text; app table without region | box Region from the box map; the app table gains a Region column (stored region label) |
| 12 | customer fleet detail | `templates/fleetdetail.html` | no region | unchanged: a customer's fleet is not a platform region; its apps show "fleet <name>" on surfaces 1 to 9 |
| 13 | new app picker | `templates/app_new.html` | full place | unchanged (a picker) |
| 14 | architecture page | `templates/architecture.html` | box bands | unchanged (an operator diagram of boxes) |
| 15 | `carlos apps list` | `temporary.go:194` | app, state, note | REGION column (stored region label) |
| 16 | `carlos instances list` | `instances_cli.go:459`, `:586` | raw code | label and move phrase |
| 17 | `carlos instances create` | `instances_cli.go:377` (C14) | full place | label |
| 18 | `carlos apps create`, `carlos deploy` creating | `apps_region.go:37`, `region_copy.go` | printed only when `RegionsAvailable >= 2` | printed whenever the console answered a region and source (labels 9) |
| 19 | `carlos deploy --region` preflight | `deploy.go:39` | full place | label |
| 20 | `carlos deploy` watch | `deploywatch.go:571-582` | host only | "in <label>" |
| 21 | `carlos canary` | `region_copy.go` (C25, C30) | full place | label |
| 22 | `carlos status --instances` | `status_instances.go:105` | BOX first | REGION after BOX |
| 23 | `carlos status --layout` | `status_instances.go:249`, `apistatuslayout.go:112` | BOX first | REGION after BOX (labels 4) |
| 24 | `carlos status --live` | `cli.go:3638` | the box's word | box reports still come from the status store (`CARLOS_STATUS_BUCKET`, else the deployment bucket). Edges files come from the deployment store, resolved separately as direct mode resolves it (`CARLOS_DEPLOYMENT_BUCKET` or `CARLOS_DEPLOYMENT_DIR`). No deployment store configured, or its `control/edges/` unreadable or not completely read: the box's word, and one line saying places could not be read (labels R2-2, plan review 5) |
| 25 | `carlos move` (Phase 1) | `move.go:684` and its lines | codes | labels from `detail.from_name`, `detail.to_name`, `target_name`; commands keep codes |
| 26 | `carlos move offline status` | `move.go` | codes in the active view; none in `offlineOutcomeLine` (`:1391`) | labels in the active view; outcomes unchanged (labels 5, 6). The console's own offline sentences, which the CLI prints as written (M-C10's waiting line, the offline doors' refusals), name regions by label too; the views' `from` and `to` stay codes **(plan review 4)** |
| 27 | `carlos db` refusals and status lines | `dbforward.go:42-61` | "region uk" | label |
| 28 | `carlos db` while moving | `dbforward.go:52`, `:289` | host only | both labels when sent; DBF-16 otherwise |
| 29 | `carlos sidecars list` | `sidecars_cli.go:408` | raw code | label |
| 30 | `carlos routes` (labels 8) | `routes_cli.go:52-61`, `apimode.go:3789` (`GET .../routes`) | no region | a REGION column with the label from the console's answer, the code against an older console (labels R2, round 1 #8). Rev 2's exclusion was wrong: the command goes through the console |
| 31 | Activity lines naming a region | `s.audit` callers | codes | labels |
| 32 | `carlos instances update`, `delete` | `instances_cli.go` | host | unchanged (nothing placed) |

## 6. Copy

No em dashes; full stop and a new sentence; case as the string replaced.

| id | where | text |
|---|---|---|
| RC-1 | label | `fleet <name>` |
| RC-1b | label | `pool <name>` |
| RC-2 | label | `the home region` |
| RC-3 | label | `<place> (<code>)` |
| RC-4 | move phrases | `moving to <label>` / `arriving from <label>` / `returning from <label>` |
| RC-4b | label | `every region` |
| RC-5 | C9 changes, against a console that sends `region_label` **(plan review 6)** | `Region: <label>, from your timezone. Use --region to choose another.` |
| RC-6 | C10 changes | `Region: <label>, from your network location. Use --region to choose another.` |
| RC-7 | C12 changes (labels 10) | `Region: <label>.` |
| RC-8 | C11 changes (labels 10) | `Region: <label>, the platform default. Use --region to choose another.` |
| RC-9 | C13b changes | `This console is not assigning app regions yet, so --region was not applied. This app's instances start in <label>.` |
| RC-10 | C14 changes | `channel <channel>, <label>` |
| RC-11 | C15 changes | `<app> already runs in <label>. --region only applies when deploy creates an app. To place one instance elsewhere, use carlos instances create --region.` |
| RC-12 | C7 changes | `New instances start in <label>, this app's region.` |
| RC-13 | C8 changes | `New instances can't start in <label>, this app's region, right now. Pass a region to place one elsewhere.` |
| RC-14 | fleet button | `Change fleet` |
| RC-15 | elsewhere | `also in <label>: <n> instance` / `also in <label>: <n> instances` |
| RC-17 | deploy watch | `live https://<host> in <label>` (same tail on swapped, installed, failed, held) |
| RC-18 | Settings | `This app's region is <label>.` / `New instances start here.` / `New pooled instances start in <label>.` / `This app runs on your fleet <name>.` |
| RC-18e | Running, a pooled app whose allow-list leaves the home out **(plan review 7)** | `New pooled instances can't start in <label> right now. Pass a region to place one elsewhere.` |
| RC-19 | Settings, source | `Chosen when the app was created.` / `From your timezone when the app was created.` / `From your network location when the app was created.` / `The platform default.` |
| RC-20 | Deployments | `<n> in <label>` (joined with ", ") |
| RC-21 to RC-31 | DBF-3, 4, 5, 8, 11, 12, 13, 17, 18, 24, 32 change | each keeps its words with "region <code>" replaced by "<label>" |
| RC-32 | DBF-16, both labels known | `<host> is moving from <label> to <label>. read its database once the move has finished.` |

RC-16 is withdrawn with the CLI's elsewhere count (labels 3). C25, C30 and the Phase 1 move lines take the label with no other change; A2 lists each id.

## 7. Request budget

- **Boxes:** no change; zero new requests per box per day.
- **Console, added by labels:** the name map's rebuild, one `control/edges/` read (a LIST and a GET per box) per generation change, at most every 10 minutes, plus the backstop: about 48 a day quiet, at most 144. Labelling adds no read to any page view or API call: places, box placements and stored regions come from the map and SQLite; instance regions from records the page already reads. The CLI's `/list` gains only SQLite columns (labels 3).
- **Existing reads, not claimed as savings:** `appDefault`'s `liveEdges` and manifest read on its existing callers only (the Running tab, `/regions`, the create door), `pageRecords`, `pageBoxReports`. Labels add no `appDefault` call (labels R2-1).
- **`carlos status --live`:** one `control/edges/` read from the deployment store per run, run by an operator by hand.
- Test: a counting store; each surface makes the same store calls with labels as without.

## 8. Census

Console units read what they read today, at new sites: class `sites`, an approval. `ServedEverywhere` is a wrapper. The CLI is not a root unit.

## 9. Rollout

No switch. Copy review first (rows replacing approved ones are marked). Roll the console after `console-remote-instances`; release the CLI. Old CLIs ignore new fields; a new CLI against an old console prints codes, or the full place where the old console already sent one, and keeps C9 to C12 in their own shape under their two-region rule: RC-5 to RC-8, and the line with one region (labels 9), need the console's `region_label` **(plan review 6)**.

## 10. Tests

- `regionlabel`: §3.1's table in order, including a static record on a fleet (fleet), a pooled static record (pool), a pooled socket-backed record (its region), an everywhere-class row from the registry only (`everywhereRoute`); the city rule over all of C23; `NamesFrom` folding, stale files, ties; `BoxPlacement` known-home versus unknown.
- `ServedEverywhere` equals `everywhereClass` over the reconcile corpus.
- §3.3: every offline and Phase 1 state constant mapped; a flipped move reads "arriving from"; an aborted landing reads "returning from".
- §3.4: an unpooled app, a pooled app storing `uk`, a fleet app, an unread region.
- Single region and selection off (labels 9): Deployments with one region; `carlos apps create` against a switch-off console prints RC-8; the Running line on a home-only deployment.
- The request budget (§7).
- `carlos apps list` against `/list` with and without the fields; `GET /api/cli/apps` byte-identical.
- The CLI keeps raw codes in printed commands.
- The overview and Settings make the same store calls with labels as without (no `appDefault`) (labels R2-1).
- Legacy fleet placement (labels R3-3): an app with empty `apps.region` and `apps.placement` whose rows carry `fleet/private` (the `TestAppPlacementFallsBackToRouteWhenStoreEmpty` fixture) shows "fleet private" on the overview, Settings, the account app list and `/list`, with zero store requests; an unreadable registry shows a dash, not the home; `/list` opens the registry once for many apps.
- `status --live` with one bucket, with distinct status and deployment buckets, and with no deployment store configured (labels R2-2).
- `carlos routes` against a console with and without the new fields.

## 11. Plans

1. **A1, console:** `regionlabel` (names, box map, the three constructors), `ServedEverywhere`, the cache, the wire of §4, surfaces 1 to 11 and 31, RC-1 to RC-4b, RC-12 to RC-15, RC-18 to RC-20. About 9 tasks.
2. **A2, CLI:** surfaces 15 to 30, RC-5 to RC-11, RC-17, RC-21 to RC-32, C25, C30, the Phase 1 move lines, the visibility change of surface 18. About 7 tasks. Needs A1.

## 12. Astra dispositions

### 12.1 Round 1

| # | sev | disposition |
|---|---|---|
| 1 | P2 | accepted: fleet and pool first, then the everywhere class; `everywhereRoute` for registry-only rows (§3.1) |
| 2 | P2 | accepted: stored region and effective placement shown apart, from `appDefault` and `appPlacement` (§3.4) |
| 3 | P2 | accepted: the CLI's elsewhere counts dropped; the console's come from records its pages already read (§3.4, §4, §7) |
| 4 | P2 | accepted: the cache keeps box label to placement, known-home distinct from unknown (§3.1) |
| 5 | P2 | accepted: no endpoints on terminal outcomes; nothing inferred (§4) |
| 6 | P2 | accepted: label companions for each real response shape; raw codes kept for commands (§4) |
| 7 | P2 | accepted: phase-aware phrases (§3.3) |
| 8 | P2 | accepted: `fleet.html` is the platform fleet page; `flow.html` and `carlos routes` added; exclusions stated (§5) |
| 9 | P2 | accepted: labels shown in the single-region and switch-off cases (§5 rows 5, 8, 18) |
| 10 | P3 | accepted: RC-7 replaces C12, RC-8 replaces C11 |

### 12.2 Round 2

| # | sev | disposition |
|---|---|---|
| round 1 #8 | P2 | accepted: `carlos routes` goes through the console; its answer gains labels (§4, §5 row 30) |
| 1 | P2 | accepted: the overview and Settings use SQLite facts only; `appDefault` stays on its existing callers (§3.4, §7) |
| 2 | P2 | accepted: `status --live` resolves the deployment store for edges separately from the status store, with a fallback (§5 row 24) |

### 12.3 Round 3

| # | sev | disposition |
|---|---|---|
| 3 | P2 | accepted: the fleet comes from `appPlacement`, whose route fallback reads the local registry, reused per page and read once per `/list`; unknown placement shows no region (§3.4, §10) |

### 12.4 Plan review, round 1 (rev 5)

Astra reviewed the two implementation plans (`CODEX-FINDINGS-REGION-LABELS-PLANS.md`, REVISE, 16 findings). Most were plan defects, answered in the plans. Five needed the spec to say more:

| # | sev | disposition |
|---|---|---|
| 2 | P1 | in part: where an unreadable registry shows a dash (`/list`), and that pages already fail in `Assemble` before any label (§3.4). Pages surviving a registry failure is declined in plan 1 |
| 4 | P1 | accepted: the console's own offline sentences name regions by label (§5 row 26) |
| 5 | P1 | accepted: an incomplete read is a failed rebuild, in the console and in `status --live` (§3.2, §5 row 24) |
| 6 | P1 | accepted: C9 to C12 and their visibility rule stay for a console without `region_label` (§6, §9) |
| 7 | P1 | accepted: RC-18e, a pooled app's line when the home cannot take it (§3.4, §5 row 5, §6) |

