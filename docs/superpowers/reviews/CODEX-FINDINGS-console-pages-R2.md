# Console pages review — round 2

Reviewed HEAD `a861053a2cb83a027051eb7b4b47ff46f7b9a480` against `04560bc32` and the round-one findings.

**2 P1, 6 P2, no P3 findings.**

## P1

### 1. The Releases test still fails

`internal/console/releasesview_test.go:101–106,133–135`, `internal/console/pendingflow_test.go:47–55`, `internal/console/releasesnow.go:154–161`.

`TestReleasesTabMarksLiveBeforeAndProposed` requires “Live now” for v2. Its fixture creates a pipeline and channel but no route. Consequently `markLive(nil, …)` returns “Live”.

The assertion contradicts the new behaviour and the explicit no-copies expectation in `appstate_test.go:369`.

**Fix:** Expect the neutral “Live” lamp in this fixture. Add a separate rendered-page case with a reporting copy serving v2.

**Fault family:** Executable tests must agree with the rendered component contract. Repeats R1 #1.

### 2. Installed versions can still receive false production confirmation

`internal/console/view.go:424–432`, `internal/console/appstate.go:58–63,184–200`, `internal/console/releasesnow.go:154–161`.

Two paths remain.

- **Systemd:** `servingVersion` trusts `Version` for `BackingUnit`. An ordinary unit's failed restart is logged and returns success in `internal/host/rootrestart.go:606–610`. The adoption pass can consequently stamp the new version at `internal/release/adopt.go:2243` while the old process continues reporting.
- **Hibernation:** The tally treats an unsampled hibernating instance as asleep even when the sweep timed out. Its installed version then qualifies for “Live now”. Moreover, the real wake planner can boot the previous good build or refuse the wake entirely (`internal/rollout/wakeplan.go:81–83,90–106`).

An operator can therefore receive green confirmation of v2 while visitors still receive v1.

**Fix:** Require affirmative serving evidence for the live assertion. Treat a missing sweep as unknown before inferring sleep. Keep installed versions separate from verified wake selections, and remove the unconditional ordinary-unit fallback.

**Fault family:** A running-version assertion requires evidence of the generation actually serving each counted copy. Repeats R1 #2.

## P2

### 3. Static sites can still receive an incorrect “Live now” lamp

`internal/console/appstate.go:55–63,175–176`, `internal/edge/static.go:50–53`, `internal/edge/static_refresh.go:61–88,191–193`.

The brief's premise that static requests always resolve the current pointer is incorrect. The edge caches its tree and continues serving the previous version when a refresh fails or takes too long.

A failed v2 extraction leaves v1 online while Releases marks v2 live.

**Fix:** Keep the neutral channel-selection lamp until actual serving evidence is available. Update `appstate_test.go:365` accordingly.

**Fault family:** Channel selection and observed adoption are separate facts. Repeats R1 #6 and #11.

### 4. A metrics timeout hides confirmed replica failures

`internal/console/applist.go:165–169,184–193`, `internal/console/appstate.go:151–165`.

The independent hub read now survives a metrics timeout. However, `judge` subsequently deletes every copy problem whenever `swept` is false, including failures established by the hub.

An app with two confirmed-down replicas and an installed route version can retain a green “Deployed” row without an attention item.

**Fix:** Preserve authoritative hub failures and explicit box failures. Suppress only failures inferred from an unavailable sweep.

**Fault family:** Hub evidence remains authoritative independently of metrics availability. Repeats R1 #4.

### 5. The first-deployment heading bypasses the corrected serving checks

`internal/console/deployjourney.go:115–145`, `internal/console/templates/appnav.html:2`, `internal/console/deploymentstatus.go:42–60`.

For a recent first deployment, `observe` still accepts the installed version and the legacy deployment verdict. Its “It’s live” heading replaces the heading calculated from the corrected tally.

A ready instance with v1 installed, a reporting process and no known serving version can receive an affirmative version announcement.

**Fix:** Require the same affirmative adoption evidence before selecting the journey's live stage.

**Fault family:** Every visible version assertion must use the same serving evidence. Repeats R1 #2.

### 6. The approval card still calls a selected version “Live now”

`internal/console/pipelinepage.go:89–96`, `internal/console/templates/pending.html:6–11`.

`LiveVersion` is populated directly from the channel pointer. A pending v3 proposal therefore describes v2 as live even when v2 is held and every copy still serves v1. The Versions panel can simultaneously show the corrected neutral lamp.

**Fix:** Derive the card's live value from verified adoption, or distinguish the currently selected channel version from the serving version.

**Fault family:** Approval decisions must distinguish selected and serving builds. Repeats R1 #11.

### 7. Failed reads can still produce “Live is up to date”

`internal/console/releasesnow.go:113–117,140–145`, `internal/console/view.go:952–955,1225–1244`, `internal/console/appstate.go:356–367`.

A failed channel listing becomes an error row named `(all)`, so looking up individual channel errors misses it. Separately, a failed newest-manifest read leaves `ReleasesListed` true and sorts the unreadable build behind builds with known timestamps.

For a gated, one-channel app, an unreadable newer release can therefore disappear from the readiness calculation while the heading certifies the current release.

**Fix:** Carry explicit channel-list and candidate-read completeness into `fillReleases`. Suppress the affirmative heading whenever those prerequisite reads fail.

**Fault family:** An affirmative release verdict requires complete evidence. Repeats R1 #11.

### 8. Workers remain clickable on other app pages

`internal/console/templates/app_instances.html:85`, `internal/console/templates/app_instance.html:7`, `internal/console/view.go:900–903`, `internal/console/templates/app_releases.html:146`.

Overview and the apps list now exclude worker addresses correctly. Running and instance detail still render external links for sidecars. A worker following a canary can also enter its address list.

These links lead to synthetic `.sidecar.internal` names that cannot resolve.

**Fix:** Apply the routability check to external links throughout these views, retaining internal navigation to the worker's details.

**Fault family:** A process identity is not evidence of a public address. Repeats R1 #12.

## Other checks

The toolbar assertion, completion-time deadline handling, independent reads, replica version counting, partial-copy wording, pending-action permissions, promotion ordering, responsive heading markup, canary labels and CSS cleanup check out by inspection. The email-link CSP restores the default restriction, and the themed claim test covers both footer states.

The serving-evidence fault family has now produced findings in two consecutive rounds. Under the repository's stopping rule, I recommend centralising the invariant and adding guard tests across all affected page presentations before further fixes.

No files were edited. I did not run Go tests given the machine load. The P1 test failure is established from the committed fixture, rendering path and assertion.

**NOT READY**
