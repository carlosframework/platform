# Config versions, digests and receipts: proving what a config change touched

Status: APPROVED rev 6, 2026-11-03 (Paul). Discussion: amadan carlos/platform #522
(filed by the Oficina Home agent; its consumer is oficina/home #103).
Branch `design-config-receipts-522`, cut from main `5394c7f9`. Every
file:line below is on that commit.

Revisions:
- Rev 1 (148c56d5, eff06f96): first draft.
- Rev 2 (c3ed3178): builder check's five Plan 2 gaps settled (§7 calls 6, 9-12).
- Rev 3: Astra round 1 (`docs/superpowers/reviews/CODEX-FINDINGS-config-receipts-R1.md`,
  NOT READY, 5 P1 and 4 P2), every finding taken. Changes are marked
  **(R1-n)**.
- Rev 4: Astra round 2 (`CODEX-FINDINGS-config-receipts-R2.md`, NOT READY,
  3 P1 and 1 P2; R1-1 and R1-3 to R1-9 resolved, R1-2 partly). R2-2, R2-3 and
  R2-4 taken, marked **(R2-n)**. R2-1 is R1-2's fault family a second time, so
  under AGENTS.md stopping rule 2 it went to Paul as a choice, not a third fix.
  Paul chose (2026-11-03) to refuse the names carlos sets at launch, keep them
  in one list pinned by one guard test, and report `<host>.env` overrides by
  name (§5.5, "Overrides").
- Rev 5: Paul's choice for R2-1 written into §5.5 "Overrides".
- Rev 6: Astra round 3 (`CODEX-FINDINGS-config-receipts-R3.md`, NOT READY,
  2 P1 and 1 P2; R2-2, R2-3, R2-4 resolved, R2-1 partly). R3-3 taken. R3-1
  and R3-2 are the same launch-evidence family a third time; round 3 was the
  last, so Paul chose the cut (2026-11-03): Plan 2's verdict states what was
  true **at the launch that took the config** and no more (§5.5, "What the
  verdict claims"). Marked **(R3-n)**. Approved by Paul with this cut.

## 0. Status and shape

One spec, built as two plans:

- **Plan 1, versions, digests and conditional writes** (§4). Console and
  `internal/appconfig` only. No box change.
- **Plan 2, proof of delivery** (§5). Box-side: what the running process on
  each route actually has. Touches the root binary's packages, so it carries a
  census section and Astra's census verdict (#280).

Oficina's production activation needs both. Plan 1 lands first because it is
small, self-contained, and lets the adoption runner be written and tested
against real doors while Plan 2 is built.

## 1. Intent

An agent adopting an existing app has to add two settings (`AGENT_ISSUER`,
`AGENT_TEAM`) to six live apps and then show, with evidence the platform
supports, that it changed those two and nothing else. Today it cannot:

- `GET /api/cli/apps/{account}/{app}/config` returns only `key` and `kind`
  for a secret (`internal/console/apiconfig.go:184`). A list of names does not
  show that a value is unchanged.
- `PUT` on the same path is a per-key read-modify-write behind a CAS on the
  bucket object (`applyAt`, `internal/appconfig/store.go:162`), but the
  version it compared against is never shown to the caller, the caller cannot
  supply one, and the answer is `{"result":"ok","removed":n}`: no record of
  what moved.
- A stored bundle that is correct does not mean the process has it (#516:
  months of undelivered config behind healthy listings; #490: a release that
  started before its config arrived).

Paul's ruling, 2026-11-02: the per-key question is **"has this changed since
I last looked"**, not "does this equal a value I hold". Nobody needs to check
a stored secret against a plaintext copy. That ruling is what lets secrets be
covered without any risk of revealing or confirming a value.

Both people and agents use this (Paul, 2026-11-02). People see it as a
receipt after `carlos env set` / `carlos secrets set` and a version in
`list`; agents use the conditional write and the digests to make scripted
changes that refuse to land on top of something they did not expect.

## 2. Goals, non-goals, anti-goals

Goals:

1. Every config layer read through the console carries a **version** that
   changes when, and only when, the stored object changes.
2. Every var read through the console carries a **digest** that changes when
   its stored value changes, for secrets as well as plain vars, and reveals
   nothing about a secret's plaintext.
3. A write can carry a **precondition** (the version the caller last saw) and
   is refused, with nothing written, when the layer has moved.
4. Every successful write returns a **receipt**: the layer, its version before
   and after, and the exact names set, removed and asked-to-remove-but-absent.
5. An owner can see, for one instance, which layer each key's value comes
   from (shadowing).
6. (Plan 2) An owner can see, per route, whether the running process has the
   config now stored, with honest pending, blocked and unknown answers.

Non-goals:

- Checking a stored secret against a plaintext value (ruled out above).
- Cross-layer transactions. Layers are separate bucket objects; this spec
  reports what moved around a write rather than pretending several objects
  changed atomically (§4.6).
- Receipts for writes that do not pass through the console: a CLI in bucket
  mode writes the store directly (`appconfig_cli.go:415`). Its writes still
  move versions and digests, so an observer still sees them.
- Changing who may read config. The doors keep their existing gates (§4.8).

Anti-goals (a failure even if it works):

- A digest from which a short or guessable secret could be recovered, or that
  confirms a guess. A plain hash of the plaintext would be exactly that.
- Any envelope, plaintext or plaintext-derived hash in a log line, audit row,
  error or report.
- A version that reads as current when it is not, or "delivered" when the box
  does not know.
- A team credential learning anything about the default bundle or instance
  overlays (#449's boundary).

## 3. What exists today

### 3.1 Storage

Three layers, each one JSON bucket object of the same `Manifest` shape
(`internal/appconfig/appconfig.go:26`):

| Layer | Key | Written by |
|---|---|---|
| default | `apps/<acct>/<app>/config.json` | owner via console or bucket-mode CLI; platform features |
| named environment | `apps/<acct>/<app>/environments/<name>.json` | owner; team credential (owned environments) |
| instance overlay | `apps/<acct>/<app>/instances-config/<host>.json` | platform only (`ApplyInstance`, `instances.go:386`) |

Resolution for a route: default, then its environment on top, then its
host's overlay on top (`LoadMergedHostVersions`, `instances.go:223`). An
**owned** environment is standalone and never folds the default in
(`OwnerScope`, `appconfig.go:102`).

Every write is a read, an in-memory change and a `Put` at the read's etag
(`putManifestAt`, `store.go:212`); a lost race is `release.ErrCASConflict`,
answered 409 by the door. Every write also bumps the app's generation object
(`generation.go`) so boxes notice within seconds. The store's etag is not a
safe public version on its own: `getForWriteAt`'s comment (`store.go:91`)
notes a store may return an empty etag for an object that exists, and the
etag's derivation differs by backend (content hash in DirStore; S3's own).

### 3.2 Writers other than the owner

Platform features write into the same bundles: mail senders
(`internal/console/apimail.go`, `internal/mail/walk*.go`), relay
(`relayenv.go`, `relayops.go`), scanning (`apiscan.go`, `scankeysync.go`),
object storage (`internal/objstore/walk.go`), swap and interactive settings
(`apiswap.go`, `appswap.go`, `apiinteractivesetting.go`). Their writes move
versions like any other. That is correct: a preservation check must see them.

### 3.3 Doors

`internal/console/authcli.go:723-725`: GET, PUT and `POST .../config/sync`,
all `svcrole.Allow(svcrole.Operate)`; team credentials reach GET and PUT for
owned environments only, and never the default bundle (`apiconfig.go:197`,
`:385`).

### 3.4 Prior art for delivery

`ConfigAck` (`internal/appconfig/configack.go`): after config sync converges
a route, the box writes an acknowledgement naming what it delivered, including
the instance overlay's etag. Owners see it only through `carlos relay status`;
moves read it internally. `RenderHeld` (`renderheld.go`) and
`CheckRenderedIdentity` (`claim_identity.go`) are internal to moves and host
claims. §5 maps the gaps and builds on these.

## 4. Plan 1: versions, digests, conditional writes

### 4.1 In one paragraph

The console computes a layer's **version** as a SHA-256 of the stored
object's bytes, and each var's **digest** as a SHA-256 over its stored form
(plain value for an env var, sealed envelope for a secret). Reads return both.
A write may send `if_version`; the console reads the layer, compares, refuses
with 412 on a mismatch, otherwise applies and writes at the read's etag, so a
race between the compare and the write is still caught by the existing CAS.
The answer to every successful write is a receipt. A new read,
`GET .../config/effective?host=<host>`, shows for one instance which layer
each key comes from.

### 4.2 Version

```
version = "cv1:" + lowercase hex SHA-256(raw object bytes as stored)
```

- Computed by the console from the bytes it read, never from the store's etag
  (§3.1). Two reads of unchanged bytes give the same version on every backend.
- An absent layer has version `"none"`. It is distinct from an existing empty
  manifest, which has a real version: by `applyAt`'s contract
  (`store.go:153`) "configured, then fully unset" and "never configured" are
  different states and render differently on the box.
- Content-derived, so A, then B, then A again gives the first version back.
  That is the right answer for "has this changed": the bytes are identical.
  Secrets cannot return to an earlier version by accident, because sealing is
  randomised (§4.3).
- Manifests marshal deterministically (`json.MarshalIndent` of a struct with a
  map; Go sorts map keys), so a version does not move without a content change.
  A write that changes nothing (setting a var to its current plain value)
  still rewrites the object; with identical bytes the version stays the same,
  and the receipt says so (`changed: false`).

### 4.3 Digest

```
digest = "vd1:" + lowercase hex SHA-256(
    "carlos.config.var.v1" 0x00 kind 0x00 value 0x00 envelope 0x00 sealed_to)
```

over the four stored fields of `Var` (`appconfig.go:174`), empty strings where
a field is absent.

- **Secrets.** The input is the envelope, which is randomised at seal time, so
  the digest is unrelated to the plaintext. Nobody can test a guess against it
  without the box's private key. Setting a secret again to the same plaintext
  gives a new digest: it reads as changed, which is accurate (somebody wrote
  it).
- **Plain vars.** The input includes the plaintext value. Whoever can read the
  digest can already read that value from the same response, so the digest
  reveals nothing new to its reader. It does make a plain value guessable from
  the digest alone, so **digests of plain vars are not to be put in reports**
  that travel wider than the value would; §4.10 says so in the docs. (My call;
  the alternative, a per-app keyed MAC, needs a stored key and buys nothing for
  a reader who can already see the value.)
- A client can compute the digest of what it sent: the plain value, or the
  envelope it sealed. That is what makes retry-without-rebaselining work
  (§4.7). The CLI exposes this as a helper (§4.9).

### 4.4 Reads

`GET /api/cli/apps/{account}/{app}/config[?environment=<name>]` gains, without
removing anything:

```json
{
  "bundle": "default",
  "version": "cv1:…",
  "vars": [
    {"key": "DATABASE_URL", "kind": "secret", "digest": "vd1:…"},
    {"key": "LOG_LEVEL", "kind": "env", "value": "info", "digest": "vd1:…"}
  ],
  …existing fields…
}
```

Additive JSON; an older CLI ignores the new fields. The rule that a secret's
envelope never comes back out (`apiconfig.go:171`) is unchanged: the digest
is computed from the envelope, and the envelope is still structurally absent.

New: `GET /api/cli/apps/{account}/{app}/config/effective?host=<host>`.
`host` must be a route of this app (refused with the gate's own 404
otherwise). Answer:

```json
{
  "host": "shop.example.com",
  "environment": "prod",
  "owned": false,
  "layers": {
    "default":     {"version": "cv1:…"},
    "environment": {"name": "prod", "version": "cv1:…"},
    "overlay":     {"version": "none"}
  },
  "vars": [
    {"key": "DATABASE_URL", "kind": "secret", "digest": "vd1:…", "from": "environment",
     "shadows": ["default"]}
  ]
}
```

- `from` is the layer whose value the route gets; `shadows` lists lower layers
  that also set the key. This is how an observer sees a key it added to the
  default bundle being overridden by the environment or by a platform overlay.
- For an owned environment, `owned: true`, `layers.default` is absent, and no
  var reports `from: "default"` (it is standalone).
- Plain vars carry `value` only when it comes from the default or environment
  layer. An overlay is platform-written; its plain values are shown as they are
  in the owner's other reads today (decided by the builder from what
  `instances.go` already exposes; if nothing exposes them, digest only).
- It is the merge of the **stored layers** only **(R1-2)**. On the box, an
  exec instance's own `<host>.env` is layered over the rendered config file and
  wins conflicts, and agent-owned control variables go on top of both
  (`instanceEnv`, `internal/activator/backend_exec.go:2995`). Those are not in
  the bucket and this view cannot see them; Plan 2 reports them (§5.3,
  `overridden`).
- Read with the same merge rules boxes render with. `LoadMergedHostVersions`
  returns etags, not bytes, and the box sweeps deliberately do not call it (see
  its comment in `instances.go`), so Plan 1 adds a loader that returns each
  layer's raw bytes alongside the merged manifest, built on the same merge
  functions. The box side uses the same loader in Plan 2 (§5.3).

### 4.5 Conditional writes

`PUT` gains one optional body field, `if_version`. When present:

1. Refused with 400 if the request also carries `exec_delivery`. That half is
   a second CAS write (`apiconfig.go:590`) and cannot share one precondition.
   A caller sends two requests.
2. All existing refusals run first, unchanged (nothing written).
3. The door reads the target layer (raw bytes and etag), computes its version,
   and compares. Mismatch: **412**, nothing written, body
   `{"error": "...", "version": "<current>"}`. `if_version: "none"` means
   "only if this layer does not exist yet".
4. Applies sets and unsets in memory and writes at the read's etag. A CAS
   conflict here means the layer moved between step 3 and the write: also 412,
   nothing written.
5. Answers with a receipt (§4.6).

Without `if_version`, behaviour is today's (409 on a CAS conflict), plus the
receipt. That keeps every existing caller working.

**Only on a store with an atomic conditional write (R2-2).** The guarantee
rests on the store refusing a write whose etag has moved, whoever wrote in
between. The S3 store does (`PutObject` with `IfMatch` / `IfNoneMatch`,
`internal/release/store.go:990`). DirStore does not across processes: its
etag check and replace are guarded by a mutex inside one store instance
(`store.go:406`, `:496`), and a bucket-mode CLI builds its own instance
(`cli.go:2346`), so two processes can both pass the check. `release.Store`
gains a capability marker that only stores with a cross-process atomic
conditional write implement; a console whose store lacks it refuses
`if_version` with 400 ("conditional writes need a store that supports them")
before reading anything. Production consoles run on S3. Unconditional writes
are unchanged on every store.

Header vs body: the field is in the body because the CLI's door client sends
JSON bodies everywhere and a body field shows up in the request log the
console already keeps. ~~An `If-Match` header is accepted as a synonym if the
builder finds it cheap; the body field wins if both are sent and differ (400).
(My call.)~~ Superseded by Paul's ruling after branch review round 2: there
is no header synonym. A request carrying `If-Match` is refused with 400, and
`if_version` is accepted only as one non-empty JSON string member; null, an
empty or blank string, any other type and a repeated member are 400s before
any read. Absent means unconditional.

The expected version is carried into **both** write paths **(R1-3)**:
`applyAt` (default bundle, non-owned environments) and `ApplyEnvironmentOwned`
(`internal/appconfig/owned.go:123`, reached from team PUTs through
`teamApplyEnvironment`, `apiconfig.go:875`), which does its own read and CAS
and never calls `applyAt`. In each, the ownership check, the version compare,
the mutation and the receipt all use the one read whose etag guards the write;
the door does not compare separately. An ownership refusal still answers
before any version is revealed. A team write with `if_version: "none"` (create
the environment) is refused with 400: creating an owned environment also mints
its platform credentials in further writes (`mintOwnedEnvironment`), which
cannot share one precondition. A team creates the environment with an
unconditional write and makes conditional writes afterwards. The platform
writers in §3.2 keep calling the same functions with no expected version.

### 4.6 Receipts

Every successful PUT answers (existing fields kept):

```json
{
  "result": "ok",
  "removed": 1,
  "receipt": {
    "bundle": "default",
    "version_before": "cv1:…",
    "version_after": "cv1:…",
    "changed": true,
    "set": ["AGENT_ISSUER", "AGENT_TEAM"],
    "unset": ["OLD_FLAG"],
    "unset_absent": ["NEVER_THERE"],
    "digests": {"AGENT_ISSUER": "vd1:…", "AGENT_TEAM": "vd1:…"},
    "others": {
      "default": {"before": "cv1:…", "after": "cv1:…"}
    }
  }
}
```

- `set`, `unset` and `unset_absent` are sorted and exact. `unset` is what was
  present and removed; `unset_absent` is what was asked for and not there.
- `digests` covers the keys just set, so the caller can check what it sent.
- `others` is present for a write to a named (non-owned) environment and names
  the default bundle's version read just before and just after the write. The
  two layers are separate objects with no shared transaction: if `before` and
  `after` differ, somebody wrote the default bundle during this request, and
  the caller decides what that means. Instance overlays are not listed; there
  is one per host, and `config/effective` is the per-host view.
- The audit row is unchanged: counts and the bundle, never names
  (`apiconfig.go:570`), and **no versions** **(R1-1)**. A layer holding only
  plain vars has a version computed from plaintext alone, so an audit reader
  who cannot read the values could test guesses against it. Versions and
  digests go only to callers who can read the values they cover.

### 4.7 Retries and the adoption recipe

The facility is designed so that this procedure is sound:

1. **Baseline.** Read the layer: keep its version and the digest of every key
   the runner must preserve.
2. **Write.** PUT with `if_version` = baseline version, setting only the new
   keys. For a secret, keep the envelope sent.
3. **Receipt.** On 200, check `set` is exactly the new keys, `unset` is empty,
   and each digest in `digests` equals the digest of what was sent.
4. **Lost answer or 412.** Read again. Then:
   - every preserved key's digest equals the baseline, and every new key's
     digest equals what was sent: the write landed. Done.
   - every preserved key equals the baseline and the new keys are absent: the
     write did not land and nothing the runner cares about moved. Retry with
     `if_version` = the version just read.
   - any preserved key differs from the baseline, or is gone: stop. Something
     else changed what the runner promised to preserve.
   - preserved keys equal the baseline, but the new keys are only partly
     present, or one is present with a different digest or a different kind:
     stop **(R1-8)**. Another writer touched the keys this runner was adding.
     Do not overwrite them and do not take a new baseline; report the conflict.
   Exactly one branch applies to any read: the first that matches, in this
   order (preserved keys first, then the new keys).

The baseline is the per-key digests, not the version, so a write to some
unrelated key between attempts does not force a new baseline, and a change to
a preserved key is never absorbed into one. A secret's digest cannot collide
with a resealed copy of the same plaintext, so "preserved" really means
"nobody wrote it".

The receipt describes the stored layer only. Whether the process got it is §5.

### 4.8 Who may read what

- The GET and PUT doors keep their gates: `Operate` or `Admin`, the app's
  account only; every other account is the gate's byte-identical 404.
- `config/effective` is registered with the same gate and is **not** reachable
  by team credentials. A team reads its owned environment through the existing
  GET, which now carries its version and digests; it never sees default or
  overlay versions, digests or names. (#449.)
- #522 asks for "owner-only". Here that means: the app's own account, through
  the roles that can already read its config today. A digest says less than
  the plain values those roles already read, and a secret's digest says only
  "changed since". If the reviewer reads #522 as needing a narrower gate, the
  narrowing is to register `config/effective` with `Admin` only; this is the
  one open question for review. (My call.)

### 4.9 Command line

- `carlos env list` / `carlos secrets list`: print the layer's version in the
  header line; `--digests` adds a digest column. `--json` carries both always.
- `carlos env set` / `unset`, `carlos secrets set` / `unset`: print the
  receipt's names and, when `changed` is false, say nothing changed. A new
  `--if-version <v>` flag passes the precondition; a 412 prints the current
  version and exits non-zero with its own code so a script can tell it from
  other failures.
- `carlos env effective --app <a> --host <h>`: the effective view, table or
  `--json`.
- `carlos env digest --kind env|secret …`: computes a digest locally from a
  value or a saved envelope, for scripts doing §4.7 step 3.

All new strings go through copy review at plan time.

### 4.10 Docs

One page section on config versions and digests, the §4.7 recipe as a worked
example, and the line that a plain var's digest is as sensitive as its value.

### 4.11 Plan 1 tests

The negative checks #522 lists, each a test through the real doors:

| Case | Expected |
|---|---|
| secret changed (resealed, same plaintext) | its digest moves; version moves |
| plain value changed | its digest moves |
| key added to the default bundle shadowed by the environment | `effective` shows `from: environment`, `shadows: [default]` |
| key shadowed by a platform overlay | `from: overlay` |
| stale `if_version` | 412, layer bytes unchanged |
| concurrent write between compare and put | 412, nothing written, the competing writer's bytes intact. Driven by a store wrapper that writes competing bytes after the guarded read and before `Put`; `configPutBeforeApply` runs too early to reach this window **(R2-4)** |
| `if_version` on a DirStore-backed console | 400 before any read **(R2-2)** |
| `if_version` with `exec_delivery` | 400 |
| `if_version: none` on an existing layer | 412 |
| wrong instance (`host` of another app or account) | 404, same bytes as unknown app |
| cross-account | 404 |
| team credential on `effective` | 404 |
| team credential on its owned environment | version and digests, no default info |
| receipt names | exact `set` / `unset` / `unset_absent` |
| no envelope, plaintext or plaintext hash in any log line or audit row | asserted over captured logs and rows |
| version stable across reads; changes only with bytes | both stores (DirStore and the S3 store's test double) |

Undelivered config and wrong-storage cases belong to Plan 2.

### 4.12 Plan 1 census

The console is outside census scope. `internal/appconfig` is inside it (the
root `carlos` binary's package set includes it). Plan 1 adds pure functions
(version, digest) and a parameter to `applyAt`; the root binary gains no new
read of tenant input and no new authority. The census card is still run and
the verdict recorded on #280.

## 5. Plan 2: proof of delivery

### 5.1 What the box records today

`ConfigAck` at `control/config-ack/<box>/<host>.json`
(`configack.go:64`, `:120-125`) is the platform's only per-route statement of
what a box delivered. Its gaps, each one a way of reading "delivered" when it
is not:

1. **Declared named units write no ack at all.** `unitsync.go`'s stamped path
   (`prepareStamped`, `applyStamped`) never builds one. #516 is exactly this
   path: config blocked for two months with nothing off the box.
2. **Acks are written only on change.** The "up to date" returns
   (`sync.go:619-623`, `:635`, `syncexec.go`'s `!r.changed`) write nothing, and
   neither does any refusal. "No ack", "blocked" and "blocked after an earlier
   success" all look the same, and the last of them shows the old success.
3. **Acks name only the overlay's version.** Ordinary acks carry
   `InstanceConfigETag` and nothing for the default or environment layer, so a
   change to either cannot be seen as stale. Only move-held renders
   (`RenderHeld`, `renderheld.go:52`) record all layers plus a file hash.
4. **Nothing ties an ack to a process.** `Restarted` means the restart call
   returned nil. No invocation id, pid or start time is recorded. The armed
   rollout scheduler holds an exec route's ack until a generation started with
   that rendered revision (`rollout/config.go:62`), but only in memory, and the
   ack written afterwards does not say which generation.
5. **Blocked and skipped states are journal lines only** (`unitsync.go:165-456`,
   `sync.go:~232-382`, `syncexec.go:250-745`). The PUT's restart notice
   (`configRestartNotice`, `apiconfig.go:745`) reasons from registry rails
   alone and assumes a stamped route that passes them is delivered, so #516's
   case reports nothing.

Reusable: Plan 1's raw-bytes loader gives every layer's version; `InstanceConfigDelivery`
(`configack.go:164`) already has the delivered / stale / unknown-agent /
not-yet-delivered vocabulary, unused in production.

### 5.2 In one paragraph

Every process that delivers config for a route (the root pass for unit and
named-unit routes, the agent for exec routes) writes the route's ack **whenever
its delivery state changes**, including to blocked, and states in it the
versions of every layer it rendered (Plan 1's `cv1:` form), a
fixed-vocabulary state and reason, the names of any stored keys a host-local
layer overrides, and what it knows about the process that was started on that
config. The console reads a route's acks and compares them with the versions
stored now, answering per route and box: `delivered`, `overridden`, `pending`,
`blocked` (with a reason), `not-delivered-by-carlos`, or `unknown`. Nothing is
inferred from silence.

### 5.3 The ack, schema 2

Additive to `ConfigAck`; `ConfigAckSchema` becomes 2. New fields:

| Field | Meaning |
|---|---|
| `state` | `delivered`, `draining` (**R2-3**), `restart-pending`, `restart-failed`, `blocked`, `file-only` |
| `reason` | for `blocked` and `restart-failed`: a code from a closed list (§5.4) |
| `written` | when the file now on disk was written (the delivery event, not the ack time) |
| `versions` | `{"default": "cv1:…", "environment": "cv1:…", "overlay": "cv1:…"}` for the layers this render read, `"none"` for absent ones, omitted for ones the route does not resolve through (an owned environment has no `default`) |
| `overridden` | names (never values) of stored keys whose value the process does not get, because a host-local layer overrides them **(R1-2)** |
| `seq` | per-route sequence number from the writer, for ordering (**R1-4**) |
| `process` | see §5.5; absent when not known |
| `last_confirmed` | when `state` is not `delivered`: the last delivered ack's `versions`, `written`, `process` and `relay_suffixes`, carried forward. Absent if there never was one **(R1-6)** |

`last_confirmed` is history, not current state **(R1-6)**. It says what was
last confirmed delivered, when, and to which process. It does not say what is
running now: a failed restart can leave nothing running, and a later automatic
start can pick up the newer file. The console words it as "last confirmed
delivery: written 7 September, process started 7 September", never as "still
running". `carlos relay status` (`relayMatchingAck`, `apirelay.go`) reads
`last_confirmed.relay_suffixes` when the top-level ones are absent and labels
the answer the same way, so it neither goes backwards nor claims more than it
knows.

**No plaintext-derived hash leaves the box in a reader-visible field (R1-1).**
`renderedIdentity` (`claimsync.go:26`) is an unkeyed SHA-256 of the decrypted
file; with the other values known, a short secret can be recovered from it by
guessing. It is not added to the ack. The ack's existing move fields
(`FileSHA256`, written by `RenderHeld`) stay where they are for the moves
code, and the console never returns them, nor any other hash of rendered
content. Delivery is judged from `versions` (hashes of stored, sealed
objects), `state` and `process`.

- Versions are computed on the box from the raw bytes it read, with the same
  function the console uses (Plan 1 puts it in `internal/appconfig`), so the
  two sides compare like with like.
- `file-only` is a TCP-addr route with `exec_delivery: file`: carlos wrote the
  file and does not own the process (`syncexec.go`, the tcp-exec-file shape).
  The honest answer is "the file is current; restarting the process is yours".
- Older readers ignore the new fields; `InstanceConfigDelivery`'s schema guard
  keeps its meaning.

**When it is written.** On every pass that evaluates the route, the writer
compares the ack it would write with the current one (state, reason,
versions, written, overridden; not `process` alone and not the timestamp) and
writes only if they differ.

- The agent is long-running: it keeps the last ack it wrote per route in
  memory, so an unchanged route costs nothing; it reads the bucket only after
  it restarts.
- The root pass is a oneshot (`carlos adopt`, hourly from `carlos-adopt.timer`
  and on request from `carlos-config-sync.service`). It has no memory between
  runs, so it reads each unit route's ack once per pass: one GET per unit
  route per pass, alongside the bundle reads that pass already makes. At the
  hourly floor that is about 720 GETs per route per month, a negligible cost.
  No root-owned cache file is added. (My call: new root state would cost more
  in census and review than the requests do.)

A wake, a deploy or a crash restart does not rewrite the ack (§5.5), so apps
that sleep cost nothing extra.

**Ordering with the rollout scheduler (R1-4).** Today every
scheduler-managed exec ack goes through `DeferAck` (`internal/host/rollout.go:476`),
which holds it until the revision it names is active
(`internal/rollout/config.go:44`, `manager.go:1264`). Schema 2 splits by
state:

- A **success** (`delivered`) is still deferred until its revision activates,
  as today.
- A **refusal** (`blocked`, `restart-failed`) is published at once, through
  the same ordered writer, not around it.
- Each ack carries the writer's per-route `seq`. When a refusal is published,
  any deferred success for that route with a lower `seq` is dropped, and the
  ordered writer never writes a record whose `seq` is below the last one it
  wrote for the route. A delayed activation therefore cannot overwrite a later
  refusal.

The root pass has no scheduler; its acks are written in pass order and its
`seq` is the pass's start time.

**Older generations (R2-3).** Activation is not enough for a route-wide
`delivered`. An overlap swap reports `SwapDone` even when the retiring
generation's termination is unproven (`internal/activator/swap.go:817`); that
generation stays in the operation set until it is reaped
(`internal/activator/opset.go:508`), and the scheduler activates the new
config revision on `SwapDone` regardless (`internal/rollout/scheduler.go:278`).
So the deferred success is released as `delivered` only when the revision is
active **and** the operation set holds no older live or termination-unproven
generation for the route. Otherwise it is published at activation as
`state: draining` with `outstanding` (the count of older generations, no
identifiers beyond the generation ids the ack already uses), and rewritten to
`delivered` when the reaper accounts for the last of them. The builder adds
that notification from the reaper to the rollout manager.

**Moves.** A route held by a move is skipped by the ordinary sync passes
today and stays skipped: its ack belongs to the move (`RenderHeld`, landing's
check at `movesoffline_land.go:938`, the source's copy-and-delete at
`movesfinal.go:664`, rollback at `movesrollback.go:1582`). `RenderHeld` writes
the schema 2 fields too, keeping `MoveOp` and `FileSHA256`, so the console reads
a held route like any other. The builder confirms in the plan that every new
writer path (refusals included) is behind the same held-route skip.

**Fleet boxes.** A box on a customer fleet reaches the bucket through the
edge's store door, which lets it write only under `fleets/<fleet>/` and the
app log families (`aclWrite`, `internal/edge/storedoor.go:644`). Today its
config acks are refused and only logged. Plan 2 writes a fleet box's acks to
`fleets/<fleet>/config-ack/<box>/<host>.json`, which the door already allows,
and the console reads both prefixes. No change to the door. (My call: leaving
fleets out would make every fleet route read `unknown` for good.)

**Who writes it**, by route shape:

| Shape | Writer | Today | Change |
|---|---|---|---|
| `carlos-app@` unit | root pass, `sync.go` `finishHost` | ack on change | ack on state change, refusals included |
| declared named unit (stamped) | root pass, `unitsync.go` | **none** | ack on state change, refusals included |
| socket exec | agent, `syncexec.go` | ack on change | same as unit |
| TCP addr, `exec_delivery: file` | agent | ack on change | `state: file-only` |
| TCP addr, not opted in | nobody | nothing | no ack; the console derives `not-delivered-by-carlos` from the registry and bundle, as `AwaitingRestart` does today |

### 5.4 Reasons

A closed list, so a box never copies tenant-controlled text into the bucket:
`not-declared`, `declarations-unreadable`, `unit-not-loaded`, `unit-alias`,
`unmanaged-env-file`, `env-files-mismatch`, `foreign-drop-in`,
`restart-refused`, `restart-failed`, `exec-delivery-unresolved`,
`instance-dir-missing`, `namespace-clash`, `render-failed`. The builder maps
each journal line in §5.1 item 5 to one, adds codes for any it finds unmapped,
and keeps the journal lines as they are. The console turns codes into
sentences (copy review at plan time); #516 request 1 (say so where an app
owner looks) is answered by `carlos routes` and `env set` showing these.

### 5.5 The process

"Delivered" must mean a process started after the file was written, not only
that the file is there.

The process is recorded **at the delivery event only**, and the test is one
inequality: the process that will read the config starts after `written`.

- **Units** (both unit shapes), running at delivery: after a successful
  restart the root pass reads the unit's `InvocationID` and start time through
  the same systemd interface it restarted with, and records
  `process: {"invocation": "…", "started": "<RFC 3339>"}`. `state: delivered`
  requires `started` after `written`. A restart that fails is
  `restart-failed`.
- **Units carlos put to sleep** **(R1-5)**: only a `carlos-app@` unit that the
  activator hibernated (the ack's existing `Hibernating`), with no pending
  restart marker outstanding. Nothing to restart; the next start reads the file
  just written. `state: delivered` with `process: {"asleep": true}`. A later
  wake does not touch the ack: whatever starts after `written` has the config
  by construction.
- **Any other inactive unit** is not asleep. Declared named units keep today's
  semantics exactly: a marked unit owes a restart even when inactive, and the
  root pass runs `systemctl restart`, not try-restart
  (`internal/host/unitops.go:198`, `unitsync.go:61`). `delivered` then needs
  the process that restart started. If the restart fails, `restart-failed`;
  the pending marker stays and the next pass tries again, as today. Inactivity
  alone never counts as delivery.
- **Later restarts** (a deploy, a crash, a wake) do not rewrite the ack. The
  ack describes the launch that took the config and nothing after it (see
  "What the verdict claims" below, **R3-2**).
  `restart-pending` is only for a pass that wrote the file and deliberately did
  not restart (a unit carlos may not restart yet, such as one held for a
  swap); the builder lists those cases from `sync.go` and `unitsync.go`.
- **Exec routes under the rollout scheduler**: the deferred ack
  (`internal/host/rollout.go:476`) records the generation that started with
  this rendered revision: `process: {"generation": "…", "started": "…"}`.
- **Exec routes without the scheduler** (`syncexec.go` bounce): the bounce's
  result and the new instance's start time, as far as the agent's own process
  table knows it; otherwise `process` is absent and the console says
  `delivered (file)` rather than `delivered`.
- `file-only`: never a process.
- **Overrides (R1-2, R2-1): refused up front, one list, one guard test.**
  Paul's choice, 2026-11-03, under stopping rule 2 (R1-2 and R2-1 are one
  fault family: "delivered" while the process gets another value). Three parts:

  1. **One list.** `appconfig.LaunchOwnedNames` is every name any carlos launch
     path sets or removes, whatever the stored config says. Today that is the
     union of the existing per-path lists: `agentOwnedNames`
     (`backend_exec.go:2559`: `CARLOS_CONTROL_SOCKET`, `CARLOS_PURGE`,
     `CARLOS_REGION`, `CARLOS_HOST`), `rootfsOwnedNames` (`rootfs.go:78`:
     `CARLOS_SOCKET`, `CARLOS_DB`), the run variables `cmdunit.go` sets
     (`CARLOS_RUN_ID`, `CARLOS_RUN_DIR`), `CARLOS_SESSION_ID` and `TERM`
     (`ttyVars`, `rootfsTTYVars`, `cmdunit.go:233`; **R3-3**), and what
     `applyAgentVars` rewrites in a unit's managed file (`agentvars.go:36`).
     The per-path lists stay where they are and are pinned as subsets of it.
  2. **Refused at write.** `applyAt` and `ApplyEnvironmentOwned` refuse to set
     a name on the list, for every writer (owner, team, platform, bucket-mode
     CLI on a new binary), and the PUT door refuses it first with a 400 naming
     the key ("CARLOS_HOST is set by carlos when the app starts; it cannot be
     configured"). Unset stays allowed, so an owner can clear one already
     stored. A bundle that already holds one is reported, never rewritten:
     those keys appear in the route's `overridden` list, and `env list` marks
     them.
  3. **One guard test.** For every launch composition function
     (`agentOwnedVars`, `storageVars`, `seedVars`, the rootfs and command-unit
     composers, `ttyVars`, `rootfsTTYVars`, `applyAgentVars`), the test feeds an environment holding a
     sentinel value for every stored name plus every listed name, and asserts
     that each name whose value changed or vanished is on the list. A new
     launch variable that is not added to the list fails CI.

  What remains is the host-local layer, which is the box's, not the bucket's:
  - **Exec routes:** the instance's own `<host>.env` wins over the rendered
    config (`instanceEnv`, `backend_exec.go:2995`). The override names are taken
    from the **actual launch environment of the generation that took the
    config**, which the backend already retains (`backend_exec.go:2797`), not by
    re-reading the files later (`LaunchLayers` reads them afresh,
    `backend_exec.go:3076`, so it describes the next launch, not this one)
    **(R3-2)**. The names recorded are the stored keys whose value in that
    environment is not the stored one.
  - **Unit routes:** a declared named unit with an unmanaged EnvironmentFile is
    already refused (`unmanaged-env-file`), and systemd lets EnvironmentFile
    values override `Environment=` lines, so the managed file wins. But
    systemd applies `UnsetEnvironment=` after all of that and can remove a
    stored key **(R3-1)**. The root pass's unit probe (`unitops.go:139`, today
    `Id`, `LoadState`, `EnvironmentFiles`) also reads `UnsetEnvironment`, and
    every stored key it names (as a bare name or as `NAME=value`) is recorded
    as overridden. For `carlos-app@` units carlos writes the unit itself; the
    builder confirms in the plan that its template loads no other environment
    file after the managed one and sets no `UnsetEnvironment`.

  So for a route, `overridden` = (stored names on `LaunchOwnedNames`) plus (for
  exec routes) the `<host>.env` shadowed names. Names only. A route with any
  overridden key reads `overridden`, never plain `delivered` (§5.6).

  The claim stops at the environment carlos hands the process. What an
  `ExecStart` wrapper or the program itself does with it afterwards is the
  app's, and the docs say so.

**What the verdict claims (R3-1, R3-2; Paul's cut, 2026-11-03).** A delivery
verdict is evidence about **the launch that took the config**, recorded at that
launch, and nothing later. `delivered` means: the stored versions were rendered,
a process started after they were written, and at that start no stored key was
overridden (by the launch-owned list, `<host>.env` as it then stood, or
`UnsetEnvironment`). It does not track the box afterwards. If someone later
edits `<host>.env` or a unit's `UnsetEnvironment` and the process restarts,
the verdict does not change until the next config delivery. The console and
CLI therefore show it as `delivered at <time>` (the process start), and the
docs say in one sentence that later changes made on the box itself are not
tracked. This is the cut Astra named in round 3: no claim about the current
process beyond that launch.

Liveness of the box itself is not this record's job. The console already reads
box heartbeats (`freshHeartbeats`, `apiplacements.go:294`); an ack from a box whose heartbeat is stale is reported as
`unknown (box not reporting)`, never as delivered.

### 5.6 The read

`GET /api/cli/apps/{account}/{app}/config/delivery?host=<host>`, same gate as
`config/effective` (§4.8, not team-reachable). For each box serving the host
(from the registry/instance records the console already holds):

```json
{
  "host": "shop.example.com",
  "stored": {"default": "cv1:…", "environment": "cv1:…", "overlay": "none"},
  "boxes": [
    {"box": "box-1", "verdict": "delivered",
     "ack": {"state": "delivered", "versions": {…}, "process": {…}, "at": "…"}}
  ]
}
```

Verdicts:

| Verdict | When |
|---|---|
| `delivered` | ack `delivered`, versions equal stored, and either a process started after `written` or the unit was asleep. Shown as `delivered at <time>` or `delivered (asleep)`; evidence as of that launch only (§5.5, **R3-2**) |
| `delivered (file)` | ack `delivered`, versions equal stored, exec route with no process record (§5.5) |
| `restart-pending` | ack `restart-pending`, versions equal stored: the file is current and the process has not been restarted onto it |
| `overridden` | as `delivered`, but `overridden` names keys whose value the process gets from a host-local layer instead **(R1-2)** |
| `pending` | versions differ; the answer carries the ack's own time so the reader sees how long the box has been behind **(R1-7)** |
| `draining` | the current config is running, but an older generation on the old config is not yet proven stopped; carries `outstanding` **(R2-3)** |
| `blocked` | ack `blocked` or `restart-failed`, with the reason and, from `last_confirmed`, the last confirmed delivery (§5.3) |
| `file-only` | ack `file-only`, versions equal |
| `not-delivered-by-carlos` | TCP-addr route not opted in |
| `unknown` | no ack, schema below 2, or the box is not reporting |

`config/effective` (§4.4) gains the same per-box verdicts when called with
`delivery=1`, so an adoption observer gets stored and delivered state in one
read.

The PUT's restart notice keeps its fields and gains nothing in Plan 2. The CLI
gains `--wait` on `env set` / `secrets set`: after the receipt it polls
`config/delivery` for the app's routes until every verdict is settled
(`delivered` in any form, `overridden`, `blocked`, `file-only`,
`not-delivered-by-carlos`), or a timeout (default 2 minutes, measured from the
write the command itself just made), and prints each route's outcome.
`restart-pending`, `pending`, `draining` and `unknown` are not settled; at the timeout they
are printed as they stand and the command exits non-zero.

There is no `stale` verdict **(R1-7)**. Telling "pending" from "stale" needs
the time the stored version was written, and neither store returns it
(`release.Store.Get` returns bytes and an etag, `internal/release/store.go:50`;
the generation object is app-wide and moves on a bare sync). Rather than invent
a clock, `pending` carries the box's last report time and the caller (or
`--wait`, from its own write) judges. Polling is the console reading acks the boxes already wrote; it adds
no box-side traffic.

### 5.7 Plan 2 tests

| Case | Expected |
|---|---|
| undelivered: stamped route, no declaration (#516) | `blocked`, reason `not-declared`, visible off-box |
| block after an earlier success | ack moves to `blocked`; verdict not `delivered` |
| changed default bundle, box not yet converged | `pending`, with the ack's time |
| changed environment bundle | same; today undetectable |
| wrong storage: ack for another host or box | not matched; that box `unknown` |
| file written, restart failed | `blocked`, `restart-failed` |
| process started before the file write | not `delivered` |
| unit asleep at delivery, woken later | `delivered (asleep)`, then still delivered; no ack write on wake |
| named unit inactive with a pending marker, restart fails | `restart-failed`, never `delivered (asleep)`; marker kept **(R1-5)** |
| `<host>.env` sets a stored key (exec route) | `overridden`, naming the key, no value **(R1-2)** |
| PUT setting `CARLOS_HOST` (or any listed name), any writer | 400 naming the key; nothing written **(R2-1)** |
| bundle already holding `CARLOS_HOST` | route reads `overridden` naming it; unset allowed **(R2-1)** |
| guard: each launch composer only changes listed names | fails if a composer sets or removes an unlisted name **(R2-1)** |
| named unit with `UnsetEnvironment=AGENT_TEAM`, stored `AGENT_TEAM` | `overridden`, naming `AGENT_TEAM` **(R3-1)** |
| exec override taken from the launching generation's environment | names match that launch even if `<host>.env` changes before the ack is written **(R3-2)** |
| `<host>.env` gains a stored key after delivery, then a crash restart | verdict unchanged, shown `delivered at <time>`; the documented limit **(R3-2)** |
| guard covers `ttyVars` and `rootfsTTYVars` (`TERM`) | listed **(R3-3)** |
| scheduler holds success for revision B, then a pass is refused, then B activates | refusal published at once; the held success is dropped; final ack is the refusal **(R1-4)** |
| team PUT with a stale `if_version` racing another team write | 412, nothing written **(R1-3)** |
| team PUT with `if_version: none` | 400 **(R1-3)** |
| overlap swap with the retiring generation's termination unproven | `draining`, then `delivered` once reaped; never `delivered` while it may run **(R2-3)** |
| retry finds a new key set by someone else to another value | recipe stops with a conflict **(R1-8)** |
| any console answer or audit row | no rendered-content hash, no `FileSHA256`; no versions in audit rows **(R1-1)** |
| crash restart after delivery | still `delivered`; no ack write |
| block after success | `blocked` carrying `last_confirmed`, worded as history; relay status labelled the same way |
| route held by a move | ordinary pass writes nothing; held render's ack carries schema 2 fields |
| fleet box | ack under `fleets/<fleet>/config-ack/`, read by the console |
| unchanged route over many agent passes | no bucket request (counting store) |
| unchanged route over many root passes | one GET per pass, no write (counting store) |
| box heartbeat stale | `unknown` |
| old agent (schema 1 ack) | `unknown` |
| reason text | always a code from the list; no tenant strings in acks |

Through production wiring: the root pass and agent run against a DirStore with
real registry rows, as the existing `sync_test.go` and `syncexec_test.go` do.

### 5.8 Plan 2 census

Touches the root binary's packages: `internal/appconfig` (ack shape),
`internal/host` (root pass and agent writers), `internal/rollout` (generation
on the deferred ack), and `internal/console` plus the root CLI for the read.
What root newly does: writes an ack on the stamped path (an existing write
class, to an existing prefix), writes on refusals, reads each unit route's ack
once per pass (its own prior output, parsed into a fixed struct and used only
for the change test), and reads a unit's `InvocationID` and start time from
systemd after restarting it. The ack read is the one new read; it is root's
own record under `control/` on platform boxes, which no tenant can write.
On a fleet box it is under `fleets/<fleet>/`, which **every** credential of
that fleet can write, so there it is fleet-writable telemetry **(R1-9)**. In
both cases root treats the prior ack as untrusted input: it is parsed into a
fixed struct; its `box` and `host` must match its key or it is ignored; it is
used only to decide whether to write and to carry `last_confirmed` forward;
it never selects a unit, a path or any other target, and never satisfies or
skips a delivery check. A forged prior ack on a fleet can at worst cause a
rewrite or a false `last_confirmed` on that fleet's own routes, which is the
fleet lying to itself; the console labels a fleet route's history as reported
by the fleet's boxes. It reads no
new tenant input: reason codes are fixed, unit names come from the declaration
file root already trusts. Run `make census-card`, brief Astra from
`docs/superpowers/reviews/REVIEW-BRIEF-TEMPLATE.md`, record the verdict on
#280.

### 5.9 Not in Plan 2

- A release waiting for its config (#490 item 1). The delivery record makes
  the wait possible; the release gate itself is #490's change.
- Backfilling named-unit declarations (#516 request 2). Plan 2 makes the
  undeclared routes visible; finding and fixing them per box is ops work.

## 6. Rollout

Plan 1 is additive and needs no switch: new response fields, a new optional
request field, a new read door. Older CLIs are unaffected. Release with the
next platform release; no roll ordering beyond the usual dev first.

## 7. Calls made in this draft (for Paul to check)

1. Version is a hash of the stored bytes, not the store's etag (§4.2).
2. Plain vars' digests include the value; documented as being as sensitive as
   the value (§4.3).
3. "Owner-only" means the existing config read gate, not a new Admin-only
   gate; flagged for review (§4.8).
4. Precondition in the JSON body, header as optional synonym (§4.5).
5. Audit rows are unchanged; no versions in them (§4.6, R1-1).
6. Acks are written on state change only. The agent caches the last one in
   memory; the root pass reads one ack per unit route per pass rather than
   keeping a root-owned cache file (§5.3).
7. No `stale` verdict; `pending` carries the box's report time and the
   caller judges (§5.6, R1-7).
8. `--wait` on `env set` / `secrets set` polls the console, not the boxes
   (§5.6).
9. Fleet boxes are in scope; their acks go under `fleets/<fleet>/`, which the
   store door already allows (§5.3).
10. A process is recorded only when config is delivered; later restarts and
    wakes never rewrite the ack. Only a unit carlos hibernated, with no
    pending restart, counts as delivered while asleep (§5.5, R1-5).
11. A block after a success keeps a `last_confirmed` section, worded as
    history, never as what is running now (§5.3, R1-6).
13. Team conditional writes cannot create an environment (§4.5, R1-3).
14. Writes refuse every name carlos sets at launch; unset of one stays
    allowed; stored ones are reported, not rewritten (§5.5, R2-1, Paul's
    choice of approach).
15. Delivery verdicts describe the launch that took the config, not the box
    afterwards (§5.5, R3-1/R3-2, Paul's cut).
12. Routes held by a move keep their ack owned by the move; held renders gain
    the schema 2 fields (§5.3).
