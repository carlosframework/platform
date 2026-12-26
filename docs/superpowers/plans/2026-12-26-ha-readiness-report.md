# HA Readiness Report (Slice 1) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** `carlos system ha-readiness [--region r]` says, for every instance, that it could convert to HA or every reason it can't, and changes nothing.

**Architecture:** Two sources, one answer. Each box walks its own instances' files on a slow schedule, reading metadata only, and puts the result in its private status report. The console reads every instance record, applies one shared list of record rules, and joins the box's result. An instance is ready only on fresh evidence from its own region; missing evidence is "unknown".

**Tech Stack:** Go, `internal/hostfiles`, the box status snapshot, the console's `routeDecl` table, `clireg`.

**Spec:** `docs/superpowers/specs/2026-12-26-ha-conversion-and-moves-design.md` (section 5.1; slice 1 in section 8)

## Global Constraints

- Nothing is written to a record, a route, an app's folder or an app's bucket prefix. The only new write is one more block in the status report each box already sends.
- The walk never reads a file's contents, never follows a link, and never opens anything but a directory or a regular file.
- No override and no "probably ready": evidence that is missing, stale, partial or from another region is `unknown`.
- File names come from customers. They stay in `Box.Metrics` (private), reach only system operators, sit under a JSON key named `untrusted`, and are escaped on a terminal.
- Public repo: fixtures use `example.com` and `shop`. No real name or count in code, commits or discussions.
- Wire shapes are additive: an older box, console or CLI keeps working.
- CLI text, help and docs prose go through copy review before they are written into files. No em dashes in copy.
- Pass `ctx` down; no `time.Sleep` in tests. Commit subjects under 80 characters. Stage files by name.

## Reasons (closed words, used in every task)

| From | Can't convert today | Wait, then ask again |
|---|---|---|
| Record | `always-on` `address` `runtime` `unit` `fleet` `copies` `sign-in` `demo` `seeded` `sidecar` `invalid` | `moving` `running` `seeding` `maintenance` |
| Box | `replication` `layout` | `flat` |
| Files | `too-large` `link` `special` `unreadable` `empty-folder` `beside` `name` `path-length` | |

States, first match wins: `other` (static, service), `on` (already HA), `blocked`, `waiting`, `unknown`, `ready`. Every reason found is listed, whichever state wins.

Three reasons go past the spec's table:

- `sidecar`: the app has an ordinary sidecar. It has its own database and record, and converting the instance alone would leave it behind. Slice 2 decides how the two convert together.
- `name`: a file name that isn't valid UTF-8. The manifest is JSON, which would change the name.
- `path-length`: past `hostfiles.MaxPathBytes`, which the publisher refuses.

Folder permissions and file times aren't kept by an HA restore either. The report doesn't count them as losses.

## Review Focus

1. The walk calls a tree clean that a restore would change: Task 2 publishes and restores random trees and compares.
2. A folder with a million files, or one that hangs: one instance at a time, a time limit each, and the status report is never held up (Task 3).
3. An instance that moved region, or a box that stopped reporting: `unknown`, never `ready` from old evidence (Task 4).
4. A record that can't be read: named in the answer, which says it is incomplete (Task 4).
5. A file named with terminal escapes or an instruction: escaped, and only under `untrusted` (Tasks 4 and 5).

---

### Task 1: The record rules

**Files:**
- Create: `internal/provision/hablockers.go`, `internal/provision/hablockers_test.go`

**Interfaces:**
- Produces: `type HABlocker struct { Reason string; Wait bool }`; `func HABlockers(rec Record) []HABlocker` (sorted by `Reason`, nil when none); one exported `HA…` constant per record reason. `sidecar` is a constant here and is added by the console, which reads sidecar records.
- Slice 2's conversion check calls the same function.

- [ ] **Step 1: Failing table test `TestHABlockers`.** A plain hibernating instance: nil. One row per reason: `Hibernate` false `always-on`; `Addr` or `Addrs` `address`; `Runtime` `runtime`; `Unit` `unit`; a fleet `Region` or a `FleetBox` `fleet`; `Role` replica, `Replicas`, `ReplicaAssignment`, `Coordinator` or `ReplicaDeploy` `copies`; `SignIn` `sign-in`; `Demo` or `DemoClaim` `demo`; `Move` `moving`; `ActiveRun` or `Interactive` `running`; `Maintenance` `maintenance`; `Seed.Unfinished()` `seeding`; any other non-nil `Seed` `seeded`; a `ValidateShape` error `invalid`. A record with three of them returns all three. `Gate` (the shared password) blocks nothing: HA routes serve it today.
- [ ] **Step 2: Failing guard `TestHABlockersCoverRecord`.** Reflect over `Record`'s fields; each must be in the test's `blocks` or `harmless` list, with a reason beside each harmless one. A new field fails until someone decides.
- [ ] **Step 3: Run** `go test ./internal/provision -run TestHABlockers`. Expected: FAIL, undefined `HABlockers`. **Implement**, rerun. Expected: PASS.
- [ ] **Step 4:** `make census-card`; if it prints a change, follow AGENTS.md "The census". **Commit.**

### Task 2: What a restore would lose

**Files:**
- Create: `internal/status/hareadiness.go`, `internal/hostfiles/survey.go`, `internal/hostfiles/survey_unix.go`, `internal/hostfiles/survey_other.go` (returns `errNoPublish`)
- Test: `internal/hostfiles/survey_unix_test.go`

**Interfaces:**
- Produces:

```go
// in internal/status/hareadiness.go: hostfiles already imports status, so
// the type both share lives there
type HAFileLoss struct {
	Reason   string   `json:"reason"`
	Count    int64    `json:"count"`
	Examples []string `json:"examples,omitempty"` // at most SurveyExamples, each strconv.QuoteToASCII, at most 200 bytes
}

// in internal/hostfiles
type Survey struct {
	Files, Bytes int64 // what a publish would carry
	Losses       []status.HAFileLoss // sorted by Reason
}
const SurveyExamples = 3
func SurveyAt(ctx context.Context, dir *os.File, skip func(rel string, isDir bool) bool) (Survey, error)
```

- [ ] **Step 1: Failing `TestSurveyReasons`.** One tree each: a file of `MaxFileBytes` is clean and one byte more is `too-large` (sparse files); a symlink to a file, to a folder and to nothing `link`; a socket and a FIFO `special`, returning at once; a mode 0 file and a mode 0 folder `unreadable` (skip as root); an empty folder `empty-folder`, but not the root itself; a folder holding only a link is named once, as `link`; a name with byte `0xff` `name`; a path of 4096 bytes `path-length`. Five of one kind: `Count` 5, three examples.
- [ ] **Step 2: Failing `TestSurveyAgreesWithRestore`.** 300 seeded random trees mixing all of the above with ordinary files. Publish each with `SyncDirAt` and `Commit` to a `DirStore`, `Restore` it elsewhere, and compare names, contents and file permission bits. No losses reported if and only if the two trees match. A publish error counts as a mismatch. Log the seed.
- [ ] **Step 3: Failing `TestSurveyReadsNoContents`.** With the `readAll` seam set to fail the test, a survey completes. A file deleted between listing and look is ignored; a cancelled context stops the walk.
- [ ] **Step 4: Implement** over `handleOf`, `names`, `look` and `openDir`. Judge a regular file unreadable by opening it with `readStable`'s flags and closing it. Judge each entry once, so cost is one look per entry.
- [ ] **Step 5: Run** `go test ./internal/hostfiles -run TestSurvey`, then `GOOS=darwin go build ./internal/hostfiles` and `GOOS=windows go build ./internal/hostfiles`. Expected: PASS and clean builds. **Commit.**

### Task 3: The box's pass

**Files:**
- Create: `internal/host/hareadiness.go`, `internal/host/hareadiness_test.go`
- Modify: `internal/host/agent.go` (start the loop; `Probes`), `internal/status/hareadiness.go`, `internal/status/snapshot.go`, `internal/status/dryrun.go`

**Interfaces:**
- Consumes: `hostfiles.SurveyAt`, `layout.IsNestedPlatformName`, `pubclass.FilesDirSkip`, `instancefs.OpenDirBeneath`
- Produces, in `internal/status`:

```go
type HAReadinessRow struct {
	CheckedAt   time.Time        `json:"checked_at,omitzero"`
	Replication string           `json:"replication,omitempty"`
	Files       int64            `json:"files,omitempty"`
	Bytes       int64            `json:"bytes,omitempty"`
	Losses      []HAFileLoss     `json:"losses,omitempty"`
	Error       string           `json:"error,omitempty"` // "timeout" or "failed"
}
// BoxMetrics.HAReadiness and Probes.HAReadiness
HAReadiness map[string]HAReadinessRow `json:"ha_readiness,omitempty"`
```

- [ ] **Step 1: Failing pass tests.** `func surveyInstance(ctx, dataDir string, rt registry.Route) status.HAReadinessRow`: a nested instance with files and a database is clean, including every name `NestedPlatformNames` lists; a `uploads/` folder and a `.cache` file beside the files folder are `beside`, count 2; a missing files folder is clean with zero files; a link where the files folder should be is `link`; a survey past its limit is `timeout` and carries no losses.
- [ ] **Step 2: Failing schedule tests** with a fake clock: the first pass starts 10 minutes after the agent does; instances go one at a time; each is checked again after 6 hours; each gets 2 minutes; after each the loop rests as long as the check took. HA rows, flat rows, sidecars, and every row on a customer fleet's box are not walked. A deleted instance's row goes at the next pass. While a survey is blocked, `haReadinessReport()` still returns at once.
- [ ] **Step 3: Failing size test.** 1,000 instances with every loss and the longest names: the block stays under 256 KiB, because examples are dropped (counts kept) once they pass 64 KiB in total. The snapshot's own cap is 1 MiB, and a report over it is ignored whole.
- [ ] **Step 4: Failing privacy test.** Add `dryRunHAReadinessHost` and a file name to the needles in `dryrun.go`: required in `status/boxes/*.json`, banned in everything else published.
- [ ] **Step 5: Implement** as its own goroutine publishing through an `atomic.Pointer`. The status tick only loads it.
- [ ] **Step 6: Run** `go test ./internal/host -run HAReadiness` and `go test ./internal/status`. Expected: PASS. `make census-card`. **Commit.**

### Task 4: The console's answer

**Files:**
- Create: `internal/console/apisystemhareadiness.go`, `internal/console/apisystemhareadiness_test.go`
- Modify: `internal/console/routedecls.go`, `parity/parity.tsv`

**Interfaces:**
- Consumes: `provision.HABlockers`, `status.HAReadinessRow`, `status.LayoutReport`, `apiSystemRoller`, `systemBoxesInventory`, `forEachLimit`
- Produces: `GET /api/cli/system/ha-readiness?region=<code>`, `Kind: kindCLI, Allow: svcrole.Set{}`:

```
{complete, unreadable, regions:[{region, name, ready, on, blocked, waiting, unknown, other}],
 instances:[{account, region, state, files, bytes, checked_at,
             reasons:[{reason, wait, count, untrusted:{examples}}], untrusted:{app, host}}]}
```

- [ ] **Step 1: Failing `TestHAReadinessState`** on the pure join `haReadinessOf(rec provision.Record, sidecar bool, ev []haEvidence) haReadinessItem`, where `haEvidence{Box, Region string; Stale bool; Layout *status.RowLayout; Files *status.HAReadinessRow}`:
  - clean record, a current report from its region, layout `nested`, replication unset or `stream`, checked within 24 hours, no losses: `ready`;
  - no box, a stale box, a box in another region, a box from before this release, a row with `Error`, or a check older than 24 hours: `unknown`;
  - layout `flat`: `waiting`; any other layout: `blocked` with `layout`; `batched` or `daily`: `blocked` with `replication`;
  - an always-on record with a link and no fresh check: `blocked`, listing `always-on`, and also `link` when old evidence has it;
  - two boxes in the region disagreeing: the losses of both, and `ready` only if both are clean;
  - `HA` set: `on`, with no reasons.
- [ ] **Step 2: Failing door tests** through the real router: a system operator and an ops owner get 200 with `Cache-Control: no-store`; anyone else, and every service role, get the bare 404; `region` accepts the home region's code or name; an unknown region is a 400 with an `error`. One record that won't parse: `complete:false`, `unreadable:1`, every other instance still listed. An app with an ordinary sidecar: `sidecar`. Empty lists are `[]`.
- [ ] **Step 3: Failing `TestHAReadinessWritesNothing`** over a store that fails on any `Put` or `Delete`, and `TestHAReadinessMarksUntrusted`: plant `zz-marker` in an app name, host and file name, and fail on it outside an `untrusted` object.
- [ ] **Step 4: Implement.** List `apps/` then each account's apps with `ListDirs`, and read records and sidecar records with `forEachLimit(…, readConcurrency, …)`. Skip retired records. Never list a whole app prefix: releases dominate it.
- [ ] **Step 5: Run** `go test ./internal/console -run 'HAReadiness|Parity|Doors'`. Expected: PASS. **Commit.**

### Task 5: The command

**Files:**
- Create: `system_hareadiness.go`, `system_hareadiness_test.go`
- Modify: `system.go`, `parity/parity.tsv`, `parity/cli.tsv` (`make parity-doc`), `docs/site/cli.md`

**Interfaces:**
- Consumes: the door in Task 4
- Produces: `carlos system ha-readiness [--region r] [--all] [--json]`

Shape, wording to be settled in copy review:

```
REGION    READY  ON  BLOCKED  WAITING  UNKNOWN
Ireland      12   0        3        1        0

NOT READY
shop.example.com   Ireland   blocked   2 files over 64 MB: "video/intro.mp4", "video/tour.mp4"
                                       created from a seed
```

- [ ] **Step 1: Copy review** for the help text, column and state words, one sentence per reason, the unknown and incomplete notices, and the docs section. Apply the result byte for byte.
- [ ] **Step 2: Failing tests** on a canned answer: totals, then only instances that aren't ready; `--all` adds the ready ones and those already on; `--region` passes through; `--json` prints the console's answer with non-printable runes escaped (`incidentsJSON`'s rule); a file name holding `\x1b[2J` prints escaped; `complete:false` prints the notice above the totals; an unknown reason word from a newer console prints as itself; an older console's 404 says what is needed. Exit code 0 whatever the states are.
- [ ] **Step 3: Implement** beside `system_incidents.go`, add the docs heading, run `make parity-doc`.
- [ ] **Step 4: Run** `go test . -run 'HAReadiness|SystemVerb'` and `go test ./internal/docsite ./internal/parity/...`. Expected: PASS. **Commit.**

### Task 6: Review, then see it work

- [ ] **Step 1:** Run the changed packages' tests once, with darwin and windows builds. CI runs the full suite on amadan.
- [ ] **Step 2:** One Astra review of the whole branch, given Review Focus. Fix P1 and P2 findings, a failing test first for each.
- [ ] **Step 3:** Ask Paul for the merge.
- [ ] **Step 4:** After a release reaches dev, run the report there. Plant each file problem in our own test app and see each named within one check. Look hard at `beside`: a platform file the list doesn't know would block every instance.
- [ ] **Step 5:** The flagship gets it with its next release, on Paul's go. Until each box has the release, its instances read `unknown`. Send Paul the counts privately.
