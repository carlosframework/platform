## Round 3 findings

| Finding | Status |
|---|---|
| P1-1 — Wrong app selection | **Resolved.** Both flags use main’s account resolution again (`deploy.go:350`). |
| P2-2 — Update-hint regression | **Resolved.** The new test exercises dispatch and verifies the update lookup (`rollout_status_test.go:504–520`). |
| P2-3 — Account identity across reads | **Not resolved.** Explicitly declined and outside this round’s cut. |
| P2-4 — Unflagged version handling | **Resolved.** Promotion and watching retain the typed version (`deploy.go:625,691`, `deploy_announce.go:85,94`). |
| P2-5 — Padded channel | **Resolved by the cut.** JSON carries the trimmed channel and target selection retains main’s behaviour. |
| P2-6 — Meaning of `final` | **Partly resolved.** The untracked exception is documented, but the revised guarantee remains too strong. |

## P1

None.

## P2

### 1. The documentation promises a rollout that may not exist

**Evidence** — `docs/site/cli.md:515`, `deploy_announce.go:104–115`, `rollout_status.go:265–268,322–325`, `rollout_status_test.go:460`.

**Failure scenario** — A script receives `promoted` for a channel without instances. Following the documented instructions returns exit 1 because there is no rollout. A static deployment likewise returns `untracked`.

**Fix** — Qualify the instructions to cover channels with trackable instances. Explicitly require the script to select the same console and account.

**Fault family** — The JSON handoff must describe what the receiving command can establish.

### 2. `final` does not guarantee an unchanged answer

**Evidence** — `docs/site/cli.md:760`, `rollout_status.go:128–130,326–333`, `rollout_status_test.go:107,141–149`.

**Failure scenario** — A complete read with `generations-off` returns `untracked`, `final: true`. A subsequent incomplete read of the same report returns `unknown`, `final: false`, without anyone intervening.

**Fix** — Define `final` as recommending that the caller stop polling for this rollout. Remove the guarantee that another read cannot change the answer. Preserve the agreed precedence.

**Fault family** — Documented finality must match observable status transitions.

### 3. The revised integration test can silently skip the JSON handoff

**Evidence** — `rollout_status_test.go:456–460,471–495`.

**Failure scenario** — If the deploy JSON accidentally omits `channel`, every case passes the result and build assertions, then returns at line 487. Neither status invocation runs. The test also accepts an incorrect channel for the no-instance case.

**Fix** — Give every case an expected channel and assert it alongside `app`, `build` and `result`. Decide whether to run status from the fixture’s expected behaviour.

**Fault family** — Integration tests must detect broken machine-readable deployment identity.

## P3

None.

## Verification

Reviewed `28c33da644be8424010484141985c6bcb7c53745` against round 3 and the merged `origin/main`. The extracted deployment messages and timeout reasons retain their previous text. The account-resolution helper and generated `follow` field are gone. The merged `runDeploy` has 303 code lines, matching the ratchet.

`gofmt -l` and `git diff --check` passed. No files were edited or test suites run. CI remains unverified because sandboxed DNS failed and automatic approval rejected the amadan status request.

**READY AFTER FIXES**