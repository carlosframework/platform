## P1

1. **The root-read census will fail.**
   **Evidence:** `deploy.go:172–175,518–519`, `internal/provision/testdata/plan14-root-reads-deploy-version-1937.tsv:9`, `internal/provision/plan14_root_reads_test.go:668–679,709–713`.
   **Scenario:** The recorded `runDeploy` digest starts `1a377666`, with `Stat@8748`. I independently calculated `bc775962` and `Stat@8814` at this commit. The branch contains no census overlay. Both the changed unit and the root package envelope will fail the gate.
   **Fix:** Generate the census proposal against the corrected branch, obtain independent approval and record the verdict on #280.
   **Invariant:** Every change to root-binary source must have a reviewed census entry.

2. **A rollout can become final while a targeted instance remains unobserved.**
   **Evidence:** `rollout_status.go:122,323–325,367–374`, `rollout_status_test.go:91`, `deploywatch.go:374–379,515–516`.
   **Scenario:** One instance reports a settled failure. Another has no report because its box snapshot could not be read. Status returns `failed`, `final: true`, exit 5. The deploy watch would keep waiting. When the missing report arrives showing installation in progress, status changes to `running` without another promotion. The new test explicitly requires the premature final answer.
   **Fix:** Give outstanding observations precedence over a settled failure when determining finality. Preserve the observed failure in the instance details. Reverse the expectation at line 91 and add an incomplete-join case.
   **Invariant:** Finality requires the whole targeted rollout to have settled.

## P2

3. **A known console read failure becomes an ordinary retry outcome.**
   **Evidence:** `deploywatch.go:104–112,515–516`, `internal/console/apiinstances.go:1487–1492`, `rollout_status.go:223–237,323–325,371–372`.
   **Scenario:** The console explicitly reports `rollout_incomplete: true` and a targeted instance has no report. Status ignores that signal and returns `unknown`, exit 3, claiming the box has yet to report. The console may simply have failed to read its report.
   **Fix:** Return a descriptive exit-1 error when an incomplete join leaves a targeted instance without usable evidence. Keep `unknown` for an absent report after a complete read.
   **Invariant:** A failed observation is distinguishable from an observed rollout outcome.

4. **An invalid host/channel combination can exit 4.**
   **Evidence:** `deploy.go:1547–1566`, `rollout_status.go:251–260`, `rollout_status_test.go:164–165`.
   **Scenario:** Host `a` follows `beta`. Ask for a previously shipped `v1` on `stable`, which currently serves `v2`, explicitly selecting `--host a`. The command returns `not_current` before checking that the host follows another channel. The same query for `v2` correctly exits 1.
   **Fix:** Validate the selected host and nonempty target set before deciding `not_current`. Test both current and older builds against invalid selections.
   **Invariant:** Target validity is independent of the requested build's promotion history.

5. **`--json` does not guarantee one stdout line.**
   **Evidence:** `rollout_status.go:154–165,175–177`, `services.go:345–348`, `apimode.go:249–286`, `deploy.go:175`, `commands.go:147`, `main.go:49–54`, `update.go:157–158`.
   **Scenario:** Successful rollout status always emits indented, multiline JSON. Interactive login can print to stdout before status redirects it. A successful interactive `deploy --json` can also receive the daily update hint on stdout after the deferred restoration.
   **Fix:** Use a compact encoder for status, redirect before resolving the session, and suppress or redirect the update hint specifically for JSON deploys. Preserve ordinary deploy output.
   **Invariant:** Machine-readable stdout contains exactly one JSON line on success.

6. **`follow` can identify a different account.**
   **Evidence:** `deploy_announce.go:156–171`, `internal/console/resolve.go:10–27`, `internal/console/apicli.go:333–365`, `rollout_status_test.go:305–314`.
   **Scenario:** A deploy succeeds using `--account Team`, but the subsequent memberships request fails. The generated command falls back to `--account Team`. Another signed-in user can have a different account named Team containing the same app. The command can then report on that other account.
   **Fix:** Obtain and retain the canonical account sqid, ideally from the authenticated operation itself. If it cannot be established, omit the unsafe follow command and explain why. Test the failed-lookup case.
   **Invariant:** A transferable follow command must preserve the deployed tenant's identity.

7. **`follow` can carry a build spelling the console did not promote.**
   **Evidence:** `deploy_version.go:40–47`, `internal/console/apicli.go:1054–1057,2384,2808`, `deploy.go:511–519`, `deploy_announce.go:86,144–149`.
   **Scenario:** `--version ' v2 '` is accepted and trimmed to `v2` by both console operations. The JSON and follow command retain the whitespace. Status compares the literal argument against `v2` and subsequently requests an invalid release name.
   **Fix:** Use the canonical version returned by ship for the new announcement and follow command. Add a whitespace regression case.
   **Invariant:** The reported build identity must match the promoted release.

8. **The CLI documentation makes several false promises.**
   **Evidence:** `docs/site/cli.md:725,739,752`, `internal/domains/sqid.go:15,60–69`, `rollout_status.go:82–102,224–254`, `internal/rollout/status_test.go:47–64`.
   **Scenario:** The example's `--account-id a1b2c3` is rejected because sqids contain no digits. Status makes at least two console requests, sometimes three. Several advertised JSON fields are omitted when empty. An asleep instance counted as successful can subsequently fail its first wake without another promotion.
   **Fix:** Use a valid example sqid such as `bab`, describe a single snapshot rather than one console request, document optional fields and define `final` as completion under the deploy watch's rules at observation time.
   **Invariant:** Published examples and the status contract must match executable behaviour.

9. **The new tests bypass the stdout behaviour they claim to protect.**
   **Evidence:** `rollout_status_test.go:198–218,225–228,259–285`, `deploy_announce.go:71–77`.
   **Scenario:** Removing `announce.begin()` from `runDeploy` would leave `TestDeployAnnounce` passing because it assigns `d.out` directly. The status shape test accepts multiline JSON. The follow fixture uses `ab12`, another invalid sqid, and never executes the generated command.
   **Fix:** Exercise both commands through dispatch against a fake console, capture actual stdout and stderr separately, assert the exit code and exact line count, and replay the generated follow arguments using valid account identities. Include proposed, held and no-instance cases.
   **Invariant:** Regression tests must exercise the production output and argument-resolution paths.

## P3

None.

The unflagged proposed, held and no-instance paths retain their existing messages and control flow. The `pendingReason` extraction preserves timeout text. The deploy documentation section is whole again.

I reviewed `origin/main...fe64d8434635028b1c093c94362e22cb78a13284` without editing files or running full suites. `git diff --check` passed. The amadan CI status request was rejected by the approval mechanism, so the census finding is based on direct source and digest verification.

**NOT READY**