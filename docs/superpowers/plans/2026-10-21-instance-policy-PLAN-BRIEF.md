# Plan brief: instance sizes and egress allows (#328, #329)

For the three plan writers. The spec is
`docs/superpowers/specs/2026-10-21-instance-sizes-and-egress-design.md`
(rev 9, 2026-10-25: Paul's rulings 9 to 11 and §3a "Request budget"; rev 8 folded in what the plan writers found; rev 7 was Astra ACCEPT round 7, approved by Paul 2026-10-21). Its §0 rulings
and §8 calls are settled; do not reopen them. Passages marked "[Deferred by ruling 9]" are not in this build. Its §9 dispositions record
why each mechanism is shaped the way it is: read them before simplifying
anything.

## The three plans

| # | File | Covers |
|---|---|---|
| 1 | `2026-10-21-instance-policy-1-foundation.md` | The policy object (spec §3) as a signed record (sign, verify, revision, 72 h lifetime, re-sign on the door keys' loop), its validation, the one-writer lease (ruling 10), the operator door and audit (§6), the CLI (`apps set --egress-allow/--size`, `instances set --size`, `apps show`), the purge sweep and create-time clear (§3), the store door's read grant (§4.3 Transport), the policy key in the change index's app scope (§3a), and the agent converging the policy into registry columns on generation change and the backstop (pre-claim delivery). |
| 2 | `2026-10-21-instance-policy-2-egress.md` | The kernel proof first (§4.3), address validation in root (§4.1), root writing and re-asserting `IPAddressAllow=` on every start path and on a 30 s loop (§4.3), under claims no allow and `egress: not yet supported under claims` (ruling 9), the not-wholly-nested rail, `addrs` publication and the grant-time check and the gated report (§4.2, §3a), read-back and display (§4.4). |
| 3 | `2026-10-21-instance-policy-3-sizes.md` | The size table (§5.1), every validator (§5.3), the effective size as the box's tier source (§5.2, §5.3), live growth and the captured tier (§5.4), the cold-start-only memory shrink and swap rule (§5.4), `mem_total_mib` and the capacity check over the listed boxes (§5.5), read-back and display (§5.6). |

Build order: 1, then 2 (Tito is blocked on egress), then 3. Plans 2 and 3
consume plan 1's interfaces below and nothing else from each other, except
that both touch `internal/instancectl/server.go`'s start paths: plan 3
must say which of plan 2's additions it sits beside.

## Cross-plan interfaces (pinned here so the three plans agree)

Plan 1 produces these; plans 2 and 3 use them by these exact names.

- **Package `internal/apppolicy`** (new):
  - `const Prefix = "control/app-policy/"`; `func Key(sqid, app string) string`
    returns `Prefix + sqid + "/" + app + ".json"`.
  - `type Policy struct { V int \`json:"v"\`; Account string \`json:"account"\`; App string \`json:"app"\`; Revision uint64 \`json:"revision"\`; SignedAt time.Time \`json:"signed_at"\`; AppID string \`json:"app_id,omitempty"\`; EgressAllow []string \`json:"egress_allow,omitempty"\`; DefaultSize string \`json:"default_size,omitempty"\`; Sizes map[string]SizeOverride \`json:"sizes,omitempty"\` }` (rev 8: `Account`, `App`, `Revision`, `SignedAt` are the signed record's fields, as in `doorkey.Record`)
  - `type SizeOverride struct { Size string \`json:"size"\`; CreatedAt time.Time \`json:"created_at"\` }`
  - **The signed record** (spec §3 rev 8, the `internal/doorkey` precedent): `const Lifetime = 72 * time.Hour`; domain separator `carlos app-policy v1\n`; wire `{"payload": base64(Policy JSON), "sig": base64(ed25519 over domain+payload)}`.
    - `func Sign(priv ed25519.PrivateKey, p Policy) ([]byte, error)`
    - `func Verify(pub ed25519.PublicKey, wire []byte, now time.Time) (Policy, error)`: signature, shape, unexpired; errors wrap `ErrUnverifiable` or `ErrExpired`.
    - `func VerifyRevision(pub ed25519.PublicKey, wire []byte) (uint64, error)`: the revision of a validly signed record, expired or not.
    - `func VerifyKey(pub ed25519.PublicKey, wire []byte, now time.Time, sqid, app string) (Policy, error)`: `Verify` plus "the record names this account and app".
  - `func Get(ctx context.Context, s release.Store, pub ed25519.PublicKey, sqid, app string, now time.Time) (*Policy, string, error)`: the verified policy (`VerifyKey`). Nil policy and `os.ErrNotExist` when absent; nil policy, the ETag and `ErrUnverifiable` / `ErrExpired` when the object does not verify. The agent is its only box-side caller; root calls nothing in `apppolicy` in this build (ruling 9).
  - `func ListETags(ctx context.Context, s release.Store) (map[string]string, error)`: one listing of `Prefix`, `"<sqid>/<app>"` to ETag; `errors.ErrUnsupported` from a store that is not a `release.ETagLister`. Every production store lists, the fleet door's client included: plan 1 adds the store door's read-only `GET /store/etags`, scoped to the box's own `control/app-policy/<sqid>/` (Astra plan R3-4).
  - `func PutIfMatch(ctx context.Context, s release.Store, priv ed25519.PrivateKey, p Policy, etag string) error`: signs `p` and writes it at `Key(p.Account, p.App)`. The console's door signs every write at a revision one above the current, and re-signs every live policy on the door keys' 12-hour loop, both only while it holds the writer lease.
  - `AppID` is stamped by the console under claims and used only by the console's door (a predecessor's policy starts empty); no box reads it in this build.
- **Change index** (plan 1, spec §3a): `release.ChangeScope("control/app-policy/<sqid>/<app>.json")` is `"apps/<sqid>/<app>", true`, pinned in `TestChangeScope`. `provision.PolicyCache` (`NewPolicyCache(watch *release.ChangeWatch)`, set as `ReconcileConfig.Policies`) is the agent's only policy reader: a read on that app's generation move, a failed read's retry, or the backstop (one `ListETags`, GET only changed ETags), on every box including fleet-door boxes. An app first seen between backstops reuses the listing's absence only while its scope's generation is unchanged since the snapshot taken before that listing (Astra plan R3-2). No other plan reads the policy from the store.
- **Writer lease** (plan 1, ruling 10): `internal/lease` (the platform's one election, as the housekeeper uses it) at `control/app-policy-lease/lock.json` in the deployment bucket, TTL `lease.LeaseTTL` (15 min), renewed every TTL/3, released on SIGTERM; acquired lazily on the first signing. `console.PolicyLeaser`, `Config.PolicyLease` (its `PolicyLease` has `Err`, `Release`, `Lost` and `SafeUntil`, as `*lease.Held` does), `(*Server).policyWriter(ctx) (policyHolding, *doorRefusal)`, `policyAttempt(ctx, h policyHolding) (context.Context, context.CancelFunc, *doorRefusal)` (before every signing and every publication attempt: the same holding, live, inside its safe deadline; Astra plan R3-1), `policyHeld() bool`, `ReleasePolicyWriter(ctx)`. A second console refuses with 503 naming the lock's owner and expiry; after the holder's lease lapses it takes it and builds on the bucket's verified record. `CARLOS_DEPLOYMENT_DIR` deployments are sole (no lease). `(*Store).AppPolicyRowsContext(ctx) ([]AppPolicyRow, error)`: the console's recorded policies; plan 2's report reads live allows from it.
  - `func Delete(ctx context.Context, s release.Store, sqid, app string) error`. App creation clears the key before the app's row exists, in every mode; if the delete fails the create is refused as retryable (Astra plan R3-3).
  - `func (p Policy) Validate() error`: shape only (version, size names known to `cgroup.SizeByName`, at most 8 allows, each parsing under `egressaddr.Parse`).
- **Package `internal/egressaddr`** (new, plan 1 creates it because the door validates; plan 2 extends nothing in it, only calls it):
  - `func Parse(s string) (netip.Addr, error)`: single address, no CIDR, zone, port or hostname; unmaps v4-in-v6.
  - `func Allowed(a netip.Addr) error`: the spec §4.1 refusals and the "must be inside the fence" rule, against `FenceDeny`.
  - `var FenceDeny []netip.Prefix`: the instance templates' `IPAddressDeny=` ranges, one table; `internal/host/units_hardening_test.go` is changed to assert the templates and this table agree.
  - `func Normalize(in []string) ([]string, error)`: parse, refuse, dedupe, sort; the stored form.
- **Package `internal/cgroup`** (plan 1 adds only the names, so the door can validate; plan 3 owns the behaviour):
  - `type Size struct { Name string; Limit Limit; Shares Shares }`
  - `var Sizes []Size` in order small, standard, large, xlarge, with the spec §5.1 numbers. `standard` is exactly `TierDefault` and its current shares; `large` exactly `TierChildren` and its current shares.
  - `func SizeByName(name string) (Size, bool)`, `func SizeOf(l Limit) (Size, bool)`.
- **Registry columns** (plan 1 migrates and converges; plans 2 and 3 read):
  - `routes.egress_allow TEXT NOT NULL DEFAULT ''`: the normalized list, space-separated.
  - `routes.size TEXT NOT NULL DEFAULT ''`: the effective size name, `''` meaning the build's tier.
  - `routes.policy_expires_at INTEGER NOT NULL DEFAULT 0` (Astra plan R1-3): the verified record's `SignedAt + Lifetime`, unix seconds; `0` = none recorded. Before claims root treats a non-empty `egress_allow` whose expiry is `0` or past as no allow, so the record's lifetime holds on the box through a store outage and a restart. Under claims root reads neither egress column (ruling 9).
  - `func (r *Registry) SetPolicy(host, egressAllow, size string, expiresAt int64) error`, and the three fields on `registry.Route` as `EgressAllow string`, `Size string` and `PolicyExpiresAt int64`.
- **Door:** `PUT /api/cli/apps/{account}/{app}/policy` with body `{"egress_allow": [...] | null, "default_size": "..." | null, "size": {"host": "...", "value": "..."} | null}`, `If-Match` the policy ETag (or `If-None-Match: *`); reply `{"policy": {...}, "etag": "...", "not_checked": [...], "stale_overrides": [...]}`, where plan 2 fills `not_checked` (through plan 1's `checkEgressGrant` stub) and adds `egress_conflicts` to the GET reply, and plan 3 adds `committed`. `GET` on the same path answers the same shape. Gate: `apiSystemRoller`, empty `svcrole.Set{}`. Audit before write; refuse if the audit write fails.
- **Agent hooks** (plan 1's `internal/provision`): `ReconcileConfig.PolicyChanged func(host string)` (plan 3 sets it to the activator's `NoteSize`); `PolicyReadStates() map[string]string` (plan 2 reports it).
- **Sidecar members** (`Kind "sidecar"` rows) get no policy, and any such row makes a box not wholly nested (spec §4.3 rev 8): plan 1 leaves their columns empty, plan 2 writes no allow on that box before claims.
- **Egress under claims** (plan 2, ruling 9): `instancectl.EgressSource` is `func(ctx, host string) (EgressPolicy, error)`; `EgressPolicy{Allow []string; Closed string; Detail string}`, `Detail` carried into `EgressReport.Detail` (Astra plan R2-4). With claims on, root's source answers every host `Closed: "under_claims"`, `Detail: "not yet supported under claims"` (shown as `egress: not yet supported under claims`): every assert's desired list is empty, a held allow is reset, an empty slice is never written.
- **Sizes under claims:** no live change; a new size takes effect at the host's next start (spec §5.4 rev 8). No plan implements a below-tier CLI warning (spec §5.2 rev 8 drops it).

Any name a plan needs that is not here is that plan's to choose and pin in
its own Interfaces blocks.

## Rules every plan carries in its Global Constraints

- Go; module `github.com/carlosframework/platform`. Leave `GOCACHE` at its
  default. Scratch under `$TMPDIR`. Socket tests: `TMPDIR=/tmp/g`.
- **Local tests are targeted:** only touched packages, with `-run`. Never
  `make test`, never the whole console or host suite locally; CI runs the
  full gate (`.amadan/test-gate.sh`). Exceptions: the privileged kernel
  test (plan 2 Task 1) runs on the root runner.
- **Parallel tests** (main as of 4f55bfb): new tests in `internal/host`,
  `internal/activator`, `internal/console`, `moveprobe` call `t.Parallel()`
  unless they set env (`t.Setenv`), cwd, umask, log output or package vars,
  reach `edge.SecureUnixListen`, or listen on TCP (activator). No top-level
  test may depend on another having run first. A new test slower than a
  few seconds in console or root refreshes `.amadan/test-weights.tsv` with
  `.amadan/test-weights.sh`.
- **Cross-compile:** CI builds darwin and windows. Linux-only syscalls in
  `internal/host` or `internal/instancectl` need `//go:build linux` and a
  `!linux` stub.
- **Root code** (`internal/instancectl`, root's paths in `internal/host`,
  and packages in root's build graph): the plan ends with a census task in
  the #369 approval flow (AGENTS.md "The census: an approval, not a
  decision"): `make census-card`, a CLAIMS file, `make census-propose
  NAME=<branch> CLAIMS=<file>`, the card shown to Paul for approval; rows
  of a decision class (`reads`, `new`, `removed`, `other`) are written by
  hand and ruled on #280. The tool appends the overlay to
  `testdata/plan14-root-reads-chain.tsv`, so it loads after
  `ci-speed-activator`, `securelisten-337` and every earlier overlay (plan
  1's, then 2's, then 3's).
- **Request budget** (spec §3a, ruling 11): no reader polls the policy on
  its own timer. Steady state with nothing written, added per box per day:
  at most 48 LISTs and 0 GETs; per console per day: 2 GETs per live policy
  (the re-sign) plus 48 LISTs (plan 2's report). Root reads no store for
  egress; sizes add no store request. Each plan has a counting-store test
  that pins its part and fails on any increase. The writer lease's renewals
  (288 PUTs a day on the one writer console) go through `internal/lease`,
  outside the counted store, and are stated in plan 1 Task 8.
- **One policy writer per bucket** (ruling 10): nothing signs a policy
  without the writer lease; a second console refuses and names the holder.
- **Claims** (ruling 9): no plan builds root's claim-mode egress source; with
  claims on root writes no allow and says so. Sizes under claims are
  unchanged: a new size waits for the next start.
- **Console invariant** (main 521c6ee): a new door or worker fixture in
  `TestClaimConsoleMutationInvariant` that uses `t.Setenv` or swaps
  process-wide state is listed in `claimSerialDoors` with its reason and
  calls `claimMustRunAlone(t, ...)` before the swap.
- **Production-wired witnesses:** claim and root behaviour is tested
  through the real control service, units and wiring, not fixtures or
  sleeps.
- **Privileged tests** run on the root runner:
  `//go:build linux && rootrunner`, run with
  `~/.cache/tmp/claude-1001/own/after236/root-runner.py --worktree DIR --pkg ./internal/x --run REGEX`
  with the sandbox off; read `root-runner-contract.md` beside the script.
- **User-facing strings** (CLI output, door error messages a person
  reads, alert text) are collected in the plan's last task for copy review
  (the `copy-review` skill) before merge. Plain English, no em dashes, a
  full stop and a new sentence instead. Internal error fragments and JSON
  keys are not copy.
- **No tenant names** in code, tests or comments: neutral examples
  (`shop-a.example.com`, `10.0.5.20`).
- **Commits** per task, ending with
  `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.
- Nothing is on by default: with no policy object, every unit, slice and
  probe line is byte-identical to main. Each plan has a task that proves
  it for its part.
