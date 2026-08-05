# CLI app creation — `carlos apps create`

2026-08-04. Lifts the §7 exclusion in
`2026-08-03-cli-console-api-design.md` ("Claim/create-app via API") — Paul's
ruling 2026-08-04: "seems foolish not to allow new apps from the command
line", rate-limited so a stolen token doesn't go berserk.

## §1 What changes and what doesn't

One new console endpoint and one new CLI verb. No new authority: any
member of an account can already claim an app in the browser
(`POST /a/{sqid}/apps/new`, membership + CSRF, no step-up). This adds a
second door to the same claim, with a budget the browser door doesn't
need — not a wider grant.

The original exclusion worried about claim-proofing semantics (migrated
names need operator judgment). That judgment lives in `handleNewApp`'s
checks, and this slice moves those checks into ONE shared method both
doors call, so they cannot diverge. The ops-account legacy rules
(`HasOwners`, legacy bucket prefix) ride along unchanged.

## §2 Endpoint

`POST /api/cli/apps/{account}/new` — body `{"name":"<app>"}` (JSON, like
`POST /auth/cli/accounts`). The literal `new` segment mirrors the browser
door; no bare `POST .../{app}` route exists to collide with, and the mux
prefers literals if one ever does.

Refusal order (§3 doctrine of the parent spec):

1. bearer → address (`cliUser`) — 401.
2. account resolved against the caller's OWN memberships — SYMMETRIC
   sqid/name matching with no precedence, exactly the doctrine
   `apiAccountApp` documents (`?exact=sqid` for `-account-id`) — so
   unknown, someone else's, and ambiguous behave exactly as every other
   route (404 / 404 / 409). The resolution half of `apiAccountApp` is
   extracted (`apiAccount`) and shared; `HasAppIn` is NOT part of this
   endpoint's gate — the app is what's being created.
3. rate limit — 429 (see §3).
4. name validation (`release.ValidApp`, after ToLower+TrimSpace, same
   normalization as the browser) — 400.
5. claim checks via the shared claim method — 409 `{"error":"that name is
   taken"}`. For a non-ops account every check is scoped to the caller's
   own account (apps table row, own bucket prefix), so the 409 reveals
   nothing a member couldn't see in their own console page. The ops
   account keeps its legacy claim-proofing (owners rows, legacy prefix)
   behind the same 409.
6. create: `CreateAppIn` (the ON CONFLICT no-op means a lost race is the
   same 409), `ensureAccountManifest`, audit action `create`, detail
   `"created app <name> (cli)"` per the parent spec's audit rule.

Success: 200 `{"account":"<sqid>","app":"<name>","url":"<origin>/a/<sqid>/apps/<name>"}`.

## §3 Rate limit

A dedicated limiter in `cliLimits`, like `ship`'s own budget:
`create = 10 per address per 24h` (`cliCreateBurst = 10`,
`cliCreateWindow = 24 * time.Hour`).

- Keyed by ADDRESS, not token — the repo's own doctrine (authcli.go): a
  token-keyed counter is one the attacker re-mints; an address-keyed one
  isn't.
- Counted per ATTEMPT that reaches the limiter (before validation), not
  per success — otherwise refused probes are free and the limiter bounds
  nothing an attacker cares about.
- In-memory fixed window, per the limiter's stated design: one process on
  one box; a restart forgetting counters is the recorded, accepted
  failure mode.
- The browser door stays uncapped — it is the legit escape hatch when the
  cap is hit honestly, and it sits behind session auth + CSRF.

Stolen-token blast radius (amends parent §8): plus at most 10 claimed
app names per day, inert until shipped to — and ship has its own
10-per-hour budget. Still no key material, no stable, no AWS.

## §4 CLI verb

`carlos apps create -account <sqid|name> -app <name> [-console <url>]` —
plural `apps`, matching `carlos accounts`. New top-level `apps` dispatch
(main.go) with `create` as its first sub-verb.

API mode only. In direct mode (either store env set) the verb refuses
with the box-side answer: apps come into existence there by the first
ship (bucket-first) or `console grant` — the claims table lives in the
console's database, which direct mode deliberately never opens.

Client method `createApp` on `apiSession`; 404 surfaces the same
"check -account…" wording the other verbs use, 409/429 surface the
server's error sentence.

## §5 Testing

- Happy path: 200, apps row exists (`HasAppIn`), audit row with `(cli)`
  detail, then the created app is immediately shippable through
  `apiAccountApp`'s gate.
- Refusal matrix: no token 401; unknown account and someone-else's
  account byte-identical 404; ambiguous name 409; invalid name 400;
  duplicate in-account 409; ops legacy grant/prefix 409.
- Rate limit: 11th attempt within the window → 429; attempts count even
  when refused; a second token for the same address inherits the spent
  budget (address-keyed, the point of the design) while another address's
  budget is its own.
- Browser door unchanged: existing `handleNewApp` tests keep passing
  against the extracted claim method.
