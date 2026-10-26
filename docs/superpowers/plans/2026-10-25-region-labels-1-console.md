# Region Labels, Plan 1: Console Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Every console page and every console API answer that names where an app or instance runs names it as a place and a code ("London (uk)"), from one pure helper and a name map the console rebuilds from the edges files at most every 10 minutes.

**Architecture:**
- **Helper:** a new pure package, `internal/regionlabel`, turns a placement code, an instance record or a registry row into a `Label` (§3.1), and a record's move into a phrase (§3.3). It reads nothing. `provision.ServedEverywhere` and `provision.RouteServedEverywhere` export the reconciler's own class predicates for it.
- **Name map:** `Server.labelNames` holds the last `regionlabel.Names`, rebuilt from one `edgesfile.ReadSnapshot` when the change index shows `control/edges` at a new generation (at most once per 10 minutes) or on the 30-minute backstop (±10%). Pages and doors read the map and never the edges files.
- **Facts:** instance labels come from the records and registry rows a page already holds (`Assemble`, `pageRecords`); the app's stored region and fleet come from SQLite and the registry rows already opened (`regionFactsFor`), never from `appDefault`.
- **Wire:** additive `*_name`, `label` and `region_label` fields (§4). Raw codes stay where they are.

**Tech Stack:** Go 1.26; `internal/regionlabel` (new), `internal/provision`, `internal/geo`, `internal/console` (handlers, `html/template` pages), `internal/dbdoor`, `cmd/console`.

**Spec:** `docs/superpowers/specs/2026-10-25-region-labels-design.md` (rev 5: rev 4, which Astra accepted in round 4, plus five clarifications the plan review forced, marked **(plan review N)**, §12.4). This plan is §11's A1: §3 (all), §4 (all doors), §5 surfaces 1 to 11 and 31, §6 rows RC-1 to RC-4b, RC-12 to RC-15, RC-18 to RC-20 and RC-18e, §7, §8, §10's console items. Plan 2 (`2026-10-25-region-labels-2-cli.md`) is the CLI and needs this plan's wire.

**Baseline:** the `console-remote-instances` branch (worktree `/home/paulca/amadan.net/carlos/platform-console-remote`, tip `18b5884b`, still in review), not `main`. `pageRecords`, `remoteSource`, `addRemoteRows`, `RouteView.remote` and the `twoBoxes` test fixture (`internal/console/remoteinstances_test.go`) exist only there. Its design note is `docs/superpowers/notes/console-remote-instances.md`. Cut the build branch `region-labels` from that tip, and re-merge `main` once that branch lands. Line numbers below are at `18b5884b`.

**Ruling in force:** Paul, 2026-10-25 (Q1): the label reads "London (uk)".

## Global Constraints

- **Label text (§3.1), first match wins:** `fleet <name>` for a `fleet/<name>` placement; `pool <name>` for a named pool of the everywhere class; `every region` for the everywhere class with no pool and no fleet; `the home region` for `""` with no home named; `<place> (<code>)` for a code whose AWS region the C23 table knows, where `<place>` is the C23 place after its last ` · ` (or the whole place); otherwise `<code>`. A named pool that is not of the everywhere class keeps its region label. Pickers keep the full C23 place.
- **Codes on the wire stay:** a label goes in a `*_name` field, or in `label`/`region_label` where `name`/`region_name` already carries the full C23 place. Nothing that a command prints (`--to uk`) changes.
- **One predicate:** the labels ask `provision.ServedEverywhere` (records) and `provision.RouteServedEverywhere` (registry-only rows), never a copy of the class rule.
- **Request budget (§7):** boxes: no change, zero new requests per box per day. Console: one `control/edges/` read (a LIST and a GET per box) per rebuild; rebuilds at most every 10 minutes, about 48 a day quiet (at most 54 with the jitter), at most 145 a day busy. Labelling adds no store read to any page view or API call: places come from the map, stored regions from SQLite, instance regions from records the page already reads. No new caller of `appDefault`. No new per-box polling (Paul, 2026-10-25: "watch out for too many S3 GETs because they cost money"). The name map never polls the change index itself: it reads the generation the record view's own polls observed.
- **Tests are production-wired** (memory: production-wired witnesses): pages and doors are driven through the real HTTP server with a real session or CLI token; instances come from the real create door, minted by `provision.Reconcile` and reported by `status.CollectBox`/`status.WriteBox` (the `twoBoxes` fixture). Edges files are written as JSON in the shape a box publishes (`internal/host` has no exported writer), as `apiinstancemove_test.go` and `apidbforward_test.go` already do.
- **Local runs are targeted** (Paul, 2026-10-13): only the touched packages, with `-run`. Never `make test`, never a whole console or root package locally. CI's full run on the branch tip is the merge gate. Build, vet, gofmt and the cross-compiles stay local. Leave `GOCACHE` at its default (`~/.cache/go-build`); never point it at `/tmp`.
- **Cross-compile:** before pushing, `GOOS=darwin GOARCH=arm64 go build ./...` and `GOOS=windows GOARCH=amd64 go build ./...`. `internal/regionlabel` is linked into the CLI (plan 2) and must stay pure Go with no OS-specific calls.
- **`t.Parallel`:** new tests in `internal/regionlabel`, `internal/geo` and `internal/provision` call `t.Parallel()`. Console tests that use `newConsoleFixture` or `twoBoxes` stay serial like their neighbours: they swap process-wide seams (`openRegistry`'s cache, `Server` fields after construction). A test that calls `t.Setenv`, changes cwd, umask or log output, or sets a package var never calls `t.Parallel()`. CI shards tests across processes, so no test may depend on another having run first.
- **Test weights:** after the last task, add a `.amadan/test-weights.tsv` row by hand for each new console or root test that takes 0.25 s or more (a `t.Parallel` test counts its time divided by 8), measured with a targeted `-json` run. Do not run `.amadan/test-weights.sh` on a partial run: it replaces a whole package's rows.
- **Census (AGENTS.md "The census: an approval, not a decision"; memory: census-overlay-recipe):** `make census-card`, a CLAIMS file, `make census-propose NAME=region-labels CLAIMS=<file>`, then an independent cross-model reviewer (Astra, because the author is Claude) approves on #280. Expected classes are in "Census impact" below. A `new`, `reads`, `removed` or `other` class is a decision for Paul: write the hand rows as the recipe says and ask on #280.
- **Copy:** every new or changed human string is in "Copy rows" below and goes to a Luna pass (`codex exec -m gpt-5.6-luna`, memory: large-copy-decks-delegated) with Paul's house rules: no em dashes (a full stop and a new sentence, lower case where the string is lower case), case as the string replaced, plain words, neutral names. Mark rows approved by delegation after applying Luna's edits verbatim. Count a changed string's occurrences at the base commit before rewriting it (memory: copy-review-scope-trap). The Luna pass runs, and its edits are committed, before the census is proposed (Task 11).
- **No tenant names** in code, tests, comments or copy: account `bab`, apps `shop`, `blog`, `cart`, `legacy`, hosts under `shop.example.com`.
- **Amadan tasks** (memory: amadan-tasks-per-sdd-task): at the start of execution, `amadan task add carlos/platform -branch region-labels -title "Plan 1 Task N: <name>"` for every task below plus "Plan 1 final review", "Plan 1 census approval (#280)" and "Plan 1 copy (Luna)". Advance each to Started at dispatch and Done at review-clean; mark fix rounds in the title.

## Census impact

Expected, to be confirmed by `make census-card` in Task 11:
- `body`/`sites` on console units already in the census whose bodies change: `view.go` `Assemble` (labels on rows, the route fleet per app), `apiroutes.go` `Server.handleAPIRoutes` (two fields), `accountfleet.go` `Server.assembleAccountFleet` (chip words from the map), `fleets.go` `Server.appPlacement` (delegates to `fleetFromRoutes`), `templates/app_overview.html` (the Region tile), and any other console unit the card lists. Same reads, at new sites: approvals.
- `envelope` re-pins: `internal/console`, `internal/console/templates`, `internal/provision` (the two wrappers), possibly `internal/geo` and `internal/dbdoor`. Approvals: the reviewer reads every changed function in each package.
- **Possible decision:** `refreshRegionNames` is a new console function holding an `edgesfile.ReadSnapshot`, a kind of read the console already makes (`liveEdges`). Spec §8 expects `sites`. If the card shows it as `new`, it is Paul's decision: write its row as a console unit at `legacy`/`accepted-legacy` with basis `accepted-legacy;rev3=census-ruling-region-labels;basis=the region name map's edges read: a LIST and a GET per box under control/edges/, at most every 10 minutes`, chain it before the census-propose overlay as the recipe says, and ask on #280 with the card.
- No record writes, so the record-write census (9B8) is untouched. `cmd/console/main.go` changes only wiring.

## Copy rows

Rows from spec §6, and the new strings this plan needs that §6 does not list (marked **new**). All go to the Luna pass in Task 11.

| id | where | text |
|---|---|---|
| RC-1 | label | `fleet <name>` |
| RC-1b | label | `pool <name>` |
| RC-2 | label | `the home region` |
| RC-3 | label | `<place> (<code>)` |
| RC-4 | move phrases | `moving to <label>` / `arriving from <label>` / `returning from <label>` |
| RC-4b | label | `every region` |
| RC-12 | Running (C7), text unchanged, argument is now the label | `New instances start in <label>, this app's region.` |
| RC-13 | Running (C8), text unchanged, argument is now the label | `New instances can't start in <label>, this app's region, right now. Pass a region to place one elsewhere.` |
| RC-14 | Running, fleet button | `Change fleet` (replaces `Move`) |
| RC-15 | account app list, overview | `also in <label>: <n> instance` / `also in <label>: <n> instances` |
| RC-18a | Settings, overview | `This app's region is <label>.` |
| RC-18c | Running, pooled app the home may take | `New pooled instances start in <label>.` |
| RC-18e | Running, pooled app whose allow-list leaves the home out (spec rev 5) | `New pooled instances can't start in <label> right now. Pass a region to place one elsewhere.` |
| MV-O and M-C10 (console) | the offline doors' sentences, text unchanged, region arguments now labels (`offlinePlace`) | M-C10 `Waiting for <box> in <from> ...`, MV-O179, MV-O190, MV-O192, the start door's box-rule refusals and the already-served refusal |
| RC-18d | Settings | `This app runs on your fleet <name>.` (the Running tab's existing sentence, reused) |
| RC-19 | Settings, source | `Chosen when the app was created.` / `From your timezone when the app was created.` / `From your network location when the app was created.` / `The platform default.` |
| RC-20 | Deployments | `<n> in <label>` (joined with `, `) |
| C21 | Activity, text unchanged, argument is now the label | `created app <app> in <label>` |
| RL-H1 **new** | column and fact headings (account app list, Running, instance page, overview tile, Settings section, platform fleet apps) | `Region` (the approved C1 word, `regionCopy.PickerLabel`, reused) |
| RL-S1 **new** | Settings, link to Running | `See Running for where new instances start.` |

RC-18b (`New instances start here.`) is not used: §3.4 lets only Running and `/regions` say where new instances start, and Running already says it with RC-12. See "Interpretations".

## Review Focus

1. **A code the map has no place for yet** (a new region before the next rebuild, a box whose edges file failed to parse, a record naming a code no box publishes): the label is the bare code, never empty, never another region's place. Pinned in Task 2 (`TestForCodeWithoutAPlaceIsTheCode`).
2. **A console that has not read the edges files yet, or cannot** (just started, listing refused): every page renders, labels are codes, no page waits on or makes an edges read, and the next try is at the 10-minute floor. Pinned in Task 4 (`TestRegionNamesKeepTheOldMapOnFailure`, `TestRegionNamesRequestBudget`).
3. **Boxes that disagree about a code's AWS region** (a misconfigured box, a half-rolled region): the majority wins and a tie goes to the lexically smaller region, so two consoles show the same place. Pinned in Task 2 (`TestNamesFromFolds`).
4. **A move across its flip:** the label is the record's region (which flips at landing) plus the phase's phrase, never the target guessed early. Pinned in Task 3 (`TestMovePhraseFollowsTheFlip`) and Task 6 (`TestRegionLabelsShowAMoveInFlight`).
5. **A deployment that names no home** (`CONSOLE_HOME_REGION` unset): every surface reads "the home region", with no empty cell and no "()", and C7 reads "New instances start in the home region, this app's region." Pinned in Task 2 (`TestLabelTableInOrder`, the `no home` row) and Task 10 (`TestRunningPlacementLineWithNoHomeNamed`).

---

### Task 1: The reconciler's class predicates, exported; the C23 code list

**Files:**
- Create: `internal/provision/servedeverywhere.go`
- Create: `internal/provision/servedeverywhere_test.go`
- Modify: `internal/geo/awsregions.go` (imports at the top; `AWSRegionCodes` after `LookupAWSRegion`, ~:55)
- Test: `internal/geo/awsregions_test.go`

**Interfaces:**
- Produces:
  ```go
  // package provision
  func ServedEverywhere(rec Record) bool
  func RouteServedEverywhere(rt registry.Route) bool
  // package geo
  func AWSRegionCodes() []string // every code in the C23 table, sorted
  ```

- [ ] **Step 1: Write the failing tests**

`internal/provision/servedeverywhere_test.go`:
```go
package provision

import "testing"

// TestServedEverywhereIsTheClassRule: the exported predicates are the
// reconciler's own, over the shapes reconcile_test.go's agreement test
// uses (region labels spec §10), so a label can never disagree with what
// the boxes mint.
func TestServedEverywhereIsTheClassRule(t *testing.T) {
	t.Parallel()
	off := false
	base := func(host string) Record {
		return Record{Schema: 1, Host: host, Slug: "s", App: "shop", Account: "bab",
			Pool: "shop", Region: "ie", Channel: "stable"}
	}
	with := func(host string, mut func(*Record)) Record {
		rec := base(host)
		mut(&rec)
		return rec
	}
	recs := []Record{
		base("exec.shop.example.com"),
		with("site.shop.example.com", func(r *Record) { r.Kind = "static" }),
		with("pub.shop.example.com", func(r *Record) { r.Kind, r.Addr = "service", "203.0.113.10:443" }),
		with("pubs.shop.example.com", func(r *Record) {
			r.Kind, r.Addrs = "service", []string{"203.0.113.11:443", "198.51.100.7:443"}
		}),
		with("awake.shop.example.com", func(r *Record) { r.Kind, r.Addr, r.Hibernate = "service", "203.0.113.13:443", &off }),
		with("loop.shop.example.com", func(r *Record) { r.Kind, r.Addr = "service", "127.0.0.1:8090" }),
		with("priv.shop.example.com", func(r *Record) { r.Kind, r.Addrs = "service", []string{"10.0.0.5:3000"} }),
		with("named.shop.example.com", func(r *Record) { r.Kind, r.Addr = "service", "backend.example.com:443" }),
		with("unit.shop.example.com", func(r *Record) { r.Addr, r.Unit = "203.0.113.20:8090", "shop.service" }),
		with("fleet-site.shop.example.com", func(r *Record) { r.Kind, r.Region = "static", "fleet/private" }),
	}
	for _, rec := range recs {
		if err := ValidateShape(rec); err != nil {
			t.Fatalf("%s: not a shape the pass ever sees: %v", rec.Host, err)
		}
		if got, want := ServedEverywhere(rec), everywhereClass(rec); got != want {
			t.Errorf("%s: ServedEverywhere = %v, everywhereClass = %v", rec.Host, got, want)
		}
		rt := RouteFor(rec, "/data", `["seed"]`, false, nil)
		if got, want := RouteServedEverywhere(rt), everywhereRoute(rt); got != want {
			t.Errorf("%s: RouteServedEverywhere = %v, everywhereRoute = %v", rec.Host, got, want)
		}
	}
	if !ServedEverywhere(recs[1]) || ServedEverywhere(recs[0]) {
		t.Fatal("a static record is served everywhere and a socket-backed one is not")
	}
}
```

Append to `internal/geo/awsregions_test.go`:
```go
func TestAWSRegionCodesIsTheTable(t *testing.T) {
	t.Parallel()
	codes := AWSRegionCodes()
	if len(codes) != len(awsRegions) || !slices.IsSorted(codes) {
		t.Fatalf("AWSRegionCodes = %v: want every one of the table's %d codes, sorted", codes, len(awsRegions))
	}
	for _, c := range codes {
		if _, ok := LookupAWSRegion(c); !ok {
			t.Errorf("%s is listed but not in the table", c)
		}
	}
}
```
(add `"slices"` to that file's imports if it is not there).

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./internal/provision/ -run 'TestServedEverywhereIsTheClassRule' -count=1 && go test ./internal/geo/ -run 'TestAWSRegionCodesIsTheTable' -count=1`
Expected: FAIL, `undefined: ServedEverywhere` and `undefined: AWSRegionCodes`.

- [ ] **Step 3: Implement**

`internal/provision/servedeverywhere.go`:
```go
package provision

import "github.com/carlosframework/platform/internal/registry"

// ServedEverywhere reports whether every platform box serves rec's class:
// everywhereClass, exported so the region labels and the reconciler answer
// from one predicate (region labels spec §3.1). It answers the class
// question only. A fleet placement or a pool is the caller's to apply
// first, as inScope does.
func ServedEverywhere(rec Record) bool { return everywhereClass(rec) }

// RouteServedEverywhere is everywhereRoute: the same question asked of a
// registry row that has no record in hand.
func RouteServedEverywhere(rt registry.Route) bool { return everywhereRoute(rt) }
```

In `internal/geo/awsregions.go`, add after the package clause:
```go
import (
	"maps"
	"slices"
)
```
and after `LookupAWSRegion`:
```go
// AWSRegionCodes is every AWS region the table knows, sorted.
func AWSRegionCodes() []string {
	return slices.Sorted(maps.Keys(awsRegions))
}
```

- [ ] **Step 4: Run them to see them pass**

Run: the Step 2 command. Expected: PASS. Also `go vet ./internal/provision/ ./internal/geo/`.

- [ ] **Step 5: Commit**

```bash
git add internal/provision/servedeverywhere.go internal/provision/servedeverywhere_test.go internal/geo/awsregions.go internal/geo/awsregions_test.go
git commit -m "region labels: export the everywhere-class predicates and the C23 code list (plan 1 task 1)"
```

---

### Task 2: `internal/regionlabel`: names, the box map and the three constructors

**Files:**
- Create: `internal/regionlabel/regionlabel.go`
- Create: `internal/regionlabel/regionlabel_test.go`

**Interfaces:**
- Consumes: `provision.ServedEverywhere`, `provision.RouteServedEverywhere` (Task 1), `geo.LookupAWSRegion`, `geo.AWSRegionCodes`, `registry.FleetPlacement`, `provision.ValidRegion`, `edgesfile.Snapshot`.
- Produces:
  ```go
  type Names struct{ /* unexported: aws, box */ }
  func NamesFrom(snap edgesfile.Snapshot, home string) Names
  func (n Names) BoxPlacement(label string) (code string, known bool)
  type Label struct {
      Code, Place, Fleet, Pool string
      Everywhere               bool
      Text                     string
  }
  func City(place string) string
  func ForCode(code, home string, n Names) Label
  func ForRecord(rec provision.Record, home string, n Names) Label
  func ForRoute(rt registry.Route, home string, n Names) Label
  ```
  `home` is always the home's NAME as `Server.homeRegionOut("")` gives it (claims-aware), `""` when none is named. `Code` is the display code (the home's name for the record's `""`; `""` only when no home is named; the `fleet/<name>` value for a fleet). `Place` is the full C23 place when known. `Text` is what every surface prints.

- [ ] **Step 1: Write the failing tests**

`internal/regionlabel/regionlabel_test.go`:
```go
package regionlabel

import (
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/geo"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// names is a deployment with its home in ie, a box in uk and a box in au.
func names() Names {
	return NamesFrom(edgesfile.Snapshot{Complete: true, Files: []edgesfile.PlacementView{
		{V: 1, Box: "box-ie", Placement: "", Region: "eu-west-1"},
		{V: 1, Box: "box-uk", Placement: "uk", Region: "eu-west-2"},
		{V: 1, Box: "box-au", Placement: "au", Region: "ap-southeast-2"},
	}}, "ie")
}

func rec(region, pool, kind string) provision.Record {
	return provision.Record{Schema: 1, Host: "a.shop.example.com", App: "shop", Account: "bab",
		Region: region, Pool: pool, Kind: kind, Channel: "stable"}
}

// TestLabelTableInOrder is §3.1's table, first match wins, row by row.
func TestLabelTableInOrder(t *testing.T) {
	t.Parallel()
	n := names()
	cases := []struct {
		name string
		got  Label
		want string
	}{
		{"a static record on a fleet: fleet first", ForRecord(rec("fleet/private", "shop", "static"), "ie", n), "fleet private"},
		{"a pooled static record: pool", ForRecord(rec("uk", "shop", "static"), "ie", n), "pool shop"},
		{"a static record with no pool: every region", ForRecord(rec("uk", "", "static"), "ie", n), "every region"},
		{"a pooled socket-backed record keeps its region", ForRecord(rec("uk", "shop", ""), "ie", n), "London (uk)"},
		{"the home's record", ForRecord(rec("", "", ""), "ie", n), "Dublin (ie)"},
		{"no home named", ForCode("", "", n), "the home region"},
		{"a code the table knows", ForCode("au", "ie", n), "Sydney (au)"},
		{"the home's name as a code", ForCode("ie", "ie", n), "Dublin (ie)"},
		{"a code no box publishes", ForCode("nz", "ie", n), "nz"},
		{"a registry-only everywhere row", ForRoute(registry.Route{Host: "s.shop.example.com", Kind: "static", Region: "uk"}, "ie", n), "every region"},
		{"a registry-only pooled everywhere row", ForRoute(registry.Route{Host: "s.shop.example.com", Kind: "static", Region: "uk", Pool: "shop"}, "ie", n), "pool shop"},
		{"a registry-only socket row", ForRoute(registry.Route{Host: "e.shop.example.com", Kind: "instance", Region: "uk"}, "ie", n), "London (uk)"},
		{"a registry-only fleet row", ForRoute(registry.Route{Host: "e.shop.example.com", Kind: "static", Region: "fleet/private"}, "ie", n), "fleet private"},
	}
	for _, c := range cases {
		if c.got.Text != c.want {
			t.Errorf("%s: Text = %q, want %q (%+v)", c.name, c.got.Text, c.want, c.got)
		}
	}
	if l := ForCode("uk", "ie", n); l.Code != "uk" || l.Place != "UK · London" || l.Fleet != "" || l.Everywhere {
		t.Fatalf("ForCode(uk) = %+v", l)
	}
	if l := ForRecord(rec("uk", "shop", "static"), "ie", n); !l.Everywhere || l.Pool != "shop" || l.Code != "uk" {
		t.Fatalf("a pooled static record = %+v: the code and place still say where its record lives", l)
	}
	if l := ForCode("fleet/private", "ie", n); l.Fleet != "private" || l.Code != "fleet/private" {
		t.Fatalf("ForCode(fleet/private) = %+v", l)
	}
}

// TestForCodeWithoutAPlaceIsTheCode: Review Focus 1. Before the map is
// read, or for a code no box publishes, the label is the code, never empty.
func TestForCodeWithoutAPlaceIsTheCode(t *testing.T) {
	t.Parallel()
	for _, code := range []string{"uk", "au", "nz", "ie"} {
		if l := ForCode(code, "ie", Names{}); l.Text != code || l.Place != "" {
			t.Errorf("ForCode(%q) with no names = %+v, want the bare code", code, l)
		}
	}
	if l := ForCode("", "ie", Names{}); l.Text != "ie" {
		t.Errorf("the home with no names = %+v, want its name", l)
	}
}

// TestCityOverEveryPlace is §10's city rule over all of C23.
func TestCityOverEveryPlace(t *testing.T) {
	t.Parallel()
	for _, code := range geo.AWSRegionCodes() {
		r, _ := geo.LookupAWSRegion(code)
		city := City(r.Place)
		if city == "" || strings.Contains(city, "·") || !strings.HasSuffix(r.Place, city) {
			t.Errorf("%s: City(%q) = %q", code, r.Place, city)
		}
	}
	for place, want := range map[string]string{
		"UK · London": "London", "US East · N. Virginia": "N. Virginia", "Bahrain": "Bahrain", "UAE": "UAE",
	} {
		if got := City(place); got != want {
			t.Errorf("City(%q) = %q, want %q", place, got, want)
		}
	}
}

// TestNamesFromFolds: home folding, fleets and malformed codes skipped,
// stale files counted, majority, ties to the lexically smaller region.
func TestNamesFromFolds(t *testing.T) {
	t.Parallel()
	n := NamesFrom(edgesfile.Snapshot{Files: []edgesfile.PlacementView{
		{V: 1, Box: "home-1", Placement: "", Region: "eu-west-1"},
		{V: 1, Box: "home-2", Placement: "ie", Region: "eu-west-1", Fresh: false}, // the home's name folds to ""; stale still counts
		{V: 1, Box: "uk-1", Placement: "uk", Region: "eu-west-2"},
		{V: 1, Box: "uk-2", Placement: "uk", Region: "eu-west-2"},
		{V: 1, Box: "uk-3", Placement: "uk", Region: "eu-west-3"},     // outvoted
		{V: 1, Box: "tie-1", Placement: "tie", Region: "eu-west-3"},
		{V: 1, Box: "tie-2", Placement: "tie", Region: "eu-central-1"}, // tie: eu-central-1 < eu-west-3
		{V: 1, Box: "pi-1", Placement: "fleet/pi", Region: "eu-west-1"},
		{V: 1, Box: "bad-1", Placement: "UK!", Region: "eu-west-2"},
	}}, "ie")
	for code, want := range map[string]string{"ie": "Dublin (ie)", "uk": "London (uk)", "tie": "Frankfurt (tie)"} {
		if got := ForCode(code, "ie", n).Text; got != want {
			t.Errorf("%s: %q, want %q", code, got, want)
		}
	}
	for label, want := range map[string]string{"home-1": "", "home-2": "", "uk-3": "uk"} {
		if code, known := n.BoxPlacement(label); !known || code != want {
			t.Errorf("BoxPlacement(%s) = %q %v, want %q true", label, code, known, want)
		}
	}
	for _, label := range []string{"pi-1", "bad-1"} {
		if _, known := n.BoxPlacement(label); known {
			t.Errorf("%s: a fleet or malformed placement must not be in the box map", label)
		}
	}
}

// TestBoxPlacementKnownHomeVersusUnknown (labels 4): a home box is known
// with code "", which is not the same answer as a box with no entry.
func TestBoxPlacementKnownHomeVersusUnknown(t *testing.T) {
	t.Parallel()
	n := names()
	if code, known := n.BoxPlacement("box-ie"); !known || code != "" {
		t.Fatalf("home box = %q %v, want \"\" true", code, known)
	}
	if code, known := n.BoxPlacement("box-gone"); known || code != "" {
		t.Fatalf("unknown box = %q %v, want \"\" false", code, known)
	}
	if code, known := (Names{}).BoxPlacement("box-ie"); known || code != "" {
		t.Fatal("the zero Names knows no box")
	}
}
```

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./internal/regionlabel/ -count=1`
Expected: FAIL to build, `undefined: NamesFrom`.

- [ ] **Step 3: Implement**

`internal/regionlabel/regionlabel.go`:
```go
// Package regionlabel names where an app or an instance runs, as a place
// and a code: "London (uk)" (region labels spec
// docs/superpowers/specs/2026-10-25-region-labels-design.md §3; Paul's
// ruling of 2026-10-25). It is pure: it reads nothing. The console builds a
// Names from one edges read and keeps it (internal/console/regionnames.go).
package regionlabel

import (
	"strings"

	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/geo"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// The label words (copy rows RC-1, RC-1b, RC-2, RC-4b).
const (
	fleetWord      = "fleet "
	poolWord       = "pool "
	homeText       = "the home region"
	everywhereText = "every region"
	placeSep       = " · "
)

// Names is what the edges files say about places: each display code's AWS
// region (a majority of the boxes publishing it), and each box label's
// placement code in the record vocabulary, where present-and-"" is the home
// (labels 4). The zero Names knows nothing, so every label is its code.
// A Names is never changed once built, so one may be shared freely.
type Names struct {
	aws map[string]string // display code -> AWS region
	box map[string]string // box label -> placement code ("" the home)
}

// NamesFrom folds every edges file, fresh or stale. A placement of "" or
// the home's name is the home; a fleet ("fleet/<name>") or a malformed
// code is skipped. Each file votes its AWS region for its display code;
// the majority wins and a tie goes to the lexically smaller region.
func NamesFrom(snap edgesfile.Snapshot, home string) Names {
	n := Names{aws: map[string]string{}, box: map[string]string{}}
	votes := map[string]map[string]int{}
	for _, f := range snap.Files {
		code := f.Placement
		if home != "" && code == home {
			code = ""
		}
		if code != "" && !provision.ValidRegion(code) {
			continue
		}
		if f.Box != "" {
			n.box[f.Box] = code
		}
		display := code
		if display == "" {
			display = home
		}
		if display == "" || f.Region == "" {
			continue
		}
		if votes[display] == nil {
			votes[display] = map[string]int{}
		}
		votes[display][f.Region]++
	}
	for display, regions := range votes {
		best, most := "", 0
		for r, c := range regions {
			if c > most || (c == most && r < best) {
				best, most = r, c
			}
		}
		n.aws[display] = best
	}
	return n
}

// BoxPlacement is a box's placement code in the record vocabulary. known
// is false for a box no edges file names; ("", true) is the home.
func (n Names) BoxPlacement(label string) (code string, known bool) {
	code, known = n.box[label]
	return code, known
}

// Label is one place as the surfaces show it. Text is what they print.
type Label struct {
	Code       string // the display code: the home's name for "", the fleet/<name> value for a fleet
	Place      string // the full C23 place, "" when unknown
	Fleet      string // the customer fleet's name
	Pool       string // the record's or row's pool
	Everywhere bool   // served by every platform box (the everywhere class)
	Text       string
}

// City is a C23 place after its last " · ": "UK · London" is "London",
// "Bahrain" is "Bahrain".
func City(place string) string {
	if i := strings.LastIndex(place, placeSep); i >= 0 {
		return place[i+len(placeSep):]
	}
	return place
}

// ForCode labels a bare code: an app's stored region, a box's placement, a
// move's endpoint. "" is the home.
func ForCode(code, home string, n Names) Label {
	if name, ok := registry.FleetPlacement(code); ok {
		return Label{Code: code, Fleet: name, Text: fleetWord + name}
	}
	display := code
	if display == "" {
		display = home
	}
	if display == "" {
		return Label{Text: homeText}
	}
	l := Label{Code: display, Text: display}
	if r, ok := geo.LookupAWSRegion(n.aws[display]); ok {
		l.Place = r.Place
		l.Text = City(r.Place) + " (" + display + ")"
	}
	return l
}

// ForRecord labels an instance record: fleet first, then a pool of the
// everywhere class, then the everywhere class, then its region.
func ForRecord(rec provision.Record, home string, n Names) Label {
	if _, ok := registry.FleetPlacement(rec.Region); ok {
		return ForCode(rec.Region, home, n)
	}
	if provision.ServedEverywhere(rec) {
		return everywhere(rec.Region, rec.Pool, home, n)
	}
	l := ForCode(rec.Region, home, n)
	l.Pool = rec.Pool
	return l
}

// ForRoute labels a registry row that has no record in hand, by the same
// table, with the row's half of the class rule.
func ForRoute(rt registry.Route, home string, n Names) Label {
	if _, ok := registry.FleetPlacement(rt.Region); ok {
		return ForCode(rt.Region, home, n)
	}
	if provision.RouteServedEverywhere(rt) {
		return everywhere(rt.Region, rt.Pool, home, n)
	}
	l := ForCode(rt.Region, home, n)
	l.Pool = rt.Pool
	return l
}

// everywhere is the everywhere class's label: "pool <name>" for a named
// pool, else "every region". Code and Place still say where the record
// lives.
func everywhere(code, pool, home string, n Names) Label {
	l := ForCode(code, home, n)
	l.Everywhere, l.Pool = true, pool
	if pool != "" {
		l.Text = poolWord + pool
	} else {
		l.Text = everywhereText
	}
	return l
}
```

- [ ] **Step 4: Run them to see them pass**

Run: `go test ./internal/regionlabel/ -count=1 && go vet ./internal/regionlabel/`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/regionlabel/
git commit -m "region labels: the regionlabel package, names and constructors (plan 1 task 2)"
```

---

### Task 3: Move phrases

**Files:**
- Create: `internal/regionlabel/move.go`
- Create: `internal/regionlabel/move_test.go`

**Interfaces:**
- Consumes: `ForCode` (Task 2); `provision.Move*` and `provision.Offline*` state constants.
- Produces: `func MovePhrase(rec provision.Record, home string, n Names) string` ("" with no move or an unknown state).

- [ ] **Step 1: Write the failing tests**

`internal/regionlabel/move_test.go`:
```go
package regionlabel

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/carlosframework/platform/internal/provision"
)

// stateConsts returns every string constant in the const block of file that
// declares anchor: the Phase 1 states (provision.go, anchor MovePreparing)
// and the offline states (offline_move.go, anchor OfflineStaging). A state
// added to either block without a class fails TestEveryMoveStateHasAPhrase.
func stateConsts(t *testing.T, file, anchor string) map[string]string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), filepath.Join("..", "provision", file), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.CONST {
			continue
		}
		out, hasAnchor := map[string]string{}, false
		for _, s := range g.Specs {
			vs := s.(*ast.ValueSpec)
			for i, name := range vs.Names {
				hasAnchor = hasAnchor || name.Name == anchor
				if i < len(vs.Values) {
					if lit, ok := vs.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
						v, _ := strconv.Unquote(lit.Value)
						out[name.Name] = v
					}
				}
			}
		}
		if hasAnchor {
			return out
		}
	}
	t.Fatalf("no const block in %s declares %s", file, anchor)
	return nil
}

func TestEveryMoveStateHasAPhrase(t *testing.T) {
	t.Parallel()
	for _, block := range []struct{ file, anchor string }{
		{"provision.go", "MovePreparing"}, {"offline_move.go", "OfflineStaging"},
	} {
		for name, state := range stateConsts(t, block.file, block.anchor) {
			if moveClasses[state] == moveUnknown {
				t.Errorf("%s (%q) has no move class: add it to moveClasses", name, state)
			}
		}
	}
}

func TestMovePhraseByClass(t *testing.T) {
	t.Parallel()
	n := names()
	at := func(state string) provision.Record {
		r := rec("uk", "", "")
		r.Move = &provision.MoveState{ID: "mv_abcdefghijklmnopqrstuvwxyz", From: "uk", To: "au", State: state}
		return r
	}
	for state, want := range map[string]string{
		provision.MovePreparing:    "moving to Sydney (au)",
		provision.MoveReady:        "moving to Sydney (au)",
		provision.MoveCutting:      "moving to Sydney (au)",
		provision.OfflineStaging:   "moving to Sydney (au)",
		provision.OfflineStopping:  "moving to Sydney (au)",
		provision.OfflineSealing:   "moving to Sydney (au)",
		provision.OfflineSealed:    "moving to Sydney (au)",
		provision.MoveLanding:      "arriving from London (uk)",
		provision.MoveCommitted:    "arriving from London (uk)",
		provision.OfflineLanding:   "arriving from London (uk)",
		provision.OfflineLanded:    "arriving from London (uk)",
		provision.OfflineOpen:      "arriving from London (uk)",
		provision.OfflineFinishing: "arriving from London (uk)",
		provision.MoveAborting:     "returning from Sydney (au)",
		provision.MoveReverting:    "returning from Sydney (au)",
		provision.MoveRollingBack:  "returning from Sydney (au)",
		provision.MoveStuck:        "returning from Sydney (au)",
		provision.OfflineReverting: "returning from Sydney (au)",
		"a-state-from-a-newer-box": "",
	} {
		if got := MovePhrase(at(state), "ie", n); got != want {
			t.Errorf("%s: %q, want %q", state, got, want)
		}
	}
	if got := MovePhrase(rec("uk", "", ""), "ie", n); got != "" {
		t.Fatalf("no move: %q", got)
	}
}

// TestMovePhraseFollowsTheFlip: Review Focus 4, through the real offline
// transitions. Before the flip the record is still in uk; the flip moves
// the record to au and the phrase turns round; an abort of a landing puts
// the record back and says it is returning.
func TestMovePhraseFollowsTheFlip(t *testing.T) {
	t.Parallel()
	n := names()
	r := rec("uk", "", "")
	const id = "mv_abcdefghijklmnopqrstuvwxyz"
	r.Move = &provision.MoveState{Kind: provision.MoveKindOffline, ID: id, From: "uk", To: "au", State: provision.OfflineSealed}
	if got := ForRecord(r, "ie", n).Text + ", " + MovePhrase(r, "ie", n); got != "London (uk), moving to Sydney (au)" {
		t.Fatalf("sealed: %q", got)
	}
	if err := provision.OfflineFlip(id)(&r); err != nil {
		t.Fatal(err)
	}
	if got := ForRecord(r, "ie", n).Text + ", " + MovePhrase(r, "ie", n); got != "Sydney (au), arriving from London (uk)" {
		t.Fatalf("flipped: %q", got)
	}
	if err := provision.OfflineAbort(id)(&r); err != nil {
		t.Fatal(err)
	}
	if got := ForRecord(r, "ie", n).Text + ", " + MovePhrase(r, "ie", n); got != "London (uk), returning from Sydney (au)" {
		t.Fatalf("aborted landing: %q", got)
	}
}
```
(`names()` and `rec()` are Task 2's helpers in the same package.)

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./internal/regionlabel/ -run 'Move' -count=1`
Expected: FAIL to build, `undefined: moveClasses`.

- [ ] **Step 3: Implement**

`internal/regionlabel/move.go`:
```go
package regionlabel

import "github.com/carlosframework/platform/internal/provision"

// moveClass is where a move stands against its flip (spec §3.3). rec.Move
// stays on the record through landing, opening, finishing and a return, so
// "has a move" is not "moving forward".
type moveClass int

const (
	moveUnknown moveClass = iota
	moveBeforeFlip
	moveArriving
	moveReturning
)

// moveClasses maps every Phase 1 and offline state. TestEveryMoveStateHasAPhrase
// fails when either const block grows a state this map does not name.
var moveClasses = map[string]moveClass{
	provision.MovePreparing:    moveBeforeFlip,
	provision.MoveReady:        moveBeforeFlip,
	provision.MoveCutting:      moveBeforeFlip,
	provision.OfflineStaging:   moveBeforeFlip,
	provision.OfflineStopping:  moveBeforeFlip,
	provision.OfflineSealing:   moveBeforeFlip,
	provision.OfflineSealed:    moveBeforeFlip,
	provision.MoveLanding:      moveArriving,
	provision.MoveCommitted:    moveArriving,
	provision.OfflineLanding:   moveArriving,
	provision.OfflineLanded:    moveArriving,
	provision.OfflineOpen:      moveArriving,
	provision.OfflineFinishing: moveArriving,
	provision.MoveAborting:     moveReturning,
	provision.MoveReverting:    moveReturning,
	provision.MoveRollingBack:  moveReturning,
	provision.MoveStuck:        moveReturning,
	provision.OfflineReverting: moveReturning,
}

// The move phrases (copy row RC-4).
const (
	phraseMovingTo      = "moving to "
	phraseArrivingFrom  = "arriving from "
	phraseReturningFrom = "returning from "
)

// MovePhrase is the phrase beside an instance's label while its record
// carries a move: "" with none, and "" for a state this build does not know
// (never a guess). The label itself is always the record's region.
func MovePhrase(rec provision.Record, home string, n Names) string {
	m := rec.Move
	if m == nil {
		return ""
	}
	switch moveClasses[m.State] {
	case moveBeforeFlip:
		return phraseMovingTo + ForCode(m.To, home, n).Text
	case moveArriving:
		return phraseArrivingFrom + ForCode(m.From, home, n).Text
	case moveReturning:
		return phraseReturningFrom + ForCode(m.To, home, n).Text
	}
	return ""
}
```

- [ ] **Step 4: Run them to see them pass**

Run: `go test ./internal/regionlabel/ -count=1 && go vet ./internal/regionlabel/`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/regionlabel/move.go internal/regionlabel/move_test.go
git commit -m "region labels: phase-aware move phrases (plan 1 task 3)"
```

---

### Task 4: The console's name map

**Files:**
- Create: `internal/console/regionnames.go`
- Create: `internal/console/regionbudget_test.go` (Steps 1 and 2, at the base)
- Create: `internal/console/regionnames_test.go`
- Modify: `internal/console/server.go` (the `Server` struct, beside `boxReports`, ~:1194)
- Modify: `cmd/console/main.go` (:560-563 the change-index arming; `armChangeIndex` :1612)
- Modify: `cmd/console/changeindex_test.go` (:36, :47, the two `armChangeIndex` calls)

**Interfaces:**
- Consumes: `regionlabel.NamesFrom` (Task 2); `edgesfile.ReadSnapshot`, `edgesfile.Prefix`; `release.ChangeWatch.Gen`, `release.ChangeIndexBackstop`; `Server.homeRegionOut`.
- Produces:
  ```go
  // package console
  func (s *Server) regionNames() regionlabel.Names // the last good map; the zero Names before one
  func (s *Server) regionHome() string             // s.homeRegionOut("")
  func (s *Server) refreshRegionNames(ctx context.Context, gens scopeGens, now time.Time) bool // true when it tried a read
  func (s *Server) RunRegionNames(ctx context.Context, watch *release.ChangeWatch)             // the loop; nil watch: backstop only
  func (s *Server) LoadRegionNames(ctx context.Context) bool                                    // one refresh now (tests in other packages)
  type scopeGens interface{ Gen(scope string) (uint64, bool) }
  // package main (cmd/console)
  func armChangeIndex(getenv func(string) string, hostClaim bool, rel release.Store) (*provision.RecordView, *release.ChangeWatch)
  ```

- [ ] **Step 1: Pin the baseline, before any console code changes**

Tasks 1 to 3 touch no console file, so the console is still the base's (`18b5884b`). Pin what it reads now, so every later task can prove it added no store call (spec §7; Astra plan finding 13) and left `GET /api/cli/apps` byte-identical (§10; finding 15). Create `internal/console/regionbudget_test.go`:
```go
package console

import (
	"context"
	"maps"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// opCountStore counts every store call, across all five release.Store
// methods, by method and the key's first segment ("Get apps", "List status").
type opCountStore struct {
	release.Store
	mu sync.Mutex
	by map[string]int
}

func (c *opCountStore) note(op, key string) {
	seg, _, _ := strings.Cut(key, "/")
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.by == nil {
		c.by = map[string]int{}
	}
	c.by[op+" "+seg]++
}

func (c *opCountStore) Get(ctx context.Context, k string) ([]byte, string, error) {
	c.note("Get", k)
	return c.Store.Get(ctx, k)
}

func (c *opCountStore) Put(ctx context.Context, k string, b []byte, ifMatch string) (string, error) {
	c.note("Put", k)
	return c.Store.Put(ctx, k, b, ifMatch)
}

func (c *opCountStore) List(ctx context.Context, p string) ([]string, error) {
	c.note("List", p)
	return c.Store.List(ctx, p)
}

func (c *opCountStore) ListDirs(ctx context.Context, p string) ([]string, error) {
	c.note("ListDirs", p)
	return c.Store.ListDirs(ctx, p)
}

func (c *opCountStore) Delete(ctx context.Context, k string) error {
	c.note("Delete", k)
	return c.Store.Delete(ctx, k)
}

func (c *opCountStore) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.by = map[string]int{}
}

func (c *opCountStore) snapshot() map[string]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return maps.Clone(c.by)
}

func (c *opCountStore) total() int {
	n := 0
	for _, v := range c.snapshot() {
		n += v
	}
	return n
}

// budgetRequests are the requests whose store calls the labels must not add
// to (spec §7): every page the labels touch and every door they add fields
// to, in a fixed order (the box-report cache is shared between them).
var budgetRequests = []string{
	"GET /a/{sqid}/",
	"GET /a/{sqid}/apps/shop",
	"GET /a/{sqid}/apps/shop/instances",
	"GET /a/{sqid}/apps/shop/instances/" + remoteHost,
	"GET /a/{sqid}/apps/shop/deployments",
	"GET /a/{sqid}/apps/shop/settings",
	"CLI /api/cli/apps/{sqid}/shop/instances",
	"CLI /api/cli/apps/{sqid}/shop/instances/" + remoteHost,
	"CLI /api/cli/apps/{sqid}/list",
	"CLI /api/cli/apps/{sqid}/shop/regions",
	"CLI /api/cli/apps/{sqid}/shop/routes",
}

// writeBudgetEdges names the home ie and writes the three boxes' edges
// files, as later tasks' writeRegionEdges does, so the baseline is measured
// over the same bucket the labels later read.
func writeBudgetEdges(t *testing.T, tb *twoBoxes) {
	t.Helper()
	tb.fx.srv.cfg.HomeRegion = "ie"
	for _, f := range []struct{ machine, placement, aws string }{
		{"box-a", "", "eu-west-1"}, {"box-b", "uk", "eu-west-2"}, {"box-c", "au", "ap-southeast-2"},
	} {
		label := status.Label(f.machine)
		body := `{"v":1,"box":"` + label + `","eip":"192.0.2.10","region":"` + f.aws + `","placement":"` + f.placement + `","hosts":{}}`
		if _, err := tb.fx.rel.Put(context.Background(), "control/edges/"+label+".json", []byte(body), ""); err != nil {
			t.Fatal(err)
		}
	}
}

// measureBudget runs each request once with every store call counted, the
// clock fixed and the DNS guidance's edge fold stubbed (it predates the
// labels), and returns each request's calls.
func measureBudget(t *testing.T, tb *twoBoxes) map[string]map[string]int {
	t.Helper()
	cs := &opCountStore{Store: tb.fx.rel}
	tb.fx.srv.cfg.Releases = cs
	tb.fx.srv.foldEdgeIPs = func(context.Context) []string { return nil }
	clock := time.Now()
	tb.fx.srv.boxReports.now = func() time.Time { return clock }
	out := map[string]map[string]int{}
	for _, req := range budgetRequests {
		kind, path, _ := strings.Cut(req, " ")
		path = strings.ReplaceAll(path, "{sqid}", tb.sqid)
		cs.reset()
		var code int
		if kind == "GET" {
			code, _, _ = get(t, tb.browser, tb.fx.ts.URL+path)
		} else {
			code, _, _ = rawReq(t, http.MethodGet, tb.fx.ts.URL+path, tb.token, "")
		}
		if code != http.StatusOK {
			t.Fatalf("%s = %d", req, code)
		}
		out[req] = cs.snapshot()
	}
	return out
}

// regionBudgetBaseline is measureBudget at the branch base (18b5884b, before
// any region-label code), pasted from Step 2's failing run.
var regionBudgetBaseline = map[string]map[string]int{}

// TestRegionLabelsAddNoStoreReads (spec §7, labels R2-1): no request makes a
// store call the base did not, and /list makes none at all. A request may
// make fewer (Task 10 drops the Running tab's second edges read).
func TestRegionLabelsAddNoStoreReads(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, true)
	writeBudgetEdges(t, tb)
	got := measureBudget(t, tb)
	if len(regionBudgetBaseline) == 0 {
		t.Fatalf("no baseline yet: at the branch base, paste this as regionBudgetBaseline:\n%#v", got)
	}
	for req, calls := range got {
		want, ok := regionBudgetBaseline[req]
		if !ok {
			t.Errorf("%s has no baseline", req)
			continue
		}
		for op, n := range calls {
			if n > want[op] {
				t.Errorf("%s: %d %q calls, %d at the base: the labels added a store call", req, n, op, want[op])
			}
		}
	}
	if calls := got["CLI /api/cli/apps/{sqid}/list"]; len(calls) != 0 {
		t.Errorf("/list made store calls %v, want none", calls)
	}
}

// plainAppListBaseline is GET /api/cli/apps's body at the branch base,
// pasted from Step 2's failing run. The labels never touch that door (§10).
const plainAppListBaseline = ""

func TestPlainAppListIsUnchanged(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, true)
	code, _, body := rawReq(t, http.MethodGet, tb.fx.ts.URL+"/api/cli/apps", tb.token, "")
	if code != http.StatusOK {
		t.Fatalf("/api/cli/apps = %d %s", code, body)
	}
	if plainAppListBaseline == "" {
		t.Fatalf("no baseline yet: at the branch base, paste this as plainAppListBaseline:\n%q", body)
	}
	if body != plainAppListBaseline {
		t.Fatalf("GET /api/cli/apps changed:\n got %q\nwant %q", body, plainAppListBaseline)
	}
}
```

- [ ] **Step 2: Run it at the base and paste the two baselines**

Run: `go test ./internal/console/ -run '^(TestRegionLabelsAddNoStoreReads|TestPlainAppListIsUnchanged)$' -count=1 -v`
Expected: FAIL, each test printing a Go literal. Paste the first as `regionBudgetBaseline`'s value and the second as `plainAppListBaseline`'s, run again: PASS. If `/list`'s baseline is not empty, stop and report it: spec §7's "the CLI's `/list` gains only SQLite columns" does not hold at the base. The baselines are pasted once, here, and never again; `TestRegionLabelsAddNoStoreReads` reruns at the end of Tasks 4 and 6 to 10.

- [ ] **Step 3: Write the failing name-map tests**

`internal/console/regionnames_test.go`:
```go
package console

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/regionlabel"
	"github.com/carlosframework/platform/internal/release"
)

// edgesCountStore counts the edges reads, and can refuse the listing or the
// GET of one file.
type edgesCountStore struct {
	release.Store
	mu          sync.Mutex
	lists, gets int
	refuse      bool   // the listing fails
	failGet     string // a key whose GET fails
}

func (c *edgesCountStore) List(ctx context.Context, prefix string) ([]string, error) {
	if strings.HasPrefix(prefix, edgesfile.Prefix) {
		c.mu.Lock()
		c.lists++
		refuse := c.refuse
		c.mu.Unlock()
		if refuse {
			return nil, errors.New("listing refused")
		}
	}
	return c.Store.List(ctx, prefix)
}

func (c *edgesCountStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if strings.HasPrefix(key, edgesfile.Prefix) {
		c.mu.Lock()
		c.gets++
		fail := c.failGet == key
		c.mu.Unlock()
		if fail {
			return nil, "", errors.New("GET refused")
		}
	}
	return c.Store.Get(ctx, key)
}

func (c *edgesCountStore) counts() (lists, gets int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lists, c.gets
}

// fakeGens is a change index whose generation the test moves. It records
// the scopes it was asked for.
type fakeGens struct {
	mu     sync.Mutex
	gen    uint64
	ok     bool
	scopes map[string]int
}

func (f *fakeGens) Gen(scope string) (uint64, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.scopes == nil {
		f.scopes = map[string]int{}
	}
	f.scopes[scope]++
	return f.gen, f.ok
}

// putRegionEdges writes control/edges/<box>.json as a box publishes it: a
// dial address, its AWS region and its placement code, no hosts.
func putRegionEdges(t *testing.T, s release.Store, box, placement, aws string) {
	t.Helper()
	body := fmt.Sprintf(`{"v":1,"box":%q,"eip":"192.0.2.10","region":%q,"placement":%q,"hosts":{}}`, box, aws, placement)
	if _, err := s.Put(context.Background(), edgesfile.Key(box), []byte(body), ""); err != nil {
		t.Fatal(err)
	}
}


func TestRegionNamesSchedule(t *testing.T) {
	t0 := time.Date(2026, 10, 25, 9, 0, 0, 0, time.UTC)
	var st regionNamesState
	if !st.due(t0, 0, false) {
		t.Fatal("the first read is due at once")
	}
	st.tryAt, st.readAt, st.read, st.lastOK, st.backstop = t0, t0, true, true, 30*time.Minute
	st.gen, st.genKnown = 4, true
	for _, c := range []struct {
		name string
		at   time.Duration
		gen  uint64
		ok   bool
		want bool
	}{
		{"quiet, before the backstop", 29 * time.Minute, 4, true, false},
		{"quiet, at the backstop", 30 * time.Minute, 4, true, true},
		{"edges moved, inside the floor", 9 * time.Minute, 5, true, false},
		{"edges moved, at the floor", 10 * time.Minute, 5, true, true},
		{"watch unusable: the backstop alone", 20 * time.Minute, 0, false, false},
	} {
		if got := st.due(t0.Add(c.at), c.gen, c.ok); got != c.want {
			t.Errorf("%s: due = %v, want %v", c.name, got, c.want)
		}
	}
	st.lastOK = false
	if st.due(t0.Add(9*time.Minute), 4, true) || !st.due(t0.Add(10*time.Minute), 4, true) {
		t.Fatal("a failed read is retried at the 10-minute floor, not sooner and not later")
	}
	for i := 0; i < 1000; i++ {
		if b := regionNamesBackstop(); b < 27*time.Minute || b > 33*time.Minute {
			t.Fatalf("backstop %s is outside 30 minutes ±10%%", b)
		}
	}
}

// TestRegionNamesKeepTheOldMapOnFailure: Review Focus 2, and spec §3.2:
// a refused listing, a file that will not read and a file that will not
// parse are each a failed rebuild, the first read included.
func TestRegionNamesKeepTheOldMapOnFailure(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.HomeRegion = "ie"
	cs := &edgesCountStore{Store: fx.rel}
	fx.srv.cfg.Releases = cs
	ctx, t0 := context.Background(), time.Now()
	label := func(code string) string {
		return regionlabel.ForCode(code, fx.srv.regionHome(), fx.srv.regionNames()).Text
	}
	putRegionEdges(t, fx.rel, "box-uk", "uk", "eu-west-2")
	putRegionEdges(t, fx.rel, "box-au", "au", "ap-southeast-2")

	// The first read, with one file refusing its GET: incomplete, so codes.
	cs.failGet = edgesfile.Key("box-au")
	if !fx.srv.refreshRegionNames(ctx, nil, t0) {
		t.Fatal("the first read was not tried")
	}
	if label("uk") != "uk" || label("au") != "au" {
		t.Fatalf("after an incomplete first read: %q, %q; want the codes", label("uk"), label("au"))
	}
	// Retried at the floor, not before; a malformed file is incomplete too.
	cs.failGet = ""
	if _, err := fx.rel.Put(ctx, edgesfile.Key("box-bad"), []byte("{not json"), ""); err != nil {
		t.Fatal(err)
	}
	if fx.srv.refreshRegionNames(ctx, nil, t0.Add(9*time.Minute)) {
		t.Fatal("a failed read is retried at the floor, not after 9 minutes")
	}
	if !fx.srv.refreshRegionNames(ctx, nil, t0.Add(10*time.Minute)) || label("uk") != "uk" {
		t.Fatalf("a malformed file must keep the codes: %q", label("uk"))
	}
	// A complete read takes.
	if err := fx.rel.Delete(ctx, edgesfile.Key("box-bad")); err != nil {
		t.Fatal(err)
	}
	if !fx.srv.refreshRegionNames(ctx, nil, t0.Add(20*time.Minute)) || label("uk") != "London (uk)" || label("au") != "Sydney (au)" {
		t.Fatalf("after a complete read: %q, %q", label("uk"), label("au"))
	}
	// A later refused listing, then a later refused GET, keep that map.
	cs.refuse = true
	fx.srv.refreshRegionNames(ctx, nil, t0.Add(2*time.Hour))
	cs.refuse, cs.failGet = false, edgesfile.Key("box-uk")
	fx.srv.refreshRegionNames(ctx, nil, t0.Add(3*time.Hour))
	if label("uk") != "London (uk)" || label("au") != "Sydney (au)" {
		t.Fatalf("a failed rebuild changed the map: %q, %q", label("uk"), label("au"))
	}
}

// TestRegionNamesRequestBudget is §7's schedule: a quiet day, a busy day,
// the scope asked for, and a generation change reaching the labels at the
// floor and not before.
func TestRegionNamesRequestBudget(t *testing.T) {
	ctx := context.Background()
	day := func(gens *fakeGens, bump bool) (lists, gets int) {
		fx := newConsoleFixture(t)
		cs := &edgesCountStore{Store: fx.rel}
		fx.srv.cfg.Releases = cs
		putRegionEdges(t, fx.rel, "box-ie", "", "eu-west-1")
		putRegionEdges(t, fx.rel, "box-uk", "uk", "eu-west-2")
		t0 := time.Now()
		for m := 0; m < 24*60; m++ {
			if bump {
				gens.mu.Lock()
				gens.gen++
				gens.mu.Unlock()
			}
			fx.srv.refreshRegionNames(ctx, gens, t0.Add(time.Duration(m)*time.Minute))
		}
		return cs.counts()
	}
	quiet := &fakeGens{gen: 1, ok: true}
	if lists, gets := day(quiet, false); lists < 44 || lists > 54 || gets != 2*lists {
		t.Fatalf("a quiet day: %d listings and %d GETs, want 44 to 54 listings (48 with no jitter), two GETs each", lists, gets)
	}
	if len(quiet.scopes) != 1 || quiet.scopes[regionNamesScope] == 0 || regionNamesScope != "control/edges" {
		t.Fatalf("the map asked the index for %v, want control/edges alone", quiet.scopes)
	}
	// Busy: the generation moves every minute, so a read every 10 minutes:
	// 144, and never the backstop's 48.
	if lists, gets := day(&fakeGens{ok: true}, true); lists < 140 || lists > 145 || gets != 2*lists {
		t.Fatalf("a busy day: %d listings and %d GETs, want 140 to 145 listings, two GETs each", lists, gets)
	}

	// A generation change reaches the labels at the floor.
	fx := newConsoleFixture(t)
	fx.srv.cfg.HomeRegion = "ie"
	putRegionEdges(t, fx.rel, "box-uk", "uk", "eu-west-2")
	gens := &fakeGens{gen: 7, ok: true}
	t0 := time.Now()
	fx.srv.refreshRegionNames(ctx, gens, t0)
	putRegionEdges(t, fx.rel, "box-au", "au", "ap-southeast-2")
	gens.mu.Lock()
	gens.gen = 8
	gens.mu.Unlock()
	fx.srv.refreshRegionNames(ctx, gens, t0.Add(9*time.Minute))
	if got := regionlabel.ForCode("au", "ie", fx.srv.regionNames()).Text; got != "au" {
		t.Fatalf("inside the floor the new box is already read: %q", got)
	}
	fx.srv.refreshRegionNames(ctx, gens, t0.Add(10*time.Minute))
	if got := regionlabel.ForCode("au", "ie", fx.srv.regionNames()).Text; got != "Sydney (au)" {
		t.Fatalf("at the floor after a generation change: %q, want Sydney (au)", got)
	}
}
```

In `cmd/console/changeindex_test.go`, change the two calls to take both results:
```go
// :36
v, w := armChangeIndex(env(c.val), c.hostClaim, ds)
if got := v != nil; got != c.armed || (w != nil) != c.armed {
	t.Errorf("CARLOS_CHANGE_INDEX=%q host claim %v: armed view %v, watch %v, want both %v", c.val, c.hostClaim, got, w != nil, c.armed)
}
// :47
v, _ := armChangeIndex(func(string) string { return "read" }, false, ds)
```

- [ ] **Step 4: Run them to see them fail**

Run: `go test ./internal/console/ -run 'TestRegionNames' -count=1`
Expected: FAIL to build, `undefined: regionNamesState`.

- [ ] **Step 5: Implement**

`internal/console/regionnames.go`:
```go
package console

import (
	"context"
	"log"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/regionlabel"
	"github.com/carlosframework/platform/internal/release"
)

// The region name map (region labels spec §3.2, §7). It is rebuilt from one
// edges read when the change index shows control/edges at a new generation,
// at most once per regionNamesFloor, else on the backstop. It never polls
// the change index itself: it reads the generation the record view's own
// polls observed (release.ChangeWatch.Gen). Nothing reads edges files while
// rendering.
const (
	regionNamesFloor = 10 * time.Minute
	regionNamesTick  = time.Minute
	regionNamesScope = "control/edges"
)

// scopeGens is the one thing the map asks of the change index.
type scopeGens interface {
	Gen(scope string) (uint64, bool)
}

// regionNamesState is Server.labelNames.
type regionNamesState struct {
	mu       sync.Mutex
	names    regionlabel.Names
	read     bool          // a rebuild has produced names
	lastOK   bool          // the last try succeeded (a complete read)
	readAt   time.Time     // the last rebuild that produced names
	tryAt    time.Time     // the last try, whatever its outcome
	gen      uint64        // control/edges' generation when names were last read
	genKnown bool          // ... and whether the watch could vouch for it
	backstop time.Duration // this cycle's jittered backstop
}

// due says whether a rebuild should be tried at now, given the scope's
// generation (genOK false: the watch cannot vouch, so only the backstop
// counts). A failed or incomplete try is retried at the floor.
func (st *regionNamesState) due(now time.Time, gen uint64, genOK bool) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	switch {
	case st.tryAt.IsZero():
		return true
	case !st.lastOK:
		return now.Sub(st.tryAt) >= regionNamesFloor
	case genOK && (!st.genKnown || gen != st.gen):
		return now.Sub(st.tryAt) >= regionNamesFloor
	}
	return now.Sub(st.readAt) >= st.backstop
}

// regionNamesBackstop is release.ChangeIndexBackstop jittered by up to 10%
// either way, drawn once per cycle.
func regionNamesBackstop() time.Duration {
	b := release.ChangeIndexBackstop
	return b - b/10 + rand.N(b/5)
}

// regionNames is the last good map; the zero Names (every label its code)
// before one.
func (s *Server) regionNames() regionlabel.Names {
	s.labelNames.mu.Lock()
	defer s.labelNames.mu.Unlock()
	return s.labelNames.names
}

// regionHome is the home's name every label folds "" into: claims-aware,
// as homeRegionOut is.
func (s *Server) regionHome() string { return s.homeRegionOut("") }

// refreshRegionNames tries one rebuild when it is due, and reports whether
// it tried. A failed listing, and a read that is not complete (a file that
// would not read or parse), is a failed rebuild (spec §3.2): the old map
// stays, before the first success every label is its code, and the next
// try is at the floor. A partial read is never folded: a missing file can
// change which AWS region wins a code's vote.
func (s *Server) refreshRegionNames(ctx context.Context, gens scopeGens, now time.Time) bool {
	if s.cfg.Releases == nil {
		return false
	}
	var gen uint64
	var genOK bool
	if gens != nil {
		gen, genOK = gens.Gen(regionNamesScope)
	}
	st := &s.labelNames
	if !st.due(now, gen, genOK) {
		return false
	}
	snap, err := edgesfile.ReadSnapshot(ctx, s.cfg.Releases)
	st.mu.Lock()
	defer st.mu.Unlock()
	st.tryAt = now
	switch {
	case err != nil:
		log.Printf("console: region names: listing %s: %v; labels keep the names read %s", edgesfile.Prefix, err, readWhen(st))
		st.lastOK = false
		return true
	case !snap.Complete:
		log.Printf("console: region names: an edges file under %s would not read or parse; labels keep the names read %s", edgesfile.Prefix, readWhen(st))
		st.lastOK = false
		return true
	}
	st.names = regionlabel.NamesFrom(snap, s.regionHome())
	st.read, st.lastOK = true, true
	st.readAt, st.gen, st.genKnown = now, gen, genOK
	st.backstop = regionNamesBackstop()
	return true
}

// readWhen says when the held names were read, for the two log lines.
func readWhen(st *regionNamesState) string {
	if !st.read {
		return "never (labels are codes until a read succeeds)"
	}
	return "at " + st.readAt.UTC().Format(time.RFC3339)
}

// RunRegionNames keeps the map: a try at start, then a due check every
// minute (no request unless due). watch is the record view's change watch,
// nil when the index is not armed (the backstop alone).
func (s *Server) RunRegionNames(ctx context.Context, watch *release.ChangeWatch) {
	var gens scopeGens
	if watch != nil {
		gens = watch
	}
	for {
		rctx, cancel := context.WithTimeout(ctx, instanceStoreTimeout)
		s.refreshRegionNames(rctx, gens, time.Now())
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-time.After(regionNamesTick):
		}
	}
}

// LoadRegionNames is one refresh now, for callers outside this package that
// need the map before they serve (the CLI's end-to-end tests). It reads
// only when a read is due.
func (s *Server) LoadRegionNames(ctx context.Context) bool {
	return s.refreshRegionNames(ctx, nil, time.Now())
}
```

In `internal/console/server.go`, add to the `Server` struct after `boxReports boxReportCache`:
```go
	// labelNames is the region name map the labels read (regionnames.go),
	// rebuilt from one edges read at most every 10 minutes. The zero value
	// is "nothing read yet": every label is its code.
	labelNames regionNamesState
```

In `cmd/console/main.go`, `armChangeIndex` returns the watch it builds:
```go
func armChangeIndex(getenv func(string) string, hostClaim bool, rel release.Store) (*provision.RecordView, *release.ChangeWatch) {
	if getenv("CARLOS_CHANGE_INDEX") != "read" {
		return nil, nil
	}
	if hostClaim {
		log.Printf("console: change index: CARLOS_CHANGE_INDEX=read is ignored on a host-claim console, whose sweeps are off")
		return nil, nil
	}
	w := release.NewChangeWatch(rel)
	v := provision.NewRecordView(rel, w)
	log.Printf("console: change index armed: the run and seed sweeps read the record view (backstop %s)", release.ChangeIndexBackstop)
	return v, w
}
```
and the call site (:560) becomes:
```go
	var edgesWatch *release.ChangeWatch
	if v, w := armChangeIndex(os.Getenv, cfg.HostClaim, rel); v != nil {
		srv.SetRecordView(v)
		go recordViewBackstopLoop(context.Background(), v)
		edgesWatch = w
	}
	// The region labels' name map (region labels spec §3.2): one edges read
	// at start, then at most every 10 minutes on a generation change, else
	// every 30 (±10%).
	go srv.RunRegionNames(context.Background(), edgesWatch)
```

- [ ] **Step 6: Run them to see them pass, and measure with the map read**

In `TestRegionLabelsAddNoStoreReads`, after `writeBudgetEdges(t, tb)`, add the line below, so this run and every later one measures with the name map read (the read itself happens before the counting store is installed and is the map's, not a page's):
```go
	tb.fx.srv.refreshRegionNames(context.Background(), nil, time.Now())
```
Run: `go test ./internal/console/ -run 'TestRegionNames|TestRegionLabelsAddNoStoreReads|TestPlainAppListIsUnchanged' -count=1 && go test ./cmd/console/ -run 'ChangeIndex' -count=1 && go vet ./internal/console/ ./cmd/console/`
Expected: PASS.

- [ ] **Step 7: Commit**

```bash
git add internal/console/regionbudget_test.go internal/console/regionnames.go internal/console/regionnames_test.go internal/console/server.go cmd/console/main.go cmd/console/changeindex_test.go
git commit -m "region labels: the console's region name map, on the change index and its backstop (plan 1 task 4)"
```

---

### Task 5: The app's stored region and fleet, from SQLite and rows in hand

**Files:**
- Create: `internal/console/regionfacts.go`
- Create: `internal/console/regionfacts_test.go`
- Modify: `internal/console/fleets.go` (`appPlacement`, :490-511)
- Modify: `internal/console/server.go` (`Server` struct: the `listRoutes` seam beside `appRegionOf`, ~:918)

**Interfaces:**
- Consumes: `regionlabel.ForCode`, `Server.regionNames`, `Server.regionHome` (Task 4); `Store.AppPlacement`, `Server.appRegion`, `registry.FleetPlacement`.
- Produces:
  ```go
  type appRegionFacts struct {
      Known  bool              // false: the placement or region could not be read; lists show a dash
      Fleet  string            // the customer fleet's name, when placed on one
      Label  regionlabel.Label // the stored region's label, or the fleet's ("fleet <name>")
      Source string            // apps.region_source
  }
  func (f appRegionFacts) Text() string           // label text, "fleet <name>", or "" when unknown
  func (f appRegionFacts) Code() string           // display code, the fleet/<name> value, or "" when unknown
  func (f appRegionFacts) Sentence() string       // RC-18a or RC-18d, "" when unknown
  func (f appRegionFacts) SourceSentence() string // RC-19, "" for a fleet or a source with no sentence
  func fleetFromRoutes(routes []registry.Route, sqid, app string) string
  func (s *Server) registryRoutes() ([]registry.Route, bool)
  func (s *Server) regionFactsFor(acct *Account, app, routeFleet string, routesOK bool) appRegionFacts
  type regionCount struct{ Text string; N int }
  func (c regionCount) Line() string                 // RC-15
  func (c regionCount) InLine() string               // RC-20 element
  func elsewhereCounts(routes []RouteView, sqid string, stored appRegionFacts) []regionCount
  var regionLabelCopy regionLabelCopyStrings
  ```
  `RouteView.Region` is added in Task 6; `elsewhereCounts` reads it, so this task adds the field (`Region regionlabel.Label`) to `RouteView` (view.go, after `Provisioned`), filled in Task 6.

- [ ] **Step 1: Write the failing tests**

`internal/console/regionfacts_test.go`:
```go
package console

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/regionlabel"
	"github.com/carlosframework/platform/internal/registry"
)

// TestRegionFactsByCase is §10's §3.4 list: an unpooled app, a pooled app
// storing uk, a fleet app, a legacy route-only fleet app, an unread
// registry. All of it from SQLite and rows in hand: zero store calls.
func TestRegionFactsByCase(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.HomeRegion = "ie"
	putRegionEdges(t, fx.rel, "box-ie", "", "eu-west-1")
	putRegionEdges(t, fx.rel, "box-uk", "uk", "eu-west-2")
	fx.srv.refreshRegionNames(context.Background(), nil, time.Now())
	cs := &opCountStore{Store: fx.rel} // Task 4: every Store method counted
	fx.srv.cfg.Releases = cs
	now := time.Now()
	acct := &Account{ID: OpsAccountID, Sqid: fx.sqid}
	mustCreate := func(app, region, source string) {
		if _, err := fx.st.CreateAppInRegion(OpsAccountID, app, "paul@keymail.dev", region, source, now); err != nil {
			t.Fatal(err)
		}
	}
	mustCreate("shop", "", "default")
	mustCreate("blog", "uk", "timezone") // a pooled manifest would not change this: the manifest is never read
	mustCreate("cart", "", "chosen")
	if err := fx.st.SetAppPlacement(OpsAccountID, "cart", "fleet/private"); err != nil {
		t.Fatal(err)
	}
	mustCreate("legacy", "", "")
	legacyRows := []registry.Route{{Host: "legacy.shop.example.com", Kind: "instance", App: "legacy", Account: fx.sqid, Region: "fleet/private"}}

	for _, c := range []struct {
		app            string
		routes         []registry.Route
		routesOK       bool
		text, sentence string
		source         string
	}{
		{"shop", nil, true, "Dublin (ie)", "This app's region is Dublin (ie).", "The platform default."},
		{"blog", nil, true, "London (uk)", "This app's region is London (uk).", "From your timezone when the app was created."},
		{"cart", nil, true, "fleet private", "This app runs on your fleet private.", ""},
		{"legacy", legacyRows, true, "fleet private", "This app runs on your fleet private.", ""},
		{"legacy", nil, false, "", "", ""},
		{"cart", nil, false, "fleet private", "This app runs on your fleet private.", ""}, // the store's placement needs no registry
	} {
		f := fx.srv.regionFactsFor(acct, c.app, fleetFromRoutes(c.routes, fx.sqid, c.app), c.routesOK)
		if f.Text() != c.text || f.Sentence() != c.sentence || f.SourceSentence() != c.source {
			t.Errorf("%s (registry read %v): %q / %q / %q, want %q / %q / %q", c.app, c.routesOK,
				f.Text(), f.Sentence(), f.SourceSentence(), c.text, c.sentence, c.source)
		}
	}
	if n := cs.total(); n != 0 {
		t.Fatalf("the stored-region facts made %d store calls, want 0", n)
	}
}

// TestFleetFromRoutesIsAppPlacementsFallback pins appPlacement's legacy
// route fallback (TestAppPlacementFallsBackToRouteWhenStoreEmpty's shape,
// with neutral names) to the shared function, and its account and app scope.
func TestFleetFromRoutesIsAppPlacementsFallback(t *testing.T) {
	fx := newConsoleFixture(t)
	if _, err := fx.st.CreateAppIn(OpsAccountID, "legacy", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	reg := openTestReg(t, fx)
	for _, rt := range []registry.Route{
		{Host: "other.shop.example.com", Kind: "instance", App: "legacy", Account: "bac", Region: "fleet/theirs"},
		{Host: "sibling.shop.example.com", Kind: "instance", App: "shop", Account: fx.sqid, Region: "fleet/wrong"},
		{Host: "legacy.shop.example.com", Kind: "instance", App: "legacy", Account: fx.sqid, Region: "fleet/private"},
	} {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	got, err := fx.srv.appPlacement(reg, &Account{ID: OpsAccountID, Sqid: fx.sqid}, "legacy")
	if err != nil || got != "fleet/private" {
		t.Fatalf("appPlacement = %q %v, want fleet/private", got, err)
	}
	routes, _ := reg.List()
	if got := fleetFromRoutes(routes, fx.sqid, "legacy"); got != "fleet/private" {
		t.Fatalf("fleetFromRoutes = %q", got)
	}
}

func TestRegistryRoutesSeamAndFailure(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.listRoutes = func() ([]registry.Route, error) { return nil, errors.New("registry unreadable") }
	if _, ok := fx.srv.registryRoutes(); ok {
		t.Fatal("an unreadable registry reads as read")
	}
	fx.srv.listRoutes = nil
	fx.srv.cfg.Registry = ""
	if _, ok := fx.srv.registryRoutes(); ok {
		t.Fatal("a console with no registry reads as read (and would have made a temp database)")
	}
}

func TestElsewhereCounts(t *testing.T) {
	n := regionlabel.NamesFrom(edgesSnapOf("ie:eu-west-1", "uk:eu-west-2", "au:ap-southeast-2"), "ie")
	row := func(acct, code string, everywhere bool) RouteView {
		l := regionlabel.ForCode(code, "ie", n)
		if everywhere {
			l.Everywhere, l.Text = true, "every region"
		}
		return RouteView{Account: acct, Region: l}
	}
	stored := appRegionFacts{Known: true, Label: regionlabel.ForCode("", "ie", n)}
	routes := []RouteView{
		row("bab", "", false), row("bab", "uk", false), row("bab", "uk", false), row("bab", "au", false),
		row("bab", "uk", true), // served everywhere: not "elsewhere"
		row("bac", "uk", false), // another account's row: never counted
	}
	got := elsewhereCounts(routes, "bab", stored)
	if len(got) != 2 || got[0].Line() != "also in London (uk): 2 instances" || got[1].Line() != "also in Sydney (au): 1 instance" {
		t.Fatalf("elsewhere = %+v", got)
	}
	if elsewhereCounts(routes, "bab", appRegionFacts{}) != nil {
		t.Fatal("an unknown stored region has no elsewhere")
	}
}

// edgesSnapOf builds a snapshot from "code:aws" pairs, the home's code
// written as its name.
func edgesSnapOf(pairs ...string) edgesSnapshot {
	var s edgesSnapshot
	s.Complete = true
	for i, p := range pairs {
		code, aws, _ := strings.Cut(p, ":")
		s.Files = append(s.Files, edgesFilePlacementView{V: 1, Box: "box-" + string(rune('a'+i)), Placement: code, Region: aws})
	}
	return s
}

func TestRegionLabelCopyHasNoEmDash(t *testing.T) {
	for _, s := range regionLabelCopy.all() {
		if strings.ContainsRune(s, '—') {
			t.Errorf("em dash in %q", s)
		}
	}
}
```
(`edgesSnapshot` and `edgesFilePlacementView` are the console's existing aliases of `edgesfile.Snapshot` and `edgesfile.PlacementView`, `instancesplacement.go:79` and `:38`.)

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./internal/console/ -run 'TestRegionFacts|TestFleetFromRoutes|TestRegistryRoutesSeam|TestElsewhereCounts|TestRegionLabelCopy' -count=1`
Expected: FAIL to build, `undefined: appRegionFacts`.

- [ ] **Step 3: Implement**

`internal/console/regionfacts.go`:
```go
package console

import (
	"fmt"
	"log"
	"sort"

	"github.com/carlosframework/platform/internal/regionlabel"
	"github.com/carlosframework/platform/internal/registry"
)

// regionLabelCopy is every console string the region labels add (copy rows
// RC-14, RC-15, RC-18 (a, c, d, e), RC-19, RC-20, RL-S1; the labels themselves, RC-1 to
// RC-4b, live in internal/regionlabel). Change none without a copy review.
type regionLabelCopyStrings struct {
	StoredIs      string // RC-18a: label
	OnFleet       string // RC-18d: fleet name (the Running tab's existing sentence)
	PooledStart   string // RC-18c: label
	PooledCant    string // RC-18e: label
	SourceChosen  string // RC-19
	SourceTZ      string // RC-19
	SourceIP      string // RC-19
	SourceDefault string // RC-19
	ElsewhereOne  string // RC-15: label, count
	ElsewhereMany string // RC-15: label, count
	CountIn       string // RC-20: count, label
	CountJoin     string // RC-20's joiner
	ChangeFleet   string // RC-14
	SeeRunning    string // RL-S1
}

var regionLabelCopy = regionLabelCopyStrings{
	StoredIs:      "This app's region is %s.",
	OnFleet:       "This app runs on your fleet %s.",
	PooledStart:   "New pooled instances start in %s.",
	PooledCant:    "New pooled instances can't start in %s right now. Pass a region to place one elsewhere.",
	SourceChosen:  "Chosen when the app was created.",
	SourceTZ:      "From your timezone when the app was created.",
	SourceIP:      "From your network location when the app was created.",
	SourceDefault: "The platform default.",
	ElsewhereOne:  "also in %s: %d instance",
	ElsewhereMany: "also in %s: %d instances",
	CountIn:       "%d in %s",
	CountJoin:     ", ",
	ChangeFleet:   "Change fleet",
	SeeRunning:    "See Running for where new instances start.",
}

func (c regionLabelCopyStrings) all() []string {
	return []string{c.StoredIs, c.OnFleet, c.PooledStart, c.PooledCant, c.SourceChosen, c.SourceTZ, c.SourceIP,
		c.SourceDefault, c.ElsewhereOne, c.ElsewhereMany, c.CountIn, c.CountJoin, c.ChangeFleet, c.SeeRunning}
}

func (p page) RegionLabelCopy() regionLabelCopyStrings { return regionLabelCopy }

// appRegionFacts is an app's stored region or fleet as the pages, /list and
// the account app list show it (spec §3.4, labels 2 and R3-3): SQLite and
// the registry rows a request already listed. Never appDefault, never a
// store request.
type appRegionFacts struct {
	Known  bool
	Fleet  string            // the fleet's name; Label is then the fleet's ("fleet <name>")
	Label  regionlabel.Label // the stored region's label, or the fleet's
	Source string
}

func (f appRegionFacts) Text() string {
	if !f.Known {
		return ""
	}
	return f.Label.Text
}

func (f appRegionFacts) Code() string {
	if !f.Known {
		return ""
	}
	return f.Label.Code
}

func (f appRegionFacts) Sentence() string {
	switch {
	case !f.Known:
		return ""
	case f.Fleet != "":
		return fmt.Sprintf(regionLabelCopy.OnFleet, f.Fleet)
	}
	return fmt.Sprintf(regionLabelCopy.StoredIs, f.Label.Text)
}

func (f appRegionFacts) SourceSentence() string {
	if !f.Known || f.Fleet != "" {
		return ""
	}
	switch f.Source {
	case "chosen":
		return regionLabelCopy.SourceChosen
	case "timezone":
		return regionLabelCopy.SourceTZ
	case "ip":
		return regionLabelCopy.SourceIP
	case "default":
		return regionLabelCopy.SourceDefault
	}
	return ""
}

// fleetFromRoutes is appPlacement's legacy fallback over rows already
// listed: the first fleet placement among sqid/app's rows, compared on the
// raw account column exactly as appPlacement always has (fleets.go).
func fleetFromRoutes(routes []registry.Route, sqid, app string) string {
	for _, rt := range routes {
		if rt.Account != sqid || rt.App != app {
			continue
		}
		if _, ok := registry.FleetPlacement(rt.Region); ok {
			return rt.Region
		}
	}
	return ""
}

// registryRoutes lists the console box's registry once for a request that
// folds many apps (/list, the platform fleet page). ok is false when it
// cannot be read, or when this console serves no registry (opening "" would
// make a throwaway database and answer "no routes").
func (s *Server) registryRoutes() ([]registry.Route, bool) {
	if s.listRoutes != nil {
		routes, err := s.listRoutes()
		if err != nil {
			log.Printf("console: region labels: registry: %v", err)
		}
		return routes, err == nil
	}
	if s.cfg.Registry == "" {
		return nil, false
	}
	reg, err := openRegistry(s.cfg.Registry)
	if err != nil {
		log.Printf("console: region labels: open registry: %v", err)
		return nil, false
	}
	routes, err := reg.List()
	if err != nil {
		log.Printf("console: region labels: list registry: %v", err)
		return nil, false
	}
	return routes, true
}

// regionFactsFor is appPlacement's answer and the stored region, from the
// store's columns and a route fleet the caller already folded from rows it
// listed (routeFleet, with routesOK false when that listing failed). An
// unread fact is unknown: never the home by default.
func (s *Server) regionFactsFor(acct *Account, app, routeFleet string, routesOK bool) appRegionFacts {
	placed, err := s.store.AppPlacement(acct.ID, app)
	if err != nil {
		log.Printf("console: region labels %s/%s: placement: %v", acct.Sqid, app, err)
		return appRegionFacts{}
	}
	if placed == "" {
		if !routesOK {
			return appRegionFacts{}
		}
		placed = routeFleet
	}
	if name, ok := registry.FleetPlacement(placed); ok {
		return appRegionFacts{Known: true, Fleet: name, Label: regionlabel.ForCode(placed, s.regionHome(), s.regionNames())}
	}
	region, source, err := s.appRegion(acct.ID, app)
	if err != nil {
		log.Printf("console: region labels %s/%s: region: %v", acct.Sqid, app, err)
		return appRegionFacts{}
	}
	return appRegionFacts{Known: true, Label: regionlabel.ForCode(region, s.regionHome(), s.regionNames()), Source: source}
}

// regionCount is how many of an app's instances one label covers.
type regionCount struct {
	Text string
	N    int
}

// Line is RC-15.
func (c regionCount) Line() string {
	if c.N == 1 {
		return fmt.Sprintf(regionLabelCopy.ElsewhereOne, c.Text, c.N)
	}
	return fmt.Sprintf(regionLabelCopy.ElsewhereMany, c.Text, c.N)
}

// InLine is one element of RC-20.
func (c regionCount) InLine() string { return fmt.Sprintf(regionLabelCopy.CountIn, c.N, c.Text) }

// elsewhereCounts is RC-15's counts (spec §3.4, labels 3): the viewed
// account's non-platform rows whose label is not the stored region's,
// grouped by label, in label order. A row served everywhere is not
// elsewhere. Nothing is said when the stored region is unknown.
func elsewhereCounts(routes []RouteView, sqid string, stored appRegionFacts) []regionCount {
	if !stored.Known {
		return nil
	}
	home := stored.Text()
	by := map[string]int{}
	for _, rt := range routes {
		if rt.Account != sqid || rt.Platform || rt.Region.Everywhere || rt.Region.Text == "" || rt.Region.Text == home {
			continue
		}
		by[rt.Region.Text]++
	}
	return sortedCounts(by)
}

// sortedCounts orders label counts by label.
func sortedCounts(by map[string]int) []regionCount {
	if len(by) == 0 {
		return nil
	}
	out := make([]regionCount, 0, len(by))
	for text, n := range by {
		out = append(out, regionCount{Text: text, N: n})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Text < out[j].Text })
	return out
}
```

`fleets.go` `appPlacement`'s fallback becomes:
```go
	routes, err := reg.List()
	if err != nil {
		return "", err
	}
	return fleetFromRoutes(routes, acct.Sqid, app), nil
```

`server.go`, beside `appRegionOf` (~:918), add:
```go
	// listRoutes is registryRoutes' TEST SEAM (nil in production): a
	// test counts how often a request lists the registry, or makes the
	// listing fail.
	listRoutes func() ([]registry.Route, error)
```

`view.go`, `RouteView`, after `Provisioned bool`:
```go
	// Region is where this row runs, as the labels show it (region labels
	// spec §3.1): from the instance record when the row has one, else from
	// the registry row. Moving is the record's move phrase (§3.3), "" with
	// no move. Both are zero on a view assembled without a remote source.
	Region regionlabel.Label
	Moving string
```

- [ ] **Step 4: Run them to see them pass**

Run: the Step 2 command, then `go test ./internal/console/ -run 'TestAppPlacement|TestPlace' -count=1`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/console/regionfacts.go internal/console/regionfacts_test.go internal/console/fleets.go internal/console/server.go internal/console/view.go
git commit -m "region labels: stored region and fleet facts from SQLite and rows in hand (plan 1 task 5)"
```

---

### Task 6: Labels on rows: Running, the instance page, the overview's addresses

**Files:**
- Modify: `internal/console/remoteinstances.go` (`remoteRows` :276, `remoteSource` :428)
- Modify: `internal/console/view.go` (`AppView`; `Assemble` :593-680; `addRemoteRows` :691-745)
- Modify: `internal/console/overview.go` (`InstanceRow` :257, `assembleInstanceRows` :276-308)
- Modify: `internal/console/flow.go` (`FlowAddress` :101, the build at :198-205)
- Modify: `internal/console/templates/app_instances.html` (table head, group `colspan`, `instance_row`)
- Modify: `internal/console/templates/app_instance.html` (the facts list, :14-16)
- Modify: `internal/console/templates/flow.html` (:35-38)
- Create: `internal/console/regionlabels_test.go`

**Interfaces:**
- Consumes: `regionlabel.ForRecord`, `ForRoute`, `MovePhrase` (Tasks 2, 3); `Server.regionNames`, `regionHome` (Task 4); `fleetFromRoutes`, `RouteView.Region`/`Moving` (Task 5).
- Produces: `remoteRows.labels bool`, `.home string`, `.names regionlabel.Names`; `AppView.routeFleet string`; `InstanceRow.Region, Moving string`; `FlowAddress.Region string`; test helpers `writeRegionEdges(t, tb)`, `loadRegionLabels(t, tb)`, `publishRegionEdges(t, tb)`.

- [ ] **Step 1: Write the failing tests**

`internal/console/regionlabels_test.go`:
```go
package console

import (
	"context"
	"html"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/status"
)

const labelMoveID = "mv_abcdefghijklmnopqrstuvwxyz"

// writeRegionEdges names the console's home ie and writes the edges files
// the boxes publish: box A (the console's box, the home's "") in
// eu-west-1, box B in uk (eu-west-2), and a box in au (ap-southeast-2)
// that hosts nothing. Written after setUp, so the create door's placement
// gate saw the fixture exactly as remoteinstances_test.go builds it.
func writeRegionEdges(t *testing.T, tb *twoBoxes) {
	t.Helper()
	tb.fx.srv.cfg.HomeRegion = "ie"
	putRegionEdges(t, tb.fx.rel, status.Label("box-a"), "", "eu-west-1")
	putRegionEdges(t, tb.fx.rel, status.Label("box-b"), "uk", "eu-west-2")
	putRegionEdges(t, tb.fx.rel, status.Label("box-c"), "au", "ap-southeast-2")
}

func loadRegionLabels(t *testing.T, tb *twoBoxes) {
	t.Helper()
	if !tb.fx.srv.refreshRegionNames(context.Background(), nil, time.Now()) {
		t.Fatal("the region names were not read")
	}
}

func publishRegionEdges(t *testing.T, tb *twoBoxes) {
	t.Helper()
	writeRegionEdges(t, tb)
	loadRegionLabels(t, tb)
}

func (tb *twoBoxes) text(t *testing.T, path string) string {
	t.Helper()
	return html.UnescapeString(tb.page(t, path))
}

func TestRegionLabelsOnRunningInstanceAndFlow(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, true)
	publishRegionEdges(t, tb)

	running := tb.text(t, "/apps/shop/instances")
	for _, want := range []string{"<th scope=\"col\">Region</th>", "Dublin (ie)", "London (uk)"} {
		if !strings.Contains(running, want) {
			t.Fatalf("Running lacks %q:\n%s", want, running)
		}
	}
	if inst := tb.text(t, "/apps/shop/instances/"+remoteHost); !strings.Contains(inst, "<dt>Region</dt><dd>London (uk)") {
		t.Fatalf("instance page lacks the Region fact:\n%s", inst)
	}
	if ov := tb.text(t, "/apps/shop"); !strings.Contains(ov, remoteHost) || !strings.Contains(ov, "London (uk)") {
		t.Fatalf("overview addresses lack the label:\n%s", ov)
	}
}

// TestRegionLabelsShowAMoveInFlight: the label stays the record's region,
// with the phrase beside it (§3.3).
func TestRegionLabelsShowAMoveInFlight(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, false)
	publishRegionEdges(t, tb)
	if _, err := provision.SetRecordMove(context.Background(), tb.fx.rel, tb.sqid, "shop", remoteHost,
		provision.OfflineStart(labelMoveID, "uk", "au", "ops@example.com", time.Now())); err != nil {
		t.Fatal(err)
	}
	running := tb.text(t, "/apps/shop/instances")
	if !strings.Contains(running, "London (uk)") || !strings.Contains(running, "moving to Sydney (au)") {
		t.Fatalf("Running lacks the label and move phrase:\n%s", running)
	}
	if inst := tb.text(t, "/apps/shop/instances/"+remoteHost); !strings.Contains(inst, "moving to Sydney (au)") {
		t.Fatalf("instance page lacks the move phrase:\n%s", inst)
	}
}

// TestRegionLabelsBeforeTheMapIsRead: Review Focus 2 on a page: codes.
func TestRegionLabelsBeforeTheMapIsRead(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, true)
	writeRegionEdges(t, tb) // home named, files written, map never read
	running := tb.text(t, "/apps/shop/instances")
	if strings.Contains(running, "London (uk)") || !strings.Contains(running, ">uk<") {
		t.Fatalf("before a read the label must be the code:\n%s", running)
	}
}
```

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./internal/console/ -run 'TestRegionLabelsOnRunning|TestRegionLabelsShowAMove|TestRegionLabelsBeforeTheMap' -count=1`
Expected: FAIL, Running has no Region column.

- [ ] **Step 3: Implement**

`remoteinstances.go`, `remoteRows` gains three fields:
```go
	// labels says rows get region labels (Server.remoteSource sets it),
	// from home and the name map as they were when the view began.
	labels bool
	home   string
	names  regionlabel.Names
```
and `remoteSource` sets them in the returned value: `labels: true, home: s.regionHome(), names: s.regionNames(),`.

`view.go`:
- `AppView` gains (unexported, after `Production`): `routeFleet string // the first fleet placement among this app's rows in the console box's registry (fleetFromRoutes)`.
- In `Assemble`'s local loop, build the `RouteView` into a variable `rv` (same fields as today) and, before appending, add:
  ```go
  if remote != nil && remote.labels {
  	rv.Region = regionlabel.ForRoute(rt, remote.home, remote.names)
  }
  ```
- In the per-app loop, set `routeFleet: fleetFromRoutes(routes, acct, app)` on the `AppView` literal.
- In `addRemoteRows`, the local-with-record branch becomes:
  ```go
  if i, ok := ownLocal[rec.Host]; ok {
  	routes[i].since, routes[i].bounded = rec.CreatedAt, true
  	if remote.labels {
  		// The record says where the instance is, and carries its move.
  		routes[i].Region = regionlabel.ForRecord(rec, remote.home, remote.names)
  		routes[i].Moving = regionlabel.MovePhrase(rec, remote.home, remote.names)
  	}
  }
  ```
  and after `rv, dv := remoteRoute(...)`:
  ```go
  if remote.labels {
  	rv.Region = regionlabel.ForRecord(rec, remote.home, remote.names)
  	rv.Moving = regionlabel.MovePhrase(rec, remote.home, remote.names)
  }
  ```

`overview.go`: `InstanceRow` gains `Region string // the row's label text` and `Moving string // its move phrase, "" with none`; `assembleInstanceRows` sets `Region: rt.Region.Text, Moving: rt.Moving`.

`flow.go`: `FlowAddress` gains `Region string // the address's label text, "" when unlabelled`; the build at :200 sets `Region: r.Region`.

`app_instances.html`:
- head: `<th scope="col">Address</th><th scope="col">{{.RegionCopy.PickerLabel}}</th><th scope="col">Health</th>...` (the Region column second);
- the group row: `colspan="7"`;
- `instance_row`, after the address cell:
  ```html
  <td>{{if .Row.Region}}{{.Row.Region}}{{else}}—{{end}}{{if .Row.Moving}}<br><span class="small">{{.Row.Moving}}</span>{{end}}</td>
  ```
  (`.Page.RegionCopy` is not needed inside the row; the header uses the page's `RegionCopy`.)

`app_instance.html`, after the Health fact:
```html
  {{if .Row.Region}}<dt>{{$.RegionCopy.PickerLabel}}</dt><dd>{{.Row.Region}}{{if .Row.Moving}}, {{.Row.Moving}}{{end}}</dd>{{end}}
```

`flow.html`, inside each `flow-addr` item, after the host link:
```html
      {{if .Region}}<span class="flow-region">{{.Region}}</span>{{end}}
```
(both address lists in the template: the rolled-up one at :35-38 and the plain one below it).

The `—` in the Running cell is the table's existing empty-cell mark (the Version cell beside it uses it), not prose; it is listed for Luna under "Interpretations".

- [ ] **Step 4: Run them to see them pass**

Run: the Step 2 command, then the branch's own page tests: `go test ./internal/console/ -run 'TestRemoteInstance|TestInstanceRows|TestFlow|TestAppInstances' -count=1`
Expected: PASS. (If an existing test asserts the Running table's column count or the group `colspan`, update it to the new column.)

- [ ] **Step 5: Commit**

```bash
git add internal/console/remoteinstances.go internal/console/view.go internal/console/overview.go internal/console/flow.go internal/console/templates/app_instances.html internal/console/templates/app_instance.html internal/console/templates/flow.html internal/console/regionlabels_test.go
git commit -m "region labels: labels and move phrases on Running, the instance page and the flow (plan 1 task 6)"
```

---

### Task 7: The account app list, the overview, Settings and Deployments

**Files:**
- Modify: `internal/console/server.go` (`appRow` :2197; `handleAccountHome` :3255-3262; `appPage` :3402-3450; the `page` struct beside `RegionLine` :1831)
- Modify: `internal/console/deployments.go` (`deploymentTarget` :8; `assembleDeploymentTargets` :35-80)
- Modify: `internal/console/templates/apps.html`, `app_overview.html`, `app_settings.html`, `app_deployments.html`
- Test: `internal/console/regionlabels_test.go`

**Interfaces:**
- Consumes: `regionFactsFor`, `elsewhereCounts`, `sortedCounts`, `regionCount`, `regionLabelCopy` (Task 5); `AppView.routeFleet`, `RouteView.Region` (Task 6).
- Produces: `appRow.Region appRegionFacts`, `appRow.Elsewhere []regionCount`; `page.StoredRegion appRegionFacts`, `page.StoredElsewhere []regionCount`; `deploymentTarget.Regions []regionCount` and `func (d deploymentTarget) RegionsText() string`.

- [ ] **Step 1: Write the failing tests**

Append to `internal/console/regionlabels_test.go`:
```go
func TestRegionLabelsOnAccountOverviewSettingsDeployments(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, true)
	now := time.Now()
	if _, err := tb.fx.st.CreateAppInRegion(5151, "blog", "paul@keymail.dev", "uk", "timezone", now); err != nil {
		t.Fatal(err)
	}
	publishRegionEdges(t, tb)

	home := tb.text(t, "/")
	for _, want := range []string{"Region</th>", "Dublin (ie)", "also in London (uk): 1 instance", "London (uk)"} {
		if !strings.Contains(home, want) {
			t.Fatalf("account app list lacks %q:\n%s", want, home)
		}
	}
	ov := tb.text(t, "/apps/shop")
	for _, want := range []string{"<h2>Region</h2>", "Dublin (ie)", "also in London (uk): 1 instance"} {
		if !strings.Contains(ov, want) {
			t.Fatalf("overview lacks %q:\n%s", want, ov)
		}
	}
	if st := tb.text(t, "/apps/shop/settings"); !strings.Contains(st, "This app's region is Dublin (ie).") ||
		!strings.Contains(st, "See Running for where new instances start.") {
		t.Fatalf("Settings lacks the region section:\n%s", st)
	}
	if st := tb.text(t, "/apps/blog/settings"); !strings.Contains(st, "This app's region is London (uk).") ||
		!strings.Contains(st, "From your timezone when the app was created.") {
		t.Fatalf("blog's Settings lacks its region and source:\n%s", st)
	}
	if dep := tb.text(t, "/apps/shop/deployments"); !strings.Contains(dep, "1 in Dublin (ie), 1 in London (uk)") {
		t.Fatalf("Deployments lacks the regions with the count:\n%s", dep)
	}
}

// TestDeploymentsNameTheOneRegion (labels 9): one region still says where.
func TestDeploymentsNameTheOneRegion(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, false)
	publishRegionEdges(t, tb)
	if dep := tb.text(t, "/apps/shop/deployments"); !strings.Contains(dep, "1 in London (uk)") {
		t.Fatalf("Deployments with one region:\n%s", dep)
	}
}

// TestLegacyFleetPlacementOnPages (labels R3-3): empty store placement,
// rows carrying fleet/private.
func TestLegacyFleetPlacementOnPages(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, false)
	if _, err := tb.fx.st.CreateAppIn(5151, "legacy", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	regA, err := registry.Open(tb.fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := regA.Upsert(registry.Route{Host: "legacy.shop.example.com", Kind: "instance", App: "legacy",
		Account: tb.sqid, Region: "fleet/private"}); err != nil {
		t.Fatal(err)
	}
	publishRegionEdges(t, tb)
	if home := tb.text(t, "/"); !strings.Contains(home, "fleet private") {
		t.Fatalf("account app list:\n%s", home)
	}
	if ov := tb.text(t, "/apps/legacy"); !strings.Contains(ov, "fleet private") {
		t.Fatalf("overview:\n%s", ov)
	}
	if st := tb.text(t, "/apps/legacy/settings"); !strings.Contains(st, "This app runs on your fleet private.") {
		t.Fatalf("Settings:\n%s", st)
	}
}

// TestStoredRegionUnknownOnPages (spec §3.4): a stored region that cannot be
// read is a dash in the account list and the overview tile, and Settings
// says it could not read where the app runs; never the home, never a stale
// guess. A registry that cannot be read fails these pages in Assemble before
// any label, exactly as at the base (Declined plan findings, #2); /list's
// dash for an unreadable registry is Task 8's TestAppListCarriesStoredRegions.
func TestStoredRegionUnknownOnPages(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, true)
	publishRegionEdges(t, tb)
	tb.fx.srv.appRegionOf = func(int64, string) (string, string, error) {
		return "", "", errors.New("database is locked")
	}
	home := tb.text(t, "/")
	if !strings.Contains(home, "Region</th>") || strings.Contains(home, "Dublin (ie)") || strings.Contains(home, "also in") {
		t.Fatalf("account list with the stored region unread:\n%s", home)
	}
	ov := tb.text(t, "/apps/shop")
	if !strings.Contains(ov, "<h2>Region</h2>\n    <p class=\"tile-value\">—</p>") {
		t.Fatalf("overview tile with the stored region unread:\n%s", ov)
	}
	st := tb.text(t, "/apps/shop/settings")
	if !strings.Contains(st, "Could not read where this app runs.") || strings.Contains(st, "This app's region is") {
		t.Fatalf("Settings with the stored region unread:\n%s", st)
	}
}
```
(add `"errors"` and `registry` to the file's imports). The labels-add-no-store-call check for these pages (labels R2-1) is Task 4's `TestRegionLabelsAddNoStoreReads`, rerun in Step 4.

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./internal/console/ -run 'TestRegionLabelsOnAccount|TestDeploymentsNameTheOneRegion|TestLegacyFleetPlacementOnPages|TestStoredRegionUnknownOnPages' -count=1`
Expected: FAIL, no Region column on the account list.

- [ ] **Step 3: Implement**

`server.go`:
- `appRow` gains `Region appRegionFacts` and `Elsewhere []regionCount`.
- `handleAccountHome`'s loop becomes:
  ```go
  for _, v := range views {
  	row := summarize(v, acct.Sqid)
  	// Assemble listed the registry: its rows give the legacy fleet.
  	row.Region = s.regionFactsFor(acct, v.App, v.routeFleet, true)
  	row.Elsewhere = elsewhereCounts(v.Routes, acct.Sqid, row.Region)
  	p.Apps = append(p.Apps, row)
  }
  ```
- `page` gains, beside `RegionLine`:
  ```go
  	// StoredRegion is the app's stored region or fleet (regionfacts.go),
  	// filled by appPage for every app tab; StoredElsewhere is RC-15's
  	// counts from the rows the page holds.
  	StoredRegion    appRegionFacts
  	StoredElsewhere []regionCount
  ```
- `appPage`, after `p.Detail = &views[0]`:
  ```go
  	p.StoredRegion = s.regionFactsFor(acct, app, views[0].routeFleet, true)
  	p.StoredElsewhere = elsewhereCounts(views[0].Routes, acct.Sqid, p.StoredRegion)
  ```

`deployments.go`: `deploymentTarget` gains `Regions []regionCount`. In `assembleDeploymentTargets`, keep a `regions := map[string]map[string]int{}` beside `versions`; for each counted row (`group.Total++`), `if rt.Region.Text != "" { regions[ch][rt.Region.Text]++ }` (creating the inner map as `versions` does); when building `out`, set `group.Regions = sortedCounts(regions[name])`. Add:
```go
// RegionsText is RC-20: "3 in Dublin (ie)", joined with ", ", "" with none.
func (d deploymentTarget) RegionsText() string {
	parts := make([]string, 0, len(d.Regions))
	for _, c := range d.Regions {
		parts = append(parts, c.InLine())
	}
	return strings.Join(parts, regionLabelCopy.CountJoin)
}
```

`apps.html`: the head gains `<th scope="col">{{$.RegionCopy.PickerLabel}}</th>` after Running at; each row gains:
```html
    <td>{{if .Region.Known}}{{.Region.Text}}{{range .Elsewhere}}<br><span class="small">{{.Line}}</span>{{end}}{{else}}—{{end}}</td>
```

`app_overview.html`: a tile after Web addresses:
```html
  <a class="tile" href="{{$.Nav}}/apps/{{$.AppName}}/settings">
    <h2>{{$.RegionCopy.PickerLabel}}</h2>
    <p class="tile-value">{{if $.StoredRegion.Known}}{{$.StoredRegion.Text}}{{else}}—{{end}}</p>
    <p class="tile-detail">{{range $i, $c := $.StoredElsewhere}}{{if $i}} · {{end}}{{$c.Line}}{{end}}</p>
  </a>
```

`app_settings.html`, in the `general` section after the Identity table and its pipeline line:
```html
<h2>{{.RegionCopy.PickerLabel}}</h2>
{{if .StoredRegion.Known}}
<p>{{.StoredRegion.Sentence}}{{with .StoredRegion.SourceSentence}} {{.}}{{end}}</p>
<p class="small"><a href="{{.Nav}}/apps/{{.Detail.App}}/instances#app-region-line">{{.RegionLabelCopy.SeeRunning}}</a></p>
{{else}}
<p class="small">Could not read where this app runs.</p>
{{end}}
```
(`Could not read where this app runs.` is the Running tab's existing sentence, reused; count its occurrences at the base before Luna touches it.)

`app_deployments.html`, the Instances cell:
```html
  <td>{{.Total}} <a href="{{$.Nav}}/apps/{{$.AppName}}/instances?channel={{.Channel}}">{{$.DeploymentsCopy.Instances}}</a>{{with .RegionsText}}<br><span class="small">{{.}}</span>{{end}}</td>
```

- [ ] **Step 4: Run them to see them pass**

Run: the Step 2 command, then `go test ./internal/console/ -run 'TestAccountHome|TestAppOverview|TestAppSettings|TestDeployments|TestRemoteInstancePages|TestRemoteInstanceRequestBudget|TestRegionLabelsAddNoStoreReads|TestPlainAppListIsUnchanged' -count=1`
Expected: PASS: these pages make no store call the base did not.

Then prove the budget test bites (Astra plan finding 13): add `_, _, _ = s.cfg.Releases.Get(r.Context(), "apps/budget-probe")` as the first line of `appPage`, run `go test ./internal/console/ -run '^TestRegionLabelsAddNoStoreReads$' -count=1`, see it FAIL naming `"Get apps"` on every app page, and remove the line. Run it once more: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/console/server.go internal/console/deployments.go internal/console/templates/apps.html internal/console/templates/app_overview.html internal/console/templates/app_settings.html internal/console/templates/app_deployments.html internal/console/regionlabels_test.go
git commit -m "region labels: the account app list, overview, Settings and Deployments (plan 1 task 7)"
```

---

### Task 8: Wire, part 1: instances, creates, regions, /list, routes, sidecars

**Files:**
- Modify: `internal/console/apiinstances.go` (`instanceListRecord` :149, the list build :877, `instanceGetRecord` :965 and its write :956, `apiRecordView` :978, the create answer :1797-1805)
- Modify: `internal/console/apicli.go` (`echoCreatedRegion` :540-565)
- Modify: `internal/console/apiregions.go` (:40-72)
- Modify: `internal/console/regiondefault.go` (`appDefaultView` :20, `appDefault` :35-56)
- Modify: `internal/console/apitemporary.go` (`handleAPIAppList` :379-408)
- Modify: `internal/console/apiroutes.go` (`apiRoute`, the build :158-168)
- Modify: `internal/console/apisidecars.go` (`sidecarListRecord` :119, the build :151-154)
- Create: `internal/console/regionwire_test.go`

**Interfaces:**
- Consumes: Tasks 2 to 5.
- Produces (JSON, all additive):
  - list and get rows: `region_name` (label text), `move_phrase` (omitempty);
  - `POST .../instances`: `region_label` on every create, a fleet's ("fleet <name>") included, beside the existing `region_name` (full place, absent for a fleet);
  - `/new` and `/new-temporary`: `region_label`;
  - `/regions`: `label` per entry, `app_default.label`;
  - `/list`: per app `region_name` always on this console (`""` when unknown) and `region` only when known (display code or `fleet/<name>`);
  - routes: `region` (display code, `homeRegionOut` of the row's column) and `region_name`;
  - sidecar list: `region_name`.

- [ ] **Step 1: Write the failing tests**

`internal/console/regionwire_test.go`:
```go
package console

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

func decode(t *testing.T, body string, v any) {
	t.Helper()
	if err := json.Unmarshal([]byte(body), v); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
}

func TestInstanceDoorsCarryLabels(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, true)
	publishRegionEdges(t, tb)
	if _, err := provision.SetRecordMove(context.Background(), tb.fx.rel, tb.sqid, "shop", remoteHost,
		provision.OfflineStart(labelMoveID, "uk", "au", "ops@example.com", time.Now())); err != nil {
		t.Fatal(err)
	}
	status, _, body := rawReq(t, http.MethodGet, instancesURL(tb.fx, tb.sqid, "shop"), tb.token, "")
	var list struct {
		Instances []struct {
			Host, Region         string
			RegionName           string `json:"region_name"`
			MovePhrase           string `json:"move_phrase"`
		} `json:"instances"`
	}
	decode(t, body, &list)
	got := map[string][3]string{}
	for _, r := range list.Instances {
		got[r.Host] = [3]string{r.Region, r.RegionName, r.MovePhrase}
	}
	if status != http.StatusOK || got[remoteHost] != [3]string{"uk", "London (uk)", "moving to Sydney (au)"} ||
		got[localHost] != [3]string{"ie", "Dublin (ie)", ""} {
		t.Fatalf("list = %d %v", status, got)
	}
	status, _, body = rawReq(t, http.MethodGet, instancesURL(tb.fx, tb.sqid, "shop")+"/"+remoteHost, tb.token, "")
	var one struct {
		RegionName string `json:"region_name"`
		MovePhrase string `json:"move_phrase"`
	}
	decode(t, body, &one)
	if status != http.StatusOK || one.RegionName != "London (uk)" || one.MovePhrase != "moving to Sydney (au)" {
		t.Fatalf("get = %d %+v", status, one)
	}

	// The create door: region_name is still placeOf's (from eligible boxes
	// only, so here the bare code: the fixture has no secrets key), and
	// region_label is the name map's.
	status, _, body = rawReq(t, http.MethodPost, instancesURL(tb.fx, tb.sqid, "shop"), tb.token,
		`{"host":"uk2.shop.example.com","region":"uk"}`)
	var created struct {
		RegionName  string `json:"region_name"`
		RegionLabel string `json:"region_label"`
	}
	decode(t, body, &created)
	if status != http.StatusCreated || created.RegionName == "" || created.RegionLabel != "London (uk)" {
		t.Fatalf("create = %d %s", status, body)
	}
}

func TestAppDoorsCarryLabels(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, true)
	publishRegionEdges(t, tb)

	// /regions: a label per entry, and app_default's.
	_, res := getJSON(t, tb.fx.ts.URL+"/api/cli/apps/"+tb.sqid+"/shop/regions", tb.token)
	d, _ := res["app_default"].(map[string]any)
	if d["label"] != "Dublin (ie)" || d["region"] != "ie" {
		t.Fatalf("app_default = %v", d)
	}
	labels := map[string]any{}
	for _, e := range res["regions"].([]any) {
		m := e.(map[string]any)
		labels[m["code"].(string)] = m["label"]
	}
	if labels["ie"] != "Dublin (ie)" || labels["uk"] != "London (uk)" {
		t.Fatalf("regions = %v", labels)
	}

	// /new: region_label beside region_name.
	_, created := postJSON(t, newAppURL(tb.fx), map[string]string{"name": "cart"}, tb.token)
	if created["region_label"] != "Dublin (ie)" {
		t.Fatalf("/new = %v", created)
	}

	// routes: the console box's row for the ie instance.
	_, rres := getJSON(t, tb.fx.ts.URL+"/api/cli/apps/"+tb.sqid+"/shop/routes", tb.token)
	found := false
	for _, e := range rres["routes"].([]any) {
		m := e.(map[string]any)
		if m["host"] == localHost {
			found = m["region"] == "ie" && m["region_name"] == "Dublin (ie)"
		}
	}
	if !found {
		t.Fatalf("routes = %v", rres)
	}
}

// TestAppListCarriesStoredRegions: §4's /list, labels 3 and R3-3: SQLite
// and one registry listing, whatever the number of apps; no store call.
func TestAppListCarriesStoredRegions(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, false)
	now := time.Now()
	for _, app := range []string{"blog", "legacy"} {
		if _, err := tb.fx.st.CreateAppIn(5151, app, "paul@keymail.dev", now); err != nil {
			t.Fatal(err)
		}
	}
	regA, _ := registry.Open(tb.fx.regPath)
	if err := regA.Upsert(registry.Route{Host: "legacy.shop.example.com", Kind: "instance", App: "legacy",
		Account: tb.sqid, Region: "fleet/private"}); err != nil {
		t.Fatal(err)
	}
	publishRegionEdges(t, tb)
	cs := &opCountStore{Store: tb.fx.rel} // Task 4: every Store method counted
	tb.fx.srv.cfg.Releases = cs
	lists := 0
	tb.fx.srv.listRoutes = func() ([]registry.Route, error) { lists++; return regA.List() }
	listApps := func() map[string]map[string]any {
		status, _, body := rawReq(t, http.MethodGet, tb.fx.ts.URL+"/api/cli/apps/"+tb.sqid+"/list", tb.token, "")
		var rows []map[string]any
		decode(t, body, &rows)
		if status != http.StatusOK {
			t.Fatalf("/list = %d %s", status, body)
		}
		out := map[string]map[string]any{}
		for _, r := range rows {
			out[r["app"].(string)] = r
		}
		return out
	}
	cs.reset()
	rows := listApps()
	if rows["shop"]["region_name"] != "Dublin (ie)" || rows["shop"]["region"] != "ie" ||
		rows["legacy"]["region_name"] != "fleet private" || rows["legacy"]["region"] != "fleet/private" {
		t.Fatalf("/list = %v", rows)
	}
	if _, has := rows["shop"]["elsewhere"]; has {
		t.Fatal("/list carries no elsewhere counts (labels 3)")
	}
	if lists != 1 {
		t.Fatalf("/list listed the registry %d times for 3 apps, want once", lists)
	}
	if n := cs.total(); n != 0 {
		t.Fatalf("/list made %d store calls %v, want none: SQLite and the registry only", n, cs.snapshot())
	}
	// An unreadable registry: legacy's fleet is unknown, so no region and an
	// empty name (a dash in the CLI), never the home.
	tb.fx.srv.listRoutes = func() ([]registry.Route, error) { return nil, errors.New("registry unreadable") }
	rows = listApps()
	if _, has := rows["legacy"]["region"]; has || rows["legacy"]["region_name"] != "" {
		t.Fatalf("unreadable registry: legacy = %v", rows["legacy"])
	}
	// §10's GET /api/cli/apps check is Task 4's TestPlainAppListIsUnchanged,
	// against the base's bytes.
}

// TestFleetCreateCarriesItsLabel (spec §4; Astra plan finding 3): a
// fleet-placed app's create answer has no region_name (the fleet is not a
// platform place) but does carry region_label, "fleet <name>".
func TestFleetCreateCarriesItsLabel(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, false)
	publishRegionEdges(t, tb)
	ctx := context.Background()
	if _, err := tb.fx.st.CreateAppIn(5151, "cart", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := provision.PutManifest(ctx, tb.fx.rel, tb.sqid, "cart",
		provision.Manifest{Schema: 1, App: "cart", Domain: "cart.example.com", Channel: "stable"}); err != nil {
		t.Fatal(err)
	}
	if err := tb.fx.st.SetAppPlacement(5151, "cart", "fleet/private"); err != nil {
		t.Fatal(err)
	}
	code, _, body := rawReq(t, http.MethodPost, instancesURL(tb.fx, tb.sqid, "cart"), tb.token, `{"host":"a.cart.example.com"}`)
	var created struct {
		Region      string `json:"region"`
		RegionName  string `json:"region_name"`
		RegionLabel string `json:"region_label"`
	}
	decode(t, body, &created)
	if code != http.StatusCreated || created.Region != "fleet/private" || created.RegionName != "" || created.RegionLabel != "fleet private" {
		t.Fatalf("fleet create = %d %s", code, body)
	}
}

func TestSidecarListCarriesLabels(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, false)
	publishRegionEdges(t, tb)
	if err := provision.PutSidecarManifest(context.Background(), tb.fx.rel, tb.sqid, "shop", provision.SidecarManifest{
		Schema: 1, App: "shop", Pool: "shop", Channel: "stable", Regions: []string{"uk"}, Args: []string{"worker"}}); err != nil {
		t.Fatal(err)
	}
	u := sidecarsURL(tb.fx, tb.sqid, "shop")
	if status, _, out := rawReq(t, http.MethodPost, u, tb.token, `{"name":"bot","region":"uk"}`); status != http.StatusCreated {
		t.Fatalf("create = %d %s", status, out)
	}
	_, _, body := rawReq(t, http.MethodGet, u, tb.token, "")
	var list struct {
		Sidecars []struct {
			RegionName string `json:"region_name"`
		} `json:"sidecars"`
	}
	decode(t, body, &list)
	if len(list.Sidecars) != 1 || list.Sidecars[0].RegionName != "London (uk)" {
		t.Fatalf("sidecars = %s", body)
	}
}
```

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./internal/console/ -run 'TestInstanceDoorsCarryLabels|TestFleetCreateCarriesItsLabel|TestAppDoorsCarryLabels|TestAppListCarriesStoredRegions|TestSidecarListCarriesLabels' -count=1`
Expected: FAIL, `region_name` absent.

- [ ] **Step 3: Implement**

`apiinstances.go`:
- `instanceListRecord` and `instanceGetRecord` each gain:
  ```go
  	// RegionName is the record's label and MovePhrase its move's phrase
  	// (region labels spec §4), from the console's name map: no read.
  	RegionName string `json:"region_name"`
  	MovePhrase string `json:"move_phrase,omitempty"`
  ```
- In `handleAPIInstanceList`, before the loop: `home, names := s.regionHome(), s.regionNames()`; in the row literal: `RegionName: regionlabel.ForRecord(rec, home, names).Text, MovePhrase: regionlabel.MovePhrase(rec, home, names),`.
- In `handleAPIInstanceGet`'s answer: the same two fields from `*rec`.
- `apiRecordView` gains `RegionLabel string \`json:"region_label,omitempty"\``. In the create answer, after the existing `if placed == "" { out.RegionName = ... }` block and outside it, add `out.RegionLabel = regionlabel.ForRecord(rec, s.regionHome(), s.regionNames()).Text`: every create carries the label, a fleet-placed one included ("fleet <name>"), while `region_name` stays what it was (absent for a fleet).

`apicli.go`, `echoCreatedRegion`, after `out["region_name"] = ...`: `out["region_label"] = regionlabel.ForCode(gotRegion, s.regionHome(), s.regionNames()).Text`.

`regiondefault.go`: `appDefaultView` gains `Label string \`json:"label,omitempty"\`` (after `Name`); in `appDefault`'s `if rerr == nil` block add `v.Label = regionlabel.ForCode(stored, s.regionHome(), s.regionNames()).Text`.

`apiregions.go`: the local `region` type gains `Label string \`json:"label,omitempty"\``, and `named` sets `Label: regionlabel.ForCode(s.homeRegionIn(code), s.regionHome(), s.regionNames()).Text`.

`apitemporary.go`, `handleAPIAppList`: before the loop, `routes, routesOK := s.registryRoutes()`; inside it, after `entry` is built:
```go
		// Region labels (spec §4, labels 3): the stored region or fleet from
		// SQLite and the one registry listing above. region_name is always
		// sent by this console, "" when the placement could not be read, so
		// a CLI can tell an unknown from an older console.
		f := s.regionFactsFor(acct, l.App, fleetFromRoutes(routes, acct.Sqid, l.App), routesOK)
		entry["region_name"] = f.Text()
		if f.Known {
			entry["region"] = f.Code()
		}
```

`apiroutes.go`: `apiRoute` gains `Region string \`json:"region"\`` and `RegionName string \`json:"region_name,omitempty"\``; before the loop `home, names := s.regionHome(), s.regionNames()`; in the literal `Region: s.homeRegionOut(rt.Region), RegionName: regionlabel.ForRoute(rt, home, names).Text,`.

`apisidecars.go`: `sidecarListRecord` gains `RegionName string \`json:"region_name,omitempty"\``; the build sets `RegionName: regionlabel.ForCode(rec.Region, home, names).Text` with `home, names` read once before the loop.

- [ ] **Step 4: Run them to see them pass**

Run: the Step 2 command, then `go test ./internal/console/ -run 'TestAPIInstance|TestAPIRegions|TestRegionClaim|TestAPIAppList|TestAPIRoutes|TestAPISidecar' -count=1`
Expected: PASS. Existing tests that compare a whole answer byte for byte (for example a `/list` golden) gain the new keys; update their wants, never drop a key.

- [ ] **Step 5: Commit**

```bash
git add internal/console/apiinstances.go internal/console/apicli.go internal/console/apiregions.go internal/console/regiondefault.go internal/console/apitemporary.go internal/console/apiroutes.go internal/console/apisidecars.go internal/console/regionwire_test.go
git commit -m "region labels: label fields on the instance, app, regions, list, routes and sidecar doors (plan 1 task 8)"
```

---

### Task 9: Wire, part 2: moves, db forwarding, status

**Files:**
- Modify: `internal/console/apiinstancemove.go` (`moveView` :161, `moveViewOf` :195-215, `moveDetailBody` :1415-1445, `writeMoveDetail` :1533-1536)
- Modify: `internal/console/apiinstancemove_offline.go` (`offlineView` :1268-1295, `offlineViewOf` :1351)
- Modify: `internal/dbdoor/forward.go` (`ForwardBody`, `Forward`), `internal/dbdoor/client.go` (`doorError` :175-187)
- Modify: `internal/console/apidbforward.go` (`dbResidency` :145-148; the moving refusal :339-342)
- Modify: `internal/console/apistatusinstances.go` (`apiStatusInstance` :70, the row :134), `internal/console/apistatuslayout.go` (`apiStatusLayoutBox` :37, the build :116)
- Modify: `internal/console/regionfacts.go` (add `boxRegion`)
- Test: `internal/console/regionwire_test.go`, `internal/dbdoor/client_test.go`

**Interfaces:**
- Consumes: Tasks 2 to 5.
- Produces:
  - flat move view `target_name`; detail `detail.from_name`, `detail.to_name`;
  - offline view `from_name`, `to_name`;
  - `dbdoor.ForwardBody.RegionName` (`region_name`), `dbdoor.Forward.RegionName` (parsed raw; the CLI cleans it in plan 2);
  - the db moving refusal (DBF-10) body gains `from_name` and `to_name` when the move is not a legacy journal;
  - status instances rows and layout boxes: `region` (display code) and `region_name`;
  - `func (s *Server) boxRegion(label string) (code, name string)` (both "" for a box the map does not know).

- [ ] **Step 1: Write the failing tests**

Append to `internal/console/regionwire_test.go`:
```go
// labelMoveFixture is a console whose shop app has one non-pooled,
// hibernating instance in uk (the move doors refuse a pooled or fleet
// record, moveGate), the uk and au boxes published with fresh status
// snapshots (the offline doors read both as complete evidence), the name map
// read, an operator's CLI token, and an offline move uk -> au on the record.
// It returns the fixture, the token and the instance's move URL.
func labelMoveFixture(t *testing.T) (*consoleFixture, string, string) {
	t.Helper()
	fx := newConsoleFixture(t)
	ctx := context.Background()
	if _, err := fx.st.CreateAppIn(OpsAccountID, "shop", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := provision.PutManifest(ctx, fx.rel, release.OpsAccount, "shop",
		provision.Manifest{Schema: 1, App: "shop", Domain: "shop.example.com", Channel: "stable"}); err != nil {
		t.Fatal(err)
	}
	const host = "mv.shop.example.com"
	putShopRecord(t, fx, provision.Record{Schema: 1, Host: host, Slug: "mv", Region: "uk", Channel: "stable", CreatedAt: time.Now().UTC()})
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	token := cliToken(t, fx, "paul@keymail.dev", "code-labels-move")
	for _, b := range []struct{ box, placement, aws string }{{"box-uk", "uk", "eu-west-2"}, {"box-au", "au", "ap-southeast-2"}} {
		putRegionEdges(t, fx.rel, b.box, b.placement, b.aws)
		if err := status.WriteBox(ctx, fx.rel, status.Box{Label: b.box, GeneratedAt: time.Now(), Metrics: &status.BoxMetrics{}}); err != nil {
			t.Fatal(err)
		}
	}
	if !fx.srv.refreshRegionNames(ctx, nil, time.Now()) {
		t.Fatal("the region names were not read")
	}
	if _, err := provision.SetRecordMove(ctx, fx.rel, release.OpsAccount, "shop", host,
		provision.OfflineStart(labelMoveID, "uk", "au", "ops@example.com", time.Now())); err != nil {
		t.Fatal(err)
	}
	return fx, token, instancesURL(fx, release.OpsAccount, "shop") + "/" + host + "/move"
}

// TestMoveViewsCarryLabels (spec §4, labels 6): the Phase 1 view (its door
// needs CARLOS_MOVES_PHASE1) and the offline view (its doors refuse while
// Phase 1 is on) each carry the labels beside the codes, and the console's
// own waiting sentence names the source by its label (Astra plan finding 4).
func TestMoveViewsCarryLabels(t *testing.T) {
	fx, token, base := labelMoveFixture(t)
	t.Run("phase 1", func(t *testing.T) {
		fx.srv.cfg.MovesEnabled = true
		defer func() { fx.srv.cfg.MovesEnabled = false }()
		code, flat := getJSON(t, base, token)
		if code != http.StatusOK || flat["target"] != "au" || flat["target_name"] != "Sydney (au)" {
			t.Fatalf("flat = %d %v", code, flat)
		}
		code, det := getJSON(t, base+"?detail=1", token)
		d, _ := det["detail"].(map[string]any)
		if code != http.StatusOK || d["from"] != "uk" || d["from_name"] != "London (uk)" || d["to_name"] != "Sydney (au)" {
			t.Fatalf("detail = %d %v", code, det)
		}
	})
	t.Run("offline", func(t *testing.T) {
		code, off := getJSON(t, base+"/offline", token)
		if code != http.StatusOK || off["from"] != "uk" || off["to"] != "au" ||
			off["from_name"] != "London (uk)" || off["to_name"] != "Sydney (au)" {
			t.Fatalf("offline = %d %v", code, off)
		}
		// Stopping waits for the seal: the sentence names the source region,
		// whichever check it stops at ("no eligible box in <from> ..." or
		// "Waiting for <box> in <from> ..."), by its label.
		w, _ := off["waiting"].(string)
		if !strings.Contains(w, "London (uk)") || strings.Contains(w, " in uk ") {
			t.Fatalf("waiting = %q, want the source's label", w)
		}
	})
}

func TestDBDoorsCarryLabels(t *testing.T) {
	fx := newDBFFixture(t, true)
	// The uk box as it publishes itself, with its AWS region.
	putFixtureObject(t, fx.rel, "control/edges/uk-1.json", []byte(
		`{"v":1,"box":"uk-1","eip":"203.0.113.10","region":"eu-west-2","placement":"uk","capabilities":["`+dbreads.Capability+`"],"hosts":{}}`))
	fx.srv.refreshRegionNames(context.Background(), nil, time.Now())

	status, _, body := rawReq(t, http.MethodGet, fx.listURL(), fx.member, "")
	var marker dbdoor.ForwardBody
	decode(t, body, &marker)
	if status != http.StatusConflict || marker.Region != "uk" || marker.RegionName != "London (uk)" ||
		marker.Error != fmt.Sprintf(dbfUpdateCarlos, dbfHost, "uk") {
		t.Fatalf("marker = %d %s", status, body)
	}

	putShopRecord(t, fx.consoleFixture, provision.Record{Host: "moving.example.com", Region: "uk", CreatedAt: time.Now().UTC(),
		Move: &provision.MoveState{ID: "mv_x", From: "uk", To: "ie", State: provision.MovePreparing}})
	good, _ := queryBody(t, "SELECT 1")
	res := fx.openRead(t, "moving.example.com", fx.member, good)
	raw, _ := io.ReadAll(res.Body)
	var refusal map[string]string
	decode(t, string(raw), &refusal)
	if res.StatusCode != http.StatusConflict || refusal["error"] != fmt.Sprintf(dbfMoving, "moving.example.com") ||
		refusal["from_name"] != "London (uk)" || refusal["to_name"] != "ie" {
		t.Fatalf("moving refusal = %d %v", res.StatusCode, refusal)
	}
	// A legacy journal (no id) names no endpoints.
	putShopRecord(t, fx.consoleFixture, provision.Record{Host: "legacy.example.com", Region: "uk", CreatedAt: time.Now().UTC(),
		Move: &provision.MoveState{To: "ie", State: provision.MovePreparing}})
	res = fx.openRead(t, "legacy.example.com", fx.member, good)
	raw, _ = io.ReadAll(res.Body)
	refusal = map[string]string{}
	decode(t, string(raw), &refusal)
	if _, has := refusal["from_name"]; has {
		t.Fatalf("a legacy move named its endpoints: %v", refusal)
	}
}

func TestStatusDoorsCarryLabels(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, false)
	publishRegionEdges(t, tb)
	if err := tb.fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	// box B's layout report, as its status tick writes it.
	b := status.CollectBox(nil, status.Probes{MachineID: "box-b", Region: "uk", Layout: &status.LayoutReport{
		Mode: "flat", Rows: map[string]status.RowLayout{remoteHost: {Layout: "flat"}}}}, time.Now())
	if err := status.WriteBox(context.Background(), tb.fx.rel, b); err != nil {
		t.Fatal(err)
	}
	_, inst := getJSON(t, tb.fx.ts.URL+"/api/cli/status/instances", tb.token)
	ok := false
	for _, e := range inst["instances"].([]any) {
		m := e.(map[string]any)
		if m["box"] == status.Label("box-b") {
			ok = m["region"] == "uk" && m["region_name"] == "London (uk)"
		}
	}
	if !ok {
		t.Fatalf("status instances = %v", inst)
	}
	_, lay := getJSON(t, tb.fx.ts.URL+"/api/cli/status/layout", tb.token)
	ok = false
	for _, e := range lay["boxes"].([]any) {
		m := e.(map[string]any)
		if m["box"] == status.Label("box-b") {
			ok = m["region"] == "uk" && m["region_name"] == "London (uk)"
		}
	}
	if !ok {
		t.Fatalf("status layout = %v", lay)
	}
}
```
(add `fmt`, `io`, `strings`, `dbdoor`, `dbreads`, `release`, `status` to the imports. `/api/cli/status/instances` answers `{"instances": rows}`, `apistatusinstances.go:160`. `labelMoveFixture` is not `twoBoxes`: that fixture's manifest is pooled (`remoteinstances_test.go:56`) and `moveGate` refuses a pooled record (`apiinstancemove.go:86`); the offline doors refuse while `MovesEnabled` is on (`apiinstancemove_offline.go:98`), so the two views are read in separate subtests.)

Append to `internal/dbdoor/client_test.go`:
```go
func TestDoorErrorReadsTheRegionName(t *testing.T) {
	t.Parallel()
	err := doorError(doorResponse(http.StatusConflict,
		`{"error":"x","forward":1,"region":"uk","region_name":"London (uk)","forward_ops":["query"]}`))
	var de *DoorError
	if !errors.As(err, &de) || de.Forward == nil || de.Forward.Region != "uk" || de.Forward.RegionName != "London (uk)" {
		t.Fatalf("%#v", err)
	}
	err = doorError(doorResponse(http.StatusConflict, `{"error":"x","forward":1,"region":"uk","forward_ops":["query"]}`))
	if !errors.As(err, &de) || de.Forward == nil || de.Forward.RegionName != "" {
		t.Fatalf("an older console's marker: %#v", err)
	}
}
```
(`doorResponse` is `forward_test.go`'s helper in the same package.)

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./internal/console/ -run 'TestMoveViewsCarryLabels|TestDBDoorsCarryLabels|TestStatusDoorsCarryLabels' -count=1 && go test ./internal/dbdoor/ -run 'TestDoorErrorReadsTheRegionName' -count=1`
Expected: FAIL, `target_name` absent; `RegionName` undefined.

- [ ] **Step 3: Implement**

`apiinstancemove.go`:
- `moveView` gains `TargetName string \`json:"target_name,omitempty"\`` after `Target`; `moveViewOf` sets it with `Target`: `TargetName: regionlabel.ForCode(rec.Move.To, s.regionHome(), s.regionNames()).Text,`.
- `moveDetailBody` gains, after `From`:
  ```go
  	// FromName and ToName are the move's endpoints as the labels name them
  	// (region labels spec §4, labels 6). The CLI prints them; its commands
  	// keep From and the codes.
  	FromName string `json:"from_name,omitempty"`
  	ToName   string `json:"to_name,omitempty"`
  ```
  and `writeMoveDetail`'s `if rec.Move != nil` block also sets `out.Detail.FromName, out.Detail.ToName = regionlabel.ForCode(rec.Move.From, home, names).Text, regionlabel.ForCode(rec.Move.To, home, names).Text` with `home, names := s.regionHome(), s.regionNames()`.

`apiinstancemove_offline.go`: `offlineView` gains `FromName string \`json:"from_name,omitempty"\`` and `ToName string \`json:"to_name,omitempty"\`` after `To`; `offlineViewOf` sets them beside `v.From, v.To` (which stay `offlineName`'s codes):
```go
	v.FromName, v.ToName = s.offlinePlace(mv.From), s.offlinePlace(mv.To)
```
and, beside `offlineName` (:75):
```go
// offlinePlace is a region as the offline doors' sentences name it: its
// label (region labels spec §4, §5 row 26). offlineName stays the code the
// views send in from and to.
func (s *Server) offlinePlace(code string) string {
	return regionlabel.ForCode(code, s.regionHome(), s.regionNames()).Text
}
```
Every other call of `offlineName` formats a region into a sentence the CLI prints verbatim (Astra plan finding 4), so each becomes `offlinePlace`: `offlineSelect`'s `fromName, toName` (:386), `offlineStagedFor` (:559), `offlineStageCoords` (:588), the stager-gone call (:604), the shared-data-bucket refusal (:688, both arguments), `offlineStepFor`'s `from` (:910, which feeds M-C10 in `offlineWaitRefusal` and "no eligible box in <from> publishes an edges file" in `offlineSealCheck`, and nothing else), and the already-served refusal (:1223). Afterwards `git grep -n 'offlineName(' internal/console/` lists only its definition and `offlineViewOf`'s :1352. No sentence's text changes; with no home named, "home" in those sentences now reads "the home region" (RC-2).

`internal/dbdoor/forward.go`: `ForwardBody` gains `RegionName string \`json:"region_name,omitempty"\``; `Forward` gains `RegionName string // the console's label for Region (region labels spec §4); "" from an older console. Raw: a printer cleans it.`. `client.go` `doorError`: the anonymous `body` struct gains `RegionName string \`json:"region_name"\``, and the marker becomes `&Forward{Region: body.Region, RegionName: body.RegionName, Ops: body.ForwardOps}`.

`apidbforward.go`:
- `dbResidency`'s marker sets `RegionName: regionlabel.ForCode(rec.Region, s.regionHome(), s.regionNames()).Text`.
- The moving refusal becomes:
  ```go
  	if rec.Move != nil {
  		// DBF-10, with the move's endpoints when the journal names them
  		// (spec §4): the CLI then says RC-32. A legacy journal (no id) may
  		// not carry its origin, so it names neither.
  		body := map[string]string{"error": fmt.Sprintf(dbfMoving, host)}
  		if !rec.Move.Legacy() {
  			home, names := s.regionHome(), s.regionNames()
  			body["from_name"] = regionlabel.ForCode(rec.Move.From, home, names).Text
  			body["to_name"] = regionlabel.ForCode(rec.Move.To, home, names).Text
  		}
  		writeJSON(w, http.StatusConflict, body)
  		return none, "", false
  	}
  ```

`regionfacts.go`:
```go
// boxRegion is a box's placement as the status doors send it: its display
// code and label, both "" for a box the name map does not know.
func (s *Server) boxRegion(label string) (code, name string) {
	n := s.regionNames()
	c, known := n.BoxPlacement(label)
	if !known {
		return "", ""
	}
	l := regionlabel.ForCode(c, s.regionHome(), n)
	return l.Code, l.Text
}
```

`apistatusinstances.go`: `apiStatusInstance` gains `Region string \`json:"region,omitempty"\`` and `RegionName string \`json:"region_name,omitempty"\``; the row literal is followed by `row.Region, row.RegionName = s.boxRegion(b.Box)`. `apistatuslayout.go`: `apiStatusLayoutBox` gains the same two fields; the literal sets them from `s.boxRegion(b.Label)`.

- [ ] **Step 4: Run them to see them pass**

Run: the Step 2 commands, then `go test ./internal/console/ -run 'TestAPIInstanceMove|TestOfflineMove|TestListDoor|TestDBRead|TestAPIStatus' -count=1 && go test ./internal/dbdoor/ -count=1`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/console/apiinstancemove.go internal/console/apiinstancemove_offline.go internal/dbdoor/forward.go internal/dbdoor/client.go internal/dbdoor/client_test.go internal/console/apidbforward.go internal/console/apistatusinstances.go internal/console/apistatuslayout.go internal/console/regionfacts.go internal/console/regionwire_test.go
git commit -m "region labels: label fields on the move, db forwarding and status doors (plan 1 task 9)"
```

---

### Task 10: Running's Placement, the Activity line, the fleet pages

**Files:**
- Modify: `internal/console/server.go` (`handleAppInstances` :3740-3757; the browser create's audit :4518-4523; `handleFleet` :3107-3142; the `page` struct)
- Modify: `internal/console/templates/app_instances.html` (the Placement form button)
- Modify: `internal/console/accountfleet.go` (:100-108, the shared card's regions)
- Modify: `internal/console/templates/fleet.html` (:46-49 box Region, :66-69 the app table, :104-110 the hosts table)
- Modify: `internal/console/store.go` (add `LivePlacesNamed` beside `AppAccounts` :1927)
- Modify: `internal/console/regionfacts.go` (add `boxRegionWord`, `fleetAppRegions`)
- Test: `internal/console/regionlabels_test.go`

**Interfaces:**
- Consumes: Tasks 2 to 5, 9 (`boxRegion`).
- Produces:
  ```go
  type namedAppPlace struct {
      AccountID              int64
      Sqid, App, Region, Placement string
  }
  func (s *Store) LivePlacesNamed(names []string) ([]namedAppPlace, error)
  func (s *Server) boxRegionWord(label, word string) string             // the box's label text, else its own word
  func (s *Server) fleetAppRegions(names []string) map[string]string     // app name -> one label text, absent when ambiguous or unread
  // page gains BoxRegions map[string]string (box label -> text) and FleetAppRegions map[string]string
  ```

- [ ] **Step 1: Write the failing tests**

Append to `internal/console/regionlabels_test.go`:
```go
// blog has no instances manifest, so it is not pooled and appDefault
// answers available for the home. (shop's manifest is pooled and its
// allow-list does not name the home's "", so shop's tab says nothing.)
func TestRunningPlacementLineAlwaysNamesTheRegion(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, false)
	if _, err := tb.fx.st.CreateAppIn(5151, "blog", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	publishRegionEdges(t, tb)
	running := tb.text(t, "/apps/blog/instances")
	// labels 9: a home app is told where it starts even with no sibling
	// eligible to tell it apart from.
	if !strings.Contains(running, "New instances start in Dublin (ie), this app's region.") {
		t.Fatalf("Running lacks C7 with the label:\n%s", running)
	}
}

// TestRunningPooledPlacementLines (spec §5 row 5; Astra plan finding 7): a
// pooled app's new instances start in the home, so Running says so with the
// home's label, and says when they cannot (the manifest's allow-list leaves
// the home out), never nothing.
func TestRunningPooledPlacementLines(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, false)
	if _, err := tb.fx.st.CreateAppIn(5151, "cart", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	if err := provision.PutManifest(context.Background(), tb.fx.rel, tb.sqid, "cart",
		provision.Manifest{Schema: 1, App: "cart", Domain: "cart.example.com", Pool: "shop", Channel: "stable"}); err != nil {
		t.Fatal(err)
	}
	publishRegionEdges(t, tb)
	if got := tb.text(t, "/apps/cart/instances"); !strings.Contains(got, "New pooled instances start in Dublin (ie).") {
		t.Fatalf("a pooled app the home may take:\n%s", got)
	}
	// shop's manifest is pooled with the allow-list ie, uk: the home's ""
	// is not on it, so a pooled create cannot land.
	if got := tb.text(t, "/apps/shop/instances"); !strings.Contains(got,
		"New pooled instances can't start in Dublin (ie) right now. Pass a region to place one elsewhere.") {
		t.Fatalf("a pooled app the home may not take:\n%s", got)
	}
}

// TestRunningPlacementLineWithNoHomeNamed: Review Focus 5.
func TestRunningPlacementLineWithNoHomeNamed(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, false)
	if _, err := tb.fx.st.CreateAppIn(5151, "blog", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	loadRegionLabels(t, tb) // no home named, no edges files
	running := tb.text(t, "/apps/blog/instances")
	if !strings.Contains(running, "New instances start in the home region, this app's region.") || strings.Contains(running, "()") {
		t.Fatalf("Running with no home named:\n%s", running)
	}
}

func TestRunningFleetButtonSaysChangeFleet(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, false)
	regA, err := registry.Open(tb.fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	// The account owns a fleet, so its owner sees the placement form.
	if _, err := regA.CreateFleet(registry.Fleet{Name: "private", Account: tb.sqid, CreatedAt: time.Now().Unix()}); err != nil {
		t.Fatal(err)
	}
	running := tb.text(t, "/apps/shop/instances")
	if !strings.Contains(running, ">Change fleet</button>") || strings.Contains(running, ">Move</button>") {
		t.Fatalf("Running's fleet button:\n%s", running)
	}
}

func TestActivityCreateLineNamesTheLabel(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, false)
	publishRegionEdges(t, tb)
	tb.fx.srv.cfg.AppRegions = true
	c, csrf := signInAs(t, tb.fx, "paul@keymail.dev", "code-labels-create")
	status, _, _ := postForm(t, c, tb.fx.ts.URL+"/a/"+tb.sqid+"/apps/new",
		url.Values{"csrf": {csrf}, "name": {"cart"}, "region": {"uk"}})
	if status != http.StatusSeeOther {
		t.Fatalf("create = %d", status)
	}
	events, err := tb.fx.st.Events(5151, "cart", 5)
	if err != nil || len(events) == 0 || !strings.Contains(events[0].Detail, "created app cart in London (uk)") {
		t.Fatalf("activity = %+v %v", events, err)
	}
}

func TestFleetPagesUseTheBoxMap(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, false)
	publishRegionEdges(t, tb)
	if err := tb.fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	fleet := status.Fleet{GeneratedAt: time.Now(),
		Boxes: []status.FleetBox{{Label: status.Label("box-b"), Region: "eu-ish"}, {Label: "box-unknown", Region: "far away"}},
		Apps:  []status.FleetApp{{Name: "shop", Instances: 1, Healthy: true, Channel: "stable", Version: "v3"}}}
	raw, _ := json.Marshal(fleet)
	if _, err := tb.fx.rel.Put(context.Background(), "status/fleet.json", raw, ""); err != nil {
		t.Fatal(err)
	}
	page := tb.textAt(t, "/fleet")
	for _, want := range []string{"London (uk)", "far away", "Dublin (ie)"} { // box B, an unknown box's word, shop's stored region
		if !strings.Contains(page, want) {
			t.Fatalf("platform fleet page lacks %q:\n%s", want, page)
		}
	}
	if acct := tb.text(t, "/fleet"); !strings.Contains(acct, "London (uk)") || !strings.Contains(acct, "far away") {
		t.Fatalf("account fleet chips:\n%s", acct)
	}
}

// textAt GETs a path outside the account prefix.
func (tb *twoBoxes) textAt(t *testing.T, path string) string {
	t.Helper()
	status, loc, body := get(t, tb.browser, tb.fx.ts.URL+path)
	if status != http.StatusOK {
		t.Fatalf("GET %s = %d -> %q", path, status, loc)
	}
	return html.UnescapeString(body)
}
```
(`postForm` is `server_test.go`'s helper and `signInAs` is `apps_claim_test.go`'s. Add `encoding/json`, `net/http`, `net/url` to the imports.)

Append to `internal/console/regionfacts_test.go`:
```go
func TestLivePlacesNamedAndFleetAppRegions(t *testing.T) {
	fx := newConsoleFixture(t)
	fx.srv.cfg.HomeRegion = "ie"
	putRegionEdges(t, fx.rel, "box-uk", "uk", "eu-west-2")
	fx.srv.refreshRegionNames(context.Background(), nil, time.Now())
	now := time.Now()
	if err := fx.st.CreateAccount(6161, accountSqid(6161), "Other", "o@example.com", now); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		id              int64
		app, region     string
	}{{OpsAccountID, "shop", "uk"}, {OpsAccountID, "blog", ""}, {6161, "blog", "uk"}, {6161, "cart", "uk"}} {
		if _, err := fx.st.CreateAppInRegion(c.id, c.app, "paul@keymail.dev", c.region, "chosen", now); err != nil {
			t.Fatal(err)
		}
	}
	rows, err := fx.st.LivePlacesNamed([]string{"shop", "blog"})
	if err != nil || len(rows) != 3 {
		t.Fatalf("LivePlacesNamed = %+v %v", rows, err)
	}
	got := fx.srv.fleetAppRegions([]string{"shop", "blog", "cart", "missing"})
	if got["shop"] != "London (uk)" || got["cart"] != "London (uk)" {
		t.Fatalf("fleet app regions = %v", got)
	}
	if _, has := got["blog"]; has {
		t.Fatalf("blog is in two accounts with two regions: it must show a dash, got %q", got["blog"])
	}
}
```

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./internal/console/ -run 'TestRunningPlacement|TestRunningPooledPlacementLines|TestRunningFleetButton|TestActivityCreateLine|TestFleetPagesUseTheBoxMap|TestLivePlacesNamed' -count=1`
Expected: FAIL.

- [ ] **Step 3: Implement**

`server.go`, `handleAppInstances`, the region note becomes (no other `appDefault` caller is added; the extra `liveEdges` read in the old default branch goes):
```go
	// The app-region note (spec §10; region labels §5 row 5, labels 9):
	// shown whenever the stored region and where a create lands were read,
	// with the label. Available is nil for a fleet app and for a policy,
	// edges or stored region that could not be read, so those show
	// nothing: unreadable never reads as available.
	if d := s.appDefault(r.Context(), acct, p.AppName); d.Available != nil {
		switch {
		case d.Reason == "pooled" && *d.Available:
			// A pooled create lands on the home, not the stored region.
			p.RegionLine = fmt.Sprintf(regionLabelCopy.PooledStart, regionlabel.ForCode("", s.regionHome(), s.regionNames()).Text)
		case d.Reason == "pooled":
			// Known, and refused: the manifest's allow-list leaves the home
			// out (regiondefault.go:67). Said, as C8 is.
			p.RegionLine, p.RegionLineWarn = fmt.Sprintf(regionLabelCopy.PooledCant, regionlabel.ForCode("", s.regionHome(), s.regionNames()).Text), true
		case !*d.Available:
			p.RegionLine, p.RegionLineWarn = fmt.Sprintf(regionCopy.CantStart, d.Label), true
		default:
			p.RegionLine = fmt.Sprintf(regionCopy.StartsIn, d.Label)
		}
	}
```
The browser create's audit (:4518-4523) becomes:
```go
		if s.appRegionsOn() {
			region, _, _ := s.store.AppRegion(acct.ID, name)
			detail = fmt.Sprintf(regionCopy.AuditCreated, name, regionlabel.ForCode(region, s.regionHome(), s.regionNames()).Text)
		}
```
`handleFleet`, after `hosts` is read:
```go
	labels := map[string]string{}
	if f != nil {
		for _, b := range f.Boxes {
			if code, name := s.boxRegion(b.Label); code != "" || name != "" {
				labels[b.Label] = name
			}
		}
	}
	for _, h := range hosts {
		if _, name := s.boxRegion(h.Label); name != "" {
			labels[h.Label] = name
		}
	}
	var appRegions map[string]string
	if f != nil {
		names := make([]string, 0, len(f.Apps))
		for _, a := range f.Apps {
			names = append(names, a.Name)
		}
		appRegions = s.fleetAppRegions(names)
	}
```
and the `page` literal gains `BoxRegions: labels, FleetAppRegions: appRegions`. The `page` struct gains:
```go
	// BoxRegions maps a box label to its region label for the fleet pages;
	// a box absent from it keeps its own STATUS_BOX_REGION word.
	// FleetAppRegions maps an app name on the platform fleet page to its
	// stored region's label; absent shows a dash.
	BoxRegions      map[string]string
	FleetAppRegions map[string]string
```

`app_instances.html`: the Placement form's button text becomes `{{.RegionLabelCopy.ChangeFleet}}`.

`fleet.html`:
- box Region cell: `<td>{{with index $.BoxRegions .Label}}{{.}}{{else}}{{emptyOrDash .Region}}{{end}}</td>`;
- hosts Region cell: the same;
- app table: header `<th>{{$.RegionCopy.PickerLabel}}</th>` after Name; cell `<td>{{with index $.FleetAppRegions .Name}}{{.}}{{else}}—{{end}}</td>`.

`accountfleet.go`, the chip loop becomes:
```go
			for _, b := range f.Boxes {
				word := s.boxRegionWord(b.Label, b.Region)
				if word != "" && !seen[word] {
					seen[word] = true
					card.Regions = append(card.Regions, word)
				}
			}
```

`store.go`:
```go
// namedAppPlace is one live app holding a name, with its stored region and
// placement: the platform fleet page's app table, whose rows name apps but
// not their accounts.
type namedAppPlace struct {
	AccountID                    int64
	Sqid, App, Region, Placement string
}

// LivePlacesNamed lists every live app holding one of names, across
// accounts.
func (s *Store) LivePlacesNamed(names []string) ([]namedAppPlace, error) {
	if len(names) == 0 {
		return nil, nil
	}
	args := make([]any, len(names))
	for i, n := range names {
		args[i] = n
	}
	rows, err := s.db.Query(`SELECT a.id, a.sqid, p.app, p.region, p.placement FROM apps p
JOIN accounts a ON a.id = p.account_id
WHERE p.deleted_at = 0 AND p.app IN (?`+strings.Repeat(",?", len(names)-1)+`) ORDER BY a.sqid, p.app`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []namedAppPlace
	for rows.Next() {
		var r namedAppPlace
		if err := rows.Scan(&r.AccountID, &r.Sqid, &r.App, &r.Region, &r.Placement); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
```

`regionfacts.go`:
```go
// boxRegionWord is a box's region for a page: its label when the name map
// knows the box, else the box's own STATUS_BOX_REGION word.
func (s *Server) boxRegionWord(label, word string) string {
	if _, name := s.boxRegion(label); name != "" {
		return name
	}
	return word
}

// fleetAppRegions labels the platform fleet page's apps. status/fleet.json
// names an app but not its account, and names are unique per account only,
// so a name every holder of which agrees on one label gets it, and a name
// whose holders disagree, or whose facts could not be read, gets none (a
// dash). SQLite and one registry listing; no store request.
func (s *Server) fleetAppRegions(names []string) map[string]string {
	rows, err := s.store.LivePlacesNamed(names)
	if err != nil {
		log.Printf("console: region labels: fleet apps: %v", err)
		return nil
	}
	routes, routesOK := s.registryRoutes()
	home, n := s.regionHome(), s.regionNames()
	seen := map[string]map[string]bool{}
	for _, r := range rows {
		placed := r.Placement
		if placed == "" {
			if !routesOK {
				seen[r.App] = map[string]bool{"": true, "?": true} // unknown: ambiguous by construction
				continue
			}
			placed = fleetFromRoutes(routes, r.Sqid, r.App)
		}
		text := regionlabel.ForCode(r.Region, home, n).Text
		if _, ok := registry.FleetPlacement(placed); ok {
			text = regionlabel.ForCode(placed, home, n).Text
		}
		if seen[r.App] == nil {
			seen[r.App] = map[string]bool{}
		}
		seen[r.App][text] = true
	}
	out := map[string]string{}
	for app, texts := range seen {
		if len(texts) == 1 {
			for t := range texts {
				out[app] = t
			}
		}
	}
	return out
}
```

- [ ] **Step 4: Run them to see them pass**

Run: the Step 2 command, then `go test ./internal/console/ -run 'TestAppInstances|TestRegionLine|TestFleet|TestAccountFleet|TestRegionClaim' -count=1`
Expected: PASS. Existing tests asserting that a home app with no eligible sibling shows no C7 line (the rule labels 9 retires) are updated to expect the line; say so in the commit message.

- [ ] **Step 5: Commit**

```bash
git add internal/console/server.go internal/console/templates/app_instances.html internal/console/accountfleet.go internal/console/templates/fleet.html internal/console/store.go internal/console/regionfacts.go internal/console/regionlabels_test.go internal/console/regionfacts_test.go
git commit -m "region labels: Running's placement line always, Change fleet, the Activity line and the fleet pages (plan 1 task 10)"
```

---

### Task 11: Copy, then the census, test weights, the gate

The copy is reviewed and committed before the census is frozen (Astra plan finding 16): Luna's edits change console code and templates, which the census fingerprints (`internal/provision/plan14_root_reads_test.go:587`), so a census proposed first would be stale the moment the copy landed.

**Files:**
- Create: `docs/superpowers/plans/LUNA-COPY-BRIEF-REGION-LABELS-1.md` and Luna's answer, `docs/superpowers/plans/LUNA-COPY-REVIEW-REGION-LABELS-1.md` (in the build branch)
- Modify (by Luna's edits): `internal/regionlabel/regionlabel.go`, `internal/regionlabel/move.go`, `internal/console/regionfacts.go`, `internal/console/templates/*.html` touched in Tasks 6, 7 and 10, and the tests asserting their strings
- Create (by the tool): `internal/provision/testdata/plan14-root-reads-region-labels.tsv`, its line in `internal/provision/testdata/plan14-root-reads-chain.tsv`, `docs/superpowers/notes/census-proposal-region-labels.md`
- Modify: `.amadan/test-weights.tsv`

**Interfaces:** none new.

- [ ] **Step 1: Copy, through Luna, and commit the reviewed text**

Write `LUNA-COPY-BRIEF-REGION-LABELS-1.md` with the rows in "Copy rows" (ids, where, current text, example renderings with "London (uk)", "the home region", "fleet private", "every region"), Paul's house rules as in `LUNA-COPY-BRIEF-ROOTFS.md`, and this plan's "Interpretations" for Luna to flag. Run `codex exec -m gpt-5.6-luna` on it (memory: codex-second-reader for the sandboxed form) with `-o docs/superpowers/plans/LUNA-COPY-REVIEW-REGION-LABELS-1.md`. Apply its changes verbatim to `regionlabel.go` (RC-1 to RC-4b), `move.go` (RC-4), `regionfacts.go` (`regionLabelCopy`) and the templates, and update every test that asserts a changed string. Before rewriting a string that already existed at the base (`Could not read where this app runs.`, `This app runs on your fleet %s.`), count its occurrences there: `for f in $(git ls-files 'internal/console/*'); do git show 18b5884b:$f 2>/dev/null; done | grep -c '<string>'`; more than this plan's own uses means it is shared, and its rewrite is a separate review. Mark the rows approved by delegation in the answer file. Run the targeted tests of Tasks 2, 3 and 5 to 10, then:
```bash
git add docs/superpowers/plans/LUNA-COPY-BRIEF-REGION-LABELS-1.md docs/superpowers/plans/LUNA-COPY-REVIEW-REGION-LABELS-1.md internal/regionlabel/ internal/console/regionfacts.go internal/console/templates/ internal/console/*_test.go
git status --short   # nothing Luna touched may be left unstaged
git commit -m "region labels: copy reviewed by Luna under Paul's delegation (plan 1 task 11)"
```

- [ ] **Step 2: Run the census card, on the reviewed code**

Run: `make census-card`
Expected: changed units in the classes "Census impact" lists. Write `$TMPDIR/region-labels-claims.tsv`, one line per changed unit: `<file>:<unit><TAB><what changed, and that no read was added or which one was>`. Example lines:
```
internal/console/view.go:Assemble	Labels each row from the registry row or its record through internal/regionlabel and the cached name map; folds the app's first fleet placement from the listing it already made. No read added.
internal/console/apiroutes.go:Server.handleAPIRoutes	Adds region and region_name per row from the row's own column and the cached name map. No read added.
```
If a class is `new`, `reads`, `removed` or `other`, stop: write the hand rows as "Census impact" says and ask on #280.

- [ ] **Step 3: Propose**

Run: `make census-propose NAME=region-labels CLAIMS=$TMPDIR/region-labels-claims.tsv`
Expected: the overlay, its chain line and the card are written and the census is clean. Then `go test ./internal/provision/ -run 'TestPlan14RootReadCensus' -count=1`: PASS. Delete `$TMPDIR/region-labels-claims.tsv`.

- [ ] **Step 4: Get the approval**

Give Astra the card and `git diff origin/main...HEAD` for the named files (memory: census-overlay-recipe, codex-second-reader for the `codex exec` form, sandbox off, a script file). Record each verdict, the reviewer and the tip on #280. An escalation goes to Paul. If any code changes after this (a fix round, plan 2's Luna pass), rerun Steps 2 and 3 with the same NAME and get the changed units approved again.

- [ ] **Step 5: Test weights**

Run each new console test once with timing: `go test ./internal/console/ -run '^(TestRegionNames.*|TestRegionFacts.*|TestRegionLabels.*|TestPlainAppListIsUnchanged|TestStoredRegionUnknownOnPages|TestDeploymentsNameTheOneRegion|TestLegacyFleetPlacementOnPages|TestInstanceDoorsCarryLabels|TestFleetCreateCarriesItsLabel|TestAppDoorsCarryLabels|TestAppListCarriesStoredRegions|TestSidecarListCarriesLabels|TestMoveViewsCarryLabels|TestDBDoorsCarryLabels|TestStatusDoorsCarryLabels|TestRunningPlacement.*|TestRunningPooledPlacementLines|TestRunningFleetButtonSaysChangeFleet|TestActivityCreateLineNamesTheLabel|TestFleetPagesUseTheBoxMap|TestLivePlacesNamedAndFleetAppRegions|TestFleetFromRoutesIsAppPlacementsFallback|TestRegistryRoutesSeamAndFailure|TestElsewhereCounts)$' -count=1 -json > $TMPDIR/rl1.json`, then append a row for each top-level test of 0.25 s or more:
```bash
awk '/"Action":"(pass|fail)"/ && /"Test":"[^"\/]*"/ { match($0, /"Test":"[^"]*"/); t=substr($0, RSTART+8, RLENGTH-9); match($0, /"Elapsed":[0-9.]+/); s=substr($0, RSTART+10, RLENGTH-10)+0; if (s >= 0.25) printf "github.com/carlosframework/platform/internal/console\t%s\t%.2f\n", t, s }' $TMPDIR/rl1.json >> .amadan/test-weights.tsv
```
then sort the body below the header as the file is sorted, and delete `$TMPDIR/rl1.json`.

- [ ] **Step 6: The local gate**

Run: `gofmt -l .` (empty), `go build ./...`, `go vet ./internal/regionlabel/ ./internal/console/ ./internal/provision/ ./internal/geo/ ./internal/dbdoor/ ./cmd/console/`, `GOOS=darwin GOARCH=arm64 go build ./...`, `GOOS=windows GOARCH=amd64 go build ./...`, and the targeted test runs of Tasks 1 to 10. Not `make test`.

- [ ] **Step 7: Commit and push, every file staged by name**

```bash
git add internal/provision/testdata/plan14-root-reads-region-labels.tsv internal/provision/testdata/plan14-root-reads-chain.tsv docs/superpowers/notes/census-proposal-region-labels.md .amadan/test-weights.tsv
git status --short   # must be empty but for untracked scratch you did not create
git commit -m "region labels: census proposal on the reviewed code, test weights (plan 1 task 11)"
git push origin region-labels
```
(`make census-propose` may also re-pin `@legacy` fingerprints in files under `internal/provision/testdata/`; stage each file it names in its output.) Then `amadan ci status carlos/platform -branch region-labels` until it reports (exit 0 pass, 1 fail, 2 pending). The full run on CI is the gate.

---

## Interpretations

Decisions this plan took where the spec is silent or reads two ways. The Astra brief lists them for a ruling.

1. **The registry-row predicate is exported too.** §3.1 names only `provision.ServedEverywhere`, but `ForRoute` must ask `everywhereRoute` and `regionlabel` is outside `provision`, so `RouteServedEverywhere` is a second one-line wrapper.
2. **"queued" is not a state.** §3.3's offline "before the flip" list names `queued`; no such constant exists. The table maps every constant in the two const blocks, and a test fails when either grows one.
3. **RC-18b is unused; RC-18c and RC-18e are Running's pooled lines; Settings gains RL-S1.** §3.4 lets only Running and `/regions` say where new instances start, and Running already says it with RC-12, so `New instances start here.` has no surface. A pooled app's Running tab, which said nothing before, now says RC-18c, or RC-18e when the allow-list leaves the home out (Astra plan finding 7; spec rev 5 adds RC-18e). Settings' "link to Running" needed text: RL-S1, new, for Luna.
4. **Surface 31 is C21 only.** The only `s.audit` line naming a region is the browser create's C21; its `%s` takes the label. The fleet placement lines name a fleet target, not a region. The db forward audit details (DBF-21, DBF-22) are written through `RecordActivityContext`, not `s.audit`, have no RC row, and keep their codes.
5. **The platform fleet page's app Region.** `status/fleet.json` names apps but not accounts, and names are unique per account only. A name whose every holder shows the same label gets it; otherwise a dash. The hosts table's Region (same boxes) takes the box map as the boxes table does.
6. **Incomplete edges reads are failed rebuilds** (Astra plan finding 5; spec rev 5 §3.2 says so): a refused listing, a file that will not read and a file that will not parse each keep the old map, or the codes before the first success, and retry at the floor. A partial read is never folded: a missing file can change a code's winning AWS region.
7. **`/list` always sends `region_name`** on this console (`""` when the placement is unknown), and `region` only when known, so the CLI can tell "unknown" (a dash) from an older console (no column).
8. **`target_name` on the flat move view** is additive and present whenever a move is, with or without `CARLOS_MOVES_PHASE1`; the switch-off view was byte-identical to main before.
9. **The `—` in the new table cells** is the tables' existing empty-cell mark (the Version and Running-at cells beside them use it), not prose. Listed for Luna to confirm.
10. **"also in" skips rows served everywhere** (a static site is in every region, not elsewhere) and rows of other accounts.
11. **The console's own offline sentences name regions by label** (Astra plan finding 4; spec rev 5 §5 row 26): the CLI prints them verbatim (`move.go:1322`), so M-C10 and the other offline refusals format `offlinePlace(code)`; the views' `from` and `to` stay codes, with `from_name` and `to_name` beside them.

## Plan review, round 1 (Astra, `2e487606`)

`docs/superpowers/specs/CODEX-FINDINGS-REGION-LABELS-PLANS.md`: REVISE, 16 findings. Each was checked against `18b5884b` and `origin/main` before it was answered. Plan 2's are answered in plan 2.

| # | Sev | Where | Disposition |
|---|---|---|---|
| 2 | P1 | Task 7 | Fixed in part. `TestStoredRegionUnknownOnPages` drives the account list, the overview and Settings through real requests with the stored region unreadable (`appRegionOf` failing): a dash, a dash, "Could not read where this app runs.", never the home. The rest is declined below. Spec rev 5 §3.4 says what a page shows when. |
| 3 | P1 | Task 8 | Fixed. `region_label` is set on every create, outside `if placed == ""`; `TestFleetCreateCarriesItsLabel` creates on a fleet-placed app. Plan 2 Task 2 prints it. |
| 4 | P1 | Task 9 | Fixed. `offlinePlace` labels every region the offline doors format into a sentence (M-C10 included); only the views' `from`/`to` keep `offlineName`'s codes. `TestMoveViewsCarryLabels` asserts the waiting sentence; plan 2 Task 6 drives it through the real doors and the CLI. Spec rev 5 §5 row 26. |
| 5 | P1 | Task 4 | Fixed. An incomplete read is a failed rebuild, the first included; `TestRegionNamesKeepTheOldMapOnFailure` covers a refused GET and a malformed file, first read and later. Spec rev 5 §3.2. |
| 7 | P1 | Task 10 | Fixed. RC-18e for a pooled app the allow-list keeps off the home; `TestRunningPooledPlacementLines` covers both pooled lines. Spec rev 5 §6. |
| 8 | P1 | Task 6 | Declined, below. |
| 10 | P2 | Task 9 | Fixed. `labelMoveFixture`: a non-pooled hibernating record, fresh box snapshots, and the Phase 1 and offline views in separate subtests, each asserting 200 first. |
| 12 | P2 | Task 4 | Fixed. The busy day asserts 140 to 145 listings and two GETs each, `fakeGens` records that the map asks for `control/edges` alone, and a generation change reaches the labels at the floor and not before. |
| 13 | P2 | Tasks 4, 7, 8 | Fixed. `TestRegionLabelsAddNoStoreReads` pins, at the base, every request's calls by method and prefix over all five `release.Store` methods (`opCountStore`), and fails on any call above it; `/list` must make none at all. Task 7 adds a store read to `appPage` and watches the test fail. The cache-on/cache-off comparisons are gone. |
| 15 | P2 | Tasks 4, 8 | Fixed. `TestPlainAppListIsUnchanged` compares `GET /api/cli/apps`'s whole body with the base's. |
| 16 | P2 | Task 11 | Fixed. Luna first, its edits committed with the brief and the answer; then the census on that code; every file staged by name. |

## Declined plan findings

- **#2, the part that asks pages to survive an unreadable registry.** At the base an app page or the account list whose registry will not open or list fails in `Assemble` (`view.go:595`) with "Could not read platform state" (`server.go:3255`, `:3411`) before any label exists. Carrying a registry failure through `Assemble` would change every app page's failure contract, on the branch `console-remote-instances` is still reviewing, for a dash the page could not show anyway (its rows come from the same listing). The labels' unknown state is reached on pages by a failed SQLite read and on `/list` by an unreadable registry; both are tested. Spec rev 5 §3.4 says so.
- **#8, labels without a release store.** `remoteSource` is nil only when `cfg.Releases` is nil (`remoteinstances.go:429-431`), and then `Assemble` calls `assembleChannels(ctx, s, …)` (`view.go:659`) on that nil `release.Store` for every app, whose first line is `s.List` (`view.go:817`): no app page renders on such a console, at the base or after. There is no page on which local rows could lose their labels, so there is nothing to test.
