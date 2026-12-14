# Review findings: edge image resize plan 1, branch, round 1 (Fable)

Commit under review: `b692ea02c880dc8f87cfae33a7cbf88ce7d3c982`, diff `git diff origin/main...b692ea02c`. Read only: nothing was built or run, so every claim below is from reading the code. The census section is left to the other reviewer.

## P1

None.

## P2

### P2-1. `carlos images url` does not print the URL alone on stdout

- **Problem.** The check that follows an unsigned URL resolves the default account and app, and that resolution writes to stdout and can prompt.
- **Evidence.**
  - `images_cli.go:136` prints the URL, then `images_cli.go:142` calls `checkUnsigned`.
  - `images_cli.go:160-168` calls `sess.defaultAccount` and `sess.defaultApp` when `--account` or `--app` is absent.
  - Those write to the package `stdout` at `apimode.go:535`, `548`, `555`, `621` and `649`.
  - With several accounts or apps on a terminal they prompt on stdout (`apimode.go:578`, `656`).
- **Failure scenario.** The documented call `carlos images url --app shop --w 80 --h 80 --fit cover /media/avatar.jpg`, logged in with no `CARLOS_IMAGE_KEY`, prints the URL and then `account: … (…)`. A script taking `$(carlos images url …)` gets two lines. On a terminal with two accounts, an advisory check stops to ask a question.
- **Why the test misses it.** `TestImagesURLCommand` (`images_cli_test.go:204`) always passes `--account abc --app shop`, so it passes with this broken.
- **Fix.** Point `stdout` at `os.Stderr` for the duration of `checkUnsigned`, as `inference_console_cmd.go:260` does. Skip the check rather than prompt when it would need a chooser. Add a test case with no `--account` and a memberships reply.
- **Fault family.** A command says only what is true of what it did; plan Task 14 Built, "prints the URL alone on stdout".

### P2-2. The arming probe dials the helper differently from the jobs

- **Problem.** Arming asks `info` over a plain dial, but every job dials through the peer-path check, so arming can succeed against a socket no job can use.
- **Evidence.**
  - `internal/host/imagearm.go:98` uses `net.DialTimeout("unix", sock, …)`.
  - `internal/edge/imagehelper.go:33` uses `unixdial.Checked`, which refuses a listener whose bound path is not byte-equal to the dialled one (`internal/unixdial/unixdial.go`, `verifyPeer`).
  - A failed dial after `start` is "unproven" (`imageworker.go:44`, `54`), so `release(false)` puts admission into draining (`imageadmit.go:185-189`).
- **Failure scenario.** The socket is reached through a symlink, or bound under another spelling of the path. `info` answers, so the box arms. Every resizable image then answers 503 `busy` and re-enters draining, until the agent restarts. Check 4 asks that a wrong helper leave the box serving as an unarmed one.
- **Fix.** Have `askImageHelper` dial with `unixdial.Checked` under a context with the same deadline. A mismatch then fails arming and is logged once.
- **Fault family.** Arming proves what serving will use.

### P2-3. `TestAskImageHelperTakesASlowExit` rests on a 200 ms wall-clock deadline

- **Problem.** One 200 ms deadline covers the dial, the request, the accept goroutine's read and reply, and the wait for exit (`internal/host/imagearm_test.go:266-290`, `askImageHelper(sock, 200*time.Millisecond)`).
- **Failure scenario.** On a 2-core CI box with other packages' test binaries running, the accept goroutine is scheduled more than 200 ms late. `ReadReply` times out and the test fails with nothing wrong.
- **Fix.** Give the answer a generous deadline and bound the exit wait separately. Either split the two inside `askImageHelper`, or have the stub close after its reply in one case and hold in another.
- **Fault family.** Tests wait on a signal, not on the clock (Global Constraints).

## P3

- **`TestImageE2EOneAppCannotSlowAnother` has two clock assumptions** (`internal/edge/image_e2e_test.go:403-408`). It fails if any of 300 in-process requests takes over 1 s (`imageSlotWait/2`), and its job ceiling assumes the flood ends within 30 s (`imageSignedRate*30`). The margins are wide and the Built note owns the trade, but both are wall-clock assertions in a parallel `-race` package.
- **`images url` can exit fatally after printing the URL.** `images_cli.go:142` uses `apiAccount`, whose `checkAccountID` calls `log.Fatalf` (`accounts.go:837-842`). A bad `--account-id` kills the command after the URL is out. `apiAccountErr` (`accounts.go:865`) exists; validate before printing.
- **`unknown` in the SIZES and KEYS columns is borrowed copy.** `assets_cli.go:177` reuses `assetsStatusUnknown`, approved as EAC-26 for the folders and published columns. IMG-25 approves only the heads and `no key`. It is true of an older console, but it is not a row in the image record.
- **`carlos ship --kind static --image-sizes 48` gives advice that cannot work.** `checkShipAssets` (`cli.go`, `kind == "static" && paths != nil`) falls through to IMG-7, which says to add `--assets`. A static release then refuses `--assets`. Deploy handles the saved-list case (IMG-9); the explicit flag on a static ship does not.
- **Fleet placement refusal names the wrong step for the image key.** `staleForTarget` skips only `relayVar` (`fleetsecretskey.go:519`), so `CARLOS_IMAGE_KEY` is listed, and `staleSealedRefusal` (`fleets.go:820`) says to `carlos secrets unset` it and "set each again". The real step is `carlos images key --delete`. Following the text leaves key state and record keys the fleet's boxes cannot open. It fails closed (403, logged once per envelope), but the words mislead and need a copy row.
- **An older record writer drops `image_keys`.** `updateRecordSeeding` round-trips the `Record` struct (`provision.go:1192`, `1215`), so a previous-release console or direct-mode CLI that updates a record loses the field. The direction is always towards no keys: signed URLs get 403 until the next ship or `images key` converges, and a deleted key can never come back. Sound for check 2, but nothing reports it.
- **Draining polls `systemctl` forever when the count keeps failing.** `drain` (`imageadmit.go:300-307`) forks one `systemctl` every 500 ms for as long as `units` errors or is non-zero. The log is throttled to once a minute; the fork is not. Back off after the first minute.
- **The engine is fixed at arming.** Variant keys embed `st.engine.Engine` (`imageserve.go:171`), and a job's reply is not checked against it. A helper upgraded under a running agent stores new output under the old engine's keys. Plan 2 should restart the agent with the helper, or the job should compare.

## Checked and found sound

1. **Unarmed box.**
   - `serveImageLocal` returns at once when `e.images` is nil (`imageserve.go:68-71`), as does `retainImageKeys`.
   - `armEdgeImageResize` returns before touching the socket or the keys (`imagearm.go:61`).
   - All new JSON fields are `omitempty`, and `image_keys` joins the fingerprints only when set (`registry.go:4287`, `snapshotWhenSetCols`).
   - The differences an unarmed box does show are all in the plan (gap 1, Task 10 and 11 Built): the `/.carlos/img/` exclusion in both asset catches, the source-path judging in `edgeRulesAdmit`, `guardServed` and `rateAdmit`, and the app's own `Carlos-Image` being stripped.
   - `guardServed` matches the two blocks it replaced, in `ServeHTTP` and `serveDemoTraffic`. `runFlightFill` matches the old `leadAssetFill` body, except that the fill context is cancelled before the answer rather than after, which nothing depends on.

2. **Keys.**
   - The status door exposes kids only (`apiassets.go:209-212`).
   - The CLI never wraps a key parse error (`images_cli.go:297`).
   - Edge log lines carry the kid and the opener's error only (`imagekeys.go:104-113`).
   - Nothing reaches the edges file (`assetpolicy.go`, `Publish`).
   - Purge sweeps the app prefix, so `image-keys.json` goes with the app (`trash.go`, `purgeSweep`).
   - Upsert keeps the row's keys for the same tenant and replaces them for a new one.
   - Every `WriteRecord` create outside the host-claim paths is followed by a key convergence (`hostsused.go:867`, `domainattach.go:339`, `lifetimes_create.go:520-547`, `lifetimes_recovery.go:228`).
   - Every move write is a CAS on the etag it read.

3. **Gates.** The hook sits after the HA forward, the import gate, plan-disabled, edge rules, the guard, the hop fill and the password gate, and before hold and upgrade (`edge.go:3044`). The plan throttle runs inside it and the instance rate limit on the source fill. `localAssetCatch` excludes the prefix, so a hop fill for an image path falls through to the handler. On a path-mapped host the handler only ever fetches the front app's own declared folders from the front app.

4. **Arming.**
   - It runs on the `OnServing` goroutine, last, and each try is preceded by a stopping check.
   - The handoff closure only starts the drain goroutine, with no I/O under `handoffMu`.
   - A missing socket is not retried (`fs.ErrNotExist` passes through `net.OpError`).
   - A bad secrets key leaves images off before any dial.
   - `EnableImageResize` refuses an incomplete config without spending the one arming.

5. **Meters.**
   - One `RecordImageTransform` per job that a worker took; none for a refused dial, a worker gone before reading, a source expired in the queue, or a hit (`imageserve.go:234-240`).
   - The owner comes from the route.
   - Both meters are skipped in `PriceAccount` and written only when non-zero.
   - No other consumer of the meter map prices or validates by name.

6. **CLI.**
   - Printed text matches IMG-12 to 15, 18 to 25 and 42 to 54.
   - A partial change exits 1 and names `images key`, never a second rotation.
   - `created` and `complete` agree with the door (`apiimages.go:455-464`).
   - A 404 names all three causes.
   - A signed URL asks no console.
   - The printed URL re-parses with an empty `RawPath`, so the edge accepts it.

7. **Merge of main.** The 75 merged commits add no proxy arm without a response modifier, no path-judging gate outside the three shared ones, and no record creator outside the witnessed paths. `origin/main` has nothing the branch lacks.

8. **`boxResponseModifier`.** It keeps the header only for a path under the image prefix, on the forward, fleet, replica and link arms. The `-tunnel`, local and multi arms keep `responseModifier`. A current-release box strips its app's own value before the hub sees it.

**Not read in depth:** the option, signature, key-door and admission code already reviewed per task, beyond where the above meets it. `deploy.go`'s wiring was read only for `deployImageSizes`.

## Verdict

**READY AFTER FIXES**
