# Region Labels, Plan 2: CLI Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Every `carlos` command that names where an app or instance runs prints the label the console sends ("London (uk)"), keeps raw codes in every command it prints, and prints today's bytes against a console that sends no label.

**Architecture:**
- **One rule for every surface:** print the console's label when it sent one that is fit to print (`cleanPlace`), else exactly what the command printed before (the code, or the old full place). `placeOr(label, fallback)` is that rule.
- **Wire in, nothing new out:** the CLI reads the additive fields plan 1 adds (`region_name`, `region_label`, `label`, `target_name`, `from_name`, `to_name`, `move_phrase`) and sends nothing new. Commands it prints (`--to uk`, `--region`) keep the codes.
- **`status --live` reads places itself:** it already reads box reports straight from the status store; it now also reads `control/edges/` once from the deployment store, resolved as direct mode resolves it, and folds them with `internal/regionlabel` (plan 1). No deployment store, or an unreadable one: the box's own word and one line saying so.

**Tech Stack:** Go 1.26; the `carlos` CLI (package `main` at the repo root); `internal/regionlabel`, `internal/edgesfile`, `internal/release`, `internal/dbdoor`, `internal/moves`; the in-process e2e harness pattern of `instances_e2e_test.go` (a real `console.Server` over a `DirStore`).

**Spec:** `docs/superpowers/specs/2026-10-25-region-labels-design.md` (rev 5: rev 4, which Astra accepted in round 4, plus five clarifications the plan review forced, marked **(plan review N)**, §12.4). This plan is §11's A2: §5 surfaces 15 to 30, §6 rows RC-5 to RC-11, RC-17, RC-21 to RC-32, C25, C30, the Phase 1 move lines, and the visibility change of surface 18; §9's "a new CLI against an old console prints codes"; §10's CLI items.

**Needs:** plan 1 (`2026-10-25-region-labels-1-console.md`) on the same branch, `region-labels`, cut from `console-remote-instances` (`18b5884b`). Plan 1 Task 2 provides `internal/regionlabel`, Task 4 `(*console.Server).LoadRegionNames`, Tasks 8 and 9 every wire field this plan reads, and `dbdoor.Forward.RegionName`. Line numbers below are at `18b5884b`.

**Ruling in force:** Paul, 2026-10-25 (Q1): the label reads "London (uk)".

## Global Constraints

- **Labels from the console only:** the CLI never builds a label from a code itself, except `status --live` (surface 24), which has no console and folds the edges files with `regionlabel.NamesFrom` exactly as the console does.
- **Printed commands keep codes** (§4, labels 6): `--to <code>`, `--region <code>`, `carlos instances create --region`. A label never reaches a command line the operator might paste.
- **Old console, today's bytes** (§9): every surface prints byte-for-byte what it printed before when the console sends no label field. Each task has a test that says so. The one exception is a new column (REGION) whose cell shows a dash or the code the console already sent; `carlos apps list` adds its column only when the console sent `region_name` (plan 1 sends it on every app).
- **Nothing a console sends reaches a terminal unchecked:** a label longer than 128 bytes, not valid UTF-8, or holding a character `unicode.IsPrint` rejects (control characters, bidi overrides, escapes) is dropped and the fallback printed.
- **Request budget:** no new console request from any command. `carlos status --live` makes one `control/edges/` read (one LIST and a GET per box) from the deployment store per run, by hand. Boxes: no change.
- **Tests are production-wired where the surface has a console** (memory: production-wired witnesses): `carlos instances create`, `instances list`, `apps create`, `apps list`, `routes`, `status --instances` and `status --layout` run in process against a real `console.Server` (the `labelsE2E` harness below, the `instances_e2e_test.go` pattern), with real edges files and the console's real name map. Moves and `db` use the files' existing fake consoles (`fakeMoveConsole`, `fakeOfflineConsole`) and their real e2e tests stay green; the console side of those doors is pinned in plan 1 Task 9.
- **Local runs are targeted** (Paul, 2026-10-13): `go test . -run '<names>'` only, never `make test` and never the whole root package. CI's full run is the gate. Leave `GOCACHE` at its default.
- **Cross-compile:** `GOOS=darwin GOARCH=arm64 go build ./...` and `GOOS=windows GOARCH=amd64 go build ./...` before pushing; the CLI ships to Macs.
- **`t.Parallel`:** root-package tests here stay serial like their neighbours: the e2e harness swaps the package `stdout`, the credentials file and env (`useTempCredentials`, `clearDeploymentEnv`), and `status --live`'s tests swap a package seam and set env. A test that calls `t.Setenv` or swaps a package var never calls `t.Parallel()`. Pure helpers (`cleanPlace`, `placeOr`) may.
- **Every test that shells out to the binary** builds its env through `carlosTestEnv` and sets `cmd.Dir` to a scratch dir (AGENTS.md). This plan's e2e tests call the run functions in process, as `instances_e2e_test.go` does, and need neither.
- **Copy gates already in the repo:** `approved_copy_test.go` (the nearest-region record, `docs/superpowers/plans/2026-10-02-nearest-region-copy.json`), `approved_db_forward_copy_test.go` (`docs/superpowers/plans/2026-10-22-db-region-forward-copy.md`) and `approved_moves_copy_test.go` read the strings in code. A task that changes a recorded string updates its record row in the same commit, with the RC id and "approved by Luna under Paul's delegation" beside it. C9 to C12 are not changed: they stay for an older console (Task 2), so the nearest-region record is untouched.
- **Copy:** every new or changed human string is in "Copy rows" and goes to the Luna pass (memory: large-copy-decks-delegated) with Paul's house rules: no em dashes, a full stop and a new sentence continuing in lower case, CLI strings lower case where they were, plain words, neutral names. Count a string's occurrences at the base before rewriting it (memory: copy-review-scope-trap).
- **No tenant names** in new code, tests or copy: app `shop`, account `bab`, hosts under `oncarlos.test` and `shop.example.com`. `move_test.go`'s existing fixture constants (`tHost`, `tMovePth`) are reused as they are; this plan adds no tenant name.
- **Docs:** `docs/site/cli.md` says what the new REGION columns mean (`internal/docsite` checks headings and examples; no heading or example changes here).
- **Test weights:** add rows by hand for new root tests of 0.25 s or more (Task 8), as plan 1 Task 11 does.
- **Amadan tasks:** `amadan task add carlos/platform -branch region-labels -title "Plan 2 Task N: <name>"` for every task, plus "Plan 2 final review" and "Plan 2 copy (Luna)"; advance them as plan 1 says.

## Census impact

None expected: these are CLI verbs an operator or member runs as themselves (`carlos move` refuses root), not root units, and `internal/dbdoor`'s change landed in plan 1. Task 8 runs `make census-card` to confirm. If it lists a root-package unit or an envelope, follow plan 1 Task 11's steps with the same `NAME=region-labels` (census-propose replaces its own overlay).

## Copy rows

| id | where | text |
|---|---|---|
| RC-5 | C9, for a console that sends `region_label` (C9 stays for an older console; spec rev 5) | `Region: <label>, from your timezone. Use --region to choose another.` |
| RC-6 | C10, likewise | `Region: <label>, from your network location. Use --region to choose another.` |
| RC-7 | C12, likewise | `Region: <label>.` |
| RC-8 | C11, likewise, and shown with one region too (labels 9) | `Region: <label>, the platform default. Use --region to choose another.` |
| RC-9 | C13b, text unchanged, argument now the label | `This console is not assigning app regions yet, so --region was not applied. This app's instances start in <label>.` |
| RC-10 | C14, text unchanged, argument now the label | `channel <channel>, <label>` |
| RC-11 | C15, text unchanged, argument now the label | `<app> already runs in <label>. --region only applies when deploy creates an app. To place one instance elsewhere, use carlos instances create --region.` |
| C25 | text unchanged, argument now the label | `canary <host> already runs in <label>. --region applies only when canary creates the host. Run carlos canary rm first to start it somewhere else.` |
| C30 | unchanged | it names the fleet (`runs on your fleet <name>`); the label of a fleet would read "fleet fleet <name>" |
| RC-17 | deploy watch tail | `live https://<host> in <label>`, and the same ` in <label>` after the host on the swapped, installed, failed and held lines |
| RC-21 to RC-31 | DBF-3, 4, 5, 8, 11, 12, 13, 17, 18, 24, 32 | each keeps its words with `region <region>` replaced by `<place>` (the label, or `region <code>` from an older console) |
| RC-32 | DBF-33 (new row) | `<host> is moving from <label> to <label>. read its database once the move has finished.` |
| M-C1, M-C5, M-C6, M-C7, M-C8, M-C9, M-C11, MV-N lines | Phase 1 move lines, text unchanged, region arguments now labels | `Moving <host> from <from> to <to>.`, `<to> is ready. Starting the cut. ...`, `Stopped in <from>. Starting in <to>.`, `Moved. <host> is served from <to>. ...`, `<to> could not start <host>: <reason>. Moving it back to <from>.`, `<host> is back in <from> and serving. ...`, `<host> could not start in <to> or in <from>. ...`, `Checking that <to> can run <host>.`, `<to> cannot take this move yet: <reason>.`, `Waiting for <box> in <to> to confirm ...`, `The move was aborted. <host> stays in <from>.` |
| MV-O lines | offline move lines, text unchanged, prose region arguments now labels, `--to` arguments unchanged | the 26 sentences listed in Task 6 |
| RL-C1 **new** | column header: `carlos apps list`, `carlos routes`, `carlos status --instances`, `carlos status --layout` | `REGION` (the header `carlos instances list` already prints) |
| RL-C2 **new** | `carlos status --live`, once, when places could not be read | `region names could not be read, so each box shows the region it reports.` |
| RL-D1 **new** | `docs/site/cli.md`, `carlos instances` | `The REGION column names where each instance runs, as a place and a code, such as London (uk). While an instance moves, it also says which way.` |
| RL-D2 **new** | `docs/site/cli.md`, `carlos apps` | `carlos apps list shows each app's own region, the one it was given when it was created, or the fleet it runs on. Where its new instances start can differ, for a pooled app for example: the app's Running page in the console says.` |
| RL-D3 **new** | `docs/site/cli.md`, `carlos routes` and `carlos status` | `The REGION column names where each route or box runs, such as London (uk).` |

## Review Focus

1. **A new CLI against an older console** (no label fields anywhere): every surface prints what it printed before, byte for byte, with no empty cell and no "()". Pinned in each task's "older console" test (Tasks 2 to 7).
2. **A hostile or broken console sending a label with a terminal escape, a control character or a bidi override:** the label is dropped and the code printed. Pinned in Task 1 (`TestCleanPlaceRefusesWhatATerminalWouldObey`) and Task 3 (`TestInstancesListDropsAnUnprintableLabel`).
3. **Printed commands keep codes** (`--to uk`, `--region`): an operator pasting a printed command never pastes a label. Pinned in Task 6 (`TestMoveOfflineLinesNameRegionsByLabel`, the `--to uk` line) and Task 2 (C15's `--region`).
4. **`carlos status --live` with no deployment store, with the status and deployment stores apart, and with one bucket for both:** it prints the boxes either way, names places when it can, and says once when it cannot; it never fails the command over places. Pinned in Task 5 (`TestStatusLiveWiring`).
5. **A label longer than the column it lands in** ("N. California (us-west)", a long fleet name): tab-aligned tables stay aligned and nothing is cut; `apps list`'s fixed-width line still reads. Pinned in Task 3 (`TestAppsListLongLabel`).

---

### Task 1: Labels in: `cleanPlace`, `placeOr` and the API fields

**Files:**
- Create: `region_labels.go`
- Create: `region_labels_test.go`
- Modify: `apimode.go` (`apiCreateAppResult` :1020, `apiAppDefault` :1096, `apiRegionEntry` :1108, `apiAppLife` :1860, `apiInstanceRecord` :3261 and :3337, `apiRouteRow` :3753, `apiSidecarRecord` :4137)
- Modify: `move.go` (`moveFlat` :295, `moveDetailView` :330, `offlineView` :1000)
- Modify: `status_instances.go` (`statusInstanceRow` :36, `statusLayoutBox` :150)

**Interfaces:**
- Produces:
  ```go
  func cleanPlace(s string) string             // s when fit to print, else ""
  func placeOr(label, fallback string) string  // cleanPlace(label), else fallback
  func (r apiRegionsResult) labelOf(code string) string // the console's label for code, else nameOf(code)
  ```
  New fields (all additive JSON):
  - `apiCreateAppResult.RegionLabel` (`region_label`);
  - `apiAppDefault.Label` (`label`); `apiRegionEntry.Label` (`label`);
  - `apiAppLife.Region` (`region`), `apiAppLife.RegionName *string` (`region_name`; nil from an older console);
  - `apiInstanceRecord.RegionLabel` (`region_label`), `.MovePhrase` (`move_phrase`); `RegionName` (`region_name`) already exists and now carries the label on list and get, the full place on create;
  - `apiRouteRow.Region`, `.RegionName`; `apiSidecarRecord.RegionName`;
  - `moveFlat.TargetName` (`target_name`); `moveDetailView.FromName`, `.ToName` (`from_name`, `to_name`); `offlineView.FromName`, `.ToName`;
  - `statusInstanceRow.Region`, `.RegionName`; `statusLayoutBox.Region`, `.RegionName`.

- [ ] **Step 1: Write the failing tests**

`region_labels_test.go`:
```go
package main

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCleanPlaceRefusesWhatATerminalWouldObey(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"London (uk)":             "London (uk)",
		"Montréal (ca)":           "Montréal (ca)",
		"fleet private":           "fleet private",
		"moving to Sydney (au)":   "moving to Sydney (au)",
		"":                        "",
		"London\x1b[31m (uk)":     "",
		"London (uk)\n":           "",
		"London\u202e(ku)":        "",
		"\xff\xfe":                "",
		strings.Repeat("a", 129):  "",
	} {
		if got := cleanPlace(in); got != want {
			t.Errorf("cleanPlace(%q) = %q, want %q", in, got, want)
		}
	}
	if placeOr("London\x1b]0;x\x07", "uk") != "uk" || placeOr("London (uk)", "uk") != "London (uk)" || placeOr("", "uk") != "uk" {
		t.Fatal("placeOr must fall back on anything cleanPlace drops")
	}
}

// TestAPITypesReadLabels decodes a labels console's answers and an older
// console's: the old ones leave every new field zero (and apps list's
// region_name nil).
func TestAPITypesReadLabels(t *testing.T) {
	var rec apiInstanceRecord
	json.Unmarshal([]byte(`{"host":"a.shop.example.com","region":"uk","region_name":"London (uk)","move_phrase":"moving to Sydney (au)","region_label":"London (uk)"}`), &rec)
	if rec.RegionName != "London (uk)" || rec.MovePhrase != "moving to Sydney (au)" || rec.RegionLabel != "London (uk)" {
		t.Fatalf("instance record = %+v", rec)
	}
	var life, old apiAppLife
	json.Unmarshal([]byte(`{"app":"shop","region":"ie","region_name":"Dublin (ie)"}`), &life)
	json.Unmarshal([]byte(`{"app":"shop"}`), &old)
	if life.RegionName == nil || *life.RegionName != "Dublin (ie)" || life.Region != "ie" || old.RegionName != nil {
		t.Fatalf("apps list rows = %+v / %+v", life, old)
	}
	var regions apiRegionsResult
	json.Unmarshal([]byte(`{"regions":[{"code":"uk","name":"UK · London","label":"London (uk)"},{"code":"au","name":"Australia · Sydney"}],"app_default":{"region":"ie","label":"Dublin (ie)"}}`), &regions)
	if regions.labelOf("uk") != "London (uk)" || regions.labelOf("au") != "Australia · Sydney" || regions.labelOf("nz") != "nz" || regions.AppDefault.Label != "Dublin (ie)" {
		t.Fatalf("regions = %+v", regions)
	}
	var off offlineView
	json.Unmarshal([]byte(`{"from":"ie","to":"uk","from_name":"Dublin (ie)","to_name":"London (uk)"}`), &off)
	if off.FromName != "Dublin (ie)" || off.ToName != "London (uk)" {
		t.Fatalf("offline view = %+v", off)
	}
	var ans moveAnswer
	json.Unmarshal([]byte(`{"target":"uk","target_name":"London (uk)","detail":{"from":"ie","from_name":"Dublin (ie)","to_name":"London (uk)"}}`), &ans)
	if ans.TargetName != "London (uk)" || ans.Detail.FromName != "Dublin (ie)" || ans.Detail.ToName != "London (uk)" {
		t.Fatalf("move answer = %+v", ans)
	}
}
```

- [ ] **Step 2: Run them to see them fail**

Run: `go test . -run 'TestCleanPlace|TestAPITypesReadLabels' -count=1`
Expected: FAIL to build, `undefined: cleanPlace`.

- [ ] **Step 3: Implement**

`region_labels.go`:
```go
package main

import (
	"unicode"
	"unicode/utf8"
)

// The region labels (spec docs/superpowers/specs/2026-10-25-region-labels-design.md,
// §5 surfaces 15 to 30): the CLI prints the label the console sends,
// "London (uk)", and what it printed before when the console sends none.

// placeMaxBytes bounds a label the CLI will print: a city, a code and a
// move phrase fit many times over.
const placeMaxBytes = 128

// cleanPlace is a label the console sent, fit to print: valid UTF-8, at most
// placeMaxBytes, every rune printable (no control characters, escapes or
// bidi overrides). Anything else is "", and the caller prints its fallback.
func cleanPlace(s string) string {
	if s == "" || len(s) > placeMaxBytes || !utf8.ValidString(s) {
		return ""
	}
	for _, r := range s {
		if !unicode.IsPrint(r) {
			return ""
		}
	}
	return s
}

// placeOr is the one rule every surface follows: the console's label when
// it sent one fit to print, else exactly what the surface printed before.
func placeOr(label, fallback string) string {
	if p := cleanPlace(label); p != "" {
		return p
	}
	return fallback
}
```

`apimode.go`, after `nameOf`:
```go
// labelOf is the console's label for code (region labels §4), else nameOf's
// answer: the full place an older console sent, or the code.
func (r apiRegionsResult) labelOf(code string) string {
	for _, e := range r.Regions {
		if e.Code == code {
			if p := cleanPlace(e.Label); p != "" {
				return p
			}
		}
	}
	return r.nameOf(code)
}
```
and the fields, each with a one-line comment naming the spec section:
```go
// apiCreateAppResult
	RegionLabel      string `json:"region_label"`
// apiAppDefault
	Label          string `json:"label"`
// apiRegionEntry
	Label string `json:"label"`
// apiAppLife
	Region     string  `json:"region"`
	RegionName *string `json:"region_name"` // nil: an older console, which sends no region
// apiInstanceRecord (beside the existing RegionName, whose comment now says:
// "the label on list and get, the full C23 place on create")
	RegionLabel string `json:"region_label,omitempty"`
	MovePhrase  string `json:"move_phrase,omitempty"`
// apiRouteRow
	Region     string `json:"region"`
	RegionName string `json:"region_name"`
// apiSidecarRecord
	RegionName string `json:"region_name"`
```
`move.go`: `moveFlat` gains `TargetName string \`json:"target_name"\``; `moveDetailView` gains `FromName string \`json:"from_name"\`` and `ToName string \`json:"to_name"\``; `offlineView` gains `FromName string \`json:"from_name"\`` and `ToName string \`json:"to_name"\``.
`status_instances.go`: `statusInstanceRow` and `statusLayoutBox` each gain `Region string \`json:"region"\`` and `RegionName string \`json:"region_name"\``.

- [ ] **Step 4: Run them to see them pass**

Run: the Step 2 command, then `go vet .`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add region_labels.go region_labels_test.go apimode.go move.go status_instances.go
git commit -m "region labels: the CLI reads the console's labels and prints only clean ones (plan 2 task 1)"
```

---

### Task 2: Create-time lines: `apps create`, `deploy`, `instances create`, `canary`

**Files:**
- Modify: `region_copy.go` (add `regionLabelledLine`; `regionCreatedLine` unchanged)
- Modify: `apps_region.go` (`printAppRegion`)
- Modify: `instances_cli.go` (`instanceCreatedLine` :377-383)
- Modify: `deploy.go` (`deployRegionPreflight` :55)
- Modify: `canary.go` (:350)
- Modify: `apps_region_test.go` (append; its existing tests unchanged), `deploy_region_test.go` (`TestDeployRegionPreflight`), `canary_region_test.go` (`TestCanaryRegionCheck`)
- Create: `region_labels_e2e_test.go`

**Interfaces:**
- Consumes: `placeOr`, `cleanPlace`, `labelOf`, the Task 1 fields; `(*console.Server).LoadRegionNames` (plan 1 Task 4).
- Produces: the `labelsE2E` harness (`newLabelsE2E(t) *labelsE2E`, `(*labelsE2E).out(t, fn func([]string), args ...string) string`), used by Tasks 3 and 5.

- [ ] **Step 1: Write the failing tests**

`region_labels_e2e_test.go`:
```go
package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/console"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// labelsE2E is a real console (HomeRegion ie, apps domain oncarlos.test,
// the ops account bab owning app shop) over a DirStore holding two boxes'
// edges files, its region name map read, and a signed-in CLI.
type labelsE2E struct {
	rel     *release.DirStore
	cst     *console.Store
	srv     *console.Server
	regPath string
	buf     *bytes.Buffer
}

const (
	labelsAddr   = "paul@keymail.dev"
	labelsDomain = "bab.oncarlos.test"
)

var (
	labelsHomeBox = status.Label("ie-machine")
	labelsUKBox   = status.Label("uk-machine")
)

func newLabelsE2E(t *testing.T) *labelsE2E {
	t.Helper()
	useTempCredentials(t)
	clearDeploymentEnv(t)
	tmp := t.TempDir()
	rel := release.NewDirStore(filepath.Join(tmp, "store"))
	seed, pubB64, err := release.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	priv, err := release.ParseSigningKey(seed, "e2e")
	if err != nil {
		t.Fatal(err)
	}
	pub, err := release.ParsePublicKey(pubB64, "e2e")
	if err != nil {
		t.Fatal(err)
	}
	cst, err := console.Open(filepath.Join(tmp, "console.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cst.Close() })
	if err := cst.SetOperator(labelsAddr, true); err != nil {
		t.Fatal(err)
	}
	var srv *console.Server
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { srv.ServeHTTP(w, r) }))
	t.Cleanup(ts.Close)
	regPath := filepath.Join(tmp, "registry.db")
	srv, err = console.NewServer(console.Config{
		Origin: ts.URL, Keymail: "http://keymail.invalid", Registry: regPath,
		Releases: rel, ReleasePub: pub, Key: priv, AppScheme: "http",
		AppsDomain: "oncarlos.test", HomeRegion: "ie",
	}, cst)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := cst.AddMember(console.OpsAccountID, labelsAddr, console.RoleOwner, now); err != nil {
		t.Fatal(err)
	}
	if _, err := cst.CreateAppIn(console.OpsAccountID, "shop", labelsAddr, now); err != nil {
		t.Fatal(err)
	}
	// The boxes as they publish themselves: the home box (placement "") in
	// eu-west-1, and a uk box in eu-west-2, each with a dial address.
	for _, f := range []struct{ box, placement, aws string }{
		{labelsHomeBox, "", "eu-west-1"}, {labelsUKBox, "uk", "eu-west-2"},
	} {
		body := fmt.Sprintf(`{"v":1,"box":%q,"eip":"192.0.2.10","region":%q,"placement":%q,"hosts":{}}`, f.box, f.aws, f.placement)
		if _, err := rel.Put(context.Background(), edgesfile.Key(f.box), []byte(body), ""); err != nil {
			t.Fatal(err)
		}
	}
	if !srv.LoadRegionNames(context.Background()) {
		t.Fatal("the console did not read its region names")
	}
	token, expiresAt := e2eDeviceLogin(t, ts.URL, cst, labelsAddr, "e2e@laptop")
	credFile, err := loadCredentials()
	if err != nil {
		t.Fatal(err)
	}
	credFile.put(credential{Console: ts.URL, Address: labelsAddr, Token: token, ExpiresAt: expiresAt})
	if err := credFile.save(); err != nil {
		t.Fatal(err)
	}
	return &labelsE2E{rel: rel, cst: cst, srv: srv, regPath: regPath, buf: captureStdout(t)}
}

// out runs one CLI verb in process and returns what it printed.
func (e *labelsE2E) out(t *testing.T, fn func([]string), args ...string) string {
	t.Helper()
	e.buf.Reset()
	fn(args)
	return e.buf.String()
}

// TestRegionLabelsCreateLinesThroughTheConsole: surfaces 17 and 18, and
// labels 9: carlos apps create against a switch-off console prints RC-8.
func TestRegionLabelsCreateLinesThroughTheConsole(t *testing.T) {
	e := newLabelsE2E(t)
	e.out(t, runInstancesEnable, "-app", "shop", "-account", "ops", "-channel", "beta")
	if got := e.out(t, runInstancesCreate, "-app", "shop", "-account", "ops", "-host", "uk1."+labelsDomain, "-region", "uk"); !strings.Contains(got,
		"created instance uk1."+labelsDomain+" (channel beta, London (uk))") {
		t.Fatalf("instances create:\n%s", got)
	}
	if got := e.out(t, runAppsCreate, "-app", "cart", "-account", "ops"); !strings.Contains(got,
		"Region: Dublin (ie), the platform default. Use --region to choose another.") {
		t.Fatalf("apps create on a switch-off console:\n%s", got)
	}
}
```

`apps_region_test.go` keeps `TestPrintAppRegion`, `TestPrintAppRegionFullLines` and `TestPrintAppRegionSwitchOffFullLine` exactly as they are: their inputs carry no `region_label`, so they are an older console's answers, and their literal wants are the base's bytes (Astra plan finding 6). `fleets_cli_test.go:787` is unchanged for the same reason. Append:
```go
// TestPrintAppRegionWithLabels: a labels console (spec rev 5 §6, labels 9):
// RC-5 to RC-8 whenever it answered a region and a source, one region
// included.
func TestPrintAppRegionWithLabels(t *testing.T) {
	lab := func(source string, avail int) apiCreateAppResult {
		return apiCreateAppResult{Region: "uk", RegionName: "UK · London", RegionLabel: "London (uk)", RegionSource: source, RegionsAvailable: avail}
	}
	for _, c := range []struct {
		name  string
		res   apiCreateAppResult
		asked string
		want  string
	}{
		{"timezone", lab("timezone", 2), "", "Region: London (uk), from your timezone. Use --region to choose another.\n"},
		{"ip", lab("ip", 2), "", "Region: London (uk), from your network location. Use --region to choose another.\n"},
		{"default, one region", lab("default", 1), "", "Region: London (uk), the platform default. Use --region to choose another.\n"},
		{"chosen", lab("chosen", 3), "uk", "Region: London (uk).\n"},
		{"switch off, asked", lab("default", 1), "au",
			"This console is not assigning app regions yet, so --region was not applied. This app's instances start in London (uk).\n"},
		// A label not fit to print is no label: today's line, today's rule.
		{"unprintable label", apiCreateAppResult{Region: "uk", RegionName: "UK · London", RegionLabel: "London\x1b[0m", RegionSource: "timezone", RegionsAvailable: 2}, "",
			"Region: UK · London (from your timezone). Use --region to choose another.\n"},
	} {
		var b bytes.Buffer
		printAppRegion(&b, c.res, c.asked, false)
		if b.String() != c.want {
			t.Errorf("%s: %q, want %q", c.name, b.String(), c.want)
		}
	}
}

// TestPrintAppRegionOlderConsoleIsToday (Astra plan finding 6): no
// region_label, so C9 to C12 in their own shape, and nothing with fewer
// than two regions available, byte for byte as at the base.
func TestPrintAppRegionOlderConsoleIsToday(t *testing.T) {
	old := func(avail int) apiCreateAppResult {
		return apiCreateAppResult{Region: "ie", RegionName: "Ireland · Dublin", RegionSource: "default", RegionsAvailable: avail}
	}
	for _, c := range []struct {
		name string
		res  apiCreateAppResult
		want string
	}{
		{"one region", old(1), ""},
		{"two regions", old(2), "Region: Ireland · Dublin (the platform default). Use --region to choose another.\n"},
	} {
		var b bytes.Buffer
		printAppRegion(&b, c.res, "", false)
		if b.String() != c.want {
			t.Errorf("%s: %q, want today's %q", c.name, b.String(), c.want)
		}
	}
}

// TestInstanceCreatedLineNamesTheFleet (spec §4; Astra plan finding 3): a
// fleet create's answer carries region_label and no region_name.
func TestInstanceCreatedLineNamesTheFleet(t *testing.T) {
	if got := instanceCreatedLine(apiInstanceRecord{Host: "a.cart.example.com", Channel: "stable", RegionLabel: "fleet private"}, ""); got != "a.cart.example.com (channel stable, fleet private)" {
		t.Fatalf("fleet create: %q", got)
	}
	if got := instanceCreatedLine(apiInstanceRecord{Host: "a.cart.example.com", Channel: "stable"}, ""); got != "a.cart.example.com (channel stable)" {
		t.Fatalf("an older console's fleet create: %q, want today's", got)
	}
}
```

In `deploy_region_test.go`'s `TestDeployRegionPreflight`, beside `uk`:
```go
	labelled := &apiAppDefault{Region: "uk", Name: "P-uk", Label: "London (uk)", Effective: "uk", RegionKnown: true, PlacementKnown: true}
```
and in its table, after `"different"` (which, with no label, keeps `"P-uk"`: the older console):
```go
		{"different, labelled", apiRegionsResult{AppDefault: labelled}, nil, "ie", deployRegionMismatch("blog", "London (uk)")},
```
In `canary_region_test.go`'s `TestCanaryRegionCheck`, beside `plain`:
```go
	labelled := apiRegionsResult{Default: "ie", AppDefault: known(apiAppDefault{Region: "uk", Effective: "uk"}),
		Regions: []apiRegionEntry{{Code: "ie", Name: "P-ie", Label: "Dublin (ie)"}, {Code: "uk", Name: "P-uk", Label: "London (uk)"}}}
```
and in its table, after `"existing, different, named by place"` (which keeps `"P-uk"`):
```go
		{"existing, different, named by label", labelled, nil, []apiInstanceRecord{existingUK}, nil, "ie", canaryRegionMismatch(host, "London (uk)")},
```

- [ ] **Step 2: Run them to see them fail**

Run: `go test . -run 'TestPrintAppRegion|TestInstanceCreatedLineNamesTheFleet|TestRegionLabelsCreateLinesThroughTheConsole|TestDeployRegion|TestCanaryRegion|TestAppRegionsNameOf' -count=1`
Expected: FAIL.

- [ ] **Step 3: Implement**

`region_copy.go` keeps `regionCreatedLine` (C9 to C12) byte for byte: it is what an older console's answers print. Add beside it:
```go
// regionLabelledLine is RC-5 to RC-8 (region labels spec rev 5 §6): C9 to
// C12 for a console that sends the region's label, which carries its own
// "(code)", so the source follows a comma. An older console's answers keep
// regionCreatedLine.
func regionLabelledLine(label, source string) string {
	switch source {
	case "timezone":
		return fmt.Sprintf("Region: %s, from your timezone. Use --region to choose another.", label) // RC-5
	case "ip":
		return fmt.Sprintf("Region: %s, from your network location. Use --region to choose another.", label) // RC-6
	case "chosen":
		return fmt.Sprintf("Region: %s.", label) // RC-7
	}
	return fmt.Sprintf("Region: %s, the platform default. Use --region to choose another.", label) // RC-8
}
```

`apps_region.go`, `printAppRegion` (its doc comment gains: "A console that sends region_label gets RC-5 to RC-8 whenever it answered a region and a source, one region included (labels 9); an older console keeps C9 to C12 under the two-region rule, byte for byte."):
```go
func printAppRegion(w io.Writer, res apiCreateAppResult, asked string, onFleet bool) {
	label := cleanPlace(res.RegionLabel)
	switch {
	case res.Region == "" && res.RegionSource == "":
		if asked != "" {
			fmt.Fprintln(w, regionNotRecordedOldConsole)
		}
	case res.RegionSource == "":
		// Region read-back failed on the console. Say nothing.
	case asked != "" && res.RegionSource != "chosen" && onFleet:
		// The fleet decides placement. Say nothing.
	case asked != "" && res.RegionSource != "chosen":
		fmt.Fprintln(w, regionNotAppliedSwitchOff(placeOr(label, res.RegionName)))
	case label != "":
		// A labels console: whenever it answered (region labels §5 row 18).
		fmt.Fprintln(w, regionLabelledLine(label, res.RegionSource))
	case res.RegionsAvailable >= 2:
		// An older console: today's line under today's rule.
		fmt.Fprintln(w, regionCreatedLine(res.RegionName, res.RegionSource))
	}
}
```

`instances_cli.go`, `instanceCreatedLine`:
```go
func instanceCreatedLine(rec apiInstanceRecord, envSuffix string) string {
	place := placeOr(rec.RegionLabel, rec.RegionName)
	if place == "" {
		return fmt.Sprintf("%s (channel %s%s)", rec.Host, rec.Channel, envSuffix)
	}
	return fmt.Sprintf("%s (%s%s)", rec.Host, instanceCreatedSuffix(rec.Channel, place), envSuffix)
}
```

`deploy.go` :55: `return errors.New(deployRegionMismatch(app, placeOr(res.AppDefault.Label, res.AppDefault.Name)))`.

`canary.go` :350: `return canaryPreflight{}, errors.New(canaryRegionMismatch(host, res.labelOf(have)))`. C30 (:334) is unchanged.

The nearest-region record (`docs/superpowers/plans/2026-10-02-nearest-region-copy.json`) is untouched: C9 to C12 stay in `region_copy.go` byte for byte, and `TestApprovedCopyIsApplied` holds them there. RC-5 to RC-8 are recorded by the Luna answer (Task 8).

- [ ] **Step 4: Run them to see them pass**

Run: the Step 2 command, then `go test . -run 'TestApprovedCopy|TestE2EInstancesThroughConsole|TestCreateApp' -count=1`
Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add region_copy.go apps_region.go instances_cli.go deploy.go canary.go apps_region_test.go deploy_region_test.go canary_region_test.go region_labels_e2e_test.go
git commit -m "region labels: create-time lines name the label, and app region lines print whenever answered (plan 2 task 2)"
```

---

### Task 3: Listings: `apps list`, `instances list`, `sidecars ls`, `routes`

**Files:**
- Modify: `temporary.go` (`appLifeLine` :193-205, `runAppsList` :302-305)
- Modify: `instances_cli.go` (`runInstancesList` :586-588)
- Modify: `sidecars_cli.go` (:418-420)
- Modify: `routes_cli.go` (:60-75)
- Modify: `temporary_test.go` (the `appLifeLine` calls at :236-242 gain the new argument)
- Test: `region_labels_e2e_test.go`, `region_labels_test.go`

**Interfaces:**
- Consumes: Task 1; the `labelsE2E` harness (Task 2).
- Produces:
  ```go
  func appLifeLine(l apiAppLife, now time.Time, withRegion bool) string
  func appsListHasRegions(lives []apiAppLife) bool
  func instanceRegionCell(r apiInstanceRecord) string
  func routeRegionCell(r apiRouteRow) string
  ```

- [ ] **Step 1: Write the failing tests**

Append to `region_labels_e2e_test.go`:
```go
func TestRegionLabelsListingsThroughTheConsole(t *testing.T) {
	e := newLabelsE2E(t)
	e.out(t, runInstancesEnable, "-app", "shop", "-account", "ops", "-channel", "beta")
	e.out(t, runInstancesCreate, "-app", "shop", "-account", "ops", "-host", "uk1."+labelsDomain, "-region", "uk")
	e.out(t, runInstancesCreate, "-app", "shop", "-account", "ops", "-host", "home1."+labelsDomain)

	list := e.out(t, runInstancesList, "-app", "shop", "-account", "ops")
	for _, want := range []string{"London (uk)", "Dublin (ie)"} {
		if !strings.Contains(list, want) {
			t.Fatalf("instances list lacks %q:\n%s", want, list)
		}
	}
	apps := e.out(t, runAppsList, "--account", "ops")
	if !strings.Contains(apps, "Dublin (ie)") {
		t.Fatalf("apps list:\n%s", apps)
	}

	// A route on the console's box, in uk.
	reg, err := registry.Open(e.regPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(registry.Route{Host: "www.shop.example.com", Kind: "instance", App: "shop",
		Account: release.OpsAccount, Region: "uk"}); err != nil {
		t.Fatal(err)
	}
	routes := e.out(t, runRoutes, "-app", "shop", "-account", "ops")
	if !strings.Contains(routes, "REGION") || !strings.Contains(routes, "London (uk)") {
		t.Fatalf("routes:\n%s", routes)
	}
}
```
(add `registry` to the imports. If `runRoutes` prints its "reads the console's own box" note, the assertion is unaffected.)

Append to `region_labels_test.go`:
```go
// Older consoles: today's bytes.
func TestListingsAgainstAnOlderConsole(t *testing.T) {
	now := time.Now()
	old := apiAppLife{App: "shop"}
	if appsListHasRegions([]apiAppLife{old}) {
		t.Fatal("an older console's list has no region column")
	}
	if got, want := appLifeLine(old, now, false), strings.TrimRight(fmt.Sprintf("%-32s  %-7s  %s", "shop", "live", ""), " "); got != want {
		t.Fatalf("older console line %q, want today's %q", got, want)
	}
	if got := instanceRegionCell(apiInstanceRecord{Region: "uk"}); got != "uk" {
		t.Fatalf("older console REGION cell %q, want the code", got)
	}
	if got := instanceRegionCell(apiInstanceRecord{Region: ""}); got != "" {
		t.Fatalf("older console home cell %q, want today's blank", got)
	}
	// carlos routes against a console without the fields (§10): a dash.
	if got := routeRegionCell(apiRouteRow{Host: "www.shop.example.com"}); got != "-" {
		t.Fatalf("older console routes cell %q", got)
	}
	if got := routeRegionCell(apiRouteRow{Region: "uk", RegionName: "London (uk)"}); got != "London (uk)" {
		t.Fatalf("routes cell %q", got)
	}
}

func TestInstancesListRegionCell(t *testing.T) {
	if got := instanceRegionCell(apiInstanceRecord{Region: "uk", RegionName: "London (uk)", MovePhrase: "moving to Sydney (au)"}); got != "London (uk), moving to Sydney (au)" {
		t.Fatalf("cell %q", got)
	}
}

// TestInstancesListDropsAnUnprintableLabel: Review Focus 2.
func TestInstancesListDropsAnUnprintableLabel(t *testing.T) {
	if got := instanceRegionCell(apiInstanceRecord{Region: "uk", RegionName: "London\x1b[2J (uk)", MovePhrase: "\x07"}); got != "uk" {
		t.Fatalf("cell %q, want the code", got)
	}
}

// TestAppsListLongLabel: Review Focus 5.
func TestAppsListLongLabel(t *testing.T) {
	name := "N. California (us-west)"
	l := apiAppLife{App: "shop", Region: "us-west", RegionName: &name}
	line := appLifeLine(l, time.Now(), true)
	if !strings.Contains(line, "N. California (us-west)") || !strings.HasPrefix(line, "shop ") {
		t.Fatalf("line %q", line)
	}
	empty := ""
	if got := appLifeLine(apiAppLife{App: "shop", RegionName: &empty}, time.Now(), true); !strings.Contains(got, "  -") {
		t.Fatalf("an unknown region is a dash: %q", got)
	}
}
```
(add `fmt` and `time` to that file's imports).

- [ ] **Step 2: Run them to see them fail**

Run: `go test . -run 'TestRegionLabelsListings|TestListingsAgainstAnOlderConsole|TestInstancesList|TestAppsListLongLabel' -count=1`
Expected: FAIL to build, `undefined: instanceRegionCell`.

- [ ] **Step 3: Implement**

`temporary.go`:
```go
// appsListHasRegions is whether the console sent each app's region (region
// labels §4): a labels console sends region_name on every app, "" when it
// could not read the placement. An older console sends none, and the list
// prints as it always did.
func appsListHasRegions(lives []apiAppLife) bool {
	for _, l := range lives {
		if l.RegionName != nil {
			return true
		}
	}
	return false
}

// appLifeLine is one line of `carlos apps list` (spec §7): name, live or
// trashed, the app's region when the console sent regions (region labels
// §5 row 15; a dash when it could not read one), and "expires in 3d",
// "purged in 2d" or nothing.
func appLifeLine(l apiAppLife, now time.Time, withRegion bool) string {
	state, note := "live", "" // C11.8
	switch {
	case l.DeletedAt != nil:
		state = "trashed" // C11.8
		if l.PurgeAfter != nil {
			note = "purged " + inDuration(l.PurgeAfter.Sub(now)) // C11.8
		}
	case l.ExpiresAt != nil:
		note = "expires " + inDuration(l.ExpiresAt.Sub(now)) // C11.8
	}
	if !withRegion {
		return strings.TrimRight(fmt.Sprintf("%-32s  %-7s  %s", l.App, state, note), " ")
	}
	region := "-"
	if l.RegionName != nil {
		region = placeOr(*l.RegionName, "-")
	}
	return strings.TrimRight(fmt.Sprintf("%-32s  %-7s  %-24s  %s", l.App, state, region, note), " ")
}
```
and in `runAppsList`:
```go
	now := time.Now()
	withRegion := appsListHasRegions(lives)
	if withRegion {
		fmt.Fprintln(stdout, strings.TrimRight(fmt.Sprintf("%-32s  %-7s  %-24s  %s", "APP", "STATE", "REGION", ""), " "))
	}
	for _, l := range lives {
		fmt.Fprintln(stdout, appLifeLine(l, now, withRegion))
	}
```
(the header prints only with the new column, so an older console's output is unchanged; `APP` and `STATE` join RL-C1 in the Luna deck). `temporary_test.go`'s three `appLifeLine(…, now)` calls become `appLifeLine(…, now, false)`.

`instances_cli.go`:
```go
// instanceRegionCell is the REGION column (region labels §5 row 16): the
// console's label and its move phrase, else the record's code, which is
// what the column printed before.
func instanceRegionCell(r apiInstanceRecord) string {
	cell := placeOr(r.RegionName, r.Region)
	if p := cleanPlace(r.MovePhrase); p != "" && cleanPlace(r.RegionName) != "" {
		cell += ", " + p
	}
	return cell
}
```
and the row's `r.Region` argument (:586) becomes `instanceRegionCell(r)`.

`sidecars_cli.go` :419: `r.Region` becomes `placeOr(r.RegionName, r.Region)`.

`routes_cli.go`: add
```go
// routeRegionCell is carlos routes' REGION column (region labels §5 row
// 30): the console's label, else its code, else a dash (an older console
// sends neither).
func routeRegionCell(r apiRouteRow) string {
	return dashIfEmpty(placeOr(r.RegionName, r.Region))
}
```
the header becomes `"HOST\tREGION\tKIND\tUPSTREAM\tCHANNEL\tENVIRONMENT\tREPLICATION\tSTATUS\tHEALTH\tDB"`, the format string gains one `%s\t` after the host, and the argument after `r.Host` is `routeRegionCell(r)`.

- [ ] **Step 4: Run them to see them pass**

Run: the Step 2 command, then `go test . -run 'TestAppLife|TestRunAppsList|TestRoutes|TestSidecars|TestE2EInstancesThroughConsole' -count=1`
Expected: PASS. A routes test asserting the whole header line gains `REGION`; update its want.

- [ ] **Step 5: Commit**

```bash
git add temporary.go instances_cli.go sidecars_cli.go routes_cli.go temporary_test.go region_labels_e2e_test.go region_labels_test.go
git commit -m "region labels: REGION in apps list, instances list, sidecars ls and routes (plan 2 task 3)"
```

---

### Task 4: The deploy watch says where

**Files:**
- Modify: `deploy.go` (`watchTarget` :1409; the static targets :416-419; the `watchDeployed` call :430; `watchVersion`'s live line :1494)
- Modify: `deploywatch.go` (`printHost` :568-583; `watchDeployed` :683-687)
- Test: `region_labels_test.go`

**Interfaces:**
- Consumes: Task 1.
- Produces: `watchTarget.Place string`; `func hostPlaces(recs []apiInstanceRecord) map[string]string`; `func (t watchTarget) tail() string` (" in <place>" or ""); `watchDeployed(ctx, sess, acct, app, ver, channel string, hosts []string, places map[string]string, probe string, timeout time.Duration) error`.

- [ ] **Step 1: Write the failing tests**

Append to `region_labels_test.go`:
```go
func TestDeployWatchLinesSayWhere(t *testing.T) {
	var b bytes.Buffer
	rw := rolloutWatch{w: &b, ver: "v2"}
	c := colorFor(&b)
	at := watchTarget{Host: "a.shop.example.com", Place: "London (uk)"}
	for _, h := range []*watchedHost{
		{t: at, mode: modeURL},
		{t: at, state: rolloutSwapped},
		{t: at, state: rolloutAsleep},
		{t: at, state: rolloutFailed, fin: &apiRollout{Reason: "health"}},
		{t: at, state: rolloutHeld, fin: &apiRollout{Serving: "v1"}},
	} {
		rw.printHost(c, h)
	}
	for _, want := range []string{
		"live https://a.shop.example.com in London (uk)\n",
		"swapped https://a.shop.example.com in London (uk)\n",
		"installed https://a.shop.example.com in London (uk) (",
		"failed https://a.shop.example.com in London (uk): ",
		"held https://a.shop.example.com in London (uk): ",
	} {
		if !strings.Contains(b.String(), want) {
			t.Fatalf("watch output lacks %q:\n%s", want, b.String())
		}
	}
	// An older console: no place, today's line.
	b.Reset()
	rw.printHost(c, &watchedHost{t: watchTarget{Host: "a.shop.example.com"}, mode: modeURL})
	if b.String() != "live https://a.shop.example.com\n" {
		t.Fatalf("older console: %q", b.String())
	}
	if p := hostPlaces([]apiInstanceRecord{{Host: "a.shop.example.com", Region: "uk", RegionName: "London (uk)"}, {Host: "b.shop.example.com", Region: "uk"}}); p["a.shop.example.com"] != "London (uk)" || p["b.shop.example.com"] != "" {
		t.Fatalf("hostPlaces = %v", p)
	}
}
```
(add `bytes` to the imports.)

- [ ] **Step 2: Run them to see them fail**

Run: `go test . -run 'TestDeployWatchLinesSayWhere' -count=1`
Expected: FAIL to build, `unknown field Place`.

- [ ] **Step 3: Implement**

`deploy.go`:
```go
type watchTarget struct {
	Host, Origin string
	Probe        string
	// Place is the host's label as the console's instance list named it
	// (region labels §5 row 20), "" when it sent none.
	Place string
}

// tail is RC-17's " in <place>", or nothing.
func (t watchTarget) tail() string {
	if t.Place == "" {
		return ""
	}
	return " in " + t.Place
}

// hostPlaces maps each record's host to the label the console sent for it,
// "" for a record with none (an older console).
func hostPlaces(recs []apiInstanceRecord) map[string]string {
	out := make(map[string]string, len(recs))
	for _, r := range recs {
		out[r.Host] = cleanPlace(r.RegionName)
	}
	return out
}
```
In `runDeploy`, after `recs` is read (:271), `places := hostPlaces(recs)`; the static targets set `Place: places[h]`; the call at :430 passes `places` after `hosts`. In `watchVersion`'s loop (:1494), the line becomes `fmt.Fprintf(w, "%s https://%s%s\n", colorFor(w).ok("live"), host, pending[i].tail())`.

`deploywatch.go`, `watchDeployed` takes `places map[string]string` after `hosts` and builds `watchTarget{Host: h, Origin: watchOrigin(h), Probe: probe, Place: places[h]}`. `printHost`:
```go
func (rw rolloutWatch) printHost(c colors, h *watchedHost) {
	host, tail := h.t.Host, h.t.tail()
	if h.mode == modeURL {
		fmt.Fprintf(rw.w, "%s https://%s%s\n", c.ok("live"), host, tail)
		return
	}
	switch h.state {
	case rolloutSwapped:
		fmt.Fprintf(rw.w, "%s https://%s%s\n", c.ok(watchWordSwapped), host, tail)
	case rolloutAsleep:
		fmt.Fprintf(rw.w, "%s https://%s%s (%s)\n", c.ok(watchWordInstalled), host, tail, watchAsleepTail)
	case rolloutFailed:
		fmt.Fprintf(rw.w, "%s https://%s%s: %s\n", c.warn(watchWordFailed), host, tail, rolloutwords.Reason(h.fin.Reason))
	case rolloutHeld:
		fmt.Fprintf(rw.w, "%s https://%s%s: %s\n", c.warn(watchWordHeld), host, tail, fmt.Sprintf(watchHeldTail, stayedOn(h.fin), rw.ver))
	}
}
```
`carlos canary`'s own watch (`canary.go:652`) is not surface 20 and keeps its target without a place, so its lines are unchanged.

- [ ] **Step 4: Run them to see them pass**

Run: the Step 2 command, then `go test . -run 'TestWatch|TestDeployWatch|TestRolloutWatch|TestCanary' -count=1`
Expected: PASS: the existing watch tests build targets without `Place` and keep their exact lines.

- [ ] **Step 5: Commit**

```bash
git add deploy.go deploywatch.go region_labels_test.go
git commit -m "region labels: the deploy watch says where each host went live (plan 2 task 4)"
```

---

### Task 5: `carlos status`: `--instances`, `--layout`, `--live`

**Files:**
- Modify: `status_instances.go` (`printStatusInstances` :105-117; `printStatusLayout` :215-252)
- Modify: `cli.go` (`statusLive` :3636-3655, `printLiveBoxes` :3665-3685)
- Modify: `status_instances_test.go` (header and line wants at :34, :64, :105, :167, :177, :192)
- Test: `region_labels_e2e_test.go`, `statuslive_regions_test.go` (create)

**Interfaces:**
- Consumes: Task 1; `regionlabel.NamesFrom`, `regionlabel.ForCode`, `edgesfile.ReadSnapshot`; the `labelsE2E` harness.
- Produces:
  ```go
  type livePlaces struct {
      names regionlabel.Names
      tried bool // statusLive asked for places
      read  bool // and read them
  }
  type bucketOpener func(ctx context.Context, bucket string) (release.Store, error)
  func openS3Bucket(ctx context.Context, bucket string) (release.Store, error)
  func statusLiveWith(w io.Writer, getenv func(string) string, open bucketOpener) error // statusLive(w) is statusLiveWith(w, os.Getenv, openS3Bucket)
  func deploymentStoreFromEnv(ctx context.Context, getenv func(string) string, open bucketOpener) (release.Store, error) // nil, nil when none is configured
  func readLivePlaces(ctx context.Context, getenv func(string) string, open bucketOpener) livePlaces
  func printLiveBoxesWith(w io.Writer, boxes []status.Box, now time.Time, places livePlaces)
  func statusRegionCell(code, name string) string
  ```
  `printLiveBoxes(w, boxes, now)` stays, as `printLiveBoxesWith(w, boxes, now, livePlaces{})`, so every existing `statuslive_test.go` line is unchanged.

- [ ] **Step 1: Write the failing tests**

Append to `region_labels_e2e_test.go`:
```go
func TestRegionLabelsStatusThroughTheConsole(t *testing.T) {
	e := newLabelsE2E(t)
	e.out(t, runInstancesEnable, "-app", "shop", "-account", "ops", "-channel", "beta")
	host := "uk1." + labelsDomain
	e.out(t, runInstancesCreate, "-app", "shop", "-account", "ops", "-host", host, "-region", "uk")
	ctx := context.Background()
	// The uk box's metrics chunk and its status snapshot with a layout
	// report, as its agent writes them.
	at := time.Now().UTC()
	if err := metrics.WriteRaw(ctx, e.rel, metrics.RawChunk{V: 1, Box: labelsUKBox, Hour: metrics.HourOf(at),
		Samples: []metrics.Sample{{At: at, Units: map[string]metrics.UnitSample{"carlos-exec@" + host: {}}}}}); err != nil {
		t.Fatal(err)
	}
	b := status.CollectBox(nil, status.Probes{MachineID: "uk-machine", Region: "uk", Layout: &status.LayoutReport{
		Mode: "flat", Rows: map[string]status.RowLayout{host: {Layout: "flat"}}}}, time.Now())
	if err := status.WriteBox(ctx, e.rel, b); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := statusInstances(&out, "", ""); err != nil {
		t.Fatal(err)
	}
	// No reconcile ran, so the unit matches no route and reads as the
	// box's own: its REGION cell is the box's all the same.
	if !strings.Contains(out.String(), "REGION") || !strings.Contains(out.String(), "London (uk)") {
		t.Fatalf("status --instances:\n%s", out.String())
	}
	out.Reset()
	if err := statusLayout(&out, ""); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "BOX  REGION  HOST  LAYOUT  REASON") || !strings.Contains(out.String(), labelsUKBox+"  London (uk)  "+host) {
		t.Fatalf("status --layout:\n%s", out.String())
	}
}
```
(add `metrics` to the imports.)

Create `statuslive_regions_test.go`:
```go
package main

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

func putLiveEdges(t *testing.T, s release.Store, box, placement, aws string) {
	t.Helper()
	body := fmt.Sprintf(`{"v":1,"box":%q,"eip":"192.0.2.10","region":%q,"placement":%q,"hosts":{}}`, box, aws, placement)
	if _, err := s.Put(context.Background(), edgesfile.Key(box), []byte(body), ""); err != nil {
		t.Fatal(err)
	}
}

// liveBucket is one named bucket for statusLiveWith: a directory store that
// records every prefix it is asked to list.
type liveBucket struct {
	release.Store
	mu    sync.Mutex
	lists []string
}

func (b *liveBucket) List(ctx context.Context, prefix string) ([]string, error) {
	b.mu.Lock()
	b.lists = append(b.lists, prefix)
	b.mu.Unlock()
	return b.Store.List(ctx, prefix)
}

func (b *liveBucket) listedEdges() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, p := range b.lists {
		if strings.HasPrefix(p, edgesfile.Prefix) {
			return true
		}
	}
	return false
}

// TestStatusLiveWiring: Review Focus 4, labels R2-2 and Astra plan findings
// 5 and 14, through statusLiveWith, where the stores are chosen: one bucket
// for both, the status and deployment stores apart, no deployment store, and
// a deployment store holding an edges file that will not parse.
func TestStatusLiveWiring(t *testing.T) {
	ctx, now := context.Background(), time.Now()
	bucket := func(withBox bool, edges ...string) *liveBucket {
		b := &liveBucket{Store: release.NewDirStore(t.TempDir())}
		if withBox {
			if err := status.WriteBox(ctx, b, status.Box{Label: "uk-box", Region: "London-ish", GeneratedAt: now, Metrics: &status.BoxMetrics{}}); err != nil {
				t.Fatal(err)
			}
		}
		for _, e := range edges {
			switch e {
			case "uk":
				putLiveEdges(t, b, "uk-box", "uk", "eu-west-2")
			case "bad":
				if _, err := b.Put(ctx, edgesfile.Key("bad-box"), []byte("{not json"), ""); err != nil {
					t.Fatal(err)
				}
			}
		}
		return b
	}
	run := func(env map[string]string, buckets map[string]*liveBucket) string {
		t.Helper()
		var out bytes.Buffer
		open := func(_ context.Context, name string) (release.Store, error) {
			if b, ok := buckets[name]; ok {
				return b, nil
			}
			return nil, fmt.Errorf("no bucket %q in this test", name)
		}
		if err := statusLiveWith(&out, func(k string) string { return env[k] }, open); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	const warn = "region names could not be read"

	one := bucket(true, "uk")
	if out := run(map[string]string{"CARLOS_DEPLOYMENT_BUCKET": "one"}, map[string]*liveBucket{"one": one}); !strings.Contains(out, "London (uk)") ||
		strings.Contains(out, warn) || !one.listedEdges() {
		t.Fatalf("one bucket for both:\n%s", out)
	}

	st, dep := bucket(true), bucket(false, "uk")
	if out := run(map[string]string{"CARLOS_STATUS_BUCKET": "st", "CARLOS_DEPLOYMENT_BUCKET": "dep"},
		map[string]*liveBucket{"st": st, "dep": dep}); !strings.Contains(out, "London (uk)") || st.listedEdges() || !dep.listedEdges() {
		t.Fatalf("stores apart: edges must come from the deployment store alone:\n%s", out)
	}

	only := bucket(true, "uk") // edges here are the status store's, not a deployment store's
	if out := run(map[string]string{"CARLOS_STATUS_BUCKET": "only"}, map[string]*liveBucket{"only": only}); !strings.Contains(out, "London-ish") ||
		strings.Count(out, warn) != 1 || only.listedEdges() {
		t.Fatalf("no deployment store:\n%s", out)
	}

	bad := bucket(true, "uk", "bad")
	if out := run(map[string]string{"CARLOS_DEPLOYMENT_BUCKET": "bad"}, map[string]*liveBucket{"bad": bad}); !strings.Contains(out, "London-ish") ||
		strings.Contains(out, "London (uk)") || strings.Count(out, warn) != 1 {
		t.Fatalf("an incomplete edges read is not read:\n%s", out)
	}

	// printLiveBoxes, as every existing test calls it: no places, no line.
	var b bytes.Buffer
	printLiveBoxes(&b, []status.Box{{GeneratedAt: now, Label: "uk-box", Region: "London-ish", Metrics: &status.BoxMetrics{}}}, now)
	if strings.Contains(b.String(), warn) || !strings.Contains(b.String(), "London-ish") {
		t.Fatalf("printLiveBoxes changed:\n%s", b.String())
	}
}
```
(`statusLiveWith` takes the environment and the bucket opener, so the test runs the function that chooses the stores, not just the printer: Astra plan finding 14.)

`status_instances_test.go`: the header wants become `BOX\tREGION\tHOST\tACCOUNT\tAPP\tCPU\tMEM` (tab-written, so compare after the table flush as the test already does) and `BOX  REGION  HOST  LAYOUT  REASON`; each line want gains the region cell after the box (`-` for those fixtures, which carry no region: an older console's answer).

- [ ] **Step 2: Run them to see them fail**

Run: `go test . -run 'TestRegionLabelsStatusThroughTheConsole|TestStatusLiveWiring|TestPrintStatus|TestStatusLayout|TestStatusInstances' -count=1`
Expected: FAIL.

- [ ] **Step 3: Implement**

`status_instances.go`:
```go
// statusRegionCell is the REGION column (region labels §5 rows 22 and 23):
// the console's label, else its code, else a dash (an older console).
func statusRegionCell(code, name string) string {
	return dashIfEmpty(placeOr(name, code))
}
```
`printStatusInstances`: header `"BOX\tREGION\tHOST\tACCOUNT\tAPP\tCPU\tMEM"`, format `"%s\t%s\t%s\t%s\t%s\t%s\t%s\n"`, with `statusRegionCell(r.Region, r.RegionName)` after `r.Box`. `printStatusLayout`: the local type (:213) becomes `type line struct{ box, region, host, layout, reason string }`; the append becomes `lines = append(lines, line{box: name, region: statusRegionCell(b.Region, b.RegionName), host: r.Host, layout: r.Layout, reason: reason})`; the header becomes `"BOX  REGION  HOST  LAYOUT  REASON"` and the row `fmt.Fprintf(w, "%s  %s  %s  %s  %s\n", l.box, l.region, l.host, l.layout, dashIfEmpty(l.reason))`. The sort stays by box then host.

`cli.go`: `statusLive` (:3636-3655) is replaced by the code below; its old body moves into `statusLiveWith`, unchanged but for taking `getenv` and `open`:
```go
// livePlaces is what statusLive could learn about where its boxes are
// (region labels §5 row 24): the edges files of the deployment store,
// which is not the status store when CARLOS_STATUS_BUCKET is set.
type livePlaces struct {
	names regionlabel.Names
	tried bool
	read  bool
}

// bucketOpener opens a named bucket; statusLive's is openS3Bucket, a test's
// stands a directory in for each bucket.
type bucketOpener func(ctx context.Context, bucket string) (release.Store, error)

func openS3Bucket(ctx context.Context, bucket string) (release.Store, error) {
	s, err := release.NewDeploymentS3Store(ctx, bucket)
	if err != nil {
		return nil, err
	}
	return s, nil
}

func statusLive(w io.Writer) error {
	return statusLiveWith(w, os.Getenv, openS3Bucket)
}

// statusLiveWith is statusLive with its environment and its bucket opener
// passed in. Box reports come from the status store (host.ResolveStatusBucket,
// unchanged); places come from the deployment store, resolved as direct mode
// resolves it, read once.
func statusLiveWith(w io.Writer, getenv func(string) string, open bucketOpener) error {
	ctx := context.Background()
	bucket := host.ResolveStatusBucket(getenv)
	if bucket == "" {
		return fmt.Errorf("set CARLOS_STATUS_BUCKET or CARLOS_DEPLOYMENT_BUCKET")
	}
	s, err := open(ctx, bucket)
	if err != nil {
		return err
	}
	boxes, err := status.LoadBoxes(ctx, s)
	if err != nil {
		return err
	}
	printLiveBoxesWith(w, boxes, time.Now(), readLivePlaces(ctx, getenv, open))
	return nil
}

// deploymentStoreFromEnv resolves the deployment store as direct mode does
// (CARLOS_DEPLOYMENT_BUCKET, else CARLOS_DEPLOYMENT_DIR), without exiting
// when neither is set: nil, nil.
func deploymentStoreFromEnv(ctx context.Context, getenv func(string) string, open bucketOpener) (release.Store, error) {
	if b := getenv("CARLOS_DEPLOYMENT_BUCKET"); b != "" {
		return open(ctx, b)
	}
	if d := getenv("CARLOS_DEPLOYMENT_DIR"); d != "" {
		return release.NewDirStore(d), nil
	}
	return nil, nil
}

// readLivePlaces reads control/edges/ once from the deployment store and
// folds it as the console does. A failed listing and a read that is not
// complete (a file that will not read or parse) are both "not read", as
// they are for the console's map (spec rev 5 §3.2): the boxes keep their
// own words and one line says so.
func readLivePlaces(ctx context.Context, getenv func(string) string, open bucketOpener) livePlaces {
	p := livePlaces{tried: true}
	s, err := deploymentStoreFromEnv(ctx, getenv, open)
	if err != nil || s == nil {
		return p
	}
	snap, err := edgesfile.ReadSnapshot(ctx, s)
	if err != nil || !snap.Complete {
		return p
	}
	// The CLI does not know the console's home name, so a box publishing
	// the home's "" reads "the home region" (RC-2).
	p.names, p.read = regionlabel.NamesFrom(snap, ""), true
	return p
}
```
`printLiveBoxes(w, boxes, now)` becomes `printLiveBoxesWith(w, boxes, now, livePlaces{})`. In `printLiveBoxesWith`, each line's `orDash(b.Region)` becomes `orDash(liveRegion(b, places))` with:
```go
// liveRegion is a box's region on the --live line: its label when the
// edges files name it, else the word it reports (STATUS_BOX_REGION).
func liveRegion(b status.Box, p livePlaces) string {
	if p.read {
		if code, known := p.names.BoxPlacement(b.Label); known {
			return regionlabel.ForCode(code, "", p.names).Text
		}
	}
	return b.Region
}
```
and after the loop:
```go
	if places.tried && !places.read {
		mutedf(w, "region names could not be read, so each box shows the region it reports.") // RL-C2
	}
```

- [ ] **Step 4: Run them to see them pass**

Run: the Step 2 command, then `go test . -run 'TestStatusLive|TestPrintLiveBoxes' -count=1`
Expected: PASS; `statuslive_test.go` unchanged and green.

- [ ] **Step 5: Commit**

```bash
git add status_instances.go cli.go status_instances_test.go statuslive_regions_test.go region_labels_e2e_test.go
git commit -m "region labels: REGION in status --instances and --layout; --live reads places from the deployment store (plan 2 task 5)"
```

---

### Task 6: `carlos move`: Phase 1 and offline lines name labels, commands keep codes

**Files:**
- Modify: `move.go` (`accepted` :614; `moveWatch.learn` :685-694; `offlineView` methods; `offlineRun.learn` :1259-1263; the prose sites listed below)
- Modify: `offline_move_e2e_test.go` (`offlineE2E` gains `srv *console.Server`, set by `newOfflineE2E`'s return, :159)
- Test: `move_test.go` (append), `offline_move_e2e_test.go` (append)

**Interfaces:**
- Consumes: Task 1 (`placeOr`, the move view fields).
- Produces: `func (v offlineView) fromPlace() string`, `func (v offlineView) toPlace() string`. `moveWatch.fromRegion/toRegion` and `offlineRun.from/to` now hold places (labels or codes); they are only ever formatted into prose.

- [ ] **Step 1: Write the failing tests**

Append to `move_test.go`:
```go
// TestMoveLinesNameRegionsByLabel: surface 25. Labels in every sentence,
// the request still sends the code.
func TestMoveLinesNameRegionsByLabel(t *testing.T) {
	named := func(f frame) frame {
		f["target_name"] = "London (uk)"
		if d, ok := f["detail"].(frame); ok {
			d["from_name"], d["to_name"] = "Dublin (ie)", "London (uk)"
		}
		return f
	}
	done := none(outcome(tMoveID, "done", 41.2))
	done["detail"].(frame)["region"] = "uk"
	c := &fakeMoveConsole{frames: []frame{
		none(nil),
		named(inFlight("preparing", nil, nil)),
		named(inFlight("cutting", frame{"cut_phase": "stopping", "cut_budget_s": 45}, nil)),
		named(inFlight("committed", frame{"cut_phase": "flipped"}, nil)),
		done,
	}}
	code, out := runMoveAgainst(t, c, "--host", tHost, "--to", "uk")
	if code != 0 {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	wantLines(t, out,
		"Moving "+tHost+" from Dublin (ie) to London (uk).",
		"London (uk) is ready. Starting the cut. "+tHost+" will be offline for about 45 seconds.",
		"Stopped in Dublin (ie). Starting in London (uk).",
		"Moved. "+tHost+" is served from London (uk). It was offline for 41 seconds.")
	if m := c.mutations(); len(m) != 1 || m[0] != "POST "+tMovePth+` {"cut":"auto","region":"uk"}` {
		t.Fatalf("the request must carry the code: %q", m)
	}
}

// TestMoveOfflineLinesNameRegionsByLabel: surface 26, Review Focus 3.
func TestMoveOfflineLinesNameRegionsByLabel(t *testing.T) {
	named := func(f frame) frame { f["from_name"], f["to_name"] = "Dublin (ie)", "London (uk)"; return f }
	c := &fakeOfflineConsole{gets: []frame{named(offView("offline-sealed", frame{"next": "flip"}))}}
	if code, out := runOfflineAgainst(t, c, "status"); code != 0 || out != "Moving "+oHost+" from Dublin (ie) to London (uk).\n"+
		"Copied and checked. Run carlos move offline flip --host "+oHost+" to start it in London (uk).\n" {
		t.Fatalf("exit %d:\n%s", code, out)
	}
	// Staged, ready to start: the prose names the label, the command keeps
	// the code an operator pastes.
	c = &fakeOfflineConsole{gets: []frame{named(offView("offline-staging", frame{"next": "start"}))}}
	_, out := runOfflineAgainst(t, c, "status")
	wantLines(t, out,
		"Staging "+oHost+" in London (uk). "+oHost+" keeps serving while the data is copied.",
		oHost+" keeps serving. Run carlos move offline start --host "+oHost+" --to uk when you are ready to take it offline.")
	// No bare code in prose, in any state: once the labels, the box name
	// and --to's value are taken out, no "ie" or "uk" is left.
	bare := regexp.MustCompile(`\b(ie|uk)\b`)
	strip := strings.NewReplacer("Dublin (ie)", "", "London (uk)", "", "--to uk", "", "ie-box", "")
	for _, state := range []string{"offline-stopping", "offline-sealing", "offline-landing", "offline-landed", "offline-reverting"} {
		c = &fakeOfflineConsole{gets: []frame{named(offView(state, frame{"next": map[string]string{
			"offline-stopping": "seal", "offline-landed": "open", "offline-reverting": "finish"}[state]}))}}
		_, out := runOfflineAgainst(t, c, "status")
		for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
			if m := bare.FindString(strip.Replace(line)); m != "" {
				t.Errorf("%s: a bare code in prose: %q", state, line)
			}
		}
	}
	// An older console: today's bytes (TestMoveOfflineStatus's oStarting).
	c = &fakeOfflineConsole{gets: []frame{offView("offline-sealed", frame{"next": "flip"})}}
	if _, out := runOfflineAgainst(t, c, "status"); !strings.HasPrefix(out, oStarting+"\n"+oCopied+"\n") {
		t.Fatalf("older console:\n%s", out)
	}
}
```
(add `regexp` to the file's imports if absent. The `ie-box` exception covers the box name in the sealer and waiting lines, which is not a region.)

The console's own waiting sentence (M-C10) reaches the CLI as server text and is printed verbatim (`move.go:1322`), so only the console can label it (plan 1 Task 9's `offlinePlace`). Drive it through the real doors: in `offline_move_e2e_test.go`, add `srv *console.Server` to `offlineE2E` and `srv: srv` to the struct `newOfflineE2E` returns, then append:
```go
// TestMoveOfflineNamesRegionsThroughTheRealDoors (spec rev 5 §5 row 26;
// Astra plan finding 4): with the real console's name map read, the CLI's
// own sentence and the console's waiting sentence, which the CLI prints as
// the console wrote it, both name the regions by label.
func TestMoveOfflineNamesRegionsThroughTheRealDoors(t *testing.T) {
	e := newOfflineE2E(t, []string{"region-ha-1", "offline-move-1"})
	ctx := context.Background()
	if !e.srv.LoadRegionNames(ctx) {
		t.Fatal("the console did not read its region names")
	}
	ctxStart, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	done := make(chan struct{})
	go func() {
		e.run(ctxStart, "start", "--to", "uk") // waits for the source box; stopped below
		close(done)
	}()
	moved := false
	for deadline := time.Now().Add(20 * time.Second); !moved && time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		rec, err := provision.GetRecord(ctx, e.rel, release.OpsAccount, "shop", e.host)
		moved = err == nil && rec.Move != nil
	}
	if !moved {
		t.Fatal("start never moved the record")
	}
	code, out := e.run(ctx, "status")
	if code != 0 {
		t.Fatalf("status exit %d:\n%s", code, out)
	}
	wantLines(t, out,
		"Moving "+e.host+" from Dublin (ie) to London (uk).",
		"Waiting for ie-box in Dublin (ie) to confirm it has stopped "+e.host+". "+e.host+" is offline.")
	cancel()
	<-done
}
```
`TestMoveOfflineAgainstTheRealDoors` keeps asserting `in ie`: its console never reads its name map, so every label is its code, which is the older-console case.

- [ ] **Step 2: Run them to see them fail**

Run: `go test . -run 'TestMoveLinesNameRegionsByLabel|TestMoveOfflineLinesNameRegionsByLabel|TestMoveOfflineNamesRegionsThroughTheRealDoors' -count=1`
Expected: FAIL, the lines say `ie` and `uk` (the real-door test fails on the CLI's own `Moving` line until Step 3; its waiting line passes once plan 1 Task 9 is in).

- [ ] **Step 3: Implement**

Phase 1, in `move.go`:
- `accepted` (:614): `w.toRegion = placeOr(view.TargetName, view.Target)`.
- `moveWatch.learn`:
  ```go
  func (w *moveWatch) learn(a moveAnswer) {
  	if a.ID != w.id {
  		return
  	}
  	// Places for the sentences (region labels §5 row 25): the console's
  	// labels, else the codes it sent. Nothing here is ever a command.
  	if a.Detail != nil && (a.Detail.From != "" || a.Detail.FromName != "") {
  		w.fromRegion = placeOr(a.Detail.FromName, a.Detail.From)
  	}
  	if a.Target != "" {
  		w.toRegion = placeOr(a.TargetName, a.Target)
  	}
  }
  ```
  (`moveAnswer.Detail` is a `*moveDetailView`, `move.go:318`, nil on a flat answer.)

Offline, in `move.go`:
```go
// fromPlace and toPlace are the move's regions as a sentence names them
// (region labels §5 row 26): the console's labels, else the codes. Every
// command printed (--to) keeps v.To.
func (v offlineView) fromPlace() string { return placeOr(v.FromName, v.From) }
func (v offlineView) toPlace() string   { return placeOr(v.ToName, v.To) }
```
`offlineRun.learn` stores places: `w.id, w.from, w.to = v.ID, v.fromPlace(), v.toPlace()` (`w.from`/`w.to` feed only `MovedLine` and `MovedBackLine`, :1375 and :1382).

Then each prose argument below becomes `fromPlace()`/`toPlace()`; the `--to %s` arguments keep `v.To` (line numbers at `18b5884b`):

| line | sentence | arguments that change |
|---|---|---|
| 1056 | `The last staging round failed: %s. Run carlos move offline stage --host %s --to %s to try again.` | none (`--to`) |
| 1060 | `Staged %d of %d objects for %s in %s (%s of %s MB) at %s.` | `v.To` → `v.toPlace()` |
| 1066 | `%s keeps serving. Run carlos move offline start --host %s --to %s when you are ready to take it offline.` | none (`--to`) |
| 1236 | `%s could not take %s: %s. Run carlos move offline abort --host %s to move it back.` | first `v.To` → `v.toPlace()` |
| 1413 | `%s is served from %s. Run carlos move offline finish --host %s once %s has cleaned up.` | `v.To`, `v.From` → places |
| 1421 | `Staging %s in %s. %s keeps serving while the data is copied.` | `v.To` |
| 1430 | `moves.MoveStartingLine(host, v.From, v.To)` | both |
| 1437 | `Every box in %s has stopped %s. Run carlos move offline seal --host %s to copy it.` | `v.From` |
| 1442 | `Copying %s to %s.` | `v.To` |
| 1445 | `Copied and checked. Run carlos move offline flip --host %s to start it in %s.` | `v.To` |
| 1450 | `moves.FlippedLine(v.From, v.To)` | both |
| 1453 | `%s holds everything %s needs. Nothing is served yet. Run carlos move offline open --host %s to serve it from %s.` | both `v.To` |
| 1465 | `Moving %s back to %s.` | `v.From` |
| 1468 | `Every box has put %s back in %s. Run carlos move offline finish --host %s to end the move.` | `v.From` |
| 1567 | `Staging %s in %s. ...` | `r.v.To` |
| 1592 | `moves.MoveStartingLine(host, r.v.From, r.v.To)` | both |
| 1598 | `Every box in %s has stopped %s. ...` | `r.v.From` |
| 1614 | `Copying %s to %s.` | `r.v.To` |
| 1623 | `Copied and checked. ... to start it in %s.` | `r.v.To` |
| 1640 | `moves.FlippedLine(r.v.From, r.v.To)` | both |
| 1649 | `%s holds everything %s needs. ...` | both `r.v.To` |
| 1753 | `Moving %s back to %s.` | `r.v.From` |
| 1757 | `Every box has put %s back in %s. ...` | `r.v.From` |
| 1771 | `Removing the staged copy of %s from %s.` | `r.v.To` |

Before editing, re-run `grep -n '\.To\b\|\.From\b' move.go` on the branch: every hit is either in this table, a `--to` argument, `learn`, or a wire field; a hit that is none of these is a sentence this table missed and gets the same treatment.

- [ ] **Step 4: Run them to see them pass**

Run: the Step 2 command, then `go test . -run 'TestMove|TestMoves|TestHomeRegion|TestMoveOfflineAgainstTheRealDoors|TestMoveOfflineStageAgainstTheRealDoors' -count=1`
Expected: PASS. The moves copy gate (`TestMovesStringsAreRecorded`, `TestMovesSinksAreSentences` and the scan tests) must stay green: no format string changed, only arguments. If the scan flags the new methods as an unrecorded sink or argument source, follow its message (record the method in the gate's allow-list the way `moves.RegionText` is recorded) rather than changing a sentence.

- [ ] **Step 5: Commit**

```bash
git add move.go move_test.go offline_move_e2e_test.go
git commit -m "region labels: carlos move names regions by label; printed commands keep the codes (plan 2 task 6)"
```

---

### Task 7: `carlos db`: refusals and status lines name the label

**Files:**
- Modify: `dbforward.go` (the sentences :42-62; `dbQueryForward` :85, :110-122; the pull path :502-530; `readDBForward` :211, `openDBForward` :256, `openDBPull` :323, `dbPullStopped` :432: the `region` parameter becomes `place`)
- Modify: `db.go` (:291, DBF-8)
- Modify: `docs/superpowers/plans/2026-10-22-db-region-forward-copy.md` (rows DBF-3, 4, 5, 8, 11, 12, 13, 17, 18, 24, 32; a new row DBF-33; the placeholder list)
- Modify: `approved_db_forward_copy_test.go` (`dbForwardCopyIDs` and `dbForwardCopyBuilt` gain `DBF-33`)
- Modify: `dbforward_test.go`, `dbforward_e2e_test.go` (the wants built with `"uk"` become `"region uk"`, the older console's place)
- Test: `region_labels_test.go`

**Interfaces:**
- Consumes: Task 1; `dbdoor.Forward.RegionName` (plan 1 Task 9).
- Produces:
  ```go
  func fwdPlace(f dbdoor.Forward) string // the console's label, else "region <code>"
  func dbMovingLine(host string, body []byte) (string, bool) // RC-32 when the 409 named both regions
  const dbfMovingBetween = "%s is moving from %s to %s. read its database once the move has finished." // DBF-33, RC-32
  ```

- [ ] **Step 1: Write the failing tests**

Append to `region_labels_test.go`:
```go
func TestDBSentencesNameTheLabel(t *testing.T) {
	labelled := dbdoor.Forward{Region: "uk", RegionName: "London (uk)"}
	older := dbdoor.Forward{Region: "uk"}
	hostile := dbdoor.Forward{Region: "uk", RegionName: "London\x1b[0m"}
	unread := dbdoor.Forward{Region: "uk", RegionName: "uk"} // a labels console before its first edges read
	if fwdPlace(labelled) != "London (uk)" || fwdPlace(older) != "region uk" || fwdPlace(hostile) != "region uk" || fwdPlace(unread) != "region uk" {
		t.Fatal("fwdPlace")
	}
	for _, c := range []struct{ got, want string }{
		{fmt.Sprintf(dbfNotPicked, fwdPlace(labelled)), "no server in London (uk) started the read within 60 seconds. try again in a few minutes."},
		{fmt.Sprintf(dbfReading, "a.shop.example.com", fwdPlace(labelled)), "reading a copy of a.shop.example.com's database in London (uk)."},
		{fmt.Sprintf(dbfNoPull, "a.shop.example.com", fwdPlace(labelled)), "a.shop.example.com keeps its data in London (uk). carlos db pull cannot fetch a copy from there yet. carlos db query can read it."},
		// An older console: today's bytes.
		{fmt.Sprintf(dbfNotPicked, fwdPlace(older)), "no server in region uk started the read within 60 seconds. try again in a few minutes."},
		{fmt.Sprintf(dbfUnchecked, fwdPlace(older)), "the answer from region uk was invalid, so carlos db printed nothing. try again."},
	} {
		if c.got != c.want {
			t.Errorf("%q, want %q", c.got, c.want)
		}
	}
}

func TestDBMovingLine(t *testing.T) {
	line, ok := dbMovingLine("a.shop.example.com", []byte(`{"error":"a.shop.example.com is moving between regions. read its database once the move has finished.","from_name":"London (uk)","to_name":"Dublin (ie)"}`))
	if !ok || line != "a.shop.example.com is moving from London (uk) to Dublin (ie). read its database once the move has finished." {
		t.Fatalf("%q %v", line, ok)
	}
	for _, body := range []string{
		`{"error":"a.shop.example.com is moving between regions. read its database once the move has finished."}`, // an older console: DBF-10 as sent
		`{"error":"x","from_name":"London (uk)"}`,                    // one side only
		`{"error":"x","from_name":"\u001b[2J","to_name":"Dublin (ie)"}`, // not fit to print
		`not json`,
	} {
		if _, ok := dbMovingLine("a.shop.example.com", []byte(body)); ok {
			t.Errorf("RC-32 from %s", body)
		}
	}
}
```
(add `fmt` and `dbdoor` to the imports.)

- [ ] **Step 2: Run them to see them fail**

Run: `go test . -run 'TestDBSentencesNameTheLabel|TestDBMovingLine' -count=1`
Expected: FAIL to build, `undefined: fwdPlace`.

- [ ] **Step 3: Implement**

`dbforward.go`, the sentences (RC-21 to RC-31; each row's id comment kept):
```go
const (
	dbfNotPicked  = "no server in %s started the read within 60 seconds. try again in a few minutes."                                                         // DBF-3
	dbfTooLarge   = "the database for %s is %s once restored. carlos db can query at most %s in %s."                                                          // DBF-4
	dbfNoRoom     = "the server in %s does not have room to restore %s's database right now. try again later."                                                // DBF-5
	dbfOutputCap  = "the result was cut off at 64 MB. narrow the query with WHERE or LIMIT and run it again."                                                 // DBF-6
	dbfTimeout    = "the query ran for 5 minutes and was stopped. narrow it and run it again."                                                                // DBF-7
	dbfNoPull     = "%s keeps its data in %s. carlos db pull cannot fetch a copy from there yet. carlos db query can read it."                                // DBF-8
	dbfReading    = "reading a copy of %s's database in %s."                                                                                                  // DBF-11
	dbfUnfinished = "the read of %s's database in %s did not finish, so nothing was printed. try again."                                                      // DBF-12
	dbfUnchecked  = "the answer from %s was invalid, so carlos db printed nothing. try again."                                                                // DBF-13
	dbfChanged    = "%s changed while the read was waiting. try again."                                                                                       // DBF-15
	dbfMovingCLI  = "%s is moving between regions. read its database once the move has finished."                                                             // DBF-16
	dbfNotUTF8    = "this query cannot be sent to %s, because it contains invalid UTF-8 or the replacement character U+FFFD. fix the query and run it again." // DBF-32
	// dbfMovingBetween is DBF-16 when the console's refusal named both
	// regions (region labels RC-32).
	dbfMovingBetween = "%s is moving from %s to %s. read its database once the move has finished." // DBF-33
)

const (
	dbfPullTooLarge = "the database for %s has %s of files to fetch. carlos db pull can fetch at most %s from %s."         // DBF-17
	dbfFetching     = "fetching a copy of %s's database from %s."                                                          // DBF-18
	dbfPullNoRoom   = "the server in %s does not have room to prepare a copy of %s's database right now. try again later." // DBF-24
)

// fwdPlace is where a forwarded read's data is, as its sentences name it
// (region labels §5 row 27): the console's label, else "region <code>", the
// words every sentence carried before, so an older console's lines are
// byte-identical. A label that is only the code (a labels console that has
// not read its name map yet, spec §3.2) is no place either: "in region uk"
// still reads as it always did, never "in uk".
func fwdPlace(f dbdoor.Forward) string {
	if p := cleanPlace(f.RegionName); p != "" && p != f.Region {
		return p
	}
	return "region " + f.Region
}

// dbMovingLine is RC-32: the console's moving refusal (DBF-10) named both
// of the move's regions, so the CLI says them. Anything less, or anything
// not fit to print, is false and the console's own sentence is printed.
func dbMovingLine(host string, body []byte) (string, bool) {
	var b struct {
		FromName string `json:"from_name"`
		ToName   string `json:"to_name"`
	}
	if json.Unmarshal(body, &b) != nil {
		return "", false
	}
	from, to := cleanPlace(b.FromName), cleanPlace(b.ToName)
	if from == "" || to == "" {
		return "", false
	}
	return fmt.Sprintf(dbfMovingBetween, host, from, to), true
}
```
- In `dbQueryForward` and the pull's twin, every `fwd.Region` passed to a sentence or to `readDBForward`/`openDBForward`/`openDBPull` becomes `fwdPlace(fwd)`; rename those functions' `region` parameter (and `dbPullStopped`'s) to `place`. Confirm with `grep -n 'place' dbforward.go` that the parameter reaches only `fmt.Errorf`/`fmt.Sprintf` sentence arguments, never a request body or key.
- In both functions' `res.StatusCode != http.StatusOK` branch, before `apiErrorFromBody`, in each function's own return form (Astra plan finding 1). `dbQueryForward` returns `error` (:79):
  ```go
  	if res.StatusCode != http.StatusOK {
  		raw, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
  		if line, ok := dbMovingLine(t.host, raw); ok && res.StatusCode == http.StatusConflict {
  			return errors.New(line)
  		}
  		return apiErrorFromBody(res.StatusCode, raw)
  	}
  ```
  `dbPullForward` returns `(*dbdoor.Restored, error)` (:481):
  ```go
  	if res.StatusCode != http.StatusOK {
  		raw, _ := io.ReadAll(io.LimitReader(res.Body, 64<<10))
  		if line, ok := dbMovingLine(t.host, raw); ok && res.StatusCode == http.StatusConflict {
  			return nil, errors.New(line)
  		}
  		return nil, apiErrorFromBody(res.StatusCode, raw)
  	}
  ```
- `db.go` :291: `return fmt.Errorf(dbfNoPull, t.host, fwdPlace(*fwd.door.Forward))`.
- DBF-16 at :289 (the box's own `moving` result) is unchanged: it carries no regions (§5 row 28).

The copy record `docs/superpowers/plans/2026-10-22-db-region-forward-copy.md`: rows DBF-3, 4, 5, 8, 11, 12, 13, 17, 18, 24, 32 take the texts above with `<place>` where they had `region <region>`, status `approved`, and a note `RC-21` to `RC-31` (in that order) "approved by Luna under Paul's delegation"; add `<place>` to the placeholder list ("the region as the console labels it, or `region <code>` from an older console"); add row `| DBF-33 | dbforward.go | <host> is moving from <place> to <place>. read its database once the move has finished. | approved |` with the note RC-32. `approved_db_forward_copy_test.go`: append `"DBF-33"` to `dbForwardCopyIDs` and to the CLI line of `dbForwardCopyBuilt`, and update the inventory comment.

The existing db tests (Astra plan finding 11): the sentences now take a whole place, so every test hands them one.
- `dbforward_test.go`, the tests that call the helpers directly: the place argument of `readDBForward` (:77, :222, :260, :362, :499, :663), `openDBForward` (:81, :262) and `openDBPull` (:366, :669) becomes `"region uk"`, and so does the place in every want those tests build (:96, :105, :140, :148, :157, :158, :163, :238, :438, :458, :459, :502, :643). The printed bytes are the base's.
- `dbforward_test.go` :283-284 goes through `dbQueryForward` with `dbdoor.Forward{Region: "uk"}` (no `region_name`, an older console): the call stays and its want becomes `fmt.Sprintf(dbfNotUTF8, "region uk")`, which proves an absent `region_name` prints the legacy sentence.
- `dbforward_e2e_test.go` (:490, :544, :697, :825, :875, :963): the real console never reads its name map there, so its marker's `region_name` is the bare code and `fwdPlace` says `region uk`; each want's `"uk"` becomes `"region uk"`, the base's bytes.

And one run through the real console with its name map read. `dbfE2EOptions` (:56) gains `labels bool // the uk box publishes its AWS region and the console reads its name map`; in `newDBFE2E`, the edges map gains `"region": "eu-west-2"` when `o.labels`, and right after the edges file is put:
```go
	if o.labels && !srv.LoadRegionNames(context.Background()) {
		t.Fatal("the console did not read its region names")
	}
```
Then append:
```go
// TestDBForwardSaysTheLabel (spec §5 rows 27): the marker's region_name
// reaches the CLI's sentence through the real console.
func TestDBForwardSaysTheLabel(t *testing.T) {
	e := newDBFE2E(t, dbfE2EOptions{forward: true, noBox: true, labels: true})
	out, stderr, err := e.run(t, "db", "query", "--account", "ops", "--app", "shop", "--instance", dbfE2EFar, "--sql", "SELECT 'caf\xe9'")
	if err == nil || out != "" || !strings.Contains(stderr, fmt.Sprintf(dbfNotUTF8, "London (uk)")) {
		t.Fatalf("%q %q %v", out, stderr, err)
	}
}
```

- [ ] **Step 4: Run them to see them pass**

Run: the Step 2 command, then `go test . -run 'TestDBForward|TestDBForwardCopy|TestDB|TestDBForwardSaysTheLabel' -count=1`
Expected: PASS. (`TestDBForwardPrintsNothingForABadAnswer` and the backhaul tests are slow, 40 to 70 s each; run them once here, not per edit.)

- [ ] **Step 5: Commit**

```bash
git add dbforward.go db.go dbforward_test.go dbforward_e2e_test.go approved_db_forward_copy_test.go docs/superpowers/plans/2026-10-22-db-region-forward-copy.md region_labels_test.go
git commit -m "region labels: carlos db names the label, and both regions of a move when the console sends them (plan 2 task 7)"
```

---

### Task 8: Docs and copy, then the census check, test weights, the gate

The copy is reviewed and committed first (Astra plan finding 16), so that if a Luna edit lands in a file the census fingerprints, the census check in Step 3 sees the reviewed code.

**Files:**
- Modify: `docs/site/cli.md` (the `carlos apps`, `carlos instances`, `carlos routes` and `carlos status` sections)
- Create: `docs/superpowers/plans/LUNA-COPY-BRIEF-REGION-LABELS-2.md` and Luna's answer, `docs/superpowers/plans/LUNA-COPY-REVIEW-REGION-LABELS-2.md`
- Modify (by Luna's edits): `region_copy.go`, `dbforward.go`, `cli.go`, `temporary.go`, `routes_cli.go`, `status_instances.go`, `docs/superpowers/plans/2026-10-22-db-region-forward-copy.md`, and the tests asserting their strings
- Modify: `.amadan/test-weights.tsv`

**Interfaces:** none new.

- [ ] **Step 1: Docs**

In `docs/site/cli.md`:
- `carlos instances`, after the paragraph on the `DB` column: RL-D1.
- `carlos apps`, after the code block holding `carlos apps list`: RL-D2.
- `carlos routes`, after "Its `DB` column is ...": RL-D3; and the same sentence once in `carlos status`, after the `--layout` paragraph.

Run: `go test ./internal/docsite/ -count=1`. Expected: PASS (no heading or example changed).

- [ ] **Step 2: Copy, through Luna, and commit the reviewed text**

Write `LUNA-COPY-BRIEF-REGION-LABELS-2.md` with this plan's "Copy rows" (ids, where, current and new text, renderings with "London (uk)", "the home region", "fleet private", "region uk" from an older console), Paul's house rules (as in `LUNA-COPY-BRIEF-ROOTFS.md`), plan 1's "Interpretations" items 3 and 7, and this plan's "Interpretations". Run `codex exec -m gpt-5.6-luna` on it (memory: codex-second-reader for the sandboxed form) with `-o docs/superpowers/plans/LUNA-COPY-REVIEW-REGION-LABELS-2.md`. Apply its changes verbatim in the files listed above and in the DBF copy record; update every test that asserts a changed string, and re-run Tasks 1 to 7's targeted tests. Count occurrences at the base before rewriting a string that existed there. Mark the rows approved by delegation in the answer file. Then:
```bash
git add docs/site/cli.md docs/superpowers/plans/LUNA-COPY-BRIEF-REGION-LABELS-2.md docs/superpowers/plans/LUNA-COPY-REVIEW-REGION-LABELS-2.md docs/superpowers/plans/2026-10-22-db-region-forward-copy.md region_copy.go dbforward.go cli.go temporary.go routes_cli.go status_instances.go *_test.go
git status --short   # nothing Luna touched may be left unstaged
git commit -m "region labels: CLI copy and docs reviewed by Luna under Paul's delegation (plan 2 task 8)"
```

- [ ] **Step 3: Census check, on the reviewed code**

Run: `make census-card`. Expected: no change from this plan. If it lists one, rerun plan 1 Task 11 Steps 2 to 4 with `NAME=region-labels` (census-propose replaces its own overlay) and get the changed units approved.

- [ ] **Step 4: Test weights**

Run: `go test . -run '^(TestRegionLabelsCreateLinesThroughTheConsole|TestRegionLabelsListingsThroughTheConsole|TestRegionLabelsStatusThroughTheConsole|TestStatusLiveWiring|TestPrintAppRegionWithLabels|TestPrintAppRegionOlderConsoleIsToday|TestInstanceCreatedLineNamesTheFleet|TestMoveLinesNameRegionsByLabel|TestMoveOfflineLinesNameRegionsByLabel|TestMoveOfflineNamesRegionsThroughTheRealDoors|TestDBSentencesNameTheLabel|TestDBMovingLine|TestDBForwardSaysTheLabel|TestDeployWatchLinesSayWhere|TestCleanPlaceRefusesWhatATerminalWouldObey|TestAPITypesReadLabels)$' -count=1 -json > $TMPDIR/rl2.json`, then append rows of 0.25 s or more for package `github.com/carlosframework/platform` with plan 1 Task 11's awk line (package path changed), keep the file sorted, and delete `$TMPDIR/rl2.json`.

- [ ] **Step 5: The local gate**

Run: `gofmt -l .` (empty), `go build ./...`, `go vet .`, `GOOS=darwin GOARCH=arm64 go build ./...`, `GOOS=windows GOARCH=amd64 go build ./...`, and the targeted runs of Tasks 1 to 7. Not `make test`.

- [ ] **Step 6: Commit and push, every file staged by name**

```bash
git add .amadan/test-weights.tsv
git status --short   # must be empty but for untracked scratch you did not create
git commit -m "region labels: CLI test weights (plan 2 task 8)"
git push origin region-labels
```
Then `amadan ci status carlos/platform -branch region-labels` until it reports. The full run on CI is the gate.

---

## Interpretations

1. **An older console's full place is kept, not replaced by a code.** §9 says "a new CLI against an old console prints codes". Where an older console already sent a full C23 place (`region_name` on create, `name` on `/regions` and `app_default`), the CLI prints that place as it does today, so nothing regresses; everywhere else it prints the code.
2. **C9 to C12 stay for an older console** (Astra plan finding 6; spec rev 5 §6 and §9): RC-5 to RC-8, with the comma a label's own "(uk)" needs, print only when the console sent `region_label`, and then whenever it answered (labels 9). With no `region_label` the CLI prints C9 to C12 in their parentheses, under the two-region rule, byte for byte.
3. **`carlos apps create` prints its region line on a switch-off console** (labels 9, §10). The old gate (`RegionsAvailable >= 2`) existed so that RC-8's "Use --region to choose another." was not said where `--region` is ignored. The spec asks for the line anyway; this plan follows it, and the brief asks Astra whether RC-8 should drop that sentence on a switch-off console.
4. **C30 is unchanged:** it names the fleet in "your fleet <name>", and a fleet's label would read "fleet fleet <name>".
5. **`status --live` names the home "the home region":** the CLI does not know the console's home name, so a box publishing the home's `""` reads RC-2.
6. **RC-32 is a new copy-record row, DBF-33,** beside DBF-16, so the db copy gate holds it like the other DBF sentences.
7. **The deploy watch's places come from the instance list the deploy already read,** not from each poll, so a host that moves during a deploy keeps the label it had when the deploy began.
8. **`carlos instances list` shows the move phrase only beside a label;** against an older console, which sends no phrase, the cell is the code as before.

## Plan review, round 1 (Astra, `2e487606`)

`docs/superpowers/specs/CODEX-FINDINGS-REGION-LABELS-PLANS.md`: REVISE, 16 findings, checked against `18b5884b` and `origin/main`. Plan 1's are answered in plan 1; the ones that reach the CLI are here.

| # | Sev | Where | Disposition |
|---|---|---|---|
| 1 | P0 | Task 7 | Fixed. The moving branch is written out for each function in its own return form: `return errors.New(line)` in `dbQueryForward`, `return nil, errors.New(line)` in `dbPullForward` (:481). |
| 3 | P1 | Task 2 | Fixed (CLI half). `TestInstanceCreatedLineNamesTheFleet`: a fleet create prints `(channel stable, fleet private)`, an older console's the base's line. The console half is plan 1 Task 8. |
| 4 | P1 | Task 6 | Fixed (CLI half). `TestMoveOfflineNamesRegionsThroughTheRealDoors` reads the real console's waiting sentence, labelled by plan 1 Task 9, through `moveMain`. |
| 5 | P1 | Task 5 | Fixed. `readLivePlaces` treats an incomplete read as not read; `TestStatusLiveWiring` has a malformed edges file in the deployment store. |
| 6 | P1 | Task 2 | Fixed. C9 to C12 and the two-region rule stay for a console without `region_label`; the existing tests stay as the older console's literal bytes, and `TestPrintAppRegionOlderConsoleIsToday` adds the single-region case. Spec rev 5. |
| 9 | P1 | Task 8 | Fixed. RL-D2 says the column is the app's own region or fleet, and sends readers to Running for where new instances start (§3.4). |
| 11 | P2 | Task 7 | Fixed. Direct helper calls pass `"region uk"` and want it; the `dbQueryForward` call with no `region_name` proves the legacy sentence; `fwdPlace` also treats a label equal to the code (a console before its first edges read) as no place. `TestDBForwardSaysTheLabel` runs the labelled sentence through the real console. |
| 14 | P2 | Task 5 | Fixed. `statusLiveWith` takes the environment and a bucket opener; `TestStatusLiveWiring` runs it for one shared bucket, stores apart and no deployment store, and asserts which store was asked for `control/edges/`. |
| 16 | P2 | Task 8 | Fixed. Docs and Luna first, committed with the brief, the answer and every touched file; then the census check on that code; every file staged by name. |

## Declined plan findings

None of the findings that reach this plan.

