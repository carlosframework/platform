# CLI through the console API — ship without seeing the infrastructure

**Date:** 2026-08-03 · **Status:** approved (Paul, in-session) · **Slice:** 1

## Problem

`carlos auth login` (device flow, `cli_tokens`) shipped, but nothing consumes
the credential. The verbs an app developer actually needs still reach around
the platform's own control plane:

- `carlos ship` opens the S3 store directly — needs AWS credentials, the
  bucket name, and a region in env.
- `carlos promote` signs pointers locally — needs the release signing key.
- `carlos channels` reads the bucket directly.

So "give Vicky deploy access" today means giving her AWS credentials, which
is exactly the infrastructure the platform exists to hide. carlos commands
should talk to the carlos API; the deployment's console already holds bucket
write access and the signing key, gates every mutation on membership, and
audits it.

## Decisions (made with Paul, 2026-08-03)

1. **CLI refuses `stable`.** Stable promotion is passkey-step-up-gated in the
   browser (spec §7a) and a bearer token cannot do a passkey ceremony. The
   API returns the refusal with the console URL to finish in the browser.
   A pending-action browser-confirm handoff is future work, not this slice.
2. **AWS-direct stays, for operators and CI.** Resolution is
   credential-first: a stored `auth login` credential and no explicit
   `CARLOS_DEPLOYMENT_BUCKET`/`CARLOS_DEPLOYMENT_DIR` in env → API mode.
   Explicit store env → direct mode, unchanged. Box-side scripts, pinfra,
   and the console shipping itself keep working; the two modes never mix in
   one invocation.

## §1 Mode resolution (client)

In `ship`, `promote`, `rollback`, `channels` (and nothing else this slice):

- `CARLOS_DEPLOYMENT_BUCKET` or `CARLOS_DEPLOYMENT_DIR` set → **direct
  mode**, byte-identical to today.
- Otherwise, if the credential file has exactly one console (or `-console
  <origin>` picks one, same `pick` semantics as `auth whoami`) → **API
  mode** against that origin.
- Neither → the current "no deployment store configured" error, extended to
  mention `carlos auth login`.

No silent fallback from API mode to direct mode or vice versa: a failed API
call is a failed command. An explicit `-console` given alongside either store
env is refused outright (not a silent direct-mode win), for the same reason:
the two modes must never mix in one invocation, so a `-console` that would
otherwise be silently ignored fails closed instead. The `-account` flag keeps
its meaning in both modes; in API mode the server additionally verifies
membership.

## §2 API surface (server)

All under the existing CLI route family (`registerCLIRoutes`), all bearer
(`cliUser`), all JSON except the upload, all sharing the browser doors'
semantics — a hand-written request meets exactly the checks a button does:

- `GET  /api/cli/apps` — accounts the address belongs to, each with its
  claimed apps and the caller's role. (Powers `carlos apps`, and lets ship
  fail fast on a bad account/app pair.)
- `GET  /api/cli/apps/{account}/{app}/channels` — channel pointers:
  channel, version, promoted_at, rung. Powers `carlos channels`.
- `POST /api/cli/apps/{account}/{app}/releases` — ship. Multipart:
  `meta` part (JSON: version, kind binary|static) then one or more artifact
  parts, each part NAMED by its target (`linux-arm64`, …, or `site.tar.gz`
  for static) — the part name is the artifact key; meta carries no
  per-file fields. Server computes sha256 and sizes from the bytes it
  received — the client never states a hash it could lie about — builds the
  manifest exactly as `runShip` does (target-keyed artifacts; `BuiltBy:
  "console-api <console version>"`), and calls `release.Ship` against its
  own store. Idempotent per (account, app, version) the same way a re-run
  `carlos ship` is.
- `POST /api/cli/apps/{account}/{app}/promote` — body {version, channel}.
  Mirrors `handlePromote` minus CSRF (bearer replaces the session): valid
  channel, valid version, manifest exists, rung gate, then
  `release.PromoteOnLadder` with `Actor: addr`. No `-hotfix` from the API
  this slice — a recorded ladder bypass is an operator act, and operators
  have direct mode.
- `POST /api/cli/apps/{account}/{app}/rollback` — body {channel}. Mirrors
  the browser rollback door (rollback never bakes); stable is refused with
  the same 403 as promote (Paul's ruling 2026-08-03 — §8's no-stable blast
  radius governs).

## §3 Authorization and refusal order

Every endpoint: bearer → address; membership in `{account}`; app claimed in
that account (`HasAppIn`). Any failure in that chain is the byte-identical
404 the console's gate ordering rule demands — a token holder probing app
names learns nothing a stranger wouldn't. Then, and only then, the cheap
refusals (bad channel, bad version, unknown release), then the rung gate:

- non-stable rung: membership already proved — allowed.
- stable: `403` with body
  `{"error":"stable needs a passkey — finish in the console","console_url":
  "<origin>/a/<sqid>/apps/<app>"}`. Role is NOT consulted first — the 403 is
  identical for member and owner, because distinguishing them would leak
  role to a stolen token. (The browser's owner-404 ordering protects a
  different secret — account membership — which the 404 above already
  covers.)

Rate limits: reuse the `cliLimits` family. Uploads get their own budget keyed
by token hash, not IP — a shared NAT must not let one developer starve
another, and a token is the natural principal here.

**Amended 2026-08-23 — ships are not rare.** The original budget was 10 an
hour per token, on the premise above that "ships are rare". That premise held
for a person cutting a release by hand and does not hold for the caller doing
most of the shipping now: an agent iterating ship → verify → ship. Worse, a
fixed-window counter turns the hour into the refusal itself — spend the ten in
five minutes and the token is dead for the remaining fifty-five, answered
"wait a while", which a script cannot distinguish from an outage.

The window is now a MINUTE (`cliShipWindow`), at 2 per token
(`cliShipBurst`) and 10 per service principal (`svcShipBurst`). Three
consequences, all deliberate:

- The hourly ceiling rises 10 → 120 (person) and 60 → 600 (service). What
  bounds the storage those buy is the release retention sweep, not this
  counter — the counter's job is to make a stolen token useless for
  flooding, and 2-a-minute does that.
- The instantaneous rate gets TIGHTER, not looser: the old budget permitted
  ten uploads back to back; this one permits two.
- The worst wait a refused caller can be asked for is 60 seconds, and it is
  told the number — `Retry-After`, plus the same figure in the message body,
  which the CLI already surfaces verbatim (`apiErrorFromBody`). A refusal a
  caller can sleep on is the point of the change; the raised ceiling is the
  smaller half of it.

## §4 Upload handling

- `http.MaxBytesReader` at 256 MiB per request (largest current artifact is
  ~30 MiB; 256 leaves room for multi-target ships without inviting abuse).
- Artifacts are read part-by-part from the streaming multipart reader and
  hashed as read; each artifact is held in memory once (the size cap is the
  guard) because `release.Ship` takes `map[string][]byte` — the same
  buffering the direct path's `os.ReadFile` does.
- `version` and `target` validated against the same charsets ship enforces
  (`release.ValidVersion`; targets `GOOS-GOARCH` shaped) — they become
  bucket key segments, so the validation is path-traversal defense, stated
  as such in code.
- The console's existing store credentials cover `releases/*` writes: it
  writes `apps/<sqid>/<app>/channels/*` today and the box role grants the
  whole bucket; §9 verifies this live on tito before merge.

## §5 What the CLI prints

API-mode output stays verb-for-verb compatible with direct mode where it
can (`shipped <app> <version>`, `promoted <version> to <channel>`), plus the
console origin on first use of a credential (`using https://carlos.tito.io
as vicky@keymail.dev`) so a developer with two deployments always knows
which one they just shipped to. Stable refusal prints the console URL from
the 403 body.

## §6 Audit

API mutations audit through the same `s.audit` rows as the browser, actor =
the token's address, detail suffixed `" (cli)"`. The issuance notification
path (Keymail message on token creation) already exists; no new
notification this slice.

## §7 Out of scope (recorded, deliberate)

- ~~Claim/create-app via API~~ — LIFTED 2026-08-04, see
  `2026-08-04-cli-app-create-design.md`: the claim-proofing checks moved
  into one shared method both doors call, and the API door got its own
  10-per-address-per-day budget.
- `-hotfix`, `carlos route/add/remove/instances`, env/secrets verbs —
  operator/box territory or future slices (moved in-scope by
  2026-08-04-config-console-api-design.md — issues #43/#44).
- Stable via pending-action handoff.
- `carlos canary` — uses ship+promote internals; follows automatically if
  those go through the client seam, but is not a named requirement and is
  not tested this slice.

## §8 Security notes

- Blast radius of a stolen token: non-stable promotes and ships on apps the
  address can already deploy. No key material, no stable, no AWS.
- The signing key never moves: promotion signing stays in the console
  process. Ship needs no signature (pointers, not artifacts, are signed —
  the signed pointer names the version and the manifest carries the
  server-computed hashes).
- Server-side hashing means a compromised client cannot make the manifest
  disagree with the artifact bytes.
- Registry stays read-only to the console; nothing here touches routes.

## §9 Testing

- Unit: mode resolution matrix (env × credential file × -console flag);
  upload validation refusals; the 404/403 refusal order (a non-member and a
  member probing stable must be byte-distinguishable only where designed).
- e2e (`auth_e2e_test.go` pattern): device flow → token → `GET apps` →
  multipart ship → promote to a canary channel → channels shows it →
  stable refused with console_url → rollback. Against `httptest` console
  with a dir-backed store.
- Live before merge: on tito, confirm the box role accepts a
  `releases/*` PutObject from the console process (a 1-byte probe object,
  deleted after).

## §10 Rollout

Server first (console is backward-compatible: new routes only), then CLI.
One PR, both halves; deploy console via the normal ship/promote/adopt;
nothing changes for existing users until they run `carlos auth login`.
