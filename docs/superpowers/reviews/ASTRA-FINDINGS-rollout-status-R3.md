## Round 2 findings

| Finding | Status |
|---|---|
| P1-1 — Code-health gate | **Resolved.** `runDeploy` has 319 code lines, matching `.amadan/code-health.tsv:2162`. |
| P1-2 — Premature failure on a declined report | **Resolved.** `unseen` handles incomplete reads before declined reports. |
| P2-3 — Untracked target hidden by failure | **Resolved.** `untracked` takes precedence under #1974. |
| P2-4 — Account identity in `follow` | **Resolved.** The deploy and generated command use the same exact sqid when established. A separate app-selection regression is below. |
| P2-5 — JSON help | **Resolved by ruling.** Help is explicitly exempt. |
| P2-6 — Reporting switched off | **Resolved.** The documentation distinguishes missing reports from explicit declines. |
| P2-7 — Production output and watch coverage | **Partly resolved.** Dispatch, separate streams, exit codes and watch requests are covered. The update-hint regression remains undetected. |

## P1

### 1. Adding `--json` or `--no-wait` can deploy the wrong app

**Evidence** — `deploy.go:225,250–255,386–395,512–518`, `deploy_announce.go:87–108`, `apimode.go:623–652`, `deploy_first.go:56–61`, `internal/console/apicli_test.go:418–447`.

**Failure scenario** — A person belongs to two accounts, returned in this order.

| Sqid | Name | Apps |
|---|---|---|
| `bac` | `bad` | `shop` |
| `bad` | `team` | `shop`, `payroll` |

With no saved app default, a noninteractive `carlos deploy --account team ./binary` refuses to choose between the two apps.

Add `--json`. The new account resolution converts `team` to the exact sqid `bad`. `defaultApp` ignores `Exact` and accepts the first membership whose sqid **or name** equals `bad`. It therefore selects `shop` from `bac` and ships and promotes it in account `bad`, without asking which app the operator intended.

The console explicitly supports this kind of name/sqid collision. The new flags introduce this path for an otherwise unambiguous account name.

**Fix** — Use `acctMatches` in `defaultApp` so exact references match only sqids. Apply the same rule to the saved-account lookup in `deploy.go:787–794`. Add the two-account fixture above and assert that neither new flag permits a ship when the selected account has several apps and no app was supplied.

**Fault family** — Account identity must govern app selection as well as every subsequent write.

## P2

### 2. The update-hint regression remains untested

**Evidence** — `rollout_status_test.go:460–471,512–519,550–560`, `account_choose.go:47–49`, `main.go:48–54`, `update.go:108–115,157–158`, `update_test.go:75–85`.

**Failure scenario** — Restore stdout at the end of `runDeploy`. The subprocess tests still pass because their captured stdout disables the interactive update hint. `TestDeployJSONKeepsStdout` also passes because it examines `begin()` immediately. A release binary at a terminal can then append the hint to the JSON line.

**Fix** — Exercise `runCommand` through a successful JSON deploy with the existing `forceTerminal`, `useVersion` and `latestServer` fixtures. Assert that the hint runs and stdout still contains exactly one JSON line.

**Fault family** — Tests must exercise machine-readable stdout through completion of dispatch.

### 3. Standalone status can combine observations from different accounts

**Evidence** — `rollout_status.go:180–182,212–224,234–248`, `apimode.go:415–439`, `internal/console/apicli.go:333–365`, `internal/console/platform_store.go:734–748`.

**Failure scenario** — A caller supplies an account name. Between the instance-list request and the channels request, a rename or membership change makes that name resolve to another account with the same app name. Status can combine the first account's successful instance reports with the second account's channel pointer and return exit 0.

**Fix** — Resolve a non-exact account once before assembling the status, use its exact sqid for all reads, and return a descriptive error if the identity cannot be established. Test changing membership resolution between requests.

**Fault family** — Every observation contributing to one rollout answer must belong to the same tenant.

### 4. Canonicalizing the build changes an unflagged deploy

**Evidence** — `deploy.go:516–518,583`, `origin/main:deploy.go:625,641–648,714`, `deploy_version.go:40–47`, `internal/console/apicli.go:1054–1057,2384–2416,2808`.

**Failure scenario** — An unflagged deploy with `--version ' v2 '` now prints and watches `v2`, where previously it used the supplied spelling. More significantly, with a version target configured, `--version ' '` can cause the console to mint a version. Previously promotion refused the empty trimmed version. The branch promotes the minted version.

**Fix** — Preserve the original version path for deployments without either new flag, or explicitly approve the compatibility change. Retain canonical build identity for the new announcement and follow paths. Add regression cases for padded and whitespace-only versions.

**Fault family** — Adding output and waiting options must preserve existing unflagged deployment behaviour.

### 5. A padded channel can suppress a valid `follow`

**Evidence** — `deploy.go:433–434,848–860,1559–1565`, `deploy_announce.go:124–136,147–148`, `internal/console/apicli.go:1049–1053`.

**Failure scenario** — With an instance following `edge`, deploy using `--json --channel ' edge '`. Client-side target selection finds no matching host. The console trims the channel and promotes to `edge`. The JSON names the padded channel, omits `follow`, and the CLI incorrectly says no instance follows it.

**Fix** — Normalize the channel before target selection for the new invocation paths, or reject surrounding whitespace before shipping. Test the returned channel, follow command and watch decision together.

**Fault family** — Target selection and announcement must identify the channel actually promoted.

### 6. The documentation overstates what `final` establishes

**Evidence** — `docs/site/cli.md:750–756`, `rollout_status.go:128–130,392–399`, `rollout_status_test.go:101–108`, `deploywatch.go:247–254,374–379`.

**Failure scenario** — One target is untracked and another is still installing. Status returns `untracked`, `final: true`, exit 1. The deploy watch would still require the URL result and installation to finish. The documentation describes `final` as meaning the rollout is over.

**Fix** — Document `final` as indicating that this status command has reached a terminal answer. Explicitly distinguish an untracked rollout from a completed one. Keep #1974's precedence unchanged.

**Fault family** — The documented finality contract must match the observable result.

## P3

None.

## Verification and stopping decision

Reviewed `origin/main...ba973b851588cb253fe648c71b79366475768c60`. The extracted proposed, held and no-instance messages and timeout reasons retain their previous text. The deploy documentation section is whole.

Changed Go files pass `gofmt -l`, and `git diff --check` passes. No files were edited and no test suites were run. Automatic approval rejected the amadan CI status request after sandboxed network access failed, so CI remains unverified.

There is one P1. Its cause is inconsistent handling of exact account identity during app selection. Refusing an unresolved app choice before shipping would remove it. Cutting either new flag alone would leave the other path exposed. I recommend enforcing exact account matching in the shared lookup and guarding it with the collision test. A fourth review requires Paul's approval.

**NOT READY**