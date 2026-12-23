# Console pages review — round 3

**3 P1, 3 P2, no P3 findings.** Reviewed `9b4a5bd3c` against `a861053a2` and the round-two findings.

## P1

### 1. A sleeping instance can still be certified live when its wake will be refused

`internal/console/appstate.go:201–205`, `internal/console/view.go:733–743`, `internal/rollout/wakeplan.go:159–166,187–188`, `internal/rollout/holdran_test.go:540–551`.

The new check accepts a sleeping instance whenever its installed and last-served versions match. The wake planner explicitly refuses that combination after a hold-mode build ran and root automatically restored the previous good build.

An operator can see “Live now” for v1 while the next visitor encounters a refused wake. The local registry view does not incorporate the rollout manager's `AttemptDown` verdict.

**Fix:** Require affirmative wake eligibility before counting a sleeper toward `serves`. Otherwise retain the sleeping state without certifying a version.

**Fault family:** Serving evidence must establish what visitors can actually receive. Repeats R2 #2.

### 2. An unreadable instance record can disappear from the live verdict

`internal/console/remoteinstances.go:616–633`, `internal/console/view.go:817–822`, `internal/console/appstate.go:61–66,95–112`.

A failed individual record read is logged and omitted. The resulting incomplete inventory is cached and returned successfully. A failed listing similarly leaves the local routes alone.

With one local copy serving v2 and another box still serving v1, losing the remote record lets the tally certify v2 from the remaining copy alone.

**Fix:** Carry record-read completeness into the app view and tally. Suppress affirmative adoption and account-wide health assertions when the inventory is incomplete.

**Fault family:** Every relevant copy must be accounted for before certifying adoption.

### 3. Running still reports the installed build as the running build

`internal/console/overview.go:328–329,393–394`, `internal/console/templates/app_instances.html:49–51,88`, `internal/console/templates/app_instance.html:31–34`.

The row now distinguishes `Version` from `Serving`, but Running still displays `Version` beneath an explicit explanation that this is what each copy reports running. Instance detail also falls back to the installed stamp as its observed version.

After a failed restart, Overview can correctly report v1 while Running reports v2 for the same process.

**Fix:** Display the verified serving version, or a dash when unavailable. Keep installed versions separately labelled wherever needed. Extend the rendered guard to Running and instance detail.

**Fault family:** An installed stamp cannot establish the running generation. Repeats R2 #2.

## P2

### 4. The expanded Channels table still says “live now” without adoption evidence

`internal/console/templates/app_releases.html:90–99`, `internal/console/view.go:768–778`, `internal/console/server_test.go:467`.

A channel with no remaining safety delay displays “live now” even when its copies still serve the preceding build. The corrected Versions lamp can simultaneously be neutral.

**Fix:** Describe the delay independently of adoption, or derive the affirmative label from the serving tally. Update the assertion that currently requires this text.

**Fault family:** Channel selection and observed adoption are separate facts.

### 5. Partial sleeping-version evidence produces a confident heading and can clear the apps list

`internal/console/appstatewords.go:330–335`, `internal/console/applist.go:176–181,239–258`, `internal/console/appstate.go:201–205`.

With two sleepers, one known to wake on v2 and another with a newly installed, unverified build, `Resting` contains only v2. The heading says the entire app is asleep on v2. The unverified sleeper also leaves `Unseen` false, allowing “Everything looks good”.

**Fix:** Require `sum(t.Resting) == t.Asleep` before naming a uniform sleeping version. Mark incomplete sleeping-version evidence as unseen.

**Fault family:** Partial evidence cannot support an app-wide assertion.

### 6. A failed pipeline read can still produce “Live is up to date”

`internal/console/appframe.go:128–134`, `internal/console/appstate.go:226–229`, `internal/console/releasesnow.go:113–116,143–144`.

A failed pipeline read falls back to the legacy ladder. For a gated single-channel app using `stable`, the fallback makes `OneChannelGated()` false and bypasses the candidate checks. A newer release can be waiting while the heading certifies the current build.

**Fix:** Require `v.PipelineErr == ""` before asserting readiness or choosing the live step for an affirmative verdict.

**Fault family:** An affirmative release verdict requires complete prerequisite reads.

## Review outcome

The corrected no-route assertion, removal of the systemd fallback, independently retained hub failures, pending-card label, channel-list error propagation and worker-link exclusions check out by inspection.

The serving-evidence family remains unresolved in this final round. I recommend withholding the affirmative version claims wherever the required evidence is unavailable, consistent with the repository's stopping rule.

No files were edited. No Go tests or builds were run.

**NOT READY**

## Resolution

Round 3 was the last. Each claim was cut back to what is known, and
`TestNoPageClaimsAnInstalledVersion` now also covers Running, the instance's
page, the Channels table and a record that does not read.

1. Sleeping copies alone never make a version "Live now" (`copyTally.serves`
   needs an awake one). The first-deploy heading still accepts them: with one
   version ever shipped there is no other to wake on.
2. `AppView.partial`: a record or listing that did not read. Nothing is then
   said of all the copies, and the apps list does not say all is well.
3. Running and the instance's page show the serving version, or a dash.
4. The Channels table says "live now" only by the same rule, else a dash.
5. `restsOn`: a sleeping version is named only when every copy sleeps on it.
   Others make the apps list's row unseen.
6. An unread pipeline counts as `blind`, and offers no "make live".

Known limit: a refused wake is not visible to the page, so a sleeping app
still reads "asleep on" the version it last served.
