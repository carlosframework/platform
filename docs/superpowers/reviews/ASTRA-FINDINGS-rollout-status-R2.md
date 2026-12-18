## Round 1 findings

| Finding | Status |
|---|---|
| Astra P1-1 — Root-read census | Deferred to its separate gate, as instructed. |
| Astra P1-2 — Premature finality | **Partly resolved.** Missing reports now take precedence over failure, but declined reports on incomplete reads still escape that rule. |
| Astra P2-3 — Incomplete console read | **Resolved** for missing reports, using the agreed `unknown` outcome and `watchPendingUnread`. |
| Astra P2-4 — Invalid host/channel selection | **Resolved.** Target validation precedes `not_current`. |
| Astra P2-5 — One-line JSON | **Partly resolved.** Normal results, login and update hints are fixed. Help still exits successfully without JSON. |
| Astra P2-6 — Account identity | **Partly resolved.** Failed lookups omit `follow`, but a later lookup can resolve a different account. |
| Astra P2-7 — Canonical build version | **Resolved.** Promotion, announcement and watch use the ship response. |
| Astra P2-8 — Documentation | **Resolved** for the original example, request count, optional fields and sleeping-instance qualification. |
| Astra P2-9 — Regression coverage | **Partly resolved.** The new tests exercise the command bodies, but bypass dispatch and omit several requested assertions. |
| Fable P2-1 — Incomplete service report | **Resolved.** The incomplete-read case precedes the service fallback. |
| Fable P2-2 — Finality and non-reporting boxes | **Partly resolved.** The first-wake qualification is correct. The flag-off description remains false. |

## P1

### 1. The code-health gate will fail

**Evidence:** `deploy.go:140–589,516`, `.amadan/code-health.tsv:2162`, `internal/codehealth/scan_test.go:408–417,433–436,573–592`, `internal/codehealth/codehealth_test.go:117–131`.

**Failure scenario:** `runDeploy` contains 320 code lines. The record allows 319. I independently counted 450 physical lines, 123 comment-only lines and seven blank lines. Round 1 had 319 code lines. The canonical-version assignment added in round 2 accounts for the difference.

**Fix:** Extract a coherent responsibility from `runDeploy`, retain the canonical-version correction, and regenerate the lowered record.

**Fault family:** The code-health ratchet must bound the actual source at the reviewed tip.

### 2. A declined report can still produce a premature final failure

**Evidence:** `rollout_status.go:129,333–345,383–390`, `deploywatch.go:201–203,374–379,422–425,486–516`, `internal/rolloutwords/words.go:158–164`, `internal/console/apiinstances.go:1230–1248,1487–1492`.

**Failure scenario:** One targeted host reports a settled failure. Another has `Unavailable: "generations-off"` and the console returns `rollout_incomplete: true`.

The second report is non-nil, so it bypasses the incomplete-read check. `follows` rejects it, making that host `untracked`. The summary returns `failed`, `final: true`, exit 5.

The deploy watch rejects the same report but keeps the host undecided because the join was incomplete. It continues waiting. A subsequent complete read can change the answer without another promotion.

**Fix:** For otherwise reportable instances, handle `incomplete && !follows(r)` before the declined-report fallback. Return `instanceUnreported` with `watchPendingUnread`. Test a declined report alone and beside a settled failure.

**Fault family:** Whole-rollout finality requires every potentially outstanding observation to have settled. This is the second round in this family. I recommend enforcing the observation rule in one shared helper with a guard test, as AGENTS.md stopping rule 2 specifies.

## P2

### 3. A permanently untracked target can be hidden behind exit 5

**Evidence:** `rollout_status.go:326–332,342–344,387–390`, `rollout_status_test.go:98`, `deploywatch.go:247–254,374–379`, `docs/site/cli.md:746,750,756`.

**Failure scenario:** One instance fails and another requires a URL check. Status declares the entire rollout over, although it cannot establish that the second target finished. The new test explicitly requires that answer. The deploy watch would still require the URL result.

**Fix:** Give `untracked` precedence over a settled failure when the remaining target cannot be observed. Preserve the observed failure in the instance rows. Reverse the expectation at line 98.

**Fault family:** An unavailable observation must remain distinguishable from a completed rollout outcome.

### 4. Account resolution is still separated from the operation it identifies

**Evidence:** `deploy.go:512–521`, `deploy_announce.go:143–148,164–182`, `apimode.go:472–496`, `internal/console/apicli.go:333–365`, `internal/console/apiplatformcustomers.go:988–998`.

**Failure scenario:** A user deploys with an account name. Between promotion and the membership lookup, account renames or membership changes cause that name to identify another account. The generated `--account-id` then points at the other tenant. A previously memoized membership list can produce the inverse discrepancy.

**Fix:** Establish the canonical sqid before shipping and use the exact account for the subsequent operations and `follow`. Alternatively, obtain the sqid from the authenticated operation itself. Omit `follow` if identity cannot be established.

**Fault family:** The transferable command must preserve the identity of the tenant that received the promotion.

### 5. JSON help paths return success with empty stdout

**Evidence:** `deploy.go:141,173–176`, `rollout_status.go:145–155`, `internal/cliflag/cliflag.go:52–58`, Go standard library `flag/flag.go:1153–1169`.

**Failure scenario:** Both `carlos deploy --json --help` and `carlos rollout status --json --help` exit 0 with usage on stderr and no JSON line. Both paths finish before JSON output handling begins.

**Fix:** Give the combined JSON/help invocation an explicit contract. Under the brief's unconditional exit-0 rule, reject the combination with exit 2 or return a single JSON help response. Test both commands through dispatch.

**Fault family:** A successful JSON invocation must provide exactly one machine-readable stdout record.

### 6. The documentation still misclassifies boxes with reporting switched off

**Evidence:** `docs/site/cli.md:748–750`, `internal/console/apiinstances.go:254–258`, `internal/console/rolloutjoin_test.go:165–173`, `rollout_status.go:336–344`.

**Failure scenario:** A normal instance on a box with `CARLOS_SWAP` off has no rollout report. The code returns `unknown`, exit 3. The documentation promises `untracked`, exit 1. An explicit decline such as `generations-off` follows a different path.

**Fix:** Document absent reports under `unknown`, including boxes with reporting switched off. Reserve the corresponding `untracked` example for an explicit decline.

**Fault family:** The published state and exit-code contract must match the console's wire representation.

### 7. The round-trip tests still miss production output and watch regressions

**Evidence:** `rollout_status_test.go:253–254,374–435,439–460`, `apimode_test.go:33–44`, `main.go:48–54`, `deploy_test.go:808–834`.

**Failure scenario:** Restoring stdout before the update hint would leave these tests passing. So would accidentally skipping the watch in the integration test named `watched`, since it only asserts the promotion result. The fake console always answers `held: false`, and the tests never capture stderr independently.

**Fix:** Exercise dispatch with separately captured stdout and stderr. Assert the post-promotion instance-list request for watched deploys and its absence for `--no-wait`, held, proposed and no-instance deploys. Add a held response to the fake console and verify the actual process exit codes.

**Fault family:** Regression tests must fail when the production behaviour they claim to protect is broken.

## P3

### 8. The new channel flag omits its established short alias

**Evidence:** `rollout_status.go:147`, `flags.go:70–75`, `internal/cliflag/cliflag.go:22–28`, `deploy.go:150`.

**Failure scenario:** `carlos rollout status -a shop -c stable` rejects `-c`, although deploy and the shared channel registrar accept it.

**Fix:** Register the flag through `channelFlag` and refresh the help golden.

**Fault family:** Shared CLI flags should retain their established spellings.

## Verification

I reviewed `origin/main...b28fb786b3f4532bdd4a5f7062f67bbacb6ee014`. The unflagged proposed, held and no-instance messages and the extracted timeout messages retain their previous wording. The deploy documentation section is whole again.

Changed Go files pass `gofmt -l`. `git diff --check` reports trailing spaces only in the committed round 1 findings document.

No files were edited and no test suites were run. Automatic approval rejected the machine-status checks and the amadan CI status request. The code-health finding is independently verified from source.

**NOT READY**