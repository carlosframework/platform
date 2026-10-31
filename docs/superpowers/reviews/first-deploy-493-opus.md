**Verdict: READY AFTER FIXES.** I found no P1, one P2 and five P3s. Under the stopping rules this round ends the review. Apply the P2 without reopening it; the P3s go on the follow-up list.

I reviewed the working tree as it stood at about 15:00. The author was still editing `deploy.go` while I read it: the zero-record binary block gained `truncated`/`total` guards and the `channelsErr` handling. The census overlay was regenerated at 14:59:42, after the last `deploy.go` edit, so it matches this snapshot. As briefed, I ran no tests.

## Findings

**P2-1: existing apps with zero instances now fail under a deploy credential, before the ship.** Invariant: existing deployments keep working and service tokens stay compatible.
- **Where:** `deploy.go:402-419` → `deploy_first.go:121`, `:131`.
- **Scenario:**
  - The app already exists (`createdNow` is false) and has a pipeline (every new app gets one, `internal/console/server.go:5293`).
  - It has no promoted channel and no instance records.
  - CI runs `carlos deploy --channel canary/x` with a `deploy`-role credential. That is the only service role allowed both to list instances and to promote (`internal/console/authcli.go:565,673`). On a pipelined app it may move only `canary/<name>` (`internal/console/deployscope.go:118`).
  - Before this branch: ship, promote, and "no instance follows canary/x". Now: `instancesEnable` hits `PUT instances-manifest`, which no service role may call (`authcli.go:672`, `svcrole.Set{}`). `instanceCreate` is limited to the `Instance` role (`:725`). The run dies before shipping.
  - The window is narrow but real.
- **Fix:** keep auto-creating the instance only when this run created the app (`createdNow`), or when the caller is a member. For an existing app, treat a 403 from the manifest or create door as "take the old no-instance path" and print a muted note. This narrows the new step; it is not a retry and widens no authorisation. Add a CLI test: existing app, zero records, `PUT instances-manifest` answers 403, and the deploy still ships and promotes.

**P3-1:** `deploy.go:481`. On a truncated list, the refusal passes the app name into `{host}` and drops the `deploy:` prefix. Use `log.Fatalf("deploy: %s", …)`. Ideally name the host, or reuse FD-C10 with the app name as approved.

**P3-2:** `apimode.go:3857`. `type apiInstancesMissing` was inserted between `instanceList`'s doc comment and the func, so godoc now attaches that comment to the type. Move the type above the comment and add `Unwrap() error`. No current caller needs it: `errMembershipNotFound` checks sit on other paths, `apimode.go:5113` and `instances_cli.go:1049`.

**P3-3:** `deploy_first_preflight.go:51`. The NUL check can never fire, because `os.Stat` already fails on a NUL. Drop it.

**P3-4:** the `--region` preflight moved from before the capabilities read and wizard to after the save offer (`deploy.go:396`). A region mismatch now refuses after the person has answered questions. Nothing has been written by then.

**P3-5:** the approved docs say "creates the app and its first instance if they are missing". In fact the instance is created only when a pipeline exists and nothing has been promoted (`deploy.go:409`). A previously promoted app with no instances keeps the old path, by design. Tighten the wording at the next copy pass.

## Checks that passed
- **API shapes:**
  - The instance list answers 404 only from the membership/app gate (`internal/console/apiinstances.go:118`). A fresh app with no manifest lists 200 and empty.
  - `/api/cli/apps` filters an app-scoped service token down to its own app (`internal/console/apicli.go:715`).
  - App create refuses app-scoped service tokens (`apicli.go:389`).
  - New apps get the default `edge` pipeline, so `pipeline_entry` is present (`apicli.go:840`).
- **Absence proof:** `ensureDeployApp` creates nothing when there is no membership, when the account name matches more than one membership, when the name appears in the live or Trash list, or when the list fails or is unsupported. Two concurrent first deploys are settled by the server's create conflict.
- **Environment:** values never appear in errors or output. The kind is `env`, the same as `env set` (`appconfig_cli.go:396`). The bundle comes from the watched hosts, mixed bundles are refused, and so is a truncated list. All of this happens before the config write.
- **Static and temporary flows:** unchanged apart from the minted record being appended to `recs`. That only affects the watch labels, which are empty either way.
- **Copy:** FD-C1..C15 and FD-D1 match `copy-review/result.json` exactly. The other preflight strings are reused from `cli.go:2843,2879`.
- **No production operations:** test fakes bind `127.0.0.1`.

## Census rulings
- **`runDeploy` (`deploy.go:133`): APPROVE.**
  - The one local read is unchanged: `os.Stat(artifact)` at `deploy.go:329`, on a config artifact confined by `projectArtifact` (`:293`).
  - Every new step is a console HTTP call through existing doors, or the call into `deployArtifactPreflight`.
  - The basis items still hold: `deployAssets` refuses first (`:187`, `:351`), and `passGatedTargets` and `hostPlaces` are untouched.
  - It is a member CLI verb (`main.go:100`), and no root path reaches it.
- **`deployArtifactPreflight` (`deploy_first_preflight.go:20`), new, accepted-legacy: APPROVE.**
  - It runs `Stat` and `Open`/`Close` on `fs.Args()`: command-line paths, or the confined config artifact.
  - A binary must be a regular file before `Open`, and nothing is read.
  - It runs as the member, its only caller is `deploy.go:376`, and there is no tenant- or box-controlled input.
- **Envelope `.`: APPROVE.**
  - The changed functions are:
    - `instanceList`: error wrapping only, no new I/O.
    - `runDeploy`, `ensureDeployApp` and `createDeployInstance`: console API calls through the server's own gates.
    - `parseDeployEnv` and `deployEnvBundle`: pure.
    - `deployArtifactPreflight`.
  - None weakens a check, and no root path becomes tenant-controlled.

## Author disposition

Reviewed snapshot: 80b7fcc4206f69308af20f82d38c6e489eb50104. Round 1 was the design consultation; this is round 2 of the same change. No P1; review closed under AGENTS.md stopping rule 1.

P2-1 applied: on an existing app only, a typed 403 from instancesEnable leaves the original instance list intact and continues to the existing ship/promote/no-instance path. A newly created app still fails on that denial. The create door's errors do not trigger fallback. No permission is expanded and no new mutation is added. TestFirstDeployCLI/restricted exercises the denial, publication, and absence of instance/config writes.

P3-1 through P3-5 remain follow-ups as requested by the stopping rule. They do not reopen this review. The approved wording is unchanged.
