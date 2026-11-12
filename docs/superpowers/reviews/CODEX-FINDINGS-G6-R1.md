Reviewed `design-g6` at `b5f825d9be1ba057d32120f5bb67283418c73492`, round 1. Litestream references below are to `github.com/benbjohnson/litestream@v0.5.14`.

**G6-1.1 — P1 — Write fence §3.1: pending excludes uncaptured SQLite writes**

- **Claim:** `DB.Pos().TXID > synced` identifies locally committed transactions absent from storage.
- **Evidence:** Litestream `db.go:559-587` reads the latest local LTX position, not SQLite’s committed WAL position. WAL capture happens separately (`db.go:1165-1207`). If capture stalls or fails while the app keeps writing, local and replica TXIDs can remain equal. `Replica.Sync` can then record successful no-op syncs (`replica.go:157-179`). The fence never trips.
- **Fix:** Include WAL-capture health and unrepresented commits in the fence’s invariant. Treat inability to establish capture progress conservatively. Add a witness where SQLite continues committing while local capture is blocked or failing.

**G6-1.2 — P1 — Write fence §§3.1, 4–5: sync completion does not establish the 35-second loss bound**

- **Claim:** Every unsynced commit occurred after `LastSuccessfulSyncAt()`.
- **Evidence:** Litestream captures `dpos` before uploading (`replica.go:157-175`) and timestamps success afterward (`replica.go:179`, `db.go:618-621`). A sync can capture its target at t=0, finish at t=29, and reset the fence while writes acknowledged since t=1 remain pending. If the next upload hangs, fencing around t=60–65 can lose writes almost a minute old.
- **Fix:** Base the loss bound on the capture boundary covered by confirmed replication, or on the oldest outstanding write, rather than upload completion. Test a successful slow upload followed by a hung upload while writes continue. Update the bound and exit assertions consistently.

**G6-1.3 — P1 — Write fence §§2–3, 5: a hung upload can prevent release and owed-marker creation**

- **Claim:** Latching the fence reuses existing paths to release unclean and retry the marker.
- **Evidence:** `internal/lease/release.go:233-252` calls `db.SyncAndWait` before closing the store. Litestream’s `Replica.Sync` takes an unconditional mutex (`replica.go:134-136`); a final sync waits behind an already-hung background upload despite its context deadline. The client timeout is 24 hours (`s3/replica_client.go:365-366`). Renewal cancellation does not cancel the independently owned Litestream background work. No marker is attempted until finalization completes (`internal/lease/release.go:279-285`).
- **Fix:** Specify how fence shutdown cancels and joins outstanding replication before attempting the unclean marker, preserving the rule that uploads cannot follow release. Extend the hung-sync test through finalization, marker failure, owed retry and recovery—not just the error latch.

**G6-1.4 — P1 — Write fence §3.2: incarnation identity does not prevent duplicate stops**

- **Claim:** The watcher may call `beginStopLocked` whenever the entry is still the same incarnation.
- **Evidence:** A request can start stopping that same entry first (`internal/activator/haleaseloss.go:103-110`). `beginStopLocked` has no state guard: it replaces `e.stopped` and launches another stop goroutine (`internal/activator/activator.go:3453-3467`). Both callers can therefore stop and finalize the same entry concurrently. Also, normal renewal shutdown does not close `Lost()` (`internal/lease/health.go:301-311`), so a watcher waiting only on loss survives ordinary hibernation.
- **Fix:** Under `a.mu`, verify entry and replica identity and start a stop only from `actAwake`; latch loss without restarting an existing stop. Cancel the watcher on lifecycle completion. Add request-versus-watcher, intentional-stop-versus-loss, and clean-hibernation tests.

**G6-1.5 — P1 — Write fence §§3.2, 5: starting a graceful stop does not stop acknowledgements at the fence**

- **Claim:** The watcher stops every writer promptly enough that all lost acknowledgements precede the fence line.
- **Evidence:** `beginStopLocked` deliberately leaves in-flight requests to the graceful drain (`internal/activator/activator.go:3422-3428`). Shutdown can wait for respawn, sidecar starts and generation operations before stopping the main process (`:4803-4875`), then run a five-second next-due probe and a twenty-second process stop (`:4936-4960`). Existing requests and background writers can continue committing after the fence line.
- **Fix:** Define and enforce the cessation boundary for admitted requests and background writers. Either make fence shutdown satisfy the stated acknowledgement bound or explicitly include the stopping interval in the guarantee. Test an in-flight write and a worker that continues writing during graceful shutdown.

**G6-1.6 — P1 — Capacity §6: the resize does not select the new launch template**

- **Claim:** Changing `instance_type` and `box_count` together launches a medium, and subsequent replacements use that template.
- **Evidence:** The template takes `var.instance_type` (`infra/modules/region-host/group.tf:196`), but the ASG separately pins `var.group_launch_template_version` (`:252-255`). Step 1 leaves that pin unchanged, so scale-out launches another small. After correcting the pin, step 0’s old provider observation no longer matches; preflight checks the exact template (`internal/grouproll/engine.go:854-856,927-932`).
- **Fix:** Create the medium template, explicitly pin its numeric version before or with scale-out, and obtain the matching provider observation before `replace`. Record the actual apply counts and verify each launched member’s type.

**G6-1.7 — P1 — Capacity §6 rollback: reducing `box_count` bypasses the drain**

- **Claim:** Before step 3, rollback reverts `box_count` to two and then removes the medium member.
- **Evidence:** The module sets desired capacity directly from `box_count` (`infra/modules/region-host/group.tf:241-243`), so that apply initiates scale-in before the selected member is drained. Afterward, `remove` refuses because it must leave two members (`internal/grouproll/depart.go:120-122`).
- **Fix:** Keep the group at three while restoring the intended template pin and matching observation. Drain and remove the selected medium through the verb, then set `box_count = 2` with no instance change.

**G6-1.8 — P1 — Pool path §3.1: app creation bypasses the human-only enable boundary**

- **Claim:** Adding the manifest write to `handleAPICreateApp` is equivalent to the enable door’s create.
- **Evidence:** App creation admits account-scoped Publish service credentials (`internal/console/routedecls.go:489`, `apicli.go:416-429`). Manifest enable explicitly excludes every service role (`routedecls.go:612`) and calls `apiPerson` (`apiinstances.go:3486-3488`). The reason is that enabling instances grants standing creation policy (`apicli.go:337-343`). An account allowlist does not preserve this principal boundary.
- **Fix:** Require a human principal for the HA option before any write, retaining ordinary service app creation. Test that an allowlisted account’s Publish credential cannot create the HA manifest.

**G6-1.9 — P1 — Pool path §3.1 step 4: retry cannot distinguish partial creation from an existing app**

- **Claim:** “App exists, no manifest” identifies an interrupted HA create that a retry may complete.
- **Evidence:** Ordinary app creation does not create an instances manifest; enable creates it later (`internal/console/apiinstances.go:3573-3576`). Existing app names currently return `claimTaken` (`internal/console/server.go:5337-5343`). The proposed exception therefore also accepts an unrelated existing app, potentially with a different region, placement or existing routes. This exposes the existing-app HA conversion that §3.3 excludes.
- **Fix:** Persist HA creation intent tied to the app lifetime and exact requested region/pool. Resume only that operation; refuse unrelated existing apps. Serialize completion against enable and instance creation, and test concurrent plain enable, changed-region retries and lost success responses.

**G6-1.10 — P2 — Capacity §§3, 5: the advertised promote margin does not fit two large instances**

- **Claim:** A medium carries two large instances plus the canaries and leaves room for promote overlap.
- **Evidence:** The card allocates 2,840 MiB usable and 300 MiB to canaries. Two large instances plus one overlapping large generation require `300 + 3 × 1024 = 3372 MiB`. Large is 1,024 MiB (`internal/cgroup/sizes.go:20`), and generation memory limits are applied separately (`internal/instancectl/gen.go:75-80`).
- **Fix:** Include the maximum permitted simultaneous overlap in the sizing formula and admission envelope. Qualify the two-large recommendation or choose capacity that supports its promised overlap. Exercise that complete workload in the capacity witness.

**G6-1.11 — P2 — Pool path §§4–5: the draft promises exceed the supported behavior**

- **Claim:** The app runs on two servers; releases and maintenance do not interrupt it; losing storage stops it within about thirty seconds.
- **Evidence:** RHA §7.2 assigns execution to one lease holder. Planned handover still returns 503 for several request classes and closes some connections (`docs/region-ha-runbook.md:149-158`). The proposed fence intentionally does not trip for an idle instance with no pending writes (write-fence §3.1).
- **Fix:** Before copy review, state that another member can take over, preserve the documented handover exceptions, and qualify the storage-outage timing with the pending-write condition. This is factual scope, not wording style.

**G6-1.12 — P2 — Pool path §3.1: the API route is incorrect**

- **Claim:** `handleAPICreateApp` serves `POST /api/cli/apps/{account}`.
- **Evidence:** Its registered route is `POST /api/cli/apps/{account}/new` (`internal/console/routedecls.go:489`).
- **Fix:** Correct the endpoint and target the registered route in the forged-request and retry tests.

Verdict: NOT READY