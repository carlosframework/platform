1. **P1 — An active console can cause a legacy app-owned directory to be certified exclusive.** Spec §3 and §4 step 5.

   **Evidence:** [consolefleet.go:189](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/internal/host/consolefleet.go:189) checks claims on disk, then skips the directory check for active/activating/reloading/deactivating consoles. [converge.go:307](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/internal/caps/converge.go:307) changes capability files before reloading or restarting their units.

   **Failure scenario:** A legacy app owns `/run/carlos-console`; the console is already running and has received its drop-in without restarting. Root initially refuses exclusivity. A subsequent capability change removes the app’s claim, but the pass crashes before reload/restart. On the next pass, the console step sees no on-disk claimant and an active console, and publishes `exclusive: true`. The legacy app still owns the directory and can chmod it to 0755 and bind `fleet.sock`, satisfying the specified edge checks and receiving fleet tokens.

   **Fix:** Before granting exclusivity, establish that any existing directory belongs to the console’s effective service identity; refuse unverifiable ownership. Cover the removed-claim/live-directory case explicitly. Checking loaded claims alone is insufficient once a daemon-reload has removed the property while the old process remains alive.

   **Fault family:** Live socket ownership must follow the console’s identity, not merely the absence of an on-disk claim.

2. **P2 — The reload marker does not invalidate an existing affirmative record.** Spec §4 steps 2–5; brief check 1.

   **Evidence:** [consolefleet.go:161](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/internal/host/consolefleet.go:161) writes the marker and edits the drop-in without updating `status.json`. Persistence happens only after `run()` returns, at [consolefleet.go:308](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/internal/host/consolefleet.go:308); persistence errors only log at line 219.

   **Failure scenario:** Start with a published `exclusive: true` record and a drop-in needing repair. A crash after writing the replacement but before reload or persistence leaves the old affirmative record alongside `reload-pending`. A reload failure followed by a status-write failure has the same result. The specified edge reader checks the record, not the marker. Thus the marker ensures retry, but does not establish the requested publication invariant.

   **Fix:** Durably invalidate the affirmative record before changing the drop-in, aborting the change if invalidation fails. Publish true only after successful reload, marker removal and exclusivity checks. Add crash-boundary tests beginning with an existing true record.

   **Fault family:** Published authorization must not survive an incomplete configuration transition.

3. **P2 — The production drop-in reader omits the required trust checks.** Plan Task 3.

   **Evidence:** [consolefleet.go:244](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/internal/host/consolefleet.go:244) uses `os.ReadFile`; Task 3 requires `rootstate.OpenTrustedFile`.

   **Failure scenario:** A symlink or writable/non-root-owned drop-in containing the expected bytes is accepted as unchanged. The step neither rejects its provenance nor replaces it with the promised root-owned file.

   **Fix:** Use `rootstate.OpenTrustedFile`, read through that descriptor and close it. Preserve the absent-file handling; add rejection cases for symlinks and unsafe ownership/modes.

   **Fault family:** Root’s configuration reads must validate filesystem authority, not just pathname and contents.

The call placement satisfies full/config-only inclusion and restart-only exclusion. I found no missing-unit exit-status issue: upstream systemd’s `show` returns success for the not-found property response; explicit `-p` also includes empty properties. [systemd show implementation](https://github.com/systemd/systemd/blob/v257/src/systemctl/systemctl-show.c#L2030-L2067), [property selection](https://github.com/systemd/systemd/blob/v257/src/systemctl/systemctl.c#L590-L610).

Review was static against the requested commit. No files edited, subagents spawned, or test suites run.

**NOT READY**