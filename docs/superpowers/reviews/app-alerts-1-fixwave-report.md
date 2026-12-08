# Fix wave: whole-branch review R1 (app alerts slice 1)

Base 1d0363bfb (findings commit). Tip df1680b1e. Nine commits, none pushed.

| Commit | Findings |
|---|---|
| 4f4b54ff0 console: split long Slack alert lists over bounded sections | Astra P1 |
| 5c904c5be console: hold copy incidents on a failed read; clear only after a fire | Astra P2-1, P2-2; Fable P3-3 |
| 0be8c9d2e console: name a hub that lost its copy fields in the last tier | Fable P3-1 |
| 669ce0c5e console: ignore every console rule kind in box alert objects | Fable P3-2 |
| ed98eff9f console: forget the source's alert settings when an app moves | Astra P2-3 |
| 436807074 edge: keep the health socket's copy table as it was | Astra P2-4 |
| ade8281dd edge: mark the copy table incomplete before signalling shutdown | Astra P2-5 |
| 557a81990 docs: app alerts spec and roll notes on table and size limits | Fable P3-4, Astra P3 (and spec §3.4 for P3-1) |
| df1680b1e provision: re-pin the internal/edge envelope after the R1 fixes | census |

P2-1, P2-2 and P3-3 share one commit: all three reshape `copyStep` and its
call in the pass, and splitting the hunks would have left commits that do
not stand alone.

## Per finding

### Astra P1: Slack sections over 3,000 characters
- `internal/console/alertnotify.go:415` renderSlack now packs its lines with
  `slackSections` (`:446`): lines share a section while they fit in
  `slackSectionMax` = 2,900 bytes (`:436`); a longer line (the Affected list,
  or the update's "Now also affected" what line, which holds the joined list)
  carries over the next sections, cut by `slackCut` (`:477`) after the last
  ", " that fits, else at a space, else at a rune boundary outside an
  `&amp;`-style escape. At most `slackMaxBlocks` = 50 blocks: the headline and
  the link context block are reserved, and sections past the cap are dropped,
  leaving the existing incident link. Every rule; no new wording.
- Tests (`internal/console/alertnotify_test.go`):
  `TestRenderSlackSplitsLongListsWithinLimits` (:284, 60 copies labelled
  `bab/payments-worker-NN (payments-worker-NN.production.example.com)`, fire
  and update through alertEmitNote → alertDisplayNote → renderSlack: every
  section ≤ 2,900 bytes and ≤ 3,000 runes, ≤ 50 blocks, more than one
  section, every label present, incident link present);
  `TestRenderSlackStopsListingAtTheBlockCap` (:323, 3,000 members: exactly
  50 blocks, last is the link context); `TestSlackCutKeepsEscapesWhole` (:347).

### Astra P2-1: failed admission read still queued a fire
- `internal/console/copyhealth_pass.go:150` `copyStepOut{extras, hold, fired}`;
  `copyStep` (`:171`) returns `hold: true` on any failed read (live apps,
  listings, per-app settings, fires queued). `stepInputs` (`:208`) then
  removes every copy incident and copy signal from the step's inputs, so the
  step changes nothing for them (no fire, update, reminder or clear, members
  unchanged) and cannot open a duplicate. Other rules step normally; the
  drain runs as before. Wired at `internal/console/alertengine_pass.go:214-217`.
  `openAfterStep` still uses the full open list, so held incidents stay open.
- Test: `TestCopyUnhealthyReadFailsAtNotifyAt`
  (`internal/console/copyhealth_pass_test.go:501`): shop switched off after
  the +4 pass, apps table unreadable on the +5 pass (NotifyAt). The incident
  row is identical before and after (`sameAlertIncident`), no copy outbox
  row, the disk incident due at the same pass fires and drains; with apps
  back, +6 closes the incident with no message. Fails on the old code
  ("the held incident moved").

### Astra P2-2: admin clear with no fire queued
- `internal/console/alertappstore.go:193` `AlertIncidentsFired(ctx, ids)`:
  whether an `alert_outbox` row of kind fire exists per incident (sent rows
  are kept, so the evidence outlives delivery). Read in `copyStep` for the
  open copy incidents; `copyStepOut.owed` (`copyhealth_pass.go:222`) drops a
  copy incident's clear emit when it has no fire row.
- Test: `TestCopyUnhealthyNoClearWithoutAFire` (`copyhealth_pass_test.go:553`):
  the rule's sole connector is an unconfirmed Slack; +5 marks the incident
  notified with zero rows; the connector is confirmed, shop switched off, +6
  closes it with no clear row and no Slack request. Fails on the old code
  ("1 clears queued").

### Astra P2-3: MoveApp left the source override
- `internal/console/store.go:2841` MoveApp calls
  `forgetAppAlertRulesTx(…, fromSqid, app)` in its transaction, before
  commit. The helper's comment (`alertappstore.go`) names the move.
- Test: `TestMoveAppForgetsSourceAlertAppRules`
  (`internal/console/alertappstore_test.go:578`): shop off per-app, fleet rule
  on, move, no rows left, recreate shop in the source, `copyAdmitted` says on.

### Astra P2-4: health socket projection grew
- `internal/edge/replicaprober.go:581` `ReplicaSnapshots` takes
  `ReplicaSampled().Snapshots` and clears `NotRunningFor`/`NotRunningSince`
  on every copy (each Copies slice is built afresh in snapshotLocked, so
  nothing shared is touched). `ReplicaSampled` (heartbeat) keeps them.
- Test: `TestReplicaSocketProjectionHasNoTimings`
  (`internal/edge/replicaprober_test.go:1317`): socket copies carry no
  timings and their JSON has no `not_running` key (the two fields are the
  only additions and are omitempty, so the encoding is byte for byte the
  pre-branch shape and a table the 8 MiB reader took still fits); the
  heartbeat projection has `not_running_since`. I did not build an 8 MiB
  table: the no-key assertion proves the size is unchanged, which is the
  property that matters. Fails on the old code.

### Astra P2-5: shutdown signal before replicaStopping
- `internal/edge/shutdown.go:13` beginShutdown now takes e.replicaMu, sets
  replicaStopping and calls markStopping (p.mu inside: replicaMu → p.mu kept),
  releases it, and only then takes handoffMu and closes e.stopped. The
  handoff refusal still precedes shutdownStarted and closeTenantAdmission.
- Test: `TestReplicaShutdownSignalAfterIncomplete`
  (`replicaprober_test.go:1349`): with the test holding e.replicaMu,
  beginShutdown must not close the signal within 100 ms; after release, a
  sample taken once the signal is seen is incomplete. Fails on the old code
  ("the shutdown signal closed before the copy table was marked incomplete").

### Fable P3-1: unmarked last tier unclassified
- `internal/console/copyhealth_pass.go:82-92` copyDiagOf: a fresh hub listing
  copies with no sample time is old below copyFieldsSince and dropped at or
  above it (semver); an unparsable release stays unclassified. Comments on
  copyDiag and copyDiagOf updated; spec §3.4 gains one sentence. The page
  uses the existing `rules.copy.note.size` line; no new wording.
- Test: `TestCopyDiagOf` (`copyhealth_pass_test.go:800`) updated: hub-new
  (v0.49.0 against v0.49.0) and, against copyFieldsSince, hub-0550 and
  hub-0100 now read dropped; hub-0540 old; a fresh hub listing nothing is
  neither; hub-dev (`abc1234`) neither.

### Fable P3-2: box object with another console kind
- `internal/console/alertsignals.go:903` `alertBoxRule(rule)` =
  `!alertConsoleRules[alertRuleKind(rule)]`; used in boxAlertSignals
  (`alertsignals.go:408`) and planAlertCutover (`alertengine_pass.go:592`).
- Test: `TestEnginePassBoxObjectConsoleKindsIgnored`
  (`internal/console/alertengine_pass_test.go:1089`): a box object reporting
  `seal_key@x`, `mailer_unarmed` and `disk`, plus a watcher row telling opA
  about `mailer_unarmed`: no incident for the two console kinds, the disk
  fire alone is mailed. Fails on the old code (2 incidents).

### Fable P3-3: three reads every pass
- `copyhealth_pass.go:179`: with `!sig.copyRead` and no open copy incident,
  copyStep returns before any read. The file's header comment says so.
- Test: `TestCopyUnhealthySkipsReadsWithNothingToJudge`
  (`copyhealth_pass_test.go:589`): apps table unreadable, a non-heartbeat
  pass with no copy incident has no job error; and with shop firing and
  switched off, the +6 (non-heartbeat) pass still removes it and sends the
  clear.

### Fable P3-4 and Astra P3: docs
- Spec `docs/superpowers/specs/2026-12-07-app-alerts-addendum.md:195`: new
  bullet under "Other cases, said plainly" (a row the hub stops routing
  closes its copies as "no further reports"; a new job restarts the N-minute
  run when it returns). §3.4: the unmarked last tier is named by release.
- Roll notes `docs/superpowers/notes/roll-app-alerts-1.md`: "Hubs need this
  release first" says at most ten; "Heartbeat size" now says the old shape
  has no mark, how the page still knows it (release at or above v0.55.0 and
  copies with no `replica_copies_sampled_at`), its two limits (at most ten
  named, first by name; a dev-build release is not named in the old shape),
  and how to check one hub by hand.

## Commands and output

- `go test ./internal/console/ -run 'TestRenderSlack|TestSlackCut|TestEnginePass|TestCopyUnhealthy|TestCopySignal|TestCopyReporters|TestCopyDiagOf|TestAlertEmitNote|TestAlertNotify|Slack|TestFleetAlerts|TestMoveApp|Move|TestForgetApp|TestAppRule|TestDrain|TestAlert' -count=1 -timeout 30m`
  → `ok github.com/carlosframework/platform/internal/console 291.968s`
- `go test ./internal/edge/ -run 'TestReplica' -skip 'TestReplicaConsoleSocketRefusals' -count=1 -race`
  → `ok github.com/carlosframework/platform/internal/edge 114.570s`
- `TMPDIR=/tmp go test ./internal/edge/ -run 'TestReplicaConsoleSocketRefusals' -count=1`
  → `ok … 0.200s` (see concerns: socket path length)
- `TMPDIR=/tmp go test ./internal/host/ -run 'Replica' -count=1` → `ok … 20.241s`
- `go test ./internal/status/ ./internal/provision/ -run 'WriteBox|CollectBox|Census|RootRead|Plan14|9B8' -count=1`
  → `ok internal/status 0.326s`, `ok internal/provision 33.283s`
- `gofmt -l internal/console internal/edge internal/provision` → nothing;
  `go vet ./internal/console/ ./internal/edge/ ./internal/provision/` → clean.
- `make code-health` → `--- PASS: TestCodeHealth`, `ok internal/codehealth 231.658s`
  (only "below the record" notes, none from this wave).
- Each new test was also run against the pre-fix code (temporary revert, then
  restored) and failed as described above.

## Census

- `make census-card` (dry) against the chain including the app-alerts-1
  overlay: no unit changed, only `internal/edge` re-pinned. ReplicaSnapshots
  and beginShutdown are not root-read units (no census sites), so I added no
  claim lines: census-propose refuses a claim for a change it does not see
  ("not a change the census sees"). The claims file is unchanged.
- `make census-propose NAME=app-alerts-1 CLAIMS=…/claims.txt`: the same seven
  units and dispositions as before; the overlay diff is one line,
  `@coverage internal/edge` fc796613… → c708db29…. Seal unchanged
  (`89e2d07f…`). The proposal card file was rewritten identical (no diff).
- 9B8 record-write census (`internal/provision/app_alerts_1_census_test.go`):
  no pinned site moved; the provision run above passes, so no re-pin.
  MoveApp's added delete is inside MoveAppChecked's existing transaction.
- The reviewers' R1 envelope verdict for `internal/edge` predates this pin:
  the next review should re-read beginShutdown and ReplicaSnapshots.

## Concerns

1. `TestReplicaConsoleSocketRefusals` fails under the sandbox's long TMPDIR
   (unix socket path over 108 bytes; even `/tmp/gXXX` is too long for the
   longest subtest name). It passes with `TMPDIR=/tmp`. Unrelated to this
   wave.
2. Commits printed the expected stale `packed-refs.lock` error, and one
   (ed98eff9f) also printed an amadan ledger warning
   (`refs/amadan/ledger/app-alerts-1790` lock exists, mark-commit not
   appended). The commit itself landed; the ledger entry for that commit may
   be missing.
3. P2-2 reads `alert_outbox` as evidence. A fire row deleted unsent (its
   connector deleted, or DropOutbox on an unreadable body) also removes the
   evidence, so that incident clears silently. That matches "a fire reached
   someone"; noted in AlertIncidentsFired's comment.
4. The Slack cap truncates silently (no "and N more"): per the ruling, no new
   wording. It needs roughly 2,000 members of this label length to reach.
5. P2-1's hold also applies when the new fires-queued read fails, so one
   failed read holds every copy incident for that pass.
