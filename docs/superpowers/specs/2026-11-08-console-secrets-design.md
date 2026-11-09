# Settings and secrets in the console (slice 2)

Status: rev 3.1 for Paul, 2026-11-08. Astra round 1:
`CODEX-FINDINGS-console-secrets.md` (NOT READY, P1 x3, P2 x6), all
accepted, marked **(codex N)**. Round 2:
`CODEX-FINDINGS-console-secrets-R2.md` (NOT READY, P1 x1, P2 x1, both
recurring families); answered by Paul's ruling (one button, one shared
delivery classification with guard tests), marked **(codex R2-N)**. Slice 2
of "agent-first onboarding and console parity" (slice 0 agent login by
link, v0.34.27; slice 1 Getting started checklist, v0.34.28). Round 3:
`CODEX-FINDINGS-console-secrets-R3.md` (NOT READY: P1 managed sidecars
already restart on delivery, P2 one scope per request, one cause). Paul
accepted the cut Astra named: Save never requests a restart, and the button
is plain **Save**. Rev 3.1 applies it, marked **(codex R3-N)**; no new round.

## Why

A new user's agent told him to run a terminal command to add secrets, and
he asked: "presumably I can add secrets in the Carloku UI?" He couldn't.
Paul's ruling R3: secrets are the person's choice, through their agent or
entered on Carloku. The app settings page already has an Environments
section that lists each variable by name, marks secrets "sealed", and tells
you to use the CLI.

## Paul's decisions (2026-11-08)

- Settings and secrets live in app settings ("Wouldn't app settings have a
  Secrets section?"); he left the shape to the recommendation: ONE editable
  section, one card per environment, ordinary settings and secrets
  together, because `carlos secrets` is "the same shape as `carlos env`,
  sealed" and both write the same per-environment bundle.
- Saving applies **immediately**: the app restarts on save. (Rev 3.1:
  what CARLOS runs restarts by itself when the config lands; the page says
  plainly which routes need you.)

## What

On `/a/<account>/apps/<app>/settings`, the Environments section becomes
editable for anyone allowed to run `carlos env set` / `carlos secrets set`
on that app (the same role the CLI doors require; others keep today's
read-only view):

- Each environment card lists its variables: name, then the value for an
  ordinary setting, or "Sealed" for a secret. Secrets can be replaced or
  removed, never revealed (the GET door has no envelope field today; keep it
  that way).
- Add a variable: name, value, and a "Secret" checkbox, ticked by default
  when the name looks like a credential (contains KEY, TOKEN, SECRET,
  PASSWORD, PASS, PRIVATE, DSN, or the value looks like one).
- Changes are staged on the page and applied together with one **Save**
  button, in a bar that appears only while something is staged: one config
  write and nothing else. Save requests no restart **(codex R3-1, R3-2)**:
  every route either restarts by itself on delivery or cannot be restarted
  from here. The page then shows, per route, which of the shared delivery
  classes it falls in, in plain words **(codex R2-1, R2-2)**.
- Layout (rev 3, Paul's 390 px review): one compact row per variable (name,
  then the value or a quiet "Sealed", then one trailing Edit that opens
  Replace and Remove in place); no table header; environment names as plain
  headings with a muted "Used by <host>" line; a one-sentence intro; the
  sealing note sits under the add form, which is one line on a desktop and
  two at 390 px with the Secret box beside the value.
- Same rules as the CLI: an empty SECRET is refused (an empty ordinary setting is allowed, as in Go) **(codex 8)**, the same name rules and size
  limits, an app on a fleet sealed to the fleet's key, the same refusals for
  stamped or unreachable routes, worded for a person.

## Secrets stay sealed end to end (my call, flagged for Paul)

Today the console never sees a secret's plaintext: `carlos secrets set`
seals on the person's machine with the app's public key (ECDH P-256, HKDF
SHA-256, AES-256-GCM; v2 bound to account and app; `appconfig/crypto.go`),
and the console refuses a "secret" carrying a plaintext value
(`apiconfig.go` package comment). The console page keeps that property:
**the browser seals the secret** with the same public key and envelope
format using WebCrypto (all three primitives are built in; no library), and
posts only the envelope through the same validation as the CLI door
(`handleAPIConfigPut` rules, including the bound-sealing and SealedTo
checks). Consequence: entering a secret needs JavaScript; with JS off the
secret field explains that and points to the agent or CLI. Ordinary
settings work without JS. Golden-vector tests prove the browser envelope
opens with the Go `Open` (v2 bound) and fails for the wrong app.

## Goals

- Everything `carlos env set|unset` and `carlos secrets set|unset` can do
  for an app's environments can be done here, with the same refusals.
- The console still never handles a secret's plaintext.
- Save restarts nothing itself and never claims a restart it can't
  perform or an absence it can't establish; each route's outcome is an
  honest expectation from one shared classification **(codex R2-1, R2-2,
  R3-1)**.
- Existing console components only (docs/console-styleguide.md; mockups
  with docs/console-mockup-kit); checked at 390 px.

## Non-goals

Creating or deleting environments (fork/adopt/release stay where they are),
store or mail credentials (written by their own flows), history or rollback
of settings, bulk import (.env upload), showing secret values.

## Anti-goals

- A secret's plaintext reaching the console, a log, or the page after save.
- A save that silently doesn't reach the running app.
- A page whose rules differ from the CLI's (the parity guard in slice 3 will
  check this).

## Constraints

CSRF on every mutation (the star handler pattern), the same role gates as
the CLI doors, copy through the Luna pass (house rules), census and Astra
reviews as usual, console-only release through the agent manager.

## How Save applies (rev 3.1; replaces rev 2's section) **(codex R2-1, R2-2, R3-1, R3-2)**

Paul's ruling after round 2: one button, and sort every route the write
reaches with ONE shared classification, guarded by tests. His ruling after
round 3: Save requests no restart at all, so the button is plain "Save". Rev 2's rule ("request a host-scoped restart for whatever
`configRestartNotice.Hosts` lists") is withdrawn: those hosts are exactly the
routes CARLOS cannot restart.

### What delivery does today, per route shape (the authorities)

| Shape (predicate) | Delivered by | Restarted by | Source |
|---|---|---|---|
| carlos-app@ unit (`Backing == BackingUnit`) | root `Sync` | `Sync`, on a content change | `sync.go`, `unitDelivered` |
| Stamped named unit (`stampedForDelivery`) | root pass | root pass (`applyStamped`), unless the rails block it | `stamped.go`, `BlockedStamps` |
| Socket exec (`execSyncable`) | agent `SyncExec` | `SyncExec`'s bounce (or the scheduler's config attempt when `Managed`); a no-op on a sleeping instance, which execs fresh on wake | `syncexec.go` inScope |
| Sidecar (`execSidecarCandidate`) | agent `SyncExec` | when the box's rollout manager manages it: the scheduler's config attempt (`SyncExec` keeps `Delivered` for a managed sidecar, `rollout.Manager.ConfigDelivered`; `host/rollout_test.go` ~925). Otherwise nobody on delivery (bounce without a wake would strand it); only the APP-WIDE restart cycles it (`cycleWorkers`, stop then wake, never waking a sleeper); the narrowed restart reaches no sidecar (`scopedHosts` gates on `release.Adoptable`) | `restart.go` ~886 |
| TCP addr, opted in (`execAddrCandidate` + `exec_delivery: file`) | agent `SyncExec`, as a file | nobody: CARLOS neither spawns nor owns the process; the agent's bounce has no child for it and the root fallback tries `carlos-app@<host>`, not the app's supervisor | `awaitingrestart_test.go:25`, `restartscope.go:419`, `rootrestart.go:551` |
| TCP addr, not opted in | nobody | nobody | `AwaitingRestart` Undelivered |

### The classifier

One function in `internal/appconfig`, `ClassifyWrite(ctx, store, routes,
facts, acct, app, envName, keys) WriteReach`, built from the predicates in the
table (it calls `unitDelivered`, `stampedForDelivery`, `execSyncable`,
`execSidecarCandidate`, `execAddrCandidate`, `BlockedStamps`,
`resolveExecDelivery` and the shadowing test; it restates none of them).
`AwaitingRestart` becomes a projection of it, so the CLI notice and the
console page are the same computation. Every route the write reaches lands in
exactly one bucket:

1. **Updates itself** (unit, stamped and not blocked, socket exec, and a
   sidecar whose box manages it, see below). Delivery restarts it; nothing
   is requested. Reported as an expectation ("restarts with the new
   settings by itself"), never as an observed restart.
2. **Restarted by Carloku: empty in this slice (codex R3-1, R3-2).** Kept
   as a named, always-empty bucket so the guard tests pin that Save
   requests nothing. Filling it later needs its own design: per-box
   knowledge of delivery mode and a batch restart request with defined
   partial failure.
3. **Needs restarting by you**, with how:
   - opted-in TCP addr: the settings file is delivered and CARLOS can't
     restart it: "restart it the way you started it";
   - a sidecar whose box is not known to manage it: "check Running and
     restart the app if it hasn't picked this up" (the app-wide restart is
     the one path that cycles a sidecar on an unmanaged box).
   The page shows no per-route Restart button.
4. **Picks it up when it starts** (asleep or not running). Only when a
   source establishes it: the box status report for that host (the
   `appFacts.host` join the Running page uses: tenant known, same account
   and app, newer than the record) says asleep, or the route's registry
   status is not ready. A route with no qualifying report is NOT guessed
   asleep; it stays in its shape's bucket, whose wording already covers
   sleep ("by itself, or on its next wake").
5. **Can't be seen from here.** The console's registry is its own box's
   only. Every provision record of the app whose host is not a route in that
   registry is listed here by name: unknown, never unused. The page also
   always says, whatever the lists hold, that routes on other boxes may not
   be listed. There is no "unused" outcome any more: absence is never
   claimed, because no source here can establish it.

Exceptions, from the same function, reported beside the buckets: **blocked**
(stamped, the rail's fixed reason), **couldn't check** (bundle or overlay
would not read: "saved; couldn't check what uses it", with Retry), and
**doesn't get these settings** (TCP addr not opted in; the CLI's existing
Undelivered sentence). A shadowed route (every touched key is overridden
above the written bundle) is not reported at all, as today.

Sources and their limits, stated in the code beside the function: registry
(this box only), provision records (one listing per app at Save time,
fleet-wide, no route shape), box status reports (`pageBoxReports`, possibly
incomplete or stale; incomplete means unknown, never asleep). All three are
read at Save time only; a settings page view reads none of them beyond what
it reads today (the "Used by" line uses the routes the page already has).

### Sidecars: managed or not (codex R3-1)

Whether a sidecar updates itself depends on the box's delivery mode, which
the console's registry does not hold. A sidecar is classified "updates
itself" only when a source establishes that its box's rollout manager is
armed and manages it (the box status report, if it carries that fact; the
builder adds it there if not, additively). Missing, stale or old-format
reports mean unknown, and unknown goes to bucket 3 with the "check Running"
wording, never to bucket 1. No box change is needed for the narrowed
restart; rev 3's sidecar arm is dropped.

### Save, step by step

1. One config write, conditional on the displayed bundle version.
2. `ClassifyWrite` over the write's touched keys.
3. The page renders the buckets as the mockup's "After you save" shows:
   Updates itself, Restart it yourself (with how), Asleep / Not running,
   Can't see from here, plus the exceptions. Every word is an expectation
   from the classification; observed state is the Running page's, linked.
   No restart is requested, so no route cycles twice and there is no
   "saved, not restarted" state.

### The CLI uses the same result

The config door's `restart` object gains additive fields (`self`,
`yours`, `starting`, `unseen`), each omitted when empty, filled
from `ClassifyWrite`; the existing fields keep their meaning as projections,
so older CLIs read exactly what they read today. The CLI's notice prints the
new buckets when present. The CLI write itself requests no restart (as
today).

### Guard tests

- **One table, every shape.** A table of route shapes (each row of the
  table above, times environment bound/unbound, owned environment, shadowed
  or not, ready or not, asleep or awake or unreported, local or record-only)
  asserting the bucket for each. Exactly one bucket or exception per reached
  route (a property test over generated combinations, not examples alone).
- **Bucket 1 matches delivery.** For every row, bucket 1 holds iff the
  delivery code would restart it: asserted by calling the same predicates the
  passes use and by a `SyncExec`/`Sync` fake run that records bounces.
- **Bucket 2 is empty and Save requests nothing.** For every generated
  row, bucket 2 is empty, and the Save handler makes no restart-scope or
  restart-generation write (a store fake that fails the test on either).
- **Sidecars by mode.** A managed sidecar is bucket 1; an unmanaged one and
  one whose mode is unknown (no report, stale, old format) are bucket 3.
- **Bucket 3 shows how, never a button.** Every bucket 3 route renders
  its "how" sentence and no per-route Restart control.
- **No absence claims.** With an empty local registry and records present,
  every record lands in bucket 5; with neither, the page says "nothing on
  this box uses it" plus the other-boxes line, never "unused".
- **CLI and page agree.** The CLI's rendered notice and the page's buckets
  come from one `WriteReach` value in a test that renders both.

## Concurrency (codex 6)

The page carries each bundle's version (etag) in the form. Save submits only
the staged mutations and writes conditional on that version; if the bundle
changed since the page was shown, nothing is written and the page re-renders
with staged ordinary values kept and staged secrets dropped ("Someone else
saved first; re-enter your secrets."). Unsetting a variable that is already
gone is a no-op.

## Browser sealing contract (codex 2, 4, 7)

- **Plaintext rules before sealing.** The browser applies the same value
  predicate the CLI applies to secret plaintext before sealing
  (`appconfig_cli.go` ~975; the render-time rule in `materialize.go`), and
  refuses an empty secret. Parity: one table of cases (accepted and refused
  values, including quotes, backslash, newline, NUL, non-UTF-8, size edges)
  checked in by the build; a Go test runs the Go predicate over it and a
  test runs the shipped JavaScript predicate over it (in a headless browser
  or JS runtime available to the build); both must agree on every row.
- **Version signal.** The page carries an explicit `data-seal-version`
  ("1" or "2"), decided exactly as the GET door decides (`secrets_account`
  present means v2: `BoundSealing()` or a fleet app), with
  `data-account`/`data-app` only for v2 and `data-sealed-to` whenever the
  door would require it.
- **Encoding, pinned:** raw uncompressed P-256 ephemeral public key (65
  bytes), ECDH shared secret = X coordinate, HKDF-SHA256 with the same salt
  and info strings as `crypto.go`, 12-byte nonce, 16-byte GCM tag,
  standard padded base64; v2 prefix "CSB2" and length-prefixed AAD exactly as
  `crypto.go` builds it. Interop vectors for BOTH v1 and v2: browser-sealed
  envelopes open with Go's `Open`; v2 fails for the wrong account or app.
- **Trust boundary, stated.** Browser sealing keeps the plaintext away from
  the console's servers, logs and storage. It does not defend against an
  attacker who can alter the page the console serves (they could swap the
  key or read the input), the same trust a person already places in the
  console session that can change their app. `sealed_to` is a consistency
  check, not page authentication. Anyone who won't trust the page uses the
  agent or the CLI, which seal on their own machine.

## Other calls (builder check, still mine)

- **Who may edit: any account member**, as with the CLI doors for a person
  token (svcrole.Operate applies to service credentials only).
- **No usable key** (`errNoDeploymentKey`, keyless fleet): secret entry is
  disabled with a plain explanation; ordinary settings still work.
- **Handler:** a cookie-session form POST (CSRF, account membership) that
  calls validation extracted from `handleAPIConfigPut` into one shared
  function both doors use, so the server-side rules cannot drift.
  Envelopes travel as hidden form fields; the sealing script is inline
  (customer pages load no /static assets).
- **The default (unnamed) bundle** is shown first, as "All environments".
  **Read budget (codex 9):** this costs one extra bundle read per settings
  page view, confined to the Environments section, on top of the named
  bundles `envCards` already reads. Key selection uses only SQLite and the
  registry.

## Left to the builder

Template and handler structure, the credential-name heuristic's exact list,
how staged changes are held (form fields; no server-side draft), and how
the per-route outcome is laid out, within the existing components.
