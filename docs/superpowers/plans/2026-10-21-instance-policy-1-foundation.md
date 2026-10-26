# Instance policy, plan 1 of 3: foundation. Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** The operator-only per-app policy object (`control/app-policy/<sqid>/<app>.json`), signed with the release key, with its validation, its door, CLI, audit, re-sign loop, the one-writer lease, purge and create-time clear, its read path for fleet-door boxes, and the agent verifying it and converging it into registry columns (the allow, the size and the record's expiry), so plans 2 (egress) and 3 (sizes) only have to read it.

**Architecture:** Two small leaf packages (`internal/egressaddr`, `internal/apppolicy`) plus size names in `internal/cgroup` hold every rule. The object is a signed, revisioned, expiring record on the `internal/doorkey` pattern (spec §3): the console signs it on every door write with a revision one above the current, and re-signs every live policy on the door keys' 12-hour loop. Only the console holding the bucket's policy writer lease signs (ruling 10): the platform's one lease mechanism, `internal/lease` (`control/app-policy-lease/lock.json`), reused as the housekeeper reuses it. The console writes through one CAS door gated by `apiSystemRoller`, auditing first. Every policy write bumps the app's change-index scope (ruling 11, spec §3a), so the agent's `provision.Reconcile` re-reads an app's policy only when that app's generation moved, plus one LIST of `control/app-policy/` on the 30-minute backstop; it verifies what it reads and converges `routes.egress_allow` / `routes.size` / `routes.policy_expires_at` on every instance row of the app. Nothing on the box enforces anything in this plan.

**Tech Stack:** Go, SQLite (modernc), `net/netip`, `crypto/ed25519`, the existing `release.Store` contract and change index (`release.ChangeScope`, `ChangeWatch`), `internal/lease` (litestream's S3 leaser).

**Spec:** `docs/superpowers/specs/2026-10-21-instance-sizes-and-egress-design.md` (rev 9, approved; read §0 rulings 9 to 11 and §3a first; passages marked "[Deferred by ruling 9]" are not in this build). Brief: `docs/superpowers/plans/2026-10-21-instance-policy-PLAN-BRIEF.md`. The change index: `docs/superpowers/specs/2026-10-21-s3-change-index-design.md`.

## Global Constraints

- Go; module `github.com/carlosframework/platform`. Leave `GOCACHE` at its default. Scratch under `$TMPDIR`. Socket tests: `TMPDIR=/tmp/g`.
- Local tests are targeted: only touched packages, with `-run`. Never `make test`, never the whole console or host suite locally; CI runs the full gate (`.amadan/test-gate.sh`).
- New tests in `internal/host`, `internal/activator`, `internal/console`, `moveprobe` call `t.Parallel()` unless they set env, cwd, umask, log output or package vars, reach `edge.SecureUnixListen`, or listen on TCP (activator). No test depends on another having run. A new console test slower than a few seconds refreshes `.amadan/test-weights.tsv` with `.amadan/test-weights.sh`.
- Cross-compile: CI builds darwin and windows. Nothing in this plan may need `//go:build linux`; the new packages are pure Go.
- Root code: this plan changes packages in root's build graph (`internal/registry`, `internal/provision`, `internal/release`, `internal/cgroup`, and the new `internal/apppolicy`), so it ends with a census task (Task 14) in the #369 approval flow (AGENTS.md "The census: an approval, not a decision"): `make census-card`, a CLAIMS file, `make census-propose NAME=<branch> CLAIMS=<file>`, the card shown to Paul. The overlay is appended to `testdata/plan14-root-reads-chain.tsv`, so it loads after `ci-speed-activator`, `securelisten-337` and every overlay already chained.
- Request budget (spec §3a, ruling 11): no reader polls the policy on its own timer. Steady state with nothing written, added per box per day: at most 48 LISTs (the backstop's `ListETags` of `control/app-policy/`) and 0 GETs; per console per day: 2 GETs per live policy (the re-sign) and no LIST of its own (plan 2's report owns the console's 48). Tasks 7 and 10 pin these with counting-store tests that fail on any increase; Task 7 also runs the box's day through the real store door (a fleet box lists the same way, Task 5). The writer lease's own requests go through `internal/lease`'s S3 client, not `release.Store`, and are stated in Task 8.
- One policy writer per bucket (ruling 10): nothing signs a policy (door write or re-sign) without the writer lease held (Task 8). A second console refuses and names the holder. Every signing and every publication attempt, retries included, first rechecks that the same holding is live and inside its safe deadline (`policyAttempt`, Task 8); a lost holding aborts the write and never retries over another writer's content.
- Production-wired witnesses: the fleet-door read and its daily request count are tested through a real `edge.Edge` store door and the real `fleetapi` client; the door through the real console mux; reconcile through a real `DirStore` and registry.
- User-facing strings (CLI output, door error messages a person reads, audit details shown in the activity tab, README prose) are collected in Task 15 for copy review before merge. Plain English, no em dashes. Internal error fragments, log lines and JSON keys are not copy.
- No tenant names in new code, tests or comments: `shop`, `shop-a.example.com`, `10.0.5.20`, `fd00:5::20`. (Existing fixtures that carry other names are reused as they are.)
- Commit per task, message ending `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.
- Nothing is on by default: with no policy object every registry row, fingerprint, edges file, unit and slice is byte-identical to main (Task 13 proves this plan's part).
- Pinned names (brief, "Cross-plan interfaces") are used exactly. Names this plan adds are pinned in each task's Interfaces block.

## Review Focus

1. **A host name deleted and recreated** keeps its old override in the object. Expect: the new instance runs at the app default; `apps show` marks the entry stale; the next policy write drops it. Tests: Task 7 `TestReconcileIgnoresAnOverrideForAnotherIncarnation`, Task 9 `TestPolicyGetMarksAndPutDropsStaleOverrides`.
2. **A fleet-door box behind an edge that predates the grant** gets a bare 404 for the policy key. Expect: "policy unreadable", columns cleared, never "no policy" silently treated as known. Test: Task 5 `TestPolicyRefusalFromAnOldDoorIsNotAbsence`.
3. **A second console on the same bucket** (an HA pair someone set up, a restored console left running). Expect: it refuses every policy write and re-sign, naming the holder; once the holder's lease lapses it takes the lease and builds on the bucket's verified record, never on its own stale table. (Two operators on one console still get 412: Task 9 `TestPolicyPutIsCompareAndSwap`.) Test: Task 10 `TestPolicyWriterLeaseIsOneConsolePerBucket`.
4. **A transient store failure during a policy read, or a box whose change index is disarmed.** Expect: existing columns left as they are (a revoke is not invented, an allow is not dropped) until the recorded expiry passes, then cleared; the failed read is retried on the next pass; a corrupt or refused object, by contrast, fails closed; a disarmed box converges a change at the next backstop (within 33 minutes), never by polling. Tests: Task 7 `TestReconcilePolicyReadFailures`, `TestPolicyReadsWithTheIndexDisarmedWaitForTheBackstop`.
5. **`--egress-allow 10.0.5.20:5432`, a CIDR, a hostname or a public address.** Expect: refused before any request, naming why. Tests: Task 1 `TestParseRefusesNonAddresses`, Task 12 `TestAppsSetPolicyRefusesClientSide`.

## Boundary verification (spec §3 precondition), recorded

What was checked on main at `b06ce419`, and what this plan does about it:

- **Bucket policy and IAM (`infra/`).** `infra/modules/deployment-buckets/main.tf` carries no Deny on `control/` beyond box evidence and fences. Writes come from IAM grants: the box role (`region-host/main.tf:166`, `region-remote-host/main.tf:85`, `s3:PutObject`/`DeleteObject` on `deployment_bucket/*`) and the console, which runs on a box. Object-store credentials an app receives are scoped to `store_bucket_prefix*` buckets (`region-host/main.tf:606-622`), never the deployment bucket. App tokens, instance tokens, deploy credentials (#229) and member sessions are console bearer tokens with no bucket credential. **So no app, build, instance or member credential can write `control/app-policy/` directly. Holds; no infra change.**
- **Store door (`internal/edge/storedoor.go:529`).** `aclWrite` grants only `fleets/<fleet>/**` and `apps/<sqid>/<app>/{logs,errors,analytics}/**`. It never answers true for `control/`. **Holds;** Task 5 pins it with matrix rows. Task 5 adds one read-only, account-scoped ETag listing of `control/app-policy/<sqid>/` (Astra plan R3-4); nothing it adds writes.
- **Console mutation boundary (`internal/hostops/mutation_boundary.go`, `mutation_classifier.go:100-160`).** With host claims on, `s.cfg.Releases` is the boundary, and an unreviewed key is refused (`ErrUnclassified`). `control/app-policy/` is unreviewed today, so **the console's own policy door would be refused under claims.** Task 6 classifies it as app-scoped (the `control/door-keys/` shape) for `Put` and `Delete` only.
- **The writer lease (Task 8).** `control/app-policy-lease/lock.json` in the deployment bucket, written by `internal/lease` through its own S3 client (the housekeeper's `control/housekeeper-lease/lock.json` precedent), so it never passes the console's mutation boundary and needs no classifier row, as the housekeeper's lock does not. The console's role already has `s3:GetObject`/`PutObject`/`DeleteObject` on `deployment_bucket/*` (`region-host/main.tf:166`). **One gap, stated:** where `store_bucket_prefix` is set (flagship), the store policy's explicit Deny of `s3:DeleteObject` on the deployment bucket (`region-host/main.tf:669`, the 2026-09-09 lease outage; hand-fixed on the live role, still on main) refuses the lease's release, so a restarted console waits out `lease.LeaseTTL` (15 minutes) before it may write policies again. No infra change in this plan; it is raised with the spec author.
- **Console doors.** After this plan, only four call sites touch the key: the operator door and the re-sign pass (writes, both in `apipolicy.go`), the purge sweep (delete) and app create (delete). Task 6 adds a source test that keeps it so.
- **The agent can write the key.** The agent (`carlos-edge.service`, no `IPAddressDeny`) reaches IMDS and so holds the box role, which can write `control/app-policy/`. The same is true of flat exec children and of `carlos-app@` units granted `host_role`. Before claims this is the trust the spec already gives the agent. Under claims it is not, so spec §3 makes the object a signed record on the `internal/doorkey` precedent (discussion #171): Task 3 signs and verifies, Task 9 signs on every write, Task 10 re-signs, and Task 7 verifies before converging. A bucket writer can then only delete the object, replay an older signed one, or corrupt it. Root reads none of it under claims in this build: ruling 9 defers claim-mode egress, so with claims on root writes no allow at all (plan 2 Task 6); the root-side verification, revision floor and incarnation binding are that follow-up's.

## Interfaces produced for plans 2 and 3

Everything in the brief's "Cross-plan interfaces", plus:

- `release.AppPolicyPrefix = "control/app-policy/"`, `release.AppPolicyKey(acct, app string) string`. `apppolicy.Prefix` and `apppolicy.Key` are these (release cannot import apppolicy, and the purge sweep lives in release).
- `release.ErrRefused`: a store that can tell a refusal from absence returns an error wrapping it. Only `fleetapi` does, and only for keys under `release.AppPolicyPrefix`.
- The signed record (Task 3; the brief pins `Sign`, `Verify`, `VerifyRevision`, `Lifetime`, `Revision`, `SignedAt`): `apppolicy.ErrInvalid`, `ErrUnverifiable`, `ErrExpired`; `MaxClockSkew = 5 * time.Minute`; `func VerifyKey(pub ed25519.PublicKey, wire []byte, now time.Time, sqid, app string) (Policy, error)` (`Verify` plus "the record names this key's account and app"; the agent's reads go through it via `Get`; root calls nothing here in this build, ruling 9); `func (p Policy) Expired(now time.Time) bool`; `func GetForUpdate(ctx, s, pub, sqid, app) (*Policy, []byte, string, error)` (console only: signed records whether expired or not, with their bytes); `func OpenKey(pub ed25519.PublicKey, wire []byte, sqid, app string) (Policy, error)` (console only: `VerifyKey` without the expiry, for bytes the console recorded); `func PutWire(ctx context.Context, s release.Store, sqid, app string, wire []byte, etag string) (string, error)` (console only: writes bytes already signed and recorded); `apppolicy.PutIfMatchETag(...) (string, error)`; `apppolicy.Present(ctx, s) (map[string]bool, error)`; `apppolicy.ListETags(ctx, s) (map[string]string, error)` (key `<sqid>/<app>` to the object's ETag, one listing; `errors.ErrUnsupported` from a store that is not a `release.ETagLister`); `(*Policy).SizeFor(host string, createdAt time.Time) string`; `(*Policy).EgressColumn() string`.
- `release.ChangeScope("control/app-policy/<sqid>/<app>.json") == "apps/<sqid>/<app>", true` (Task 3, spec §3a): every policy write and delete bumps the app's generation through the concrete stores' existing hook.
- `provision.PolicyCache` (Task 7): the agent's long-lived policy reader, `NewPolicyCache(watch *release.ChangeWatch) *PolicyCache`, set as `ReconcileConfig.Policies`. Plans 2 and 3 never read the store for policy; they read the columns.
- The writer lease (Task 8): `console.PolicyLeaser` and `Config.PolicyLease`; `const appPolicyLeasePrefix = "control/app-policy-lease"`; `func (s *Server) policyWriter(ctx context.Context) (policyHolding, *doorRefusal)`; `func (s *Server) policyAttempt(ctx context.Context, h policyHolding) (context.Context, context.CancelFunc, *doorRefusal)`; `func (s *Server) ReleasePolicyWriter(ctx context.Context)`. Plan 2's report runs only while `s.policyHeld()` is true.
- `func (s *Store) AppPolicyRowsContext(ctx context.Context) ([]AppPolicyRow, error)` (Task 9): every recorded policy that is synced or pending, with its `synced_etag` and `Pending` (Astra plan R4-2); plan 2's report reads the live allows from it, not from the bucket.
- `egressaddr.MaxAllow = 8`; `cgroup.SizeNames() []string`.
- Store door: a 404 for a granted, absent policy key carries `Carlos-Store-Absent: 1`. `GET /store/etags?prefix=` (Task 5) answers the box's own `control/app-policy/<sqid>/` keys with their ETags, and `fleetapi`'s store is a `release.ETagLister` over it, so a fleet box's backstop is one LIST and GETs only changed policies.
- Console: `func (s *Server) checkEgressGrant(ctx context.Context, acct *Account, app string, old, next []string) (notChecked []string, status int, msg string)` in `internal/console/apipolicy.go`. `old` is the stored list, `next` the normalized new one. **Plan 1's body is a stub returning `[]string{}, 0, ""`. Plan 2 fills it** (the fleet-address check, §4.2, on `next` minus `old`). It is called whenever the request carries `egress_allow`; a non-zero `status` refuses with `msg` before the audit. The reply's `not_checked` is its first return.
- Plan 3 inserts its capacity check (§5.5) in `handleAPIPolicyPut` after size validation and before `checkEgressGrant`. There is no below-tier CLI warning (spec §5.2 rev 8 drops it; the console cannot see a build's `children` bit), and no plan implements one.
- `provision.Reconcile` writes `routes.size` = the configured size only (`''` = nothing configured = the build's tier). Resolving `''` against the build is plan 3's.
- `provision.ReconcileConfig.PolicyChanged func(host string)`: called after each successful (not dry-run) `SetPolicy` that changed `egress_allow` or `size` (not one that moved only the expiry), nil = no call. Plan 3 sets it to the activator's `NoteSize`.
- `registry.Route.PolicyExpiresAt int64` (`routes.policy_expires_at`, unix seconds, `0` = none recorded) and `SetPolicy(host, egressAllow, size string, expiresAt int64)` (brief, Astra plan R1): the verified record's `SignedAt + Lifetime`, converged beside the two columns. Plan 2's pre-claim source treats an allow whose expiry is `0` or past as no allow, so a store outage longer than the lifetime closes it on the box (Astra plan R1-3).
- Policy unreadable, unverifiable or expired on the agent path: columns cleared, the log line `provision: <acct>/<app>: policy <word>: <reason>` with `<word>` one of `unreadable`, `unverifiable`, `expired`, and the word published by `func PolicyReadStates() map[string]string` (key `<sqid>/<app>`, value `policy unreadable` / `policy unverifiable` / `policy expired`; absent when the last pass read the app's policy cleanly). Plan 2 Task 11 carries it to the status snapshot.
- Sidecar members (`Kind "sidecar"` rows, `ReconcileSidecars`) get no policy: the columns stay `''` and `0` (spec §4.3 rev 8). Plan 2 counts any such row as making the box not wholly nested.

---

### Task 1: `internal/egressaddr`

**Files:**
- Create: `internal/egressaddr/egressaddr.go`
- Test: `internal/egressaddr/egressaddr_test.go`
- Modify: `internal/host/units_hardening_test.go` (add one test after `TestInstanceDenyCoversTheDocEngineFence`, line ~107)

**Interfaces:**
- Produces (pinned): `Parse(s string) (netip.Addr, error)`, `Allowed(a netip.Addr) error`, `var FenceDeny []netip.Prefix`, `Normalize(in []string) ([]string, error)`; plus `const MaxAllow = 8`.

`FenceDeny`, in this order (the template line with `localhost` and `multicast` expanded the way systemd does):
`127.0.0.0/8 ::1/128 224.0.0.0/4 ff00::/8 0.0.0.0/8 10.0.0.0/8 100.64.0.0/10 169.254.0.0/16 169.254.169.254/32 172.16.0.0/12 192.0.0.0/24 192.168.0.0/16 198.18.0.0/15 240.0.0.0/4 64:ff9b::/96 fc00::/7 fd00:ec2::254/128 fe80::/10 fec0::/10`.

Error text (copy, Task 15), as named constants in the file:

| const | text |
|---|---|
| `msgEmpty` | `an address is empty` |
| `msgRange` | `%q is a range. Allow single addresses only` |
| `msgPort` | `%q has a port. An allow opens an address, never a port` |
| `msgZone` | `%q has a zone. Name the address without it` |
| `msgNotAddr` | `%q is not an IP address` |
| `msgLoopback` | `%s is a loopback address` |
| `msgUnspecified` | `%s is the unspecified address` |
| `msgMetadata` | `%s is the cloud metadata service` |
| `msgLinkLocal` | `%s is link-local` |
| `msgMulticast` | `%s is a multicast address` |
| `msgReserved` | `%s is in %s, a reserved range` |
| `msgNAT64` | `%s is in the NAT64 prefix 64:ff9b::/96, which reaches any IPv4 address` |
| `msgPublic` | `%s is a public address and is already reachable. No allow is needed` |
| `msgTooMany` | `at most %d addresses per app (%d given)` |

- [ ] **Step 1: Write the failing tests**

```go
func TestParseRefusesNonAddresses(t *testing.T) {
	for in, want := range map[string]string{
		"": "an address is empty", "10.0.5.0/24": "is a range", "10.0.5.20:5432": "has a port",
		"[fd00:5::20]:80": "has a port", "fe80::1%eth0": "has a zone", "db.example.com": "is not an IP address",
		"010.0.5.20": "is not an IP address",
	} { /* Parse(in) errors and the message contains want */ }
}
func TestParseUnmapsAndCanonicalizes(t *testing.T) {
	// "::ffff:10.0.5.20" -> 10.0.5.20 (Is4); " 10.0.5.20 " -> 10.0.5.20; "FD00:5::20" -> fd00:5::20
}
func TestAllowedRefusesEveryClass(t *testing.T) {
	refused := map[string]string{
		"127.0.0.1": "loopback", "::1": "loopback", "0.0.0.0": "unspecified", "::": "unspecified",
		"169.254.169.254": "metadata", "fd00:ec2::254": "metadata", "169.254.1.1": "link-local",
		"fe80::1": "link-local", "224.0.0.1": "multicast", "ff02::1": "multicast",
		"0.1.2.3": "reserved", "192.0.0.8": "reserved", "198.18.0.1": "reserved", "240.0.0.1": "reserved",
		"255.255.255.255": "reserved", "fec0::1": "reserved", "64:ff9b::a00:514": "NAT64",
		"8.8.8.8": "already reachable", "2001:db8::1": "already reachable",
	}
	allowed := []string{"10.0.5.20", "100.64.0.9", "172.16.3.4", "192.168.1.10", "fd00:5::20", "fc00::1", "fd00:ec2::253"}
	// each refused address: Allowed errors and the message contains the class word
	// each allowed address: Allowed returns nil
}
func TestEveryAllowedAddressIsInsideTheFence(t *testing.T) {
	// for each `allowed` above, some FenceDeny prefix contains it
}
func TestNormalize(t *testing.T) {
	// ["fd00:5::20","10.0.5.20","10.0.5.20",""] -> ["10.0.5.20","fd00:5::20"] (v4 before v6, dupes and empties gone)
	// nil and [""] -> nil, nil
	// nine distinct private addresses -> error containing "at most 8 addresses per app (9 given)"
	// ["10.0.5.20","8.8.8.8"] -> error containing "8.8.8.8 is a public address"
}
```

In `internal/host/units_hardening_test.go`:

```go
// The fence the templates write and the table an allow must fall inside
// (egressaddr.FenceDeny) are one list.
func TestInstanceFenceIsEgressaddrFenceDeny(t *testing.T) {
	t.Parallel()
	// For each of the six template names in TestNamespaceBlockCarriesTheHardening,
	// and for claimBoundTemplate's text (claimunit_template.go:48): take the
	// IPAddressDeny= line's fields, expand "localhost" -> 127.0.0.0/8 ::1/128 and
	// "multicast" -> 224.0.0.0/4 ff00::/8, parse each with netip.ParsePrefix, and
	// assert the set equals the set of egressaddr.FenceDeny exactly.
}
```

- [ ] **Step 2: Run them and see them fail**

Run: `go test ./internal/egressaddr ./internal/host -run 'TestParse|TestAllowed|TestEveryAllowed|TestNormalize|TestInstanceFenceIsEgressaddrFenceDeny'`
Expected: FAIL, package `egressaddr` does not exist.

- [ ] **Step 3: Implement `internal/egressaddr/egressaddr.go`**

Package comment: what the package is for (the one rule set the console door and root both apply, spec §4.1), and that `FenceDeny` is pinned to the templates by the host test. `Parse`: trim; empty refused; contains `/` → range; `netip.ParseAddrPort` succeeds → port; `netip.ParseAddr` fails → not an address; `Zone() != ""` → zone; return `a.Unmap()`. `Allowed` checks in the order of the test table: loopback, unspecified, the two metadata addresses, `IsLinkLocalUnicast`, `IsMulticast`, the reserved prefixes (`0.0.0.0/8 192.0.0.0/24 198.18.0.0/15 240.0.0.0/4 fec0::/10`), NAT64, then "inside some `FenceDeny` prefix" else public. `Normalize`: Parse and Allowed each non-empty trimmed entry, dedupe on the `netip.Addr`, sort with `netip.Addr.Compare`, count against `MaxAllow` after the dedupe, return `a.String()` forms; empty result is `nil`. Do not import `internal/instancectl` (root's package): `ResolverAllowed` is mirrored, not called, and the comment says so.

- [ ] **Step 4: Run the tests and see them pass**

Same command. Expected: PASS.

- [ ] **Step 5: Commit**

```bash
git add internal/egressaddr internal/host/units_hardening_test.go
git commit -m "egressaddr: the egress-allow address rules and the fence table (#328)"
```

---

### Task 2: Size names in `internal/cgroup`

**Files:**
- Create: `internal/cgroup/sizes.go`
- Test: `internal/cgroup/sizes_test.go`

**Interfaces:**
- Produces (pinned): `type Size struct { Name string; Limit Limit; Shares Shares }`, `var Sizes []Size`, `SizeByName(name string) (Size, bool)`, `SizeOf(l Limit) (Size, bool)`; plus `SizeNames() []string` (`["small","standard","large","xlarge"]`, for messages).
- Plan 1 changes no behaviour: `TierDefault`, `TierChildren`, `SharesOf` and `HighOf` are untouched.

| Name | `Limit.MemoryMax` | `Shares{CPUWeight, CPUQuotaPercent, IOWeight}` |
|---|---|---|
| `small` | `256 << 20` | `{50, 50, 50}` |
| `standard` | `512 << 20` | `{100, 100, 100}` |
| `large` | `1 << 30` | `{100, 200, 100}` |
| `xlarge` | `2 << 30` | `{200, 400, 200}` |

Every cell is a literal. The table never names `TierDefault`, `TierChildren`, `SharesOf` or `HighOf`: plan 3 Task 1 derives the tiers and `SharesOf` from this table, so a table built from them would then be a Go initialization cycle (Astra plan R1-10). The test, not the initializer, keeps `standard` and `large` equal to today's tiers.

- [ ] **Step 1: Write the failing tests**

```go
func TestSizesTable(t *testing.T) {
	// names in order small, standard, large, xlarge; the four rows above exactly
	// Sizes[1].Limit == TierDefault && Sizes[1].Shares == SharesOf(TierDefault)
	// Sizes[2].Limit == TierChildren && Sizes[2].Shares == SharesOf(TierChildren)
	// SizeByName: each name ok; "", "Large", "default", "medium" not ok
	// SizeOf(TierDefault).Name == "standard"; SizeOf(Limit{MemoryMax: 3 << 30}) not ok
	// SizeNames() == []string{"small","standard","large","xlarge"}
}
func TestSizesTableIsLiteral(t *testing.T) {
	// go/parser over sizes.go: the initializer of `Sizes` contains no identifier
	// TierDefault, TierChildren, SharesOf or HighOf (plan 3 derives those from it)
}
```

- [ ] **Step 2: Run, fail:** `go test ./internal/cgroup -run 'TestSizesTable'` → FAIL (undefined).
- [ ] **Step 3: Implement `sizes.go`** with the literal rows above. Comment: plan 3 makes this the source of every number (spec §5.1) and derives `TierDefault`, `TierChildren` and `SharesOf` from it, which is why the rows are literals; today only the console validates against it.
- [ ] **Step 4: Run, pass.**
- [ ] **Step 5: Commit** `cgroup: size names (#329)`.

---

### Task 3: `internal/apppolicy`, the signed record, and its key in `release`

**Files:**
- Modify: `internal/release/store.go:37` (add `ErrRefused` beside `ErrCASConflict`)
- Modify: `internal/release/release.go:255-266` (add `AppPolicyPrefix`, `AppPolicyKey` beside `LedgerAppPrefix`; extend `AppPrefix`'s comment to name it)
- Modify: `internal/release/changeindex.go:50-75` (`ChangeScope`: the policy row; its doc comment's scope list)
- Create: `internal/apppolicy/apppolicy.go` (the object, store calls), `internal/apppolicy/signed.go` (sign and verify)
- Test: `internal/apppolicy/apppolicy_test.go`, `internal/apppolicy/signed_test.go`, `internal/release/changeindex_test.go` (`TestChangeScope`'s table), `internal/apppolicy/changeindex_test.go` (package `apppolicy`: it calls `apppolicy.PutIfMatch`, and `apppolicy` imports `release`, so it cannot live in `package release`, Astra plan R7-1)

**Interfaces:**
- Consumes: Task 1 `egressaddr.Parse`, `MaxAllow`; Task 2 `cgroup.SizeByName`; `release.ValidAccount`, `release.ValidApp`.
- Produces (pinned in the brief): `Prefix`, `Key`, `Policy`, `SizeOverride`, `Get`, `PutIfMatch`, `Delete`, `(Policy).Validate`, `Sign`, `Verify`, `VerifyRevision`, `Lifetime`. Their exact forms:
  - `type Policy struct { V int "v"; Account string "account"; App string "app"; Revision uint64 "revision"; SignedAt time.Time "signed_at"; AppID string "app_id,omitempty"; EgressAllow []string "egress_allow,omitempty"; DefaultSize string "default_size,omitempty"; Sizes map[string]SizeOverride "sizes,omitempty" }` (JSON tags as quoted). `Account` and `App` are the doorkey record's binding: a signed record names the key it was signed for, so a record copied to another app's key is refused (`edge/doorkeys.go:160`).
  - `const Lifetime = 72 * time.Hour`; `const domain = "carlos app-policy v1\n"` (unexported, as in `doorkey`); `const MaxClockSkew = 5 * time.Minute`
  - `func Sign(priv ed25519.PrivateKey, p Policy) ([]byte, error)`
  - `func Verify(pub ed25519.PublicKey, wire []byte, now time.Time) (Policy, error)`
  - `func VerifyRevision(pub ed25519.PublicKey, wire []byte) (uint64, error)`
  - `func VerifyKey(pub ed25519.PublicKey, wire []byte, now time.Time, sqid, app string) (Policy, error)`
  - `func (p Policy) Expired(now time.Time) bool`: `!now.Before(p.SignedAt.Add(Lifetime))`
  - `func Get(ctx context.Context, s release.Store, pub ed25519.PublicKey, sqid, app string, now time.Time) (*Policy, string, error)`
  - `func GetForUpdate(ctx context.Context, s release.Store, pub ed25519.PublicKey, sqid, app string) (*Policy, []byte, string, error)`
  - `func OpenKey(pub ed25519.PublicKey, wire []byte, sqid, app string) (Policy, error)`
  - `func PutIfMatch(ctx context.Context, s release.Store, priv ed25519.PrivateKey, p Policy, etag string) error`; `func PutIfMatchETag(...same...) (string, error)`
  - `func PutWire(ctx context.Context, s release.Store, sqid, app string, wire []byte, etag string) (string, error)`: `s.Put(ctx, Key(sqid, app), wire, etag)`, for bytes the console signed and recorded first (Task 9)
  - `func Delete(ctx context.Context, s release.Store, sqid, app string) error`
  - `var ErrInvalid = errors.New("apppolicy: invalid policy")`, `ErrUnverifiable = errors.New("apppolicy: policy unverifiable")`, `ErrExpired = errors.New("apppolicy: policy expired")`
  - `release.ErrRefused = errors.New("store: refused")`
  - `const release.AppPolicyPrefix = "control/app-policy/"`; `release.AppPolicyKey(acct, app string) string` = `AppPolicyPrefix + acct + "/" + app + ".json"`
  - `const apppolicy.Prefix = release.AppPolicyPrefix`; `apppolicy.Key` calls `release.AppPolicyKey`
  - `func Present(ctx context.Context, s release.Store) (map[string]bool, error)`: the keys listed under `Prefix`
  - `func ListETags(ctx context.Context, s release.Store) (map[string]string, error)`: one `release.ETagLister.ListETags(ctx, Prefix)`; each key of exactly the `Key(sqid, app)` shape (valid account and app) is returned as `"<sqid>/<app>"` to its ETag, anything else under the prefix is skipped; a store without `ETagLister` returns an error wrapping `errors.ErrUnsupported`
  - `release.ChangeScope`: a key of exactly four segments `control/app-policy/<a>/<b>.json`, `<a>` non-empty and `<b>` non-empty before the suffix, maps to `apps/<a>/<b>`, ok (spec §3a). Any other `control/app-policy/...` key, and `control/app-policy-lease/lock.json`, is in no scope. Shape only, like the existing rows; the classifier and the readers validate names.
  - `func (p *Policy) SizeFor(host string, createdAt time.Time) string` and `func (p *Policy) EgressColumn() string`, both nil-safe

Rules (the `internal/doorkey` shape, `doorkey.go:155-240`, kept line for line where it applies):
- **Wire form:** `{"payload": "<base64 of the Policy JSON>", "sig": "<base64 ed25519 signature over domain + payload>"}`, indented as `doorkey.Sign` writes it. The release key signs other records over the bare base64 payload; the domain line keeps a policy signature from being any of them, and a door-key signature from being a policy.
- **`Sign`:** a private key of the right size; `p.Validate()`; then the signing fields: `release.ValidAccount(p.Account)`, `release.ValidApp(p.App)`, `Revision > 0`, `!SignedAt.IsZero()`. Any failure wraps `ErrInvalid`.
- **Opening** (unexported `open`, as in doorkey): signature, decode, `Validate` and the signing fields. Any failure wraps `ErrUnverifiable`. An unsigned object (a bare policy JSON a bucket writer put there) is unverifiable.
- **`Verify`:** `open`, then `p.Expired(now)` → `ErrExpired`, and `SignedAt` after `now + MaxClockSkew` → `ErrUnverifiable` (a future-dated record would otherwise live past its lifetime).
- **`VerifyRevision`:** `open` only, expired or not: the publisher's read, so the next write stays above it.
- **`VerifyKey`:** `Verify`, then `p.Account == sqid && p.App == app`, else `ErrUnverifiable` naming the account and app the record carries.
- **`Get`** (every box-side reader): absent → `nil, "", err` with `errors.Is(err, os.ErrNotExist)`; any store error passes through wrapped (a `release.ErrRefused` stays matchable); otherwise `VerifyKey(pub, body, now, sqid, app)`, and on its error `nil, etag, err` (`ErrUnverifiable` or `ErrExpired`). The ETag is returned so a caller can tell the object changed. Unknown JSON fields inside the payload are tolerated (a newer console may add some).
- **`OpenKey`**: `open` plus the account and app check, no expiry; errors wrap `ErrUnverifiable`.
- **`GetForUpdate`** (the console's door and re-sign loop only): as `Get` but with `OpenKey` (no expiry), returning the stored bytes beside the policy and the ETag (bytes and ETag also on `ErrUnverifiable`), so an operator's policy outlives a console that was down past `Lifetime` and is re-signed when it returns (the door keys' trade, spec §3).
- **`Validate`** (shape only, per brief): `V == 1`; `DefaultSize` is `""` or a known size; each `Sizes` key passes `controlname.ValidHostShape` and is lower case, its `Size` is a known size and its `CreatedAt` is non-zero; `len(EgressAllow) <= egressaddr.MaxAllow`; each entry `e` satisfies `Parse(e)` with `Parse(e).String() == e`, strictly ascending by `netip.Addr.Compare` (the stored form is canonical). Errors wrap `ErrInvalid`. It does not look at the signing fields.
- **`PutIfMatchETag`** signs first (refuses with `ErrInvalid`) and calls `s.Put(ctx, Key(p.Account, p.App), wire, etag)`; `etag == ""` is create-only (the Store contract). `release.ErrCASConflict` passes through. The caller chooses `Revision` and `SignedAt` (Task 9: current + 1, now; Task 10: unchanged, now).
- `SizeFor`: the override for `host` if its `CreatedAt.Equal(createdAt)`, else `DefaultSize`, else `""`. `EgressColumn`: `strings.Join(EgressAllow, " ")`.

- [ ] **Step 1: Write the failing tests**

`signed_test.go` (a fresh `ed25519.GenerateKey` per test; `p1` = `{V:1, Account:"ab12", App:"shop", Revision:1, SignedAt:now, EgressAllow:["10.0.5.20"]}`):

```go
func TestSignVerifyRoundTrip(t *testing.T) {
	// Sign(priv, p1) -> wire; Verify(pub, wire, now) == p1 (SignedAt compared with Equal)
	// wire decodes as {"payload","sig"}; the payload's JSON carries "revision":1 and "signed_at"
	// VerifyRevision(pub, wire) == 1
}
func TestVerifyRefuses(t *testing.T) {
	// another key's pub -> ErrUnverifiable
	// the payload re-encoded with egress_allow ["10.0.5.21"] under the old sig -> ErrUnverifiable
	// sig over "carlos door-keys v1\n"+payload (doorkey's domain) -> ErrUnverifiable
	// sig over the bare payload (the release pointer form) -> ErrUnverifiable
	// `{"v":1,"account":"ab12","app":"shop","egress_allow":["10.0.5.20"]}` (unsigned) -> ErrUnverifiable
	// `{` -> ErrUnverifiable
	// now = SignedAt+Lifetime -> ErrExpired; now = SignedAt+Lifetime-time.Nanosecond -> ok
	// SignedAt = now+6*time.Minute -> ErrUnverifiable; now+4*time.Minute -> ok
}
func TestSignRefusesAnUnsignableRecord(t *testing.T) {
	// Revision 0; zero SignedAt; Account "AB!"; App ""; DefaultSize "huge"; short key -> error, ErrInvalid
}
func TestVerifyRevisionIgnoresExpiry(t *testing.T) {
	// p1 with Revision 7 signed 73 h ago: Verify -> ErrExpired; VerifyRevision -> 7
	// a tampered wire -> VerifyRevision errors
}
func TestVerifyKeyBindsTheRecordToItsKey(t *testing.T) {
	// p1 (ab12/shop): VerifyKey(..., "ab12", "shop") ok; (..., "ab12", "other") and ("zz99","shop") -> ErrUnverifiable
	// OpenKey: p1 signed 73 h ago -> ok for ab12/shop; for ab12/other -> ErrUnverifiable; a tampered wire -> ErrUnverifiable
}
```

`apppolicy_test.go`:

```go
func TestKeyShape(t *testing.T) {
	// Key("ab12","shop") == "control/app-policy/ab12/shop.json" == release.AppPolicyKey("ab12","shop")
}
func TestRoundTripAndCAS(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	// Get on an empty store: nil policy, errors.Is(err, os.ErrNotExist)
	// PutIfMatchETag(ctx, s, priv, p{V:1, Account:"ab12", App:"shop", Revision:1, SignedAt:now,
	//   EgressAllow:["10.0.5.20"], DefaultSize:"large"}, "") -> etag1
	// PutIfMatch(..., same, "") -> errors.Is(err, release.ErrCASConflict)   // create-only
	// Get(ctx, s, pub, "ab12", "shop", now) -> p equal, etag1; PutIfMatch(..., p2, etag1) ok; PutIfMatch(..., p3, etag1) -> ErrCASConflict
	// Delete; Get -> os.ErrNotExist; Delete again -> nil
}
func TestValidate(t *testing.T) {
	// ok: {V:1}; {V:1, AppID:"x", EgressAllow:["10.0.5.20","fd00:5::20"], DefaultSize:"small",
	//      Sizes:{"shop-a.example.com":{"xlarge", t0}}}
	// ErrInvalid: V 0 and 2; DefaultSize "medium"; Sizes value "default"; Sizes zero CreatedAt;
	//   Sizes key "Shop-A.example.com" and "../x"; nine allows; ["fd00:5::20","10.0.5.20"] (unsorted);
	//   ["10.0.5.20","10.0.5.20"]; ["10.0.5.20:80"]; ["::ffff:10.0.5.20"] (not canonical)
}
func TestGetRefusesWhatItCannotVerifyButReturnsItsETag(t *testing.T) {
	// seed `{` -> Get: nil, non-empty etag, errors.Is(err, ErrUnverifiable)
	// seed an unsigned policy JSON -> same
	// seed p1 signed 73 h ago -> Get: nil, etag, ErrExpired; GetForUpdate -> the policy, the stored bytes and its etag
	// seed p1 for ab12/other at Key("ab12","shop") -> Get and GetForUpdate: ErrUnverifiable
}
func TestSizeForHonoursTheBinding(t *testing.T) {
	// p := {V:1, DefaultSize:"large", Sizes:{"shop-a.example.com": {"xlarge", t0}}}
	// SizeFor("shop-a.example.com", t0) == "xlarge"
	// SizeFor("shop-a.example.com", t0.Add(time.Second)) == "large"   // recreated host
	// SizeFor("shop-b.example.com", t1) == "large"
	// (&Policy{V:1}).SizeFor(...) == ""; (*Policy)(nil).SizeFor(...) == ""; (*Policy)(nil).EgressColumn() == ""
	// SizeFor survives a JSON round trip of the record time (t0 from time.Now(), marshalled and parsed)
}
func TestPresentListsPolicies(t *testing.T) { /* two seeded keys -> both in the map, nothing else */ }
func TestListETagsIsOneListing(t *testing.T) {
	// policies for ab12/shop and ab12/web and a stray "control/app-policy/ab12/x.txt":
	// the map is {"ab12/shop": <etag Get returns>, "ab12/web": <etag>} exactly;
	// a counting wrapper (forwarding ETagLister) sees one ListETags and no Get;
	// a wrapper hiding ETagLister -> errors.Is(err, errors.ErrUnsupported)
}
```

`changeindex_test.go`, rows added to `TestChangeScope`:

```go
"control/app-policy/bab/shop.json": "apps/bab/shop", // in scope
// not in any scope:
"control/app-policy/bab/shop.json/x", "control/app-policy/bab", "control/app-policy/bab/.json",
"control/app-policy/bab/shop.txt", "control/app-policy//shop.json", "control/app-policy-lease/lock.json",
```

`internal/apppolicy/changeindex_test.go`:

```go
func TestAPolicyWriteBumpsTheAppScope(t *testing.T) {
	// DirStore with EnableChangeIndex(); apppolicy.PutIfMatch for bab/shop, then apppolicy.Delete
	// -> ReadChangeIndex: entries["apps/bab/shop"] == 2 and no other entry exists
}
```

- [ ] **Step 2: Run, fail:** `go test ./internal/apppolicy -run . && go test ./internal/release -run 'TestChangeScope'` → FAIL (package missing; the policy key in no scope).
- [ ] **Step 3: Implement** the release additions, the `ChangeScope` row (its comment: spec §3a, so a policy write moves the app's generation and the agent re-reads only that app), `signed.go` (file comment: the door-key precedent, spec §3; why the domain line; why `Account`/`App` are inside the signature) and `apppolicy.go` (package comment: one operator-only object per app, spec §3; written only by the console's policy door and re-sign loop, under the writer lease; verified by the agent before it converges; root reads none of it in this build, ruling 9).
- [ ] **Step 4: Run, pass:** `go test ./internal/apppolicy -run . && go test ./internal/release -run 'TestPurge|TestTrash|TestChangeScope|TestBumpChangeIndex'` (the release edits must not break purge or the index).
- [ ] **Step 5: Commit** `apppolicy: the signed operator policy record (#328, #329)`.

---

### Task 4: Registry columns and `SetPolicy`

**Files:**
- Modify: `internal/registry/registry.go`: `Route` struct (add after `UpdateSettings`, ~line 316), migration list (append after `import_gate`, line 610), `routeCols`/`routeColCount` (893-903: append `egress_allow, size, policy_expires_at`; count 58), `scanRoute` (910-922), Upsert's `ON CONFLICT` (1207-1210), `routeArgs` (1261-1273), new `SetPolicy` after `SetUpdateSettings` (1972-1993), `snapshotWhenSetCols` (3305-3312)
- Modify: `internal/registry/remote_dispatch.go` (fields after `UpdateSettings` line 58; case after `SetUpdateSettings` line 244)
- Test: `internal/registry/policycols_test.go`; `internal/registry/registry_test.go:64` (`TestUpsertRoundTripsAllColumns` gains both fields)

**Interfaces:**
- Produces (pinned): `Route.EgressAllow string`, `Route.Size string`, `Route.PolicyExpiresAt int64` (`policy_expires_at INTEGER NOT NULL DEFAULT 0`, unix seconds, the `CertExpiresAt` convention; `0` = none recorded), `func (r *Registry) SetPolicy(host, egressAllow, size string, expiresAt int64) error`.
- Upsert: all three columns follow `update_settings`' rule: a tenant change takes the incoming values (empty and `0` included); the same tenant keeps an existing value when the incoming one is `''` or `0`.
- None of the three is in `Fingerprint()` (they change what root writes, not what the edge serves). All three are in `snapshotWhenSetCols`, so an unset column hashes nothing and a registry with no policy digests exactly as before.
- Remote: `remoteRequest` gains `EgressAllow string`, `Size string` and `PolicyExpiresAt int64`; method name `"SetPolicy"`.

- [ ] **Step 1: Write the failing tests**

```go
func TestPolicyColumns(t *testing.T) {
	reg := openTestRegistry(t)
	// Upsert {Host:"shop-a.example.com", Kind:"instance", Account:"ab12", App:"shop"}
	// new row: EgressAllow "", Size "", PolicyExpiresAt 0
	// f0, s0 := claimFingerprints(t, reg)
	// SetPolicy(host, "10.0.5.20 fd00:5::20", "large", 1900000000) -> Get shows all three
	// Fingerprint == f0 (edge reload not moved); SnapshotFingerprint != s0
	// Upsert same tenant without the fields -> all three kept
	// SetPolicy(host, "10.0.5.20 fd00:5::20", "large", 1900043200) -> SnapshotFingerprint moves (an expiry-only change)
	// SetPolicy(host, "", "", 0) -> all cleared; SnapshotFingerprint == s0 exactly
	// SetPolicy("nobody.example.com", ...) -> error
}
func TestTenantChangeUpsertTakesTheNewTenantsPolicy(t *testing.T) {
	// row for ab12/shop with SetPolicy("10.0.5.20","xlarge",1900000000); Upsert same host as ab12/other with no fields
	// -> EgressAllow "", Size "", PolicyExpiresAt 0   (one tenant's allow never carries into another's row)
}
func TestRemoteSetPolicy(t *testing.T) {
	// through the remote registry fixture TestRemoteRegistryRoundTrip uses (remote_test.go:38):
	// SetPolicy over the socket lands on the row
}
```

- [ ] **Step 2: Run, fail:** `go test ./internal/registry -run 'TestPolicyColumns|TestTenantChangeUpsertTakesTheNewTenantsPolicy|TestRemoteSetPolicy|TestUpsertRoundTripsAllColumns'`.
- [ ] **Step 3: Implement** in the six places `registry.go:883-892` lists. `SetPolicy` is one `UPDATE routes SET egress_allow = ?, size = ?, policy_expires_at = ? WHERE host = ?`, erroring on no row, in `SetUpdateSettings`' exact shape (remote branch first). The column comment says: the agent's converge of `control/app-policy/`, space-separated normalized addresses, a size name and the verified record's expiry, `''`/`0` = none; root reads them (plans 2, 3) and treats an allow with no expiry or a past one as no allow; the registry validates nothing (the rails are at the door and in root).
- [ ] **Step 4: Run, pass:** the same command, then `go test ./internal/registry -run 'Fingerprint|Snapshot|Upsert|Remote|Claim'`.
- [ ] **Step 5: Commit** `registry: egress_allow, size and policy_expires_at columns (#328, #329)`.

---

### Task 5: The store door's read grant and ETag listing, and refusal is not absence

**Files:**
- Modify: `internal/edge/storedoor.go`: `aclRead` (432-446) gains `appPolicyRead(sqid, key)`; `serveObject`'s GET not-found branch (159-164) adds the header; doc comment of `aclRead` gains the grant's paragraph; `ServeHTTP`'s path switch (130-139) gains `storeETagsPath`; new `serveETagListing` and `aclETagListScope` beside `serveListing` (236) and `aclListScope` (585)
- Modify: `internal/fleetapi/fleetapi.go`: `Get` (133-158) and `Open` (160-195); new `ListETags` beside `List` (254)
- Test: `internal/edge/storedoor_test.go` (rows in `TestStoreDoorACLMatrix`, one new test); `internal/fleetapi/fleetapi_test.go` (new tests)

**Interfaces:**
- Consumes: `release.AppPolicyPrefix`, `release.AppPolicyKey`, `release.ErrRefused`, `release.ValidApp`.
- Produces: header `Carlos-Store-Absent: 1` on a 404 for a key `appPolicyRead` granted and the store reports absent. `fleetapi` (`Get` and `Open`), for a key under `release.AppPolicyPrefix`: 200 as today; 404 **with** the header → `os.ErrNotExist`; 404 **without** it → an error wrapping `release.ErrRefused` (a refusal, an older edge, a bad token). Every other key is unchanged.
- Produces (Astra plan R3-4, spec §3a): `const storeETagsPath = "/store/etags"`; `func (d *storeDoor) serveETagListing(w http.ResponseWriter, r *http.Request, sqid, fleet string)`; `func aclETagListScope(sqid, prefix string) (string, bool)`; `func (s *store) ListETags(ctx context.Context, prefix string) ([]release.KeyETag, error)` in `fleetapi`, with `var _ release.ETagLister = (*store)(nil)`. Wire: `GET /store/etags?prefix=<p>` → 200 `[{"key":"…","etag":"…"}]` sorted by key, `[]` when empty, never null.

`appPolicyRead(sqid, key)`: exactly `release.AppPolicyKey(sqid, app)` for some `app` with `release.ValidApp(app)`, i.e. three segments under `control/app-policy/`, the box's own sqid. `aclDir` and `aclListScope` are unchanged, so `/store/list` and `/store/dirs` still refuse every `control/` prefix. `aclWrite` unchanged.

The ETag listing is the one new listing, and it is read-only and policy-only: `aclETagListScope` maps exactly `control/app-policy/` and `control/app-policy/<sqid>/` (the box's own sqid) to `control/app-policy/<sqid>/` and refuses every other prefix (another account, a sqid that only prefix-matches, `control/`, `apps/`, empty), so `apppolicy.ListETags`' unmodified `Prefix` works through the door the way `apps/` maps for `List`. `serveETagListing` answers only `GET` (anything else is the bare 404), calls `d.store.(release.ETagLister).ListETags(ctx, scope)` once (a backing store without it: the bare 404, as an older door answers), keeps only entries `appPolicyRead(sqid, key)` grants, and sends a store failure through `storeFailed` (502, never an empty listing). ETags pass through as the backing store produced them, as `Get`'s do. `fleetapi.ListETags`: 200 decodes the list; 404 → an error wrapping `release.ErrRefused` (a listing has no "absent"; an older edge has no such path); any other status → a plain error.

- [ ] **Step 1: Write the failing tests**

Matrix rows (`storedoor_test.go`, using the file's `testSqid`):

```go
{"control/app-policy/" + testSqid + "/web.json", opRead, true, "the box's own app's operator policy (spec §4.3)"},
{"control/app-policy/" + testSqid + "/web.json", opWrite, false, "operator-only: a box never writes it"},
{"control/app-policy/" + testSqid + "/web.json", opDelete, false, "nor deletes it"},
{"control/app-policy/zz99/web.json", opRead, false, "another account's policy"},
{"control/app-policy/" + testSqid + "/web.json/x", opRead, false, "exact shape only"},
{"control/app-policy/" + testSqid + "/Web!.json", opRead, false, "a valid app name only"},
{"control/app-policy/" + testSqid, opRead, false, "the account directory is not an object"},
{"control/app-policy/" + testSqid + "x/web.json", opRead, false, "sqid must not prefix-match"},
```

```go
func TestStoreDoorMarksOnlyAGrantedAbsentPolicy(t *testing.T) {
	// own absent policy key: 404 with Carlos-Store-Absent: 1
	// other account's policy key (seeded and absent): 404, no header, body byte-identical to the
	//   "missing in-scope key" refusal in TestStoreDoorRefusalsAreByteIdentical
	// own absent apps/<sqid>/web/nope.json: 404, no header (nothing else changes)
}
```

`fleetapi_test.go` (real `edge.Edge` door from `newTestDoor`):

```go
func TestPolicyThroughTheDoor(t *testing.T) {
	// own key absent: apppolicy.Get(ctx, d.box(t), pub, testSqid, "web", now) -> errors.Is(err, os.ErrNotExist)
	// seed a policy signed with the test key at release.AppPolicyKey(testSqid,"web"): Get -> the verified policy and its etag
	// another account's key: Get -> errors.Is(err, release.ErrRefused) && !errors.Is(err, os.ErrNotExist)
	// Put and Delete of the own key through d.box(t) -> error; the seeded object unchanged
}
func TestPolicyRefusalFromAnOldDoorIsNotAbsence(t *testing.T) {
	// httptest server answering every GET with a bare 404 (no header), the old door's shape:
	// Get("control/app-policy/ab12/web.json") -> errors.Is(err, release.ErrRefused), not os.ErrNotExist
	// Get("apps/ab12/web/x.json") -> errors.Is(err, os.ErrNotExist)   // unchanged for other keys
	// Open of the policy key behaves as Get
	// ListETags(ctx, "control/app-policy/") -> errors.Is(err, release.ErrRefused)
}
func TestPolicyETagsThroughTheDoor(t *testing.T) {
	// policies seeded for testSqid/web, testSqid/api and zz99/web:
	// apppolicy.ListETags(ctx, d.box(t)) -> exactly {testSqid+"/web": <etag Get returns>, testSqid+"/api": <etag>}
	// d.box(t) satisfies release.ETagLister (no fallback is taken)
}
```

`storedoor_test.go`:

```go
func TestStoreDoorListsOnlyItsOwnPolicyETags(t *testing.T) {
	// seeded: control/app-policy/<testSqid>/web.json, .../<testSqid>/api.json, control/app-policy/zz99/web.json,
	//   control/app-policy/<testSqid>/x.txt
	// GET /store/etags?prefix=control/app-policy/ and ?prefix=control/app-policy/<testSqid>/ -> exactly the two
	//   own .json keys, each with the ETag a GET of it returns; the backing store saw exactly one ListETags each
	// bare 404, byte-identical to TestStoreDoorRefusalsAreByteIdentical's: prefixes control/app-policy/zz99/,
	//   control/app-policy/<testSqid>x/, control/, apps/<testSqid>/, ""; PUT and DELETE of /store/etags;
	//   an unauthenticated GET
	// /store/list?prefix=control/app-policy/ -> still the bare 404 (plain listing unchanged)
	// a backing store failing ListETags -> 502, not []
}
```

- [ ] **Step 2: Run, fail:** `go test ./internal/edge -run 'TestStoreDoorACLMatrix|TestStoreDoorMarksOnlyAGrantedAbsentPolicy|TestStoreDoorRefusalsAreByteIdentical|TestStoreDoorListsOnlyItsOwnPolicyETags' && go test ./internal/fleetapi -run 'TestPolicy'`.
- [ ] **Step 3: Implement.** In `fleetapi`, a helper `notFound(key string, h http.Header) error` used by both `Get` and `Open`; its comment says why this one prefix differs from the uniform 404 mapping (Astra R3-3: a refusal read as absence is "no policy"). Note: `fleetapi` imports only `release`, not `apppolicy`. Comment on `serveETagListing`: spec §3a (a fleet box's backstop is one LIST, GETs only for changed ETags, Astra plan R3-4), why it is policy-only and read-only, and that entries are re-checked per key as `serveListing` does.
- [ ] **Step 4: Run, pass.** Same commands.
- [ ] **Step 5: Commit** `storedoor, fleetapi: own-account read and ETag listing of the app policy; refusal is not absence (#328)`.

---

### Task 6: The policy key under the console's mutation boundary

**Files:**
- Modify: `internal/hostops/mutation_classifier.go` `ClassifyMutation` (add a case beside `control/door-keys/`, line ~111)
- Test: `internal/hostops/apppolicy_classifier_test.go`
- Create: `internal/apppolicy/writers_test.go`

**Interfaces:**
- Produces: family `"app-policy"`, scoped to exactly `{sqid, app}`, for `Put` and `Delete` of `release.AppPolicyKey(sqid, app)` with valid account and app; anything else under `control/app-policy/` (and `DeleteIfMatch`) is `ErrUnclassified` or `ErrIdentity`.

- [ ] **Step 1: Write the failing tests**

```go
// Shape of promotionrecord_classifier_test.go.
func TestClassifyAppPolicyIsExact(t *testing.T) {
	// key := release.AppPolicyKey("bab","shop")
	// Put (create), Put over an existing ETag, Delete -> Family "app-policy", NonApp "", one scope {bab shop}
	// refused: "control/app-policy/BAB!/shop.json", ".../bab/Shop!.json", ".../bab/shop.json/x",
	//   ".../bab/shop.txt", "control/app-policy/bab", DeleteIfMatch of key
}
```

```go
// writers_test.go: the boundary of spec §3 kept by source. Walks every non-test .go file
// under the module root (go/parser, as apps_swap_constants_test.go does) and records each
// call of apppolicy.PutIfMatch, apppolicy.PutIfMatchETag, apppolicy.PutWire, apppolicy.Sign,
// apppolicy.Delete and release.AppPolicyKey outside internal/apppolicy.
func TestPolicyWritersAreTheDoorThePurgeAndCreate(t *testing.T) {
	// PutIfMatch/PutIfMatchETag/PutWire/Sign: only internal/console/apipolicy.go (the door, Task 9, and the re-sign pass, Task 10)
	// Delete: only internal/console/server.go (create-time clear)
	// release.AppPolicyKey: only internal/release/trash.go, internal/edge/storedoor.go,
	//   internal/hostops/mutation_classifier.go
	// Fails naming file:line of any other call.
}
```

- [ ] **Step 2: Run, fail:** `go test ./internal/hostops -run TestClassifyAppPolicyIsExact` → FAIL (unclassified). (The writers test passes vacuously until Tasks 9, 10 and 11 add the calls; it is written now so they land under it.)
- [ ] **Step 3: Implement** the case with `appScoped("app-policy", p[2], strings.TrimSuffix(p[3], ".json"))` after checking `len(p) == 4`, the `.json` suffix, the method (`Put` or `Delete`), and `t.Key == release.AppPolicyKey(...)`.
- [ ] **Step 4: Run, pass:** `go test ./internal/hostops -run 'TestClassify|TestReviewed' && go test ./internal/apppolicy -run TestPolicyWriters`.
- [ ] **Step 5: Commit** `hostops: classify the app policy as app-scoped (#328)`.

---

### Task 7: The agent converges the policy into the columns

**Files:**
- Modify: `internal/provision/reconcile.go`: the prefetch block (954-1040) gains the policy read; `convergeOwned` (706-816) gains a parameter and a converge arm after the update-settings arm; its four call sites (1302, 1436, 1451, and the adoption arm at 1419-1436); the main mint (1253-1293); `mintHeld` (1580-1620)
- Modify: `internal/provision/reconcile.go:36-110` (`ReconcileConfig` gains `PolicyChanged` and `Policies`; `ReleasePub` is already there, line ~94)
- Modify: `internal/provision/seedswap.go:150-161` (`swapImport` carries the columns on the import's row)
- Modify: `internal/host/agent.go` (the callers of `provisionTickConfig`, line 3270, which builds `provision.ReconcileConfig`: `cfg.Policies` set to one long-lived cache built after the change index is armed, over `armedChangeWatch.Load()`; `provisionTickConfig` itself keeps its `getenv`-only signature)
- Create: `internal/provision/apppolicy_cache.go` (`PolicyCache`: the gated reads and the backstop), `internal/provision/apppolicy_reconcile.go` (the verification, the column derivation and `PolicyReadStates`)
- Test: `internal/provision/apppolicy_reconcile_test.go`, `internal/provision/apppolicy_cache_test.go`, `internal/edge/fleetapi_e2e_test.go` (the fleet-door budget witness, beside `TestFleetBoxConvergesWithoutBucketCredentials`)

**Interfaces:**
- Consumes: Task 5 (`fleetapi`'s `ListETags`, the door's `/store/etags`), Task 3 (`apppolicy.ListETags`, `Get`, `ErrUnverifiable`, `ErrExpired`, `SizeFor`, `EgressColumn`, `release.ErrRefused`, the `ChangeScope` row), Task 4 (`SetPolicy`, the three `Route` fields), `apppolicy.Lifetime`, `cfg.ReleasePub` (the box's `CARLOS_RELEASE_PUBKEY`, already in `ReconcileConfig`), `release.ChangeWatch.Gen`, `release.ChangeWatch.Observed`, `release.ChangeIndexBackstop`.
- Produces:
  - `ReconcileConfig.PolicyChanged func(host string)` (cross-plan: plan 3 sets it to the activator's `NoteSize`)
  - `ReconcileConfig.Policies *PolicyCache`; `func NewPolicyCache(watch *release.ChangeWatch) *PolicyCache` (nil watch: the index is disarmed or this is a fleet box); `func (c *PolicyCache) read(ctx context.Context, s release.Store, pub ed25519.PublicKey, apps [][2]string, now time.Time) map[[2]string]policyRead`. A nil `Policies` (tests, `carlos` tools) builds a throwaway cache per pass, which therefore runs the backstop every pass: correct, never cheap; production always sets it.
  - `func PolicyReadStates() map[string]string` (cross-plan: plan 2 Task 11 reads it): a copy of the last pass's per-app problems, key `<sqid>/<app>`, value `policy unreadable`, `policy unverifiable` or `policy expired`; an app read cleanly (present or absent) has no entry. Replaced whole at the end of each pass, under a mutex.
  - (this plan's names) `type appPolicyCols struct { EgressAllow, Size string; ExpiresAt int64; Known bool }`
  - `func policyColsFor(r policyRead, rec Record) appPolicyCols`
  - `type policyRead struct { p *apppolicy.Policy; state policyState }` with `policyState` one of `policyKnown` (verified, or absent), `policyRefused`, `policyUnverifiable`, `policyExpired`, `policyTransient`
  - `convergeOwned(reg, existing, rec, policy, policyKnown, ap appPolicyCols, dryRun)`; `mintHeld(..., policy, policyKnown, ap appPolicyCols)`; `swapImport(..., policy, ap appPolicyCols)`

Rules (decisions; spec §4.3 "before claims" and §3a):
- **Which apps.** Only apps with at least one in-scope instance record this pass (the ones this box mints or keeps rows for). Other apps' policies are never read.
- **No per-pass read** (ruling 11). The cache keeps, per app, the ETag, the `policyRead` and the generation of `apps/<sqid>/<app>` taken before that read, plus the last backstop's listing and `listSnap`, the `watch.Observed()` map taken immediately before that listing (nil when the watch is nil or unusable). A pass reads the store for an app only when:
  1. **the backstop is due**: at the cache's first pass, then once `release.ChangeIndexBackstop + rand.N(release.ChangeIndexBackstop/10)` has passed since the last completed backstop (30 to 33 minutes, jittered upward only, so a day holds at most 48), or the last backstop failed. The backstop is `listSnap = watch.Observed()`, then one `apppolicy.ListETags`, then a `Get` only for each of the pass's apps whose listed ETag differs from the cached one or which has no cache entry; a pass app the listing does not name is known absent with no read, its entry's generation the `listSnap` value. Every box lists this way: a fleet-door box through the door's ETag listing (Task 5), so its day is the same 48 LISTs and GETs only for changed policies (Astra plan R3-4). A listing that fails with `release.ErrRefused` (an edge older than Task 5) makes every pass app `policyRefused` and **completes** the backstop (the next is 30 to 33 minutes on), so an old edge costs one LIST per backstop, never one per pass; any other listing error is a failed backstop. Only a store with no `ETagLister` at all (`errors.ErrUnsupported`: test fakes; no production store, since `DirStore`, `S3Store`, the prefix, boundary and record-view wrappers and now `fleetapi` all list) falls back to one `Get` per pass app per backstop. Fleet boxes have no change index (#336 spec §3.4), so the backstop is their only periodic read;
  2. **the app's generation moved**: the watch is usable, the cache has an entry, and `watch.Gen("apps/<sqid>/<app>")` differs from the entry's: one `Get` of that key. A watch that is nil or unusable reads nothing between backstops: ruling 11 has no timer, so a disarmed box converges at the backstop;
  3. **the app's last read failed** (`policyTransient`): one `Get` on the next pass, until it succeeds.
  4. **an app new to the cache between backstops** (Astra plan R3-2): it reuses the last listing's absence only when that listing succeeded and did not name the app, `listSnap` is not nil, the watch is usable now and `watch.Gen("apps/<sqid>/<app>")` equals `listSnap["apps/<sqid>/<app>"]` (a missing entry is 0), i.e. nothing in the app's scope, its policy included, was written after the snapshot. Otherwise (a policy or a record written after the listing, a nil or unusable watch, a fleet box) it gets one `Get` on first encounter, its entry's generation the one taken before that `Get`. An app the listing named gets that one `Get` too.
  Reads run in the existing prefetch `forEach`, eight at a time. The cached verified policy's expiry is re-checked against `now` on every pass with no read (`policyExpired` once it passes).
- **Verify before converging** (spec §3): every read is `apppolicy.Get(ctx, s, cfg.ReleasePub, sqid, app, cfg.Now())`, so a column is only ever written from a record the release key signed for this account and app and that has not expired. A nil `ReleasePub` makes every present policy `policyUnverifiable`.
- **States to columns:** `policyKnown` → `{p.EgressColumn(), p.SizeFor(rec.Host, rec.CreatedAt), p.SignedAt.Add(apppolicy.Lifetime).Unix(), true}` (nil `p` gives `{"", "", 0, true}`). `policyRefused`, `policyUnverifiable` and `policyExpired` → `{"", "", 0, true}`: fail closed (no allow; sizes at the build's tier from the next start, which plan 3 never applies as a live memory shrink), log `provision: %s/%s: policy <word>: %v` once per app per pass with `<word>` `unreadable`, `unverifiable` or `expired`, and record the word in `PolicyReadStates`. `policyTransient` → `Known: false`: an existing row keeps its columns **while its `PolicyExpiresAt` is in the future**; a row whose recorded expiry has passed (or is `0` with a non-empty column) is cleared as `policyExpired` is (log and state `expired`), so a store outage longer than the lifetime closes the allow even if root never reads the store (Astra plan R1-3; root enforces the same expiry itself, plan 2 Task 5). A new row is minted with `''`/`0` (no allow, the build's tier) and converges on the next readable pass. A mint never waits for the policy (unlike the update policy).
- **Scope:** instance rows from `Reconcile` only. Sidecar members (`Kind "sidecar"` rows from `ReconcileSidecars`, `*.sidecar.internal`) get no policy: the columns stay `''` and `0` (spec §4.3 rev 8; plan 2 counts any such row as making the box not wholly nested, so no allow is written on that box at all). `app_id` is not checked on this path (no store-visible incarnation before claims; spec §3).
- **Converge** all three columns in one `SetPolicy` when any differs, dry-run aware, logging `converged %s policy egress %q -> %q, size %q -> %q` in the style of the update-settings arm (an expiry-only change, which the console's 12-hour re-sign causes, logs nothing), then call `cfg.PolicyChanged(host)` when it is set and the egress or size column changed.

- [ ] **Step 1: Write the failing tests**

A fixture beside `newUpdatesFixture` (`updates_reconcile_test.go:22`), with neutral names: `dirStore(t)`, `writeAccountManifest(t, s, acctID, "Shop")`, `PutManifest(ctx, s, sqid, "shop", Manifest{Schema: 1, App: "shop", Domain: "example.com"})`, cfg `{Region: "ie", DataDir: "/data"}`, record host `shop-a.example.com`, `CreatedAt: t0`.

```go
func TestReconcileCarriesThePolicyToTheRow(t *testing.T) {
	// cfg.ReleasePub = the test key's pub; cfg.PolicyChanged records hosts
	// policy {V:1, Account, App, Revision:1, SignedAt:now, EgressAllow:["10.0.5.20","fd00:5::20"],
	//   DefaultSize:"large"} put with PutIfMatch(ctx, s, priv, p, "")
	// one pass mints the row with EgressAllow "10.0.5.20 fd00:5::20", Size "large",
	//   PolicyExpiresAt == now.Add(apppolicy.Lifetime).Unix()
	// override shop-a -> {xlarge, t0} (Revision 2); next pass -> Size "xlarge"; PolicyChanged saw shop-a once
	// the same content re-signed 12 h later -> PolicyExpiresAt moves; PolicyChanged not called again
	// apppolicy.Delete; next pass -> both "", PolicyExpiresAt 0; PolicyReadStates() has no entry for the app
}
func TestReconcileVerifiesBeforeConverging(t *testing.T) {
	// start from a converged row ("10.0.5.20", "large"), then replace the object with:
	// an unsigned policy JSON granting "10.0.5.21" -> row "" "", PolicyReadStates()[sqid+"/shop"] == "policy unverifiable"
	// a policy signed by another key -> same
	// the right key's record for app "other" copied to shop's key -> same
	// the right record signed Lifetime+1m before cfg.Now() -> row "" "", state "policy expired"
	// cfg.ReleasePub nil with a valid record -> row "" "", "policy unverifiable"
}
func TestReconcileGivesSidecarMembersNoPolicy(t *testing.T) {
	// a valid policy for the app and a sidecar member of it (ReconcileSidecars) -> the sidecar row's
	// EgressAllow and Size stay ""
}
func TestReconcileIgnoresAnOverrideForAnotherIncarnation(t *testing.T) {
	// override shop-a -> {xlarge, t0.Add(-time.Hour)}, DefaultSize "small" -> row Size "small"
}
func TestReconcilePolicyReadFailures(t *testing.T) {
	// start from a converged row ("10.0.5.20", "large"), then wrap the DirStore:
	// transient (a backstop pass): ListETags of the prefix fails and the fallback Get returns a plain
	//   error -> row unchanged; the next pass makes exactly one Get of that key (the retry)
	// still transient, cfg.Now() advanced past the row's PolicyExpiresAt (an outage longer than
	//   apppolicy.Lifetime) -> row "" "" 0, state "policy expired"   (Astra plan R1-3)
	// refused: Get returns fmt.Errorf("x: %w", release.ErrRefused) -> row "" "", state "policy unreadable"
	// unverifiable: the object's bytes are `{` -> row "" ""
	// a new record minted during the transient pass -> its row is "" "" 0 and converges on the next good pass
}
func TestReconcileDryRunWritesNoPolicy(t *testing.T) { /* cfg.DryRun: row columns unchanged */ }
```

`apppolicy_cache_test.go` (a `countingStore` wrapping a `DirStore` with `EnableChangeIndex()`, forwarding `ETagLister` and `ConditionalGetter` and counting `List`/`ListETags` under `control/app-policy/` and `Get` of keys under it; a `release.ChangeWatch` over the same store, polled once before each pass as the agent's fast tick does; a fake clock; three apps with records, policies for two):

```go
// The §3a budget, pinned (ruling 11). Fails on any increase.
func TestPolicyReadsKeepTheRequestBudget(t *testing.T) {
	// pass 1 (the first backstop): 1 ListETags, 2 Gets (the two policies), 0 for the third app
	// reset the counters; 288 passes 5 minutes apart (one day) with nothing written:
	//   ListETags <= 48, Get == 0, List == 0
	// write app 1's policy (PutIfMatch, which bumps apps/<sqid>/app1); one pass:
	//   exactly 1 Get, of app 1's key; 0 Gets of app 2's; the row converged
	// a fourth app whose records predate the last listing enters scope between backstops
	//   (its generation unchanged since the snapshot): 0 Gets for it
	// a fifth app whose records are written after the listing: exactly 1 Get on its first pass, then 0
}
// Astra plan R3-2: the exact ordering. Fails if a new app reuses the listing's absence after its scope moved.
func TestAPolicyWrittenBeforeItsAppEntersScopeIsReadOnFirstEncounter(t *testing.T) {
	// watch armed; pass 1 (the backstop) hosts app 1 only and lists control/app-policy/ empty
	// then, before the next backstop: PutIfMatch app 5's policy {DefaultSize:"large", EgressAllow:["10.0.5.20"]}
	//   and CreateRecord an in-scope instance of app 5; watch polled
	// the next pass (no backstop due): exactly 1 Get, of app 5's key; 0 ListETags; app 5's row
	//   Size "large", EgressAllow "10.0.5.20"   (the old rule left both "" until the backstop)
	// the same ordering with NewPolicyCache(nil) (a fleet or disarmed box): the same 1 Get and the same row
}
func TestPolicyReadsWithTheIndexDisarmedWaitForTheBackstop(t *testing.T) {
	// NewPolicyCache(nil): a policy written after pass 1 is not read by passes inside the next
	// 30 minutes (0 Gets); the pass after the backstop is due reads it (1 ListETags, 1 Get) and converges
}
func TestPolicyReadsFallBackToOneGetPerAppWithoutAListing(t *testing.T) {
	// a store hiding ETagLister (a test fake's shape; no production store): a backstop pass makes one
	// Get per pass app and no List; between backstops, with no watch and no new app, 0 requests
}
func TestARefusedListingIsUnreadableAndWaitsForTheNextBackstop(t *testing.T) {
	// ListETags returns fmt.Errorf("x: %w", release.ErrRefused) (an edge older than Task 5):
	// the backstop pass: 1 ListETags, 0 Gets, every pass app's row "" "" 0, state "policy unreadable";
	// the passes inside the next 30 minutes: 0 requests
}
func TestPolicyCacheExpiresWithoutAReading(t *testing.T) {
	// a cached verified record; the clock past SignedAt+Lifetime with no backstop due and no
	// generation move: 0 Gets, the row cleared, PolicyReadStates "policy expired"
}
```

`internal/edge/fleetapi_e2e_test.go` (the real door and the real `fleetapi` client, Astra plan R3-4):

```go
// The §3a box budget through the store door, counted where the door reaches the backing store.
func TestFleetBoxPolicyReadsKeepTheRequestBudget(t *testing.T) {
	// newFleetDoorWorld with EnableStatic handed a counting wrapper over w.store (forwarding
	// release.ETagLister) that counts List/ListETags under control/app-policy/ and Gets of keys under it.
	// box A hosts three apps with records; policies for two, signed by the world's release key.
	// NewPolicyCache(nil) (fleet boxes have no change index); cfg.Now a fake clock; ReleasePub the world's pub.
	// pass 1: 1 ListETags, 2 Gets (the two policies), 0 for the third; both rows converged
	// reset; 288 passes 5 minutes apart, nothing written: ListETags <= 48, Get == 0, List == 0
	// reset; another 288 passes with both policies re-signed (same revision, later SignedAt) at hours 6 and 18:
	//   ListETags <= 48, Get == 4 (2 per live policy), 0 Gets of the third app's key, List == 0
}
```

- [ ] **Step 2: Run, fail:** `go test ./internal/provision -run 'TestReconcileCarriesThePolicy|TestReconcileVerifiesBeforeConverging|TestReconcileGivesSidecarMembersNoPolicy|TestReconcileIgnoresAnOverride|TestReconcilePolicyReadFailures|TestReconcileDryRunWritesNoPolicy|TestPolicyReads|TestPolicyCache|TestAPolicyWrittenBeforeItsAppEntersScope|TestARefusedListing' && go test ./internal/edge -run TestFleetBoxPolicyReadsKeepTheRequestBudget`.
- [ ] **Step 3: Implement** as the rules above. The `RouteFor` signature does not change: the mint sites set `nr.EgressAllow, nr.Size` from `policyColsFor` after calling it, so the adoption comparisons (`shapeMatches`) are untouched. In the agent, build the cache once, after `armChangeIndex` has run (so it sees the armed watch, or nil), and hand the same pointer to every pass's config. Comment on `PolicyCache`: ruling 11 and §3a, why a disarmed box waits for the backstop instead of polling, that the generation is taken before the read (a write landing during it stays due), and why a new app reuses the listing's absence only while its scope is unmoved since the snapshot taken before that listing (Astra plan R3-2).
- [ ] **Step 4: Run, pass** (the Step 2 commands), then the neighbours: `go test ./internal/provision -run 'TestReconcile|TestUpdates|TestSeed|TestHold|TestEverywhere'`, `go test ./internal/host -run 'TestProvisionTickConfig|TestChangeIndex'` and `go test ./internal/edge -run TestFleetBox`.
- [ ] **Step 5: Commit** `provision: converge the app policy into the registry (#328, #329)`.

---

### Task 8: The policy writer lease (ruling 10)

**Files:**
- Create: `internal/console/policylease.go`, `internal/console/policylease_test.go`
- Modify: `internal/console/server.go` (`Config` ~483-570 gains `PolicyLease PolicyLeaser` and `PolicyLeaseTTL time.Duration`; `Server` gains the holding state beside `doorPublishLock`)
- Modify: `cmd/console/main.go` (the `console.Config` literal at ~398: `PolicyLease: policyLeaseFor(os.Getenv)`; a signal handler started after the server is built), `cmd/console/main_test.go`

**Interfaces:**
- Consumes: `lease.AcquireTTL(ctx, bucket, prefix, region string, ttl time.Duration) (*lease.Held, error)`, `*lease.HeldError{Owner string; ExpiresAt time.Time}`, `lease.LeaseTTL`, `(*lease.Held).Err`, `(*lease.Held).Release`, `(*lease.Held).Lost() <-chan struct{}` and `(*lease.Held).SafeUntil() (time.Time, error)` (`lease.go:234-251`: the expiry less `lease.RenewMargin`, 5 s; "a worker must recheck Err/SafeUntil"); `s.cfg.Bucket` (the deployment bucket's name, `CARLOS_DEPLOYMENT_BUCKET`).
- Produces:

```go
const appPolicyLeasePrefix = "control/app-policy-lease" // the lock is <prefix>/lock.json
type PolicyLease interface { // *lease.Held satisfies it
	Err() error
	Release(ctx context.Context) error
	Lost() <-chan struct{}
	SafeUntil() (time.Time, error)
}
type PolicyLeaser func(ctx context.Context, bucket, prefix string, ttl time.Duration) (PolicyLease, error)
// lease.AcquireTTL(ctx, bucket, prefix, "", ttl), returning a nil interface on error
// (the typed-nil guard acquireDeploymentLease has, internal/host/housekeeper.go:121).
func ProductionPolicyLeaser(ctx context.Context, bucket, prefix string, ttl time.Duration) (PolicyLease, error)
type policyHolding struct { n uint64; sole bool; lease PolicyLease } // lease nil when sole
func (s *Server) policyWriter(ctx context.Context) (policyHolding, *doorRefusal)
// Astra plan R3-1: called before every signing and every publication attempt.
const policyAttemptWindow = 10 * time.Second
func (s *Server) policyAttempt(ctx context.Context, h policyHolding) (context.Context, context.CancelFunc, *doorRefusal)
func (s *Server) policyHeld() bool // non-blocking: a holding exists and its Err() is nil (sole: always)
func (s *Server) ReleasePolicyWriter(ctx context.Context)
// cmd/console
func policyLeaseFor(getenv func(string) string) console.PolicyLeaser // ProductionPolicyLeaser when CARLOS_DEPLOYMENT_BUCKET is set, else nil
```

Why this mechanism: it is the platform's one election, `internal/lease` (litestream's conditional-write `lock.json`), already reused by the housekeeper with the comment "no second election pattern may be introduced" (`housekeeper.go:9-16`). No store-CAS record of our own, no bespoke TTL.

Rules:
- **Modes.** `cfg.Bucket == ""` (a `CARLOS_DEPLOYMENT_DIR` deployment) is **sole**, the `housekeeperSole` precedent: a directory store is one console by construction, so `policyWriter` returns holding `{1, true}` and never refuses. `cfg.Bucket != ""` with `cfg.PolicyLease == nil` refuses every call with 503 `policyLeaseMissingMsg` (fail closed: a console that lost the wiring signs nothing). Otherwise the lease.
- **Lazy, then long-lived.** Nothing is acquired at start. The first `policyWriter` call (a door PUT, Task 9; a re-sign pass with something to sign, Task 10; an app create, whose clear runs inside the writer's exclusion, Task 11) acquires `appPolicyLeasePrefix` in `cfg.Bucket` with TTL `cfg.PolicyLeaseTTL` (`0` = `lease.LeaseTTL`, 15 minutes); `internal/lease` renews it every TTL/3 for as long as it is held. Later calls return the same holding while its `Err()` is nil. Once `Err()` is non-nil (a renewal lost), the holding ends (`Release` best-effort, log `console: policy writer lease lost: %v`) and that call makes one fresh attempt. Each successful acquisition is a new holding, `n` one above the last. `s.policyLeaseMu` serializes acquisition; it is never held across a policy read.
- **Every write is bound to its holding** (Astra plan R3-1). A caller keeps the `policyHolding` its `policyWriter` call returned and never asks for a new one mid-write. `policyAttempt(ctx, h)` is the check before each signing and each publication attempt: sole → `ctx` unchanged, a no-op cancel, no refusal. Otherwise it refuses with 503 `policyLeaseLostMsg` unless `h` is still the server's current holding (`h.n` equals it: a later holding does not revive an earlier one), `h.lease.Err()` is nil, `h.lease.SafeUntil()` succeeds and `safe` is at least `policyAttemptWindow` away. On success it returns a context that ends at the earlier of `now + policyAttemptWindow` and `safe`, and as soon as `h.lease.Lost()` closes. A refusal for a lost lease also ends the holding as `policyWriter` does. An attempt cut off by that context counts as the same refusal, never as a store failure. Bound, stated: `safe` is 5 s before the lease's expiry and no other console can acquire until that expiry, so an attempt either reaches the store before another console can hold the lease or is cancelled; a request the network holds back past its own cancellation is the residual, and a later holder's CAS write then sees a changed ETag (Task 9 step 11).
- **Refusal names the holder.** `*lease.HeldError` (via `errors.As`) → 503 `policyLeaseHeldMsg` with the lock's `Owner` (litestream's `<hostname>:<pid>`) and `ExpiresAt` as RFC 3339 UTC. Any other acquire error → 503 `policyLeaseUnavailableMsg`, logged with the error.
- **Release.** `ReleasePolicyWriter` releases the held lease within its own 5 s budget and ends the holding. `cmd/console` calls it from a `signal.Notify(SIGTERM, os.Interrupt)` handler, then `os.Exit(0)`, so a rolled console's successor does not wait out the TTL (the housekeeper's "graceful stand-down must be reachable"). Where the role's `DeleteObject` is denied (Boundary verification), the release fails, is logged, and the successor waits up to 15 minutes.
- **Cost** (outside `release.Store`; stated, not counted by the §3a tests): nothing on a console that never signs a policy or creates an app. While held, one conditional PUT per renewal: 288 PUTs a day for the one writer console, independent of apps and boxes. A refused console tries again only on its next need (an operator write, an app create or its 12-hour re-sign pass), never on a timer.
- **What a holding means to the content.** A new holding is "another console may have written since I last did". Task 9's base rules use `n` for that: on the first touch of each app in a holding, the console builds on the bucket's verified record unless the bucket still holds exactly what this console last published.

Copy (Task 15): `policyLeaseHeldMsg` = `another console (%s) is the policy writer for this deployment until %s. Make the change there, or try again after that`; `policyLeaseUnavailableMsg` = `could not take the policy writer lease. Try again`; `policyLeaseMissingMsg` = `this console is not set up to write app policies (no writer lease). Deploy a console built from current main`; `policyLeaseLostMsg` = `this console stopped being the policy writer during the change, so it may not have been published. Read the policy again before you retry`.

- [ ] **Step 1: Write the failing tests** (`policylease_test.go`, each `t.Parallel()`, a fake `PolicyLeaser` recording its calls and returning a fake `PolicyLease` whose `Err`, `SafeUntil` and `Lost` channel the test sets; `SafeUntil` defaults to now + 10 minutes)

```go
func TestPolicyWriterIsSoleWithoutABucket(t *testing.T) {
	// cfg.Bucket "": policyWriter -> {1, true}, nil; the fake leaser is never called; policyHeld() true
}
func TestPolicyWriterRefusesWithoutALeaser(t *testing.T) {
	// cfg.Bucket "deploy", PolicyLease nil: 503, policyLeaseMissingMsg
}
func TestPolicyWriterAcquiresLazilyAndKeepsTheHolding(t *testing.T) {
	// a new server: 0 leaser calls, policyHeld() false
	// policyWriter -> 1 call with ("deploy", "control/app-policy-lease", lease.LeaseTTL); holding n 1
	// policyWriter again -> no call, n 1
	// fake Err set -> policyWriter: the old lease released once, 1 new call, n 2
}
func TestPolicyWriterNamesTheHolder(t *testing.T) {
	// leaser returns fmt.Errorf("acquire lease: %w", &lease.HeldError{Owner: "console-b:4242", ExpiresAt: t1})
	// -> 503 whose message contains "another console (console-b:4242)" and t1.UTC().Format(time.RFC3339)
	// a plain error -> 503 policyLeaseUnavailableMsg
}
func TestReleasePolicyWriterEndsTheHolding(t *testing.T) {
	// held: ReleasePolicyWriter -> fake Release called once, policyHeld() false; a second call is a no-op
}
// Astra plan R3-1. Fails if any check is dropped.
func TestPolicyAttemptBindsToTheSameLiveHolding(t *testing.T) {
	// sole: policyAttempt -> the same ctx (no deadline), nil refusal
	// holding 1, SafeUntil now+10m: nil refusal; ctx deadline within policyAttemptWindow of now
	// SafeUntil now+30m: deadline still now+policyAttemptWindow; SafeUntil now+8s: 503 policyLeaseLostMsg
	// SafeUntil returning an error: 503 policyLeaseLostMsg
	// Err set: 503 policyLeaseLostMsg; then policyWriter -> holding 2 (live): policyAttempt(holding 1) -> 503,
	//   policyAttempt(holding 2) -> nil refusal
	// holding 2's Lost channel closed after policyAttempt returned: that ctx's Done() closes
}
```

`cmd/console/main_test.go`:

```go
func TestPolicyLeaseForFollowsTheDeploymentBucket(t *testing.T) {
	// CARLOS_DEPLOYMENT_BUCKET "deploy" -> non-nil; unset (a CARLOS_DEPLOYMENT_DIR deployment) -> nil
}
```

- [ ] **Step 2: Run, fail:** `go test ./internal/console -run 'TestPolicyWriter|TestReleasePolicyWriter|TestPolicyAttempt' && go test ./cmd/console -run TestPolicyLeaseFor` → FAIL (undefined).
- [ ] **Step 3: Implement.** File comment on `policylease.go`: ruling 10; why `internal/lease` and not a new record (the housekeeper's rule); why lazy (no requests on a deployment without policies); what a holding number is for (Task 9); why every signing and publication attempt goes through `policyAttempt` (a write that outlives its holding could overwrite the next writer's revoke, Astra plan R3-1) and the stated bound; the flagship `DeleteObject` caveat.
- [ ] **Step 4: Run, pass.** Same commands, plus `GOOS=windows go build ./cmd/console && GOOS=darwin go build ./cmd/console`.
- [ ] **Step 5: Commit** `console: one policy writer per bucket, on the platform's lease (#328, #329)`.

---

### Task 9: The operator door

**Files:**
- Create: `internal/console/apipolicy.go`
- Create: `internal/console/apppolicy_store.go` (the revision and recorded-content table, in the shape of `door_key_revisions`, `doorkeys_store.go:33-70`, with its writes as `claimRaw*` methods behind `withAutoAppSQL` adapters, the `DoorKeyAdvanceRevisionContext` shape at `doorkeys_store.go:236-250`)
- Modify: `internal/console/store_gate.go` (`claimSQLTables`, ~193: classify `app_policy_revisions` beside `door_key_revisions`; `claimSQLCensus` at ~307 refuses every unclassified table, and `OpenGated` returns that refusal at ~1854)
- Modify: `internal/console/store_gate_test.go` (`TestClaimSQLTableCensus`, ~720: the table joins the must-be-gated list)
- Modify: `internal/console/authcli.go` (register after the swap door, line 911)
- Modify: `internal/console/svcroutes_test.go` (`closedDoors`, line 95: both routes, with a comment)
- Modify: `internal/console/claim_invariant_fixtures_test.go` (a door fixture for the PUT, `"route PUT /api/cli/apps/{account}/{app}/policy"`, beside the swap one at line 1809, a `claimRead` for the GET near line 804) and `claim_invariant_probes_read_test.go` / the probe table (a read probe for the GET); `claim_invariant_test.go` only if the fixture is staged serially (below)
- Test: `internal/console/apipolicy_test.go`

**Interfaces:**
- Consumes: Tasks 1-3, 6, 8 (`policyWriter`, `policyHolding`, `policyAttempt`, `policyLeaseLostMsg`); `s.cfg.Key` (the release signing key, as `apidoorkeys.go:142` signs with it) and `doorKeyWritable` (`apidoorkeys.go:184`, its approved 503 messages reused).
- Produces:
  - `CREATE TABLE IF NOT EXISTS app_policy_revisions (account_id INTEGER NOT NULL, app TEXT NOT NULL, revision INTEGER NOT NULL, wire BLOB NOT NULL, synced_etag TEXT NOT NULL DEFAULT '', pending INTEGER NOT NULL DEFAULT 0, PRIMARY KEY (account_id, app))`, classified in `claimSQLTables` as `{Account: "account_id", App: "app"}` (gated, app-scoped; the purge never writes it, so no `PurgeMonotone`). `synced_etag` is the bucket ETag the row last matched: the ETag this console's publication of `wire` got back, or the ETag of a bucket record it adopted; `''` = no publication of this row confirmed. `pending` (Astra plan R4-2) tells the two kinds of `''` apart: `1` = signed bytes recorded whose publication is not yet confirmed (set by every record and re-sign, cleared only by a confirmed publication, an adoption, or a read that found the object absent), so a first publication whose bucket write landed and whose sync-marker write failed stays visible; `0` with `''` = confirmed absent (never published, or found absent by Task 10).
  - `type AppPolicyRow struct { AccountID int64; Sqid, App string; Revision uint64; Wire []byte; SyncedETag string; Pending bool }`
  - `func (s *Store) AppPolicyRecordContext(ctx context.Context, accountID int64, app string) (AppPolicyRow, error)`: the row; the zero row (Revision 0) and nil error when there is none.
  - `func (s *Store) AppPolicyRowsContext(ctx context.Context) ([]AppPolicyRow, error)`: every row whose `synced_etag` is not `''` **or** whose `pending` is `1`, joined to its account's sqid (Task 10's re-sign and plan 2's report read this, so neither lists the bucket; a pending row is a live policy as far as either knows, until a read finds its object absent).
  - `func (s *Store) RecordAppPolicyContext(ctx context.Context, accountID int64, app string, rev uint64, wire []byte) error`: one transaction that sets `revision = rev, wire = wire` only when `rev` is above the row's revision (inserting when there is none), else `errAppPolicyRevisionUsed`; `synced_etag` is left as it was and `pending` is set to `1`. It is both the counter bump and the content record, so a revision number is never recorded twice and never names two contents.
  - `func (s *Store) AdoptAppPolicyContext(ctx context.Context, accountID int64, app string, rev uint64, wire []byte, etag string) error`: the bucket's verified record becomes the row's content: `revision = max(revision, rev)`, `wire = wire`, `synced_etag = etag`, `pending = 0`, inserting when there is none. Revisions still only rise; the next write is one above.
  - `func (s *Store) SyncedAppPolicyContext(ctx context.Context, accountID int64, app string, rev uint64, etag string) error`: sets `synced_etag = etag, pending = 0` where `revision = rev` (after a publication of that revision landed; `etag ""` is Task 10's "found absent"), else `errAppPolicyRevisionMoved`. It is the only write that clears `pending` for a recorded revision.
  - `func (s *Store) ResignAppPolicyContext(ctx context.Context, accountID int64, app string, rev uint64, wire []byte) error`: replaces `wire` and sets `pending = 1` only where `revision = rev` (the re-sign: same revision, same content, a later `signed_at`), else `errAppPolicyRevisionMoved`.
  - Each write is a `claimRaw*` method plus its `withAutoAppSQL` adapter (`"sql.RecordAppPolicy"`, `"sql.AdoptAppPolicy"`, `"sql.SyncedAppPolicy"`, `"sql.ResignAppPolicy"`), the only path the armed gate admits.
  - `func (s *Server) policyBase(ctx context.Context, acct *Account, app string, h policyHolding, commit bool) (base apppolicy.Policy, etag string, next uint64, row AppPolicyRow, err error)`: step 7's reads and rules below, shared by the GET (`commit` false: nothing recorded, no holding mark), the PUT and Task 10's re-sign (`commit` true).
  - The table is the authority for content once a revision is recorded, as the door keys' database is (`doorkeys_store.go:3-11`): the door records the signed bytes **before** the bucket write, so a write whose reply is lost, or a bucket writer that puts an older record back, can never leave the console building on, or re-signing, content older than what it last signed (Astra plan R1-1). The purge leaves the row: revisions only rise, so a recreated app's first policy is above every record its predecessor had. The recorded content is used only while the bucket holds an object at the key: an absent object (a purge, a create-time clear, or a first write that never landed) starts empty, so a purged app's content is never brought back.
  - `func (s *Server) policyLock(sqid, app string) *sync.Mutex` (the app's policy mutex, created on first use as `doorPublishLock` is; Task 10 shares it)
  - `Server.policyAfterBase func(sqid, app string)`: a test seam, nil in production, called right after `policyBase` returns in the PUT and in Task 10's `resignAppPolicy` (the `beforeClaimInsert` precedent, `server.go:4338`), so a test can pause a writer that has read its base (Astra plan R3-1)
  - `GET /api/cli/apps/{account}/{app}/policy` → `handleAPIPolicyGet`; `PUT` same path → `handleAPIPolicyPut`. Both `svcrole.Set{}`.
  - Request (strict reader, 8 KiB): `type policyPutReq struct { EgressAllow *[]string `json:"egress_allow"`; DefaultSize *string `json:"default_size"`; Size *policySizeReq `json:"size"` }`, `type policySizeReq struct { Host string `json:"host"`; Value string `json:"value"` }`. `null` or absent leaves a field; `[]` clears the allow; `""` clears the default size; `value: "default"` removes the override.
  - Reply: `type policyReply struct { Policy apppolicy.Policy `json:"policy"`; ETag string `json:"etag"`; NotChecked []string `json:"not_checked"`; Stale []string `json:"stale_overrides,omitempty"` }`; the `ETag` header carries the same value. An absent object reads as `{V:1}` with `etag ""`.
  - `checkEgressGrant(ctx, acct, app, old, next []string)` (stub; see "Interfaces produced"), `auditRequired(ctx context.Context, acct *Account, app, addr, detail string) error` (wraps `s.store.RecordEventContext`, action `"app-policy"`).

PUT order (each refusal writes nothing):
1. `apiSystemRoller` (bare 404). 2. `AccountBySqid(r.PathValue("account"))`, then `HasAppIn`: either missing → bare 404. 3. `allowWrite` → 429 `apiSwapLimited`. 4. `doorKeyWritable`: no signing key or no bucket → 503 with its message. 5. Body; nothing set → 400. 6. Precondition: `If-Match: <etag>` or `If-None-Match: *` (= `""`); neither → 428. 7. Take `policyLock(acct.Sqid, app)` until the reply, then `hold, ref := s.policyWriter(ctx)` (Task 8); a refusal is returned as it is (503 naming the holder), before any read, audit or write. Then `policyBase(..., hold, true)` (and `s.policyAfterBase(acct.Sqid, app)` when set): read the bucket with `apppolicy.GetForUpdate(ctx, s.cfg.Releases, pub, acct.Sqid, app)` (`b`, its bytes, `etag`) and the table with `AppPolicyRecordContext` (row: `h` its revision, `rw` its wire, `se` its synced ETag); a read error of either other than absence or `ErrUnverifiable` → 502. Choose the base, in order:
   - the bucket object is absent → `{V:1}`, `etag ""` (Task 10 never revives an absent object, so neither does the door);
   - **a new holding** (ruling 10's takeover): `hold` is not sole, this app has not been touched in holding `hold.n` (`s.policySynced[sqid+"/"+app] != hold.n`), and the bucket's `etag != se` and its bytes are not `rw`, so another console may have written since this one last did → the bucket is the base: `b` verified → `AdoptAppPolicyContext(b.Revision, its bytes, etag)`, base `b`; unverifiable → `{V:1}` with its ETag (the row's content is not used). Logged `console: app policy %s/%s: new writer holding; building on the bucket's record (revision %d)`. When the bucket still holds what this console last published (`etag == se`, or the bytes are `rw` after a lost reply), the rules below apply as within a holding, so a publication a crash interrupted is still finished (Astra plan R1-1). A sole console never rebases: it is the only writer by construction;
   - `b` verified at a revision above `h` (a database restored from backup, or a record this console signed and then lost the row of) → adopt it: `AdoptAppPolicyContext(b.Revision, its bytes, etag)`, base `b`;
   - `h > 0` → base `OpenKey(pub, rw, acct.Sqid, app)` (the recorded content; an error here → 502), whatever the bucket holds; when the bucket's object is unverifiable, below `h`, or at `h` with other content (`rw`'s payload differs), log `console: app policy %s/%s: not building on the stored object: %v` (the operator's repair path);
   - no row and `b` verified → adopt it as above; no row and `ErrUnverifiable` → `{V:1}` with the object's ETag.
   With `s.cfg.HostClaim`: `cur := s.store.ClaimAppID(acct.ID, app)` (error → 503); a base whose `AppID` is not `cur` (a predecessor's policy a failed create-time clear left, Task 11) is replaced by `{V:1}` **before** the change is applied, keeping the object's ETag and the revision floor, logged `console: app policy %s/%s: stored policy is for incarnation %q, not %q; starting empty` (Astra plan R1-2). With `commit`, `s.policySynced[sqid+"/"+app] = hold.n` once the base is chosen (a map under its own mutex). The precondition must equal the bucket's current ETag, else 412. `next := max(h, revision of a verified b) + 1`. `old` (for step 10 and the audit) is the base after these rules. 8. Apply: `egressaddr.Normalize` (400 with its message); `default_size` via `cgroup.SizeByName` or `""`; `size`: `ValidHostShape` (400 `invalid host`), `provision.GetRecord(ctx, s.cfg.Releases, acct.Sqid, app, strings.ToLower(host))` (absent → 404 `no instance %s in this app`), then set `{value, rec.CreatedAt}` or delete. Drop every other override whose record is absent or whose `CreatedAt` differs (the spec's "removes the entry, for tidiness", done here so no member door writes the object). 9. With `s.cfg.HostClaim`, `p.AppID = cur` (step 7); without, `AppID` stays as read (empty). 10. `checkEgressGrant(ctx, acct, app, old.EgressAllow, p.EgressAllow)` whenever `egress_allow` was sent. 11. `s.appMutation(ctx, acct, app, "app-policy", ...)`: inside, `s.policyAttempt(ctx, hold)` first, the holding step 7 took (a refusal → 503 `policyLeaseLostMsg`: nothing audited, recorded or written); then `auditRequired` (failure → 503 `policyAuditFailedMsg`: nothing recorded, signed or written); then set `p.Account, p.App, p.Revision, p.SignedAt = acct.Sqid, app, next, time.Now().UTC()`, `policyAttempt(ctx, hold)` again (the check before signing; a refusal → 503 `policyLeaseLostMsg`, nothing recorded), `wire := apppolicy.Sign(s.cfg.Key, p)`, and **record before publishing**: `RecordAppPolicyContext(ctx, acct.ID, app, next, wire)` (failure → 503 `the change could not be recorded, so it was not made. Try again`, no bucket write). Then publish, **each attempt bound to the holding** (Astra plan R3-1): every attempt, the first and each retry, begins `actx, cancel, ref := s.policyAttempt(ctx, hold)`; a refusal, or `actx` ending during the attempt, → 503 `policyLeaseLostMsg` and no further attempt. The attempt is `apppolicy.PutWire(actx, s.cfg.Releases, acct.Sqid, app, wire, etag)`; on success `SyncedAppPolicyContext(ctx, acct.ID, app, next, newETag)` (a failure is logged only: the row stays `pending`, so it stays among Task 10's candidates on every pass, never excluded, and the next touch finds the bytes equal to `rw` and treats them as this console's; Astra plan R4-2). `ErrCASConflict` (the object changed after step 7, which under the lock and a live holding only a bucket writer can do: two operators are serialised by the lock and refused at the precondition, a second console by the lease) → re-read with `GetForUpdate(actx, ...)` under that attempt's check. A record that verifies for this key at a revision of `next` or above with bytes other than `wire` is another writer's (only the release key signs one) → 503 `policyLeaseLostMsg`, never overwritten. Otherwise take its ETag and start the next attempt with the same bytes, up to `doorKeyPublishAttempts` (the door keys' publish loop, `apidoorkeys.go:106-155`). Any other failure, or the attempts spent → 502 `the change is recorded but not yet published. Run the command again to publish it now` (the door keys' 502 precedent, `apidoorkeys.go:321`). The change stands once recorded: Task 10's pass (at console start and every 12 h) publishes the recorded content over whatever an existing object holds, and the next operator write builds on it. After a lost holding the recorded revision is published only if this console's next holding finds the bucket still holding its last publication (Task 9 step 7's new-holding rule); otherwise the next holding builds on the other writer's record. 12. `s.bumpSerial(ctx)`. 13. 200 with the reply.

Audit detail (copy, Task 15): the changed parts joined with `"; "`, each `egress allow: <old> -> <new>`, `default size: <old> -> <new>`, `size of <host>: <old> -> <new>`, with `none`, `the build's size` and `the app default` for empty values, ending ` (cli)`.

GET: steps 1-2, then step 7's reads and base rules without writing (`policyBase(..., commit false)`: no adoption is recorded, no holding is marked, and no lease is taken; a console not holding the lease evaluates the rules as a new holding would, so it shows what a takeover would build on); 200 with the base, the bucket's ETag, and `stale_overrides` (empty for `{V:1}`). So the GET shows exactly what a PUT would build on: the recorded content, `{V:1}` for an absent or unusable object, `{V:1}` for another incarnation's policy under claims. An expired record is shown as stored (its `signed_at` says when). `Stale` lists override hosts whose record is absent or whose `CreatedAt` differs.

Door messages (copy, Task 15): `nothing to set: send egress_allow, default_size or size`; `default_size must be small, standard, large or xlarge, or empty for the build's size`; `size must be small, standard, large, xlarge or default`; `no instance %s in this app`; `send If-Match with the policy's etag, or If-None-Match: * when there is none`; `the policy changed since it was read. Read it again and retry`; `the change could not be recorded, so it was not made. Try again`; `policyAuditFailedMsg` = `the change could not be audited, so it was not made. Try again` (Astra plan R8-3: distinct from the record refusal, so a test can tell which write failed); `the change is recorded but not yet published. Run the command again to publish it now`; `could not read the policy. Try again`.

- [ ] **Step 1: Write the failing tests** (each `t.Parallel()`; `newConsoleFixture`, `paul@keymail.dev` is the ops owner; a local helper `policyReq(t, fx, method, app, token, body string, hdr map[string]string) (int, http.Header, string)`. `newConsoleFixture` has no `cfg.Bucket`, so its door runs sole; a fixture that sets `Bucket` (the claim-enabled `newClaimCase` among them) also sets `cfg.PolicyLease` to Task 8's fake leaser)

```go
func TestPolicyDoorsAreForSystemOperatorsOnly(t *testing.T) {
	// a RoleMember of the ops account: GET and PUT -> bare 404 identical to /api/cli/system/no-such-door
	// a service credential: refused by the zero Set (closedDoors)
	// an unknown app or account for the owner: the same bare 404
}
func TestPolicyPutSetsAuditsAndBumps(t *testing.T) {
	// PUT If-None-Match:* {"egress_allow":["fd00:5::20","10.0.5.20","10.0.5.20"],"default_size":"large"}
	// -> 200; policy.egress_allow == ["10.0.5.20","fd00:5::20"]; default_size "large"; not_checked == []
	// stored object equals the reply; reply etag == header ETag == stored etag; serial bumped by 1
	// one event, action "app-policy", detail contains "egress allow: none -> 10.0.5.20, fd00:5::20"
}
func TestPolicyPutIsCompareAndSwap(t *testing.T) {
	// no precondition -> 428; If-Match "stale" -> 412; If-None-Match:* over an existing object -> 412
	// two PUTs with the same If-Match: the first 200, the second 412 and its change absent
}
func TestPolicyPutRefusesBeforeWriting(t *testing.T) {
	// {}, {"egress_allow":["10.0.5.20:5432"]}, ["8.8.8.8"], nine addresses, {"default_size":"huge"},
	// {"size":{"host":"shop-a.example.com","value":"huge"}}, {"size":{"host":"../x","value":"large"}},
	// {"egress_alow":[]} (misspelt) -> 400; size for a host with no record -> 404
	// no object written, no event recorded
}
func TestPolicyOverrideCapturesTheRecord(t *testing.T) {
	// create record shop-a (CreatedAt t0) through provision.CreateRecord on fx.rel
	// PUT {"size":{"host":"SHOP-A.example.com","value":"xlarge"}} -> sizes["shop-a.example.com"] == {xlarge, t0}
	// PUT {"size":{"host":"shop-a.example.com","value":"default"}} -> no entry
}
func TestPolicyGetMarksAndPutDropsStaleOverrides(t *testing.T) {
	// override for shop-a at t0; delete and recreate the record (new CreatedAt)
	// GET -> stale_overrides == ["shop-a.example.com"]
	// PUT {"default_size":"small"} -> the stale entry is gone from the stored object
}
func TestPolicyPutRefusesWhenTheAuditFails(t *testing.T) {
	// Astra plan R8-3. Only the audit insertion fails: the authorization and account reads before it
	// (apiSystemRoller's Role, AccountBySqid, HasAppIn) use the same database, so closing it never reaches the audit.
	// PUT If-None-Match:* {"default_size":"small"} -> 200; keep the stored bytes, its etag, the row
	//   (AppPolicyRecordContext: Revision 1, Wire, SyncedETag) and the serial
	// fx.st.db.Exec(`CREATE TRIGGER fail_policy_audit BEFORE INSERT ON audit WHEN NEW.action = 'app-policy'
	//   BEGIN SELECT RAISE(ABORT, 'test audit failure'); END`) (the restore_test.go:365 precedent)
	// PUT If-Match <that etag> {"default_size":"large"} -> 503, body policyAuditFailedMsg (not the record message)
	// the stored object's bytes and etag unchanged (default_size still small); the row still Revision 1 with the
	//   same Wire and SyncedETag; the serial unchanged; exactly one "app-policy" audit row
	// DROP TRIGGER fail_policy_audit; the same PUT -> 200, Revision 2 (the refused write used no revision)
}
func TestPolicyPutSignsOneRevisionAboveTheCurrent(t *testing.T) {
	// PUT -> the stored bytes pass apppolicy.Verify(fx's release pub, wire, now) and VerifyKey for this
	//   account and app; Revision 1; SignedAt within the test's window;
	//   AppPolicyRecordContext: Revision 1, Wire the stored bytes exactly, SyncedETag the stored etag
	// second PUT -> Revision 2
	// RecordAppPolicyContext(7, a record of the same content at 7) by hand -> next PUT Revision 8
	// a record signed by the fixture's key at Revision 9 put at the key directly -> next PUT builds on it, Revision 10, table 10
}
func TestAppPolicyRevisionsAreNeverReused(t *testing.T) {
	// RecordAppPolicyContext(2, w2) -> ok; RecordAppPolicyContext(2, w2') and (1, w1) -> errAppPolicyRevisionUsed,
	//   the row still (2, w2)
	// ResignAppPolicyContext(2, w2 re-signed) -> ok; ResignAppPolicyContext(1, ...) -> errAppPolicyRevisionMoved
	// AdoptAppPolicyContext(1, w1'', "e9") over (2, w2) -> the row (2, w1'', "e9"): revision never falls
	// SyncedAppPolicyContext(2, "e10") -> SyncedETag "e10"; (1, ...) -> errAppPolicyRevisionMoved
	// AppPolicyRowsContext lists rows with a synced etag or Pending, each with its account's sqid
	// Astra plan R4-2: RecordAppPolicyContext on a new row -> Pending true, SyncedETag "", listed;
	//   SyncedAppPolicyContext(rev, "e1") -> Pending false; ResignAppPolicyContext -> Pending true;
	//   SyncedAppPolicyContext(rev, "") (found absent) -> Pending false, SyncedETag "", not listed
}
func TestPolicyBaseRebasesOnANewHolding(t *testing.T) {
	// Ruling 10's takeover, with Task 8's fake leaser (cfg.Bucket "deploy").
	// holding 1: PUT egress ["10.0.5.20"] (rev 1), PUT {"default_size":"small"} (rev 2, synced E2)
	// another console's record put at the key directly: Revision 2, egress [], default "large"
	//   (signed by the fixture's key; its own table was at 1)
	// still holding 1: GET -> the recorded rev 2 (10.0.5.20, small): not building on the stored object
	// the fake's Err set, so the next call is holding 2: GET -> egress none, default "large"
	//   (the bucket's record); PUT If-Match <its etag> {"default_size":"xlarge"} -> stored Revision 3,
	//   no egress_allow, default xlarge; the row (3, that wire, its etag)
	// interrupted publication across holdings: RecordAppPolicyContext(4, w4) by hand with the bucket still
	//   at rev 3 (etag == SyncedETag); holding 3: GET -> w4's content (finished, never rebased)
	// the same first sequence on a sole fixture (cfg.Bucket "") with policySynced cleared, as after a
	//   restart: GET -> the recorded rev 2 (a sole console never rebases)
}
func TestPolicyDoorRefusesWhileAnotherConsoleHoldsTheLease(t *testing.T) {
	// fake leaser returning a *lease.HeldError{Owner: "console-b:4242"}: PUT -> 503 naming console-b:4242;
	// no object written, no event recorded, no row; GET -> 200 (reading needs no lease)
}
func TestPolicyRevokeSurvivesALostWriteAndAReplay(t *testing.T) {
	// Astra plan R1-1. PUT egress ["10.0.5.20"] -> rev 1; keep the stored bytes w1
	// a Releases wrapper makes the next Put of the policy key write the object and then return an error
	//   (the bucket write landed, everything after it failed)
	// PUT egress [] -> 502 with the not-yet-published message; AppPolicyRecordContext == rev 2 with no egress_allow
	// put w1 back at the key (a bucket writer restoring the older object)
	// resignAppPolicies -> the stored object verifies at Revision 2 with no egress_allow (the interrupted publication finished)
	// put w1 back again; GET -> no egress_allow; PUT If-Match <its etag> {"default_size":"small"} -> 200,
	//   stored Revision 3, no egress_allow, default_size small
}
func TestPolicyPutStartsEmptyOverAnotherIncarnationsPolicy(t *testing.T) {
	// Astra plan R1-2. claim-enabled fixture (newClaimCase): PUT egress ["10.0.5.20"] -> app_id a1, rev 1; keep its bytes w1
	// purge and recreate the app through the doors (Task 11 clears the key); ClaimAppID is now a2
	// put w1 back at the key directly (an older console's create, which never clears, spec §3 "Older consoles")
	// GET -> {v:1}, no egress_allow
	// PUT If-Match <the object's etag> {"default_size":"small"} -> stored app_id a2, Revision 2,
	//   no egress_allow, default_size small; the audit detail has no "egress allow" part
}
// Astra plan R3-1, the retry half. Fake leaser (cfg.Bucket "deploy"); a Releases wrapper over the policy key.
func TestPolicyPublishRechecksTheHoldingOnEveryAttempt(t *testing.T) {
	// the wrapper's first Put returns ErrCASConflict and sets the fake lease's Err in the same call:
	//   PUT -> 503 policyLeaseLostMsg; exactly 1 Put reached the store; the row is the recorded revision
	// the fake's SafeUntil now+8s before the PUT: 503 policyLeaseLostMsg, 0 Puts, nothing recorded, no event
	// the fake's SafeUntil moved to now+8s by the wrapper's first (conflicting) Put: 503, exactly 1 Put
	// the wrapper's first Put writes a record the fixture's key signed at Revision next (another writer's)
	//   and returns ErrCASConflict, the lease still live: 503 policyLeaseLostMsg, no second Put, the object is that record
	// control: a first Put that only returns ErrCASConflict (the object unchanged): the second attempt lands, 200
}
func TestOpenGatedClassifiesAppPolicyRevisions(t *testing.T) {
	// Astra plan R1-4. openGatedStore(t) succeeds (OpenGated runs the migration and the census);
	// claimSQLCensus(s.bootDB(), claimSQLTables) lists app_policy_revisions as gated (NonApp == "");
	// an outer db.Exec INSERT into it on the armed store is refused; RecordAppPolicyContext through a
	// claim-enabled fixture's admission seam lands
}
func TestPolicyPutDoesNotBuildOnAReplayedRecord(t *testing.T) {
	// PUT egress ["10.0.5.20"] (rev 1, wire w1); PUT egress [] (rev 2); put w1 back at the key
	// GET -> policy {v:1} with no egress_allow
	// PUT If-Match <that etag> {"default_size":"small"} -> stored Revision 3, no egress_allow, default_size small
}
func TestPolicyPutRepairsAnInvalidObject(t *testing.T) {
	// seed `{`, then an unsigned `{"v":1,"egress_allow":["10.0.5.20"]}`, at the key:
	// GET -> 200 {v:1} with an etag; PUT If-Match that etag -> 200, a verifiable object, no egress allow
}
func TestPolicyDoorRefusesWithoutASigningKey(t *testing.T) {
	// fixture with cfg.Key nil -> PUT 503 with doorKeyReadOnlyMsg; nothing written, no event
}
func TestPolicyGetShowsAnExpiredRecord(t *testing.T) {
	// a record signed by the fixture's key 73 h ago -> GET 200 with its egress_allow and signed_at
}
func TestPolicyPutStampsTheAppIDUnderClaims(t *testing.T) {
	// claim-enabled fixture (newClaimCase): PUT -> stored app_id == s.store.ClaimAppID(acct, app)
}
```

**The console invariant (main 521c6ee).** `TestClaimConsoleMutationInvariant` needs the PUT's door fixture, `"route PUT /api/cli/apps/{account}/{app}/policy"`: `apps: claimRefs("bab/titogo")` (the existing fixture's names, reused), a PUT with `If-None-Match: *` and a body setting `default_size`, and its staging sets `cx.srv.cfg.PolicyLease` to Task 8's fake leaser, because the claim case carries a `Bucket`. That is the server's own field, not process-wide state, so the fixture runs in parallel and is **not** listed in `claimSerialDoors`. If an implementer stages the real lease instead (`leasetest.NewS3Server` with `t.Setenv("CARLOS_S3_ENDPOINT", ...)` and the AWS variables, as `internal/host/claimempty_lease_test.go:19-30` does), the fixture is listed in `claimSerialDoors` with the reason `stages the writer lease's S3 endpoint through t.Setenv: process environment, which t.Parallel forbids` and calls `claimMustRunAlone(t, "route PUT /api/cli/apps/{account}/{app}/policy")` before its first `t.Setenv`. Either way the lock object is written by `internal/lease`'s own client, outside the boundary the invariant observes, as the housekeeper's lock is.

- [ ] **Step 2: Run, fail:** `go test ./internal/console -run 'TestPolicy|TestAppPolicyRevisions|TestOpenGatedClassifiesAppPolicyRevisions|TestClaimSQLTableCensus|TestClaimSQLSeamCallers|TestClaimConsoleMutationInvariant|TestClaimSerialDoor|TestNoRoleReaches|TestAdminIsRefusedAtAClosedDoor'`. Expected: the new tests fail; the census tests fail on the unregistered routes once registered; with the migration in and the table not yet classified, every gated open fails with `table "app_policy_revisions" is not classified in claimSQLTables`.
- [ ] **Step 3: Implement** `apppolicy_store.go` (migration beside the door-key tables' and the five methods with their adapters), the `claimSQLTables` entry, `apipolicy.go` (file comment: spec §6, operator-only, why the zero Set, why the audit is not best-effort, why the door signs with a revision above both the bucket's and the table's and records the signed bytes before it publishes them, and why a new writer holding builds on the bucket, ruling 10), the registration (comment: `apiSystemRoller` in the handler, the zero Set at the mux), the `closedDoors` lines, the claim fixture as above (add a header-capable request helper next to `claimAPI` if none exists) and the read probe.
- [ ] **Step 4: Run, pass.** Same command.
- [ ] **Step 5: Commit** `console: the app policy door (#328, #329)`.

---

### Task 10: The re-sign pass, on the door keys' loop

**Files:**
- Modify: `internal/console/apipolicy.go` (`resignAppPolicies`, `resignAppPolicy`)
- Modify: `internal/console/apidoorkeys.go:346-365` (`StartDoorKeyResign` runs `s.resignAppPolicies(ctx)` after `s.resignDoorKeys(ctx)` on each pass; its doc comment names both)
- Modify: `internal/console/claim_invariant_fixtures_test.go:1861` (the `worker StartDoorKeyResign` fixture's setup also PUTs a policy for `bab/titogo`, so the invariant sees the re-sign's write, and sets `cx.srv.cfg.PolicyLease` to Task 8's fake leaser: the server's own field, so it stays parallel and out of `claimSerialDoors`, Task 9's rule)
- Test: `internal/console/apipolicy_resign_test.go`, `internal/console/policylease_twoconsoles_test.go`

**Interfaces:**
- Consumes: Task 3 (`Present`, `Key`, `GetForUpdate`, `OpenKey`, `Sign`, `PutWire`, `ErrUnverifiable`), Task 8 (`policyWriter`, `policyHeld`, `policyAttempt`, `policyLeaseLostMsg`), Task 9 (`policyLock`, `policyBase`, `policyAfterBase`, `AppPolicyRowsContext`, `AppPolicyRecordContext`, `SyncedAppPolicyContext`, `ResignAppPolicyContext`), `s.appMutation`, `AccountBySqid`, `doorKeyPublishBudget`.
- Produces: `func (s *Server) resignAppPolicies(ctx context.Context)`; `func (s *Server) resignAppPolicy(ctx context.Context, acct *Account, app string, hold policyHolding) error`.

Rules (the door keys' re-sign, `apidoorkeys.go:328-365`, with the console's table as the content's source, Astra plan R1-1, and the writer lease, ruling 10):
- Runs only where `StartDoorKeyResign` runs (a signing key and a bucket): at start, then every `doorKeyResignEvery` (12 h). A record lives `Lifetime` (72 h), so a console down for up to 60 h past its last pass leaves no policy expired; one down longer closes every granted address until it is back (spec §3, the door keys' trade), and its first pass re-signs them. The pass at start is also the restart recovery: it finishes any publication a crash or a lost write interrupted.
- **Which apps, with no listing in steady state** (spec §3a). The candidates are `AppPolicyRowsContext`'s rows, read on **every** pass (every policy this console published or adopted, and every pending one: recorded, its publication not yet confirmed, Task 9; Astra plan R4-2). So a first publication whose sync-marker write failed after the holding's listing is still re-signed; the listing is never its only way back. The pass also lists `control/app-policy/` with `Present` (one LIST) when this process has not listed in its current holding: its first pass, the first pass of a new holding, and every pass while another console holds the lease (so it sees what the holder has before it takes over). A listed key with no row is a candidate too; each must be exactly `Key(sqid, app)` with a valid account and app, else skipped. `AccountBySqid` missing → logged and skipped (the purge sweep owns it). No candidates → the pass ends with no lease taken.
- **The lease.** With candidates, `hold, ref := s.policyWriter(ctx)`; a refusal is logged once per pass (`console: app policies: not re-signing; %s`, the refusal's message naming the holder) and nothing is signed. The pass keeps that one holding, and every app's signing and publication go through `policyAttempt(ctx, hold)` (below), so a holding lost part way through the pass stops it (Astra plan R3-1): log `console: app policies: stopped re-signing at %s/%s; the writer lease was lost`, and no later candidate is read or written in that pass.
- Per app, under `policyLock` and `s.appMutation(ctx, acct, app, "app-policy-resign", ...)`, within `doorKeyPublishBudget`: `policyBase(ctx, acct, app, hold, true)`, Task 9's rules exactly, including the new-holding rebase. Then:
  - the object is absent → `SyncedAppPolicyContext(row.Revision, "")` (confirmed absence: `pending` cleared, so the row leaves the candidates until an operator write), nothing written; an absent object is never recreated (purge, create-time clear);
  - the base is a row's recorded content → the content to sign is `OpenKey(pub, row.Wire, ...)`, **never the bucket's** within a holding: the bucket object may be the recorded revision, an interrupted publication's predecessor, a replayed older record or unverifiable bytes. When it is anything but the recorded content, log `console: app policy %s/%s: the bucket held revision %d, not the recorded %d; publishing the recorded one`;
  - the base is `{V:1}` from an unverifiable object with no usable row → logged `console: app policy %s/%s: not re-signing an object that does not verify; an operator write repairs it`, nothing written (the console never signs bytes it neither recorded nor verified).
  - Re-sign: `policyAttempt(ctx, hold)` (the check before signing), then that content at the row's **recorded revision** with `SignedAt = now`; `ResignAppPolicyContext(rev, wire')` before the write (the record never lags the bucket); then `actx, cancel, ref := s.policyAttempt(ctx, hold)` and `PutWire(actx, ..., wire', etag)` (one attempt, replace-only on the ETag just read, so a purge that deleted the key between the read and the write is never undone, and a writer that took over meanwhile is never overwritten; `ErrCASConflict` and a not-found are both logged and skipped, never retried); a refusal from either check, or `actx` ending, stops the pass as above; on success `SyncedAppPolicyContext(rev, newETag)`. The same revision is safe to re-sign: every signing of it carries the same content with a different expiry, so replaying an older one gains nothing.
- A failure for one app is logged and does not stop the others.
- **Cost:** per pass, one `Get` per candidate (the base read) and one `Put` per re-signed policy; a `List` only on the passes named above. With the change index enabled each re-sign `Put` bumps the app's scope, so each armed box re-reads that one policy (Task 7) twice a day.

- [ ] **Step 1: Write the failing tests** (`t.Parallel()` unless stated; the fixture's release key; records written with `PutIfMatch` directly, and recorded with `RecordAppPolicyContext` and `SyncedAppPolicyContext` where a test says "recorded"; the fixture runs sole (`cfg.Bucket` empty) unless stated)

```go
func TestResignRefreshesSignedAtAndKeepsTheRevision(t *testing.T) {
	// a record at Revision 3 signed 50 h ago, recorded -> after resignAppPolicies: Verify ok at now+71h,
	//   Revision 3, content equal, SignedAt within the test's window; the recorded bytes equal the stored bytes
}
func TestResignRevivesAnExpiredRecord(t *testing.T) {
	// signed 80 h ago (Verify -> ErrExpired), recorded -> after the pass Verify ok
}
func TestResignPublishesOnlyTheRecordedContent(t *testing.T) {
	// app a: `{` at its key, nothing recorded -> byte-identical after the pass
	// app b: Revision 4 recorded with no egress_allow, a Revision 1 record granting 10.0.5.20 at the key
	//   -> after the pass the object verifies at Revision 4 with no egress_allow
	// app c: `{` at its key, Revision 2 recorded -> the object verifies at Revision 2 with the recorded content
	// app d: a Revision 6 record at the key, Revision 2 recorded -> re-signed at 6, the table now (6, its content)
	// app e: Revision 5 recorded with egress [] and a Revision 5 record granting 10.0.5.20 at the key
	//   (other content at the same revision) -> the object carries the recorded content, never the bucket's
}
func TestResignFinishesAnInterruptedPublication(t *testing.T) {
	// Revision 2 (revoke) recorded, the key still holding Revision 1 (allow), as after a crash between
	// RecordAppPolicyContext and the write -> StartDoorKeyResign's first pass leaves Revision 2 at the key
}
func TestResignNeverRecreatesAPurgedPolicy(t *testing.T) {
	// a store wrapper that deletes the key between GetForUpdate's Get and the Put -> the key is absent after the pass
}
func TestStartDoorKeyResignAlsoResignsPolicies(t *testing.T) {
	// StartDoorKeyResign with a context cancelled after its first pass -> the policy's SignedAt moved
	// a console with no signing key -> StartDoorKeyResign returns at once; the object is untouched
}
func TestResignStopsWhenTheHoldingIsLost(t *testing.T) {
	// Astra plan R3-1. cfg.Bucket "deploy", the fake leaser; three recorded policies a, b, c;
	// a Releases wrapper sets the fake lease's Err once the first policy Put returns
	// -> exactly 1 policy re-signed; the other two objects byte-identical; no further Get or Put of the prefix
}
// Astra plan R4-2. Fails if pending rows are left out of the candidates.
func TestResignPicksUpAFirstPublicationWhoseSyncMarkFailed(t *testing.T) {
	// sole fixture: PUT a policy for shop (synced); resignAppPolicies once (this holding's listing has run)
	// a test trigger on fx.st's database aborts UPDATEs of app_policy_revisions.synced_etag to a non-empty value
	// PUT If-None-Match:* {"egress_allow":["10.0.5.20"]} for shop-b -> 200; the object verifies at Revision 1;
	//   the row: SyncedETag "", Pending true; AppPolicyRowsContext lists it
	// resignAppPolicies (trigger still on): shop-b's SignedAt moved, the row still Pending (its marker failed again)
	// drop the trigger; resignAppPolicies: SignedAt moved again, Revision 1; the row Pending false,
	//   SyncedETag the stored etag; no List of the prefix in either pass
	// delete shop-b's object directly; resignAppPolicies -> nothing written, the row Pending false and SyncedETag "";
	//   the next pass makes no Get of shop-b's key
}
func TestResignWithNoPoliciesTakesNoLease(t *testing.T) {
	// cfg.Bucket "deploy", the fake leaser: an empty bucket and table -> one Present listing, 0 leaser calls
}
// The §3a console budget for the re-sign, pinned (ruling 11). Fails on any increase.
func TestPolicyResignKeepsTheRequestBudget(t *testing.T) {
	// a counting wrapper over the fixture's Releases (List/ListETags and Get under control/app-policy/);
	// three live policies published through the door; reset the counters after the start pass;
	// two passes (one day): List == 0, ListETags == 0, Get == 6 (2 per live policy)
	// the fake lease's Err set before the next pass (a new holding): that pass makes exactly 1 List
}
```

`policylease_twoconsoles_test.go` (ruling 10's witness; **not** `t.Parallel()`: it sets `CARLOS_S3_ENDPOINT` and the AWS variables with `t.Setenv`, as `internal/host/claimempty_lease_test.go:19-30` does):

```go
func TestPolicyWriterLeaseIsOneConsolePerBucket(t *testing.T) {
	// one leasetest.VersionedBucket "deploy" behind leasetest.NewS3Server; two console fixtures A and B
	// with their OWN store databases, the same release key, Releases = release.NewS3Store(ctx, "deploy")
	// (EnableChangeIndex) on that server, cfg.Bucket "deploy", PolicyLease ProductionPolicyLeaser,
	// PolicyLeaseTTL policyWitnessTTL (30 s, renewed every 10 s by internal/lease; Astra plan R4-3, below).
	// First line: policyWitnessTTL >= 3*lease.RenewMargin (so the margin is RenewMargin, not TTL/10) and
	//   policyWitnessTTL - policyWitnessTTL/3 - lease.RenewMargin >= policyAttemptWindow, else t.Fatal.
	// 1. B: PUT egress ["10.0.5.20"] -> 200, rev 1 (B holds). B.ReleasePolicyWriter (graceful).
	// 2. A: PUT egress [] -> 200, rev 2 (A takes the free lease; builds on B's rev 1 from the bucket)
	// 3. B: PUT {"default_size":"small"} -> 503 whose message names the lock's Owner (read from
	//    control/app-policy-lease/lock.json) and its expiry; the object, B's table and B's events unchanged
	// 4. B.resignAppPolicies -> the object byte-identical (refused, nothing signed)
	// 5. A's lease lapses: the bucket's FailOn refuses puts to the lock key, so A's renewals fail;
	//    poll (policyLapseDeadline) until A.policyHeld() is false and the lock's ExpiresAt has passed; clear FailOn
	// 6. B: GET -> no egress_allow (the bucket's rev 2, not B's stale table, which granted 10.0.5.20);
	//    B: PUT If-Match <that etag> {"default_size":"small"} -> 200, stored Revision 3, no egress_allow,
	//    default_size small; B's row (3, that wire, its etag)
	// 7. A: PUT -> 503 naming B's owner; A.resignAppPolicies -> nothing signed
}
// Astra plan R3-1: a writer paused inside a write must not overwrite the next writer's revoke.
// Same world as above (one leasetest bucket, two console databases, policyWitnessTTL, not parallel).
func TestALapsedWriterCannotOverwriteTheNextWritersRevoke(t *testing.T) {
	// 1. A: PUT egress ["10.0.5.20"] -> 200, rev 1 (A holds)
	// 2. A.policyAfterBase blocks on a channel; A: PUT {"default_size":"small"} If-Match <rev 1's etag> in a
	//    goroutine; wait until the seam is entered (A has read the allow as its base)
	// 3. FailOn refuses puts to the lock key; poll (policyLapseDeadline) until A.policyHeld() is false and the
	//    lock's ExpiresAt has passed; clear FailOn
	// 4. B: GET -> egress 10.0.5.20; B: PUT {"egress_allow":[]} If-Match <that etag> -> 200, rev 2; keep the bytes wB
	// 5. release A's seam: A's PUT -> 503 policyLeaseLostMsg; the object is wB byte for byte (no egress_allow)
	// 6. the re-sign: B.policyAfterBase blocks and B.resignAppPolicies runs in a goroutine; B's lease lapses as
	//    in 3; A: PUT {"default_size":"large"} -> 200, rev 3, no egress_allow; keep wA
	// 7. release B's seam: B's pass writes nothing; the object is wA byte for byte
	// (with policyAttempt's checks removed, step 5 publishes A's rev over wB and the allow returns)
}
```

**The witnesses' TTL (Astra plan R4-3).** Both two-console tests use the production leaser and the production `policyAttempt` checks; only the TTL is the test's. `policylease_twoconsoles_test.go` pins `const policyWitnessTTL = 30 * time.Second` and `const policyLapseDeadline = 45 * time.Second`. Why 30 s: `internal/lease` subtracts `lease.RenewMargin` (5 s) from the expiry for a TTL of 15 s or more and a tenth of the TTL below that (`marginForTTL`, `health.go:28-33`; `until = started + TTL - margin`, `health.go:53`), and renews every TTL/3. So at 30 s `SafeUntil` is 25 s ahead after a renewal and never less than 15 s ahead before the next one: always above `policyAttemptWindow` (10 s), so a live holding's attempt is admitted at any moment. At the old 3 s it was 2.7 s, below the window, so every first write was refused. Why 45 s: after `FailOn` the next renewal fails within 10 s (`policyHeld` false) and the lock's `ExpiresAt` passes at most 30 s after the last renewal that landed; 45 s is that plus `RenewMargin` and 10 s of slack. Each lapse now costs up to about 35 s, so the first test runs about 40 s and the second about 80 s.

- [ ] **Step 2: Run, fail:** `go test ./internal/console -run 'TestResign|TestStartDoorKeyResignAlsoResignsPolicies|TestPolicyResignKeepsTheRequestBudget|TestPolicyWriterLeaseIsOneConsolePerBucket|TestALapsedWriterCannotOverwriteTheNextWritersRevoke|TestClaimConsoleMutationInvariant'`.
- [ ] **Step 3: Implement.** Comment on `resignAppPolicies`: why the content and the revision both come from the table (Task 9; the door keys' database-as-authority rule, Astra plan R1-1), why only present objects are re-signed (an absent one is a purge or a clear, never revived), why adopting a higher bucket revision is safe (only a console with the release key can have signed it), why the pass lists only once per holding (spec §3a), that nothing is signed without the writer lease (ruling 10), and that the whole pass is bound to one holding through `policyAttempt` (Astra plan R3-1).
- [ ] **Step 4: Run, pass.** Same command, plus `go test ./internal/console -run 'TestDoorKey'` (the door keys' own pass is unchanged). The two-console tests run for tens of seconds (above), so refresh `.amadan/test-weights.tsv` with `.amadan/test-weights.sh`.
- [ ] **Step 5: Commit** `console: re-sign every app policy on the door keys' loop (#328, #329)`.

---

### Task 11: The purge sweep and the create-time clear

**Files:**
- Modify: `internal/release/trash.go:276-295` (append `AppPolicyKey(acct, app)` to `keys` before the delete loop, with a comment in the ledger paragraph's style)
- Modify: `internal/console/server.go`: `claimOutcome` (4103: `claimPolicyClearFailed`), `claimAppWith` (its `createClaimAppRow` call, 4341-4349), new `clearAppPolicy`, the browser door's outcome switch (4458); `internal/console/claim_app_enroll.go` `createClaimAppRow` (16-44); `internal/console/apicli.go` (the create door's outcome switch, 465-483); `internal/console/apitemporary.go` (its outcome switch, 205-219)
- Modify (tests): every console fixture that sets `cfg.Bucket` and creates an app through a door sets `cfg.PolicyLease` to Task 8's fake leaser, since create now takes the writer holding: the claim world's config (`claim_invariant_world_test.go:516`, already done for `newClaimCase` in Task 9) and each `fx.srv.cfg.Bucket = ...` site (`grep -n 'cfg.Bucket = ' internal/console/*_test.go`) whose test creates an app
- Test: `internal/release/trash_test.go`; `internal/console/apipolicy_test.go`; `internal/console/regionclaim_test.go` (`TestClaimLostAfterResolutionWritesNothing`, ~187)

**Interfaces:**
- Consumes: Task 8 (`policyWriter`, `policyAttempt`), Task 9 (`policyLock`), `release.AppPolicyKey`, `apppolicy.Delete`, `s.appMutation`, `claimEnrollmentContext` (`claim_app_admission.go:189`) and `mutationAppID`'s enrollment branch (212-220).
- Produces: `claimPolicyClearFailed` and `claimPolicyWriterRefused` (`claimOutcome`s); `type policyWriterRefused struct{ ref *doorRefusal }` (an `error`, so `createClaimAppRow` keeps its signature); `func (s *Server) clearAppPolicy(ctx context.Context, acct *Account, app string) error`: first a GET of `apppolicy.Key(acct.Sqid, app)` (through `apppolicy`, so Task 6's source test, which allows `release.AppPolicyKey` in three files only, stays as it is, Astra plan R6-3); **absent → return nil with no delete request** (Astra plan R5-1: deployments built from `infra/modules/region-host` deny `s3:DeleteObject` across the deployment bucket, `main.tf:669`, and `S3Store.deleteRaw` sends the request even for an absent key, `store.go:1236`, so an unconditional delete would break every create there); present → `s.appMutation(ctx, acct, app, "app-policy-clear", func(ctx) error { return apppolicy.Delete(ctx, s.cfg.Releases, acct.Sqid, app) })`, wrapped in `errAppPolicyClear` on failure (an access-denied delete included); `createClaimAppRow` keeps its signature.
- Rules: purge deletes the policy before the marker **only when the key is present** (a GET first; confirmed absence sends no delete, so a purge of an app that never had a policy is unaffected by the `s3:DeleteObject` Deny). A present policy whose delete fails, access denied included, fails the purge with the marker kept, so the next pass retries it once permissions allow (spec §3, Astra plan R6-2); the error is logged as `release: purge %s/%s: policy object %s not deleted (%v); the purge retries until it can be removed` (a purge that dies on any other error is retried by the next pass the same way; covers the console's "Delete now" at `ownership.go:514` and the auto-purge at `domains/reconcile.go:271`). **Create never succeeds while a policy object at the key cannot be deleted, in every mode** (spec §3: "before the name is usable"; Astra plan R3-3). `createClaimAppRow` calls `clearAppPolicy` **before the row is inserted**, inside the exclusion below: with `HostClaim` off, right before the insert; with `HostClaim` on, after `EnrollNewApp` and `claimEnrollmentContext`, with the enrollment context, whose identity `mutationAppID` already answers before the row exists, so the boundary admits the app-scoped delete (Task 6), and before `withAutoAppSQL("sql.CreateApp")`. **The clear runs inside policy publication's exclusion** (Astra plan R4-1): a create that passed `claimAppWith`'s `HasAppIn` check may have paused while another create took the name and an operator granted its policy, so clearing on that stale check would delete the winner's policy. `createClaimAppRow`, in every mode and first thing, takes `s.policyLock(acct.Sqid, app)` and holds it until it returns (through the clear and the row insert), then `hold, ref := s.policyWriter(ctx)` (lazy acquisition, as a door write does; sole without a bucket); a refusal returns `policyWriterRefused{ref}`, before any enrollment, delete or insert. Then (under claims, after `EnrollNewApp` and `claimEnrollmentContext`) it rechecks `s.store.HasAppIn(acct.ID, app)`: a row → `false, nil` (`claimTaken`, nothing deleted); a lookup error → returned as the insert's error is. Then `actx, cancel, ref := s.policyAttempt(ctx, hold)` (the enrollment context under claims), and `clearAppPolicy(actx, ...)`; a refusal, or `actx` ending, counts as a failed clear. The insert follows under the same lock, with the request's (or enrollment) context. A failed clear (a store error, the boundary refusing, or the holding lost) inserts no row and returns `errAppPolicyClear`; `claimAppWith` maps it to `claimPolicyClearFailed`, and `policyWriterRefused` (via `errors.As`) to `claimPolicyWriterRefused`, returning the refusal's message as its second value (documented on `claimAppWith`: for that outcome the second value is the message, not a placement). The CLI create door and `/new-temporary` answer `claimPolicyWriterRefused` with 503 and that message (Task 8's `policyLeaseHeldMsg`, naming the holder, or `policyLeaseUnavailableMsg` / `policyLeaseMissingMsg`), the browser door flashes it; one console per bucket is the norm (ruling 10), so this is the second-console case only. The PUT door (Task 9 step 7) and the re-sign take the same lock, so a policy for this name can only be written once a row exists, and the recheck sees that row. An enrollment left with no row is the state an insert failure after `EnrollNewApp` leaves today, so a retry takes that existing path. The doors answer `claimPolicyClearFailed` as retryable: the CLI create door and `/new-temporary` 503 `appCreatePolicyClearMsg`, the browser door the flash `appCreatePolicyClearFlash`. A retry of the create re-runs the clear. Applies to the owner's adopt-existing case too. Task 9 step 7's `AppID` rule stays, for an object an older console's create left (spec §3 "Older consoles"); nothing here reads `app_id` on a box.

Copy (Task 15): `appCreatePolicyClearMsg` = `an earlier app's settings under this name could not be cleared, so nothing was created. Try again, or ask an operator to delete %s from the deployment bucket`; `appCreatePolicyClearFlash` = `Could not clear an earlier app's settings under this name, so nothing was created. Please try again.`

- [ ] **Step 1: Write the failing tests**

```go
// apipolicy_test.go (Astra plan R5-1)
func TestCreateWithNoPolicySendsNoDelete(t *testing.T) {
	// a store whose Delete always fails with an access-denied error (the region-host Deny):
	// creating a name that never had a policy succeeds, and the store saw zero Delete calls
}
func TestCreateRefusedWhenAPredecessorPolicyCannotBeDeleted(t *testing.T) {
	// the same store, with an object at AppPolicyKey: create refuses (claimPolicyClearFailed,
	// the message names the key), no app row, the object still there
}
// trash_test.go
func TestPurgeKeepsTheMarkerWhenThePolicyDeleteIsDenied(t *testing.T) {
	// access-denied Delete for the policy key only: PurgeApp errors, the marker is kept, the policy remains;
	// permissions restored: a second PurgeApp deletes the policy, then the marker
}
func TestPurgeOfAnAppWithNoPolicySendsNoPolicyDelete(t *testing.T) {
	// no object at the key, a store whose Delete of that key always fails: PurgeApp completes
}
// trash_test.go, beside TestPurgeAppSweepsTheAppsLedgers
func TestPurgeAppSweepsThePolicyBeforeTheMarker(t *testing.T) {
	// seedApp bab/derp and bab/derpy; policy objects at AppPolicyKey for both
	// TrashApp + PurgeApp -> derp's policy gone, derpy's kept, marker deleted last
	// a store whose Delete of the marker fails: PurgeApp errors, derp's policy already gone;
	//   a second PurgeApp completes
}
```

```go
// regionclaim_test.go: TestClaimLostAfterResolutionWritesNothing keeps its first half and gains a second
// (Astra plan R4-1). Fails if the clear runs on the stale existence check.
//   a second app name racy2; fx.srv.beforeClaimInsert, on its first entry only (a flag: B's own create
//   enters it again and returns at once), creates racy2 through the CLI create door (B: 200), then PUTs
//   If-None-Match:* {"egress_allow":["10.0.5.20"]} for racy2 as the ops owner (200); keep the stored bytes wB
//   A's POST for racy2 (paused at that seam, after its HasAppIn check) -> 409 taken
//   the object at release.AppPolicyKey(fx.sqid, "racy2") is wB byte for byte; exactly one racy2 row

// apipolicy_test.go
func TestCreateIsRefusedWhileAnotherConsoleIsThePolicyWriter(t *testing.T) {
	// cfg.Bucket "deploy", Task 8's fake leaser returning &lease.HeldError{Owner: "console-b:4242", ExpiresAt: t1}
	// a predecessor's policy seeded at the key; CLI create -> 503 naming console-b:4242; HasAppIn false;
	//   the object unchanged; /new-temporary and the browser form: the same refusal, no row
}
func TestCreatingAnAppClearsAStalePolicy(t *testing.T) {
	// for each mode: newConsoleFixture (claims off) and newClaimCase (claims on)
	// seed a policy at the key of a name no app holds; create the app through the CLI create door
	// -> 2xx and the object is gone (under claims the delete passed the boundary as "app-policy-clear")
}
// Astra plan R3-3. Fails if any mode lets the create stand after a failed clear.
func TestCreateIsRefusedWhileAPredecessorsPolicyLingers(t *testing.T) {
	// for each mode: newConsoleFixture and newClaimCase
	// seed a predecessor's policy at the key (signed by the fixture's key, DefaultSize "xlarge",
	//   EgressAllow ["10.0.5.20"]); a Releases wrapper fails Delete of that key
	// CLI create -> 503 appCreatePolicyClearMsg; HasAppIn false; the object unchanged; no "create" event;
	//   /new-temporary of a tmp- name over a seeded tmp- key and the browser form: the same refusal, no row
	// an instance create for the app through the instances door -> refused (no app); no record under its prefix
	// provision.Reconcile over fx.rel (apiinstancesenable_test.go's shape): no route row for the app
	// clear the fault; CLI create again -> 2xx, the object gone; create an instance record; Reconcile with
	//   ReleasePub the fixture's pub -> its row Size "", EgressAllow "", PolicyExpiresAt 0
}
```

- [ ] **Step 2: Run, fail:** `go test ./internal/release -run 'TestPurgeApp' && go test ./internal/console -run 'TestCreatingAnAppClearsAStalePolicy|TestCreateIsRefusedWhileAPredecessorsPolicyLingers|TestCreateIsRefusedWhileAnotherConsoleIsThePolicyWriter|TestClaimLostAfterResolutionWritesNothing'`.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run, pass**, plus `go test ./internal/console -run 'TestPurge|TestAppCreate|TestClaimApp|TestClaimMutationStaleConsoleCannotMutateRecreatedApp|TestTemporary|TestPolicyPutStartsEmpty|TestClaimConsoleMutationInvariant'` and the tests of each fixture changed above and `go test ./internal/apppolicy -run TestPolicyWriters`.
- [ ] **Step 5: Commit** `purge and create clear the app policy (#328, #329)`.

---

### Task 12: CLI: `apps set --egress-allow/--size`, `instances set --size`, `apps show`

**Files:**
- Create: `apps_policy.go` (constants, client calls, `runAppsShow`)
- Modify: `apps_swap.go` `runAppsSet` (129-182): two flags; `apps_updates.go` `appsSetRun` (91-140): a third change; `instances_updates.go` `runInstancesSet` (96-145) and `instancesSetRun` (151-177); `apps.go` `RunApps` (141-171) and `appsUsage` (37): the `show` verb; `apimode.go` (`sendJSON`, 866-893)
- Test: `apps_policy_test.go`; update callers in `apps_updates_test.go` and the `instances set` tests for the new parameters

**Interfaces:**
- Consumes: the door (Task 9), `egressaddr.Normalize`, `cgroup.SizeByName`.
- Produces:
  - `func (s *apiSession) sendJSONHeader(ctx context.Context, method, path string, in any, hdr http.Header) (int, http.Header, []byte, error)`; `sendJSON` calls it with `nil` and drops the header.
  - `type policyChange struct { EgressAllow *[]string `json:"egress_allow,omitempty"`; DefaultSize *string `json:"default_size,omitempty"`; Size *policySize `json:"size,omitempty"` }`, `type policySize struct { Host string `json:"host"`; Value string `json:"value"` }`, `type apiAppPolicy` (the door's reply).
  - `func (s *apiSession) getAppPolicy(ctx context.Context, a apiAcct, app string) (apiAppPolicy, error)`; `func (s *apiSession) changeAppPolicy(ctx context.Context, a apiAcct, app string, c policyChange) (apiAppPolicy, error)` (GET, then PUT with `If-Match: <etag>` or `If-None-Match: *`; a 412 is returned as `appsPolicyChanged`, never retried silently).
  - `func appsPolicyChangeFrom(fs *flag.FlagSet, egress, size string) (*policyChange, error)`: `--egress-allow` split on commas and `egressaddr.Normalize`d client-side (an empty value clears: `&[]string{}`); `--size` is a size name or `default` (→ `""`).
  - `appsSetRun(ctx, sess, acct, app, swap *swapPolicyReq, policy updatePolicyReq, change *policyChange) error`; `instancesSetRun(ctx, sess, acct, app, host string, req map[string]any, channel *string, size *string) error` (order: settings, size, channel).
  - `carlos apps show <app>`: operator view of the policy.

Copy (Task 15), as named constants in `apps_policy.go` (the `TestAppsSetCopyIsNamedConstants` walker accepts identifiers):

| const | text |
|---|---|
| `appsSetFlagEgress` | `private addresses every instance of the app may reach, comma-separated, never a port. "" clears them. System operators only` |
| `appsSetFlagSize` | `the size the app's instances run at: small, standard, large or xlarge. default goes back to the build's size. System operators only` |
| `instancesSetFlagSize` | `this instance's size: small, standard, large or xlarge. default follows the app's size. System operators only` |
| `appsSetPolicyUsage` | usage addendum naming both flags and that the change reaches the app's boxes within seconds once they run a release that applies it |
| `appsSetBadEgress` | `apps set: --egress-allow: %v` |
| `appsSetBadSize` | `apps set: --size is small, standard, large, xlarge or default, not %q` |
| `instancesSetBadSize` | `instances set: --size is small, standard, large, xlarge or default, not %q` |
| `appsPolicyOldConsole` | `not found: either %s is not an app in this account, you are not a system operator, or this console predates app policies (deploy a console built from current main)` |
| `appsPolicyChanged` | `the policy changed while this ran. Run it again` |
| `appsSetEgressDone` | `%s instances may reach %s` |
| `appsSetEgressCleared` | `%s instances have no egress allow` |
| `appsSetSizeDone` | `%s instances run at %s unless an instance has its own size` |
| `appsSetSizeCleared` | `%s instances run at the build's size unless an instance has its own size` |
| `instancesSetSizeDone` | `%s runs at %s` |
| `instancesSetSizeDefault` | `%s follows the app's size` |
| `appsShowUsage` | `usage: carlos apps show <app> [--account <sqid|name>] [--account-id <sqid>] [--console <origin>]` |
| `appsShowEgress` / `appsShowDefault` / `appsShowOverride` | `egress allow   %s` / `default size   %s` / `size           %s  %s` |
| `appsShowNone` / `appsShowBuildSize` / `appsShowStale` | `none` / `the build's size` / `  (not in force. The instance was deleted or recreated)` |
| `appsShowDirectMode` | `apps show works through a console, and this shell is in direct bucket mode (CARLOS_DEPLOYMENT_BUCKET or CARLOS_DEPLOYMENT_DIR is set). Log in instead: carlos auth login --console <url>` |

`appsSetNothing` ("Pass --swap, --swap-concurrency, or both") gains the two flags: an edit to approved copy, listed in Task 15. `appsUsage` gains `show` and its line.

- [ ] **Step 1: Write the failing tests** (`apps_policy_test.go`, against an `httptest` console in the style of `TestAPISessionSetSwapPolicyWireShape`)

```go
func TestAppsSetPolicyRefusesClientSide(t *testing.T) {
	// appsPolicyChangeFrom with --egress-allow "10.0.5.20:5432" -> error containing "has a port", no request sent
	// "10.0.5.0/24" -> "is a range"; "8.8.8.8" -> "already reachable"; --size huge -> appsSetBadSize
}
func TestChangeAppPolicyWireShape(t *testing.T) {
	// fake GET returns {"policy":{"v":1},"etag":""} -> the PUT carries If-None-Match: * and
	//   body {"egress_allow":["10.0.5.20","fd00:5::20"]} exactly (no default_size, no size keys)
	// fake GET returns etag "e1" -> the PUT carries If-Match: e1
	// --egress-allow "" -> body {"egress_allow":[]}; --size default -> {"default_size":""}
	// PUT answers 412 -> error == appsPolicyChanged; GET answers bare 404 -> appsPolicyOldConsole
}
func TestInstancesSetSizeUsesThePolicyDoor(t *testing.T) {
	// instancesSetRun(..., req nil, channel nil, size "xlarge") -> one PUT to /policy with
	//   {"size":{"host":"shop-a.example.com","value":"xlarge"}}; no updates-door request
}
func TestAppsShowPrintsThePolicy(t *testing.T) {
	// reply {egress ["10.0.5.20"], default "large", sizes {shop-a: xlarge}, stale [shop-b]} ->
	//   stdout lines: "egress allow   10.0.5.20", "default size   large",
	//   "size           shop-a.example.com  xlarge", and shop-b's line followed by appsShowStale
	// empty policy -> "egress allow   none", "default size   the build's size"
}
func TestAppsSetWithoutPolicyFlagsSendsNoPolicyRequest(t *testing.T) {
	// --swap hold alone -> no request to /policy (today's behaviour exactly)
}
```

- [ ] **Step 2: Run, fail:** `go test . -run 'TestAppsSetPolicy|TestChangeAppPolicy|TestInstancesSetSize|TestAppsShow|TestAppsSetWithoutPolicy|TestAppsSet|TestAPISession'`.
- [ ] **Step 3: Implement.** Direct bucket mode refuses (`appsSetDirectMode` for set, `appsShowDirectMode` for show). The CLI prints no below-tier warning for `--size` (spec §5.2 rev 8 drops it, and no plan adds one). The `not checked` line from the reply's `not_checked` and the committed figures are plan 2's and plan 3's to add.
- [ ] **Step 4: Run, pass**, plus `go test . -run 'TestApprovedCopy|TestAppsSetCopyIsNamedConstants'`.
- [ ] **Step 5: Commit** `cli: apps set --egress-allow/--size, instances set --size, apps show (#328, #329)`.

---

### Task 13: Nothing set is byte-identical (this plan's part)

**Files:**
- Test: `internal/provision/apppolicy_reconcile_test.go` (one test); no production change

This plan changes no unit, slice or probe line. Its byte-identity surface is the registry row, both registry fingerprints, and the store door's answers for every other key.

- [ ] **Step 1: Write the test**

```go
func TestNoPolicyLeavesRowsAndFingerprintsAsMain(t *testing.T) {
	// fixture with two apps, records, no policy objects. Pass 1 mints.
	// Every row: EgressAllow == "" && Size == "" && PolicyExpiresAt == 0.
	// Build a second registry by Upsert-ing RouteFor(rec, "/data", seed, false, nil) for each record
	//   (main's mint, which carries neither column) and assert Fingerprint and SnapshotFingerprint
	//   of the two registries are equal.
	// Pass 2: SnapshotFingerprint unchanged (no converge wrote anything).
}
```

- [ ] **Step 2: Run the proof set**

```bash
go test ./internal/provision -run 'TestNoPolicyLeavesRowsAndFingerprintsAsMain|TestReconcileMints|TestAnUntouchedFleetConvergesNothing'
go test ./internal/registry -run 'TestPolicyColumns|TestFingerprintsSeeEachClaimOwnershipField|TestUpdateSettingsMovesSnapshotFingerprint'
go test ./internal/edge -run 'TestStoreDoorRefusalsAreByteIdentical|TestStoreDoorMarksOnlyAGrantedAbsentPolicy'
go test ./internal/fleetapi -run 'TestGetMissingIsNotExist|TestPolicyRefusalFromAnOldDoorIsNotAbsence'
go test . -run 'TestAppsSetWithoutPolicyFlagsSendsNoPolicyRequest'
```

Expected: all PASS. `TestReconcileMints` compares the whole minted route to a literal, so it is the existing witness that a no-policy mint is main's.

- [ ] **Step 3: Commit** `instance policy: nothing set is byte-identical (plan 1's part)`.

---

### Task 14: The census, as an approval (#369)

The flow is AGENTS.md "The census: an approval, not a decision" (merged #369). `NAME` is the branch this plan is built on (`instance-policy-1` unless it is built elsewhere); the tool appends the overlay to `internal/provision/testdata/plan14-root-reads-chain.tsv`, so it loads after `ci-speed-activator`, `securelisten-337` and every overlay already chained. Nothing in `plan14_root_reads_test.go` is edited by hand.

**Files:**
- Scratch (not committed): `$TMPDIR/census-claims-instance-policy-1.tsv`
- Created by the tool: `internal/provision/testdata/plan14-root-reads-instance-policy-1.tsv`, its line in `plan14-root-reads-chain.tsv`, `docs/superpowers/notes/census-proposal-instance-policy-1.md` (the card)

- [ ] **Step 1: Read the card.** `make census-card` (writes nothing). Expected classes: `body` for the moved units (`scanRoute`, `routeArgs`, `convergeOwned`, the prefetch, `purgeApp`, `ChangeScope`, the classifier, `fleetapi.Get`/`Open`, ...), `envelope` for the re-pinned packages (`internal/apppolicy`, `internal/registry`, `internal/provision`, `internal/release`, `internal/cgroup`, `internal/fleetapi`, `internal/hostops`), and `sites` where a unit gains reads of a kind it already makes (`PolicyCache.read`'s `Get` and `ListETags` beside the walk's). `fleetapi`'s `ListETags` (Task 5) is a new unit: if the card classes it `new`, Step 3's hand-row path applies. Root reads neither new column in this plan.
- [ ] **Step 2: Write the CLAIMS file**, one line per changed unit the card lists: `<file>:<unit><TAB><what changed, and that no read was added or which one was>`, for example `internal/provision/reconcile.go:convergeOwned	body: converges egress_allow, size and policy_expires_at from the verified policy; no read added` and `internal/release/changeindex.go:ChangeScope	body: maps control/app-policy/<a>/<b>.json to apps/<a>/<b>; no read added`. The executing identity is in each claim where it is not obvious: the agent (`carlos-edge.service`, user `carlos`) for reconcile and the policy cache, the console for the classifier and purge, boxes for the auto-purge.
- [ ] **Step 3: Propose.** `make census-propose NAME=instance-policy-1 CLAIMS=$TMPDIR/census-claims-instance-policy-1.tsv`. Expected: it writes the overlay (rows `rev3=census-ruling-instance-policy-1`), the `@legacy` fingerprints, the envelope re-pins, the seal, the chain line and the card, and checks the census is clean. If the card has a decision class (`reads`, `new`, `removed`, `other`), the tool refuses: write those rows by hand following the chained overlays, and the card goes to #280 for the owner's decision, not an approval.
- [ ] **Step 4: Ask for the approval.** Show Paul the card (`docs/superpowers/notes/census-proposal-instance-policy-1.md`) with one question: approve or hold. If he is not in the session, post the card on #280. Record the approval on #280: who, when, and the tip.
- [ ] **Step 5: Run, pass:** `go test ./internal/provision -run '^TestPlan14RootReadCensus$' -count=1`.
- [ ] **Step 6: Commit** the overlay, the chain line and the card: `census: instance-policy-1, for approval (#280, #369)`. If the code changes after this, rerun Step 3 with the same `NAME` (it replaces its own overlay, which must still be the chain's last line) and show the new card. Delete the scratch CLAIMS file.

---

### Task 15: Strings for copy review, and the rollout note

**Files:**
- Modify: `README.md` under "Releasing the platform" (line 243): a dated entry, drafted for review, stating the rollout rule of spec §3 and §7 (every console that writes the bucket runs this version before the first policy is granted; one console per bucket writes policies, held by the writer lease, ruling 10; a console downgraded below it must delete `control/app-policy/` first; with nothing granted, the release changes nothing)
- After review: `approved_instance_policy_copy_test.go` in the shape of `approved_run_copy_test.go`, pinning the approved strings

- [ ] **Step 1: Collect every user-facing string** from: Task 1's error table; Task 9's door messages and audit detail parts (`egress allow: …`, `default size: …`, `size of …: …`, `none`, `the build's size`, `the app default`, ` (cli)`; the new 502 `the change is recorded but not yet published. Run the command again to publish it now`); Task 8's four lease refusals (`policyLeaseHeldMsg`, `policyLeaseUnavailableMsg`, `policyLeaseMissingMsg`, `policyLeaseLostMsg`); Task 11's create refusals (`appCreatePolicyClearMsg`, `appCreatePolicyClearFlash`, and Task 8's lease refusals, which a create now also shows, the browser as a flash); Task 12's table, the changed `appsSetNothing`, the `appsUsage` `show` line and `appsSetPolicyUsage`; the README entry. Count each string's occurrences at the base commit first (memory: shared strings need their own review).
- [ ] **Step 2: Run the copy-review skill** with that list; wait for Paul's edits.
- [ ] **Step 3: Apply the edits verbatim**, rerun `go test . -run 'TestApprovedCopy|TestAppsSet|TestAppsShow|TestChangeAppPolicy'`, `go test ./internal/egressaddr`, `go test ./internal/console -run 'TestPolicy|TestReleasePolicyWriter|TestCreateIsRefusedWhileAPredecessorsPolicyLingers'`.
- [ ] **Step 4: Add the approved-copy test** pinning the reviewed strings; run it.
- [ ] **Step 5: Commit** `instance policy: approved copy and rollout note`.

---

## Self-review

- **Spec coverage (plan 1's share):** §3 signed record (domain, revision one above the current, 72 h lifetime, re-sign on the door keys' loop, the agent verifying before converging) → Tasks 3, 7, 9, 10; sidecar members get no policy (§4.3 rev 8) → Task 7; no below-tier warning (§5.2 rev 8) → Task 12 says so. §3 object, CAS, `CreatedAt` binding, `app_id` stamp under claims, purge sweep before the marker, create-time clear, tidy removal (done at the next operator write instead of at instance delete, so no member door writes the object), precondition (recorded above, Task 6) → Tasks 3, 6, 9, 10, 11. §4.1 address rules → Task 1. §4.3 before-claims delivery and Transport → Tasks 5, 7. §5.1 names → Task 2. §5.2 resolution of the configured part → Tasks 3, 7. §6 door, roles, mandatory audit → Task 9. §2 CLI goals → Task 12. §7 rollout note → Task 15. "Nothing set" → Task 13. Not here by design: §4.2 checks (plan 2, stub in Task 9), root's reads and writes, read-back and display columns (plans 2, 3), §5.3-5.6 (plan 3).
- **Names:** the brief's pinned names (rev 8: `Get`, `PutIfMatch` and `Policy` changed for the signature, and the brief was updated with them) are used unchanged; additions are listed under "Interfaces produced". `apppolicy.Prefix`/`Key` are defined through `release` (cycle), with the same values.
- **Decisions the spec did not pin:** see the report that accompanies this plan.
- **Spec rev 9 re-check** (run after the dispositions below). Coverage: ruling 10's writer lease → Task 8 (mechanism, refusal naming the holder), Tasks 9 and 10 (no signing without it; a new holding builds on the bucket); ruling 11 and §3a → Task 3 (`ChangeScope` row and its table test), Task 7 (gated reads, backstop, budget test), Task 10 (no steady-state listing, budget test); ruling 9 → Boundary verification and Task 11 (no box reads `app_id`; root reads no policy). The policy itself stays signed and expiring, and the agent still verifies before converging (§3, still needed pre-claim). Names: `AppPolicyRecordContext` now returns `AppPolicyRow` everywhere it is used (Tasks 9, 10); `AdoptAppPolicyContext`, `SyncedAppPolicyContext`, `AppPolicyRowsContext`, `policyBase`, `policyWriter`, `policyHeld`, `ReleasePolicyWriter`, `PolicyLeaser`, `PolicyCache`, `apppolicy.ListETags` are defined once and used with the same signatures in Tasks 3, 7, 8, 9, 10, the "Interfaces produced" list and the brief; `apppolicy.Present` is now used only by Task 10's once-per-holding listing; the per-pass `Present` read in Task 7 is gone. Proportion: the plan grew by one task and two test files; no step carries a body the signature and tests already decide. Placeholders: none.
- **Astra plan R3 re-check** (run after the R3 dispositions). Spec coverage: §3 "before the name is usable" → Task 11 (create refused in every mode); §3a's box budget now holds for fleet-door boxes too → Tasks 5 and 7 (the door's ETag listing, the fleet-door witness); ruling 10's one writer now holds through a lapse mid-write → Tasks 8 to 10 (`policyAttempt`). Names: `policyAttempt`, `policyAttemptWindow`, `policyLeaseLostMsg`, `PolicyLease`'s `Lost`/`SafeUntil`, `policyHolding.lease`, `policyAfterBase`, `storeETagsPath`, `serveETagListing`, `aclETagListScope`, `fleetapi`'s `ListETags`, `listSnap`, `claimPolicyClearFailed`, `clearAppPolicy`, `errAppPolicyClear`, `appCreatePolicyClearMsg`/`Flash` are each defined once and used the same way in Tasks 5, 7, 8, 9, 10, 11, 15, "Interfaces produced" and the brief. Plans 2 and 3 consume none of the changed names (plan 2 uses `policyHeld` and Task 8's fake leaser, both unchanged in use). Copy: three new strings, listed in Task 15. Placeholders: none. Proportion: five tests and two rule paragraphs added; no bodies.
- **Astra plan R4 re-check** (run after the R4 dispositions). Spec coverage: §3 "before the name is usable" now holds against a concurrent create and grant → Task 11 (the clear inside `policyLock` and a live writer holding, with the recheck); §3's 72 h lifetime now holds for a first publication whose marker failed → Tasks 9 and 10 (`pending`); ruling 10's witnesses now reach their race → Task 10 (`policyWitnessTTL`). Names: `pending`/`AppPolicyRow.Pending`, `claimPolicyWriterRefused`, `policyWriterRefused`, `policyWitnessTTL`, `policyLapseDeadline` are each defined once and used the same way in Tasks 9, 10 and 11; `AppPolicyRowsContext`'s signature is unchanged (the brief's pin holds; plan 2's report now also sees pending rows, which is the safe side). Copy: no new strings; Task 8's lease refusals now also reach the create doors, noted in Task 15. Placeholders: none. Proportion: three tests (one extended), one column, two rule paragraphs; no bodies.
- **Astra plan R1 re-check:** the self-review was run again after the dispositions below. Spec coverage is unchanged (the table now records content as the door keys' database does, spec §3's precedent; the expiry column carries §3's lifetime to the box before claims). Names: `GetForUpdate` gains the bytes, `OpenKey`, `PutWire`, `AppPolicyRecordContext`, `RecordAppPolicyContext`, `ResignAppPolicyContext` and `Route.PolicyExpiresAt` are used the same way in Tasks 3, 4, 7, 9 and 10 and in the brief; `RaiseAppPolicyRevisionContext` and `AppPolicyRevisionContext` are gone everywhere. Copy: one new door message (the 502), and the `app-policy-not-applied` row is gone.

## Review dispositions (Astra plan R1)

| Finding | What changed |
|---|---|
| R1-1 (P1) lost counter write resurrects a revoke | Task 9: `app_policy_revisions` now records the signed bytes with the revision, in one transaction (`RecordAppPolicyContext`), **before** the bucket write; the door builds on the recorded content whenever an object exists; a revision is never recorded twice. Task 10: the pass signs only the recorded content (never the bucket's), adopts only a higher verified bucket revision, and so finishes an interrupted publication at start and every 12 h. A publication failure is now a 502 "recorded but not yet published" (the door keys' precedent). Tests: `TestPolicyRevokeSurvivesALostWriteAndAReplay`, `TestAppPolicyRevisionsAreNeverReused`, `TestResignPublishesOnlyTheRecordedContent`, `TestResignFinishesAnInterruptedPublication`. |
| R1-2 (P1) predecessor's policy rebound to the new app | Task 9 step 7: under claims a base whose `AppID` is not `ClaimAppID` is replaced by `{V:1}` before the change, keeping the ETag and the revision floor; the GET shows the same. Test: `TestPolicyPutStartsEmptyOverAnotherIncarnationsPolicy` (failed create-time clear, then a size-only edit). |
| R1-3 (P1) pre-claim allow outlives its expiry | Task 4: `routes.policy_expires_at` (`Route.PolicyExpiresAt`, `SetPolicy`'s fourth argument; brief updated). Task 7: converged as `SignedAt + Lifetime`; a transient pass clears a row whose recorded expiry has passed. Plan 2 Task 5 closes the allow in root on the same column. Test: `TestReconcilePolicyReadFailures` (an outage past the lifetime). |
| R1-4 (P1) unclassified table blocks gated startup | Task 9: `app_policy_revisions` classified in `claimSQLTables` as app-scoped, writes as `claimRaw*` methods behind `withAutoAppSQL` adapters, `TestClaimSQLTableCensus` lists it. Test: `TestOpenGatedClassifiesAppPolicyRevisions`. |
| R1-10 (P1) size-table initialization cycle | Task 2: every row of `Sizes` is a literal; the test, not the initializer, ties `standard`/`large` to today's tiers. Test: `TestSizesTableIsLiteral`. |

## Review dispositions (Astra plan R2 + spec rev 9)

| Finding or ruling | What changed |
|---|---|
| R2-1 (P1, plan 2) unsigned admission resets root's revision floor | Superseded by ruling 9: root reads no policy under claims in this build, so there is no floor and no admission binding. Plan 1 keeps the console's `app_id` stamp (cheap; the door's R1-2 rule uses it) and no box reads it. Boundary verification and Task 11 say so. |
| R2-2 (P1) two consoles sign different content at one revision | Replaced by ruling 10's fix. Task 8: one writer per bucket on the platform's lease, `internal/lease` at `control/app-policy-lease/lock.json`, TTL `lease.LeaseTTL` (15 min), renewed every 5 min, released on SIGTERM; a second console refuses (503 naming the lock's owner and expiry). Tasks 9 and 10: nothing is signed without it; a new holding builds on the bucket's verified record unless the bucket still holds this console's last publication (`synced_etag`), so a restarted console still finishes an interrupted publication. Tests: `TestPolicyWriterLeaseIsOneConsolePerBucket` (two console databases, one S3-compatible store, lapse and takeover), `TestPolicyBaseRebasesOnANewHolding`, `TestPolicyDoorRefusesWhileAnotherConsoleHoldsTheLease`. |
| R2-3 (P1, plan 2) a restart keeps a claim-mode allow past expiry | Superseded by ruling 9 (no claim-mode allow exists). The pre-claim expiry stays on the registry column (Task 4, Task 7). |
| Ruling 11, spec §3a | Task 3: `ChangeScope` maps the policy key to `apps/<sqid>/<app>` (table rows and a bump test). Task 7: the agent's per-pass LIST and GETs are gone; reads happen on that app's generation move, a failed read's retry, or the backstop (one `ListETags`, GET only changed ETags). Task 10: the re-sign visits the table's rows and lists only once per holding. Budget tests: `TestPolicyReadsKeepTheRequestBudget` (box: at most 48 LISTs and 0 GETs a day with nothing written), `TestPolicyResignKeepsTheRequestBudget` (console: 0 LISTs and 2 GETs per live policy a day). |
| Console invariant (main 521c6ee) | Task 9: the PUT's fixture in `TestClaimConsoleMutationInvariant` injects a fake leaser on its own server, so it stays parallel; the serial alternative (`claimSerialDoors` plus `claimMustRunAlone`) is spelled out. Task 10's worker fixture does the same. |
| Census (#369) | Task 14 is the approval flow: `make census-card`, a CLAIMS file, `make census-propose`, the card to Paul; the chain manifest loads it after `ci-speed-activator` and `securelisten-337`. |

## Review dispositions (Astra plan R3)

All four findings' citations were checked and hold (`lease.go:234-251`, `storedoor.go:159`, spec §3 "The policy dies with its app"; the door has `/store/list` and `/store/dirs` only, with no ETag or `ListMod` listing).

| Finding | What changed |
|---|---|
| R3-1 (P1) an in-flight writer overwrites a revoke after losing its lease | Task 8: `PolicyLease` gains `Lost` and `SafeUntil` (`*lease.Held` has both); `policyHolding` carries its lease; `policyAttempt(ctx, h)` refuses (503 `policyLeaseLostMsg`) unless `h` is still the current holding, live, and at least `policyAttemptWindow` (10 s) inside `SafeUntil`, and returns a context that ends at that deadline or on `Lost`. Task 9 step 11: checked before the audit, before signing and before every publication attempt including CAS retries; a CAS retry that finds another writer's record at `next` or above stops instead of overwriting. Task 10: the pass is bound to one holding, checked before each signing and each single `PutWire`; a loss stops the pass. Tests: `TestPolicyAttemptBindsToTheSameLiveHolding`, `TestPolicyPublishRechecksTheHoldingOnEveryAttempt`, `TestResignStopsWhenTheHoldingIsLost`, and the two-console witness `TestALapsedWriterCannotOverwriteTheNextWritersRevoke` (A paused by `policyAfterBase` after reading the allow, its lease lapses, B revokes, A resumes: B's bytes stand; the same for a paused re-sign). |
| R3-2 (P1) a newly hosted app misses an already-written policy until the backstop | Task 7: the backstop takes `listSnap = watch.Observed()` before its listing; a new app reuses the listing's absence only if its scope's generation still equals `listSnap`'s, else one `Get` on first encounter (always on a fleet or disarmed box). The budget test's "new app" lines now say which case is free. Test: `TestAPolicyWrittenBeforeItsAppEntersScopeIsReadOnFirstEncounter` (empty listing, then policy and record for an app not yet in scope, then the first pass that hosts it reads the policy). |
| R3-3 (P1) failed create-time cleanup lets a recreated app inherit its predecessor's size | Task 11: `createClaimAppRow` clears the key before inserting the row in every mode; under claims it does so in the enrollment context, which `mutationAppID` already resolves before the row exists. A failure inserts nothing and answers `claimPolicyClearFailed` (503 `appCreatePolicyClearMsg`, browser flash `appCreatePolicyClearFlash`, both in Task 15); a retry re-runs the clear. Task 9's `TestPolicyPutStartsEmptyOverAnotherIncarnationsPolicy` now gets its lingering object from an older console's create, since a failed clear no longer lets the create stand. Test: `TestCreateIsRefusedWhileAPredecessorsPolicyLingers` (both modes: failed clear, refused create, no instance, no row; then a clean create and provision at the build's size with no allow). |
| R3-4 (P2) fleet-door reads exceed the request budget | Task 5: the store door gains `GET /store/etags`, read-only and policy-only, mapping `control/app-policy/` to the box's own `control/app-policy/<sqid>/` and re-checking each key with `appPolicyRead`; `fleetapi` implements `release.ETagLister` over it (404 → `release.ErrRefused`). Task 7: fleet boxes list like every other box; a refused listing (an older edge) marks the apps unreadable and completes the backstop; the one-`Get`-per-app fallback is left for stores with no `ETagLister` (no production store). Tests: `TestStoreDoorListsOnlyItsOwnPolicyETags`, `TestPolicyETagsThroughTheDoor`, `TestARefusedListingIsUnreadableAndWaitsForTheNextBackstop`, and `TestFleetBoxPolicyReadsKeepTheRequestBudget`, counted at the backing store behind the real door: at most 48 LISTs and 0 GETs on a quiet day, 2 GETs per live policy on a day with two re-signs (§3a unchanged). |

## Review dispositions (Astra plan R4)

All three findings' citations were checked against the code and hold: `server.go:4253` (`HasAppIn`) runs before the `beforeClaimInsert` seam (`server.go:4338`) and `createClaimAppRow` (`claim_app_enroll.go:16-44`), with no recheck before the clear; `regionclaim_test.go:187` is that seam's lost-race test; `internal/lease/health.go:28-33,53` gives a 3 s TTL a 0.3 s margin, so `SafeUntil` is 2.7 s ahead, below `policyAttemptWindow`.

| Finding | What changed |
|---|---|
| R4-1 (P1) a losing create deletes the winner's policy | Task 11: `createClaimAppRow` takes `policyLock` first and holds it through the clear and the insert, takes the writer holding lazily (`policyWriter`; a refusal answers the create with Task 8's lease refusal, outcome `claimPolicyWriterRefused`), rechecks `HasAppIn` inside the lock (a row → `claimTaken`, nothing deleted), and clears under `policyAttempt`. Fixtures with a bucket get Task 8's fake leaser. Tests: `TestClaimLostAfterResolutionWritesNothing` extended (A pauses after its check, B creates and an operator grants, A resumes: 409, B's bytes stand), `TestCreateIsRefusedWhileAnotherConsoleIsThePolicyWriter`. |
| R4-2 (P1) a first publication whose marker failed leaves re-signing | Task 9: `app_policy_revisions.pending` (`AppPolicyRow.Pending`), set by every record and re-sign, cleared only by a confirmed publication, an adoption or a read that found the object absent; `AppPolicyRowsContext` lists synced or pending rows. Task 10: candidates are those rows on every pass; absence clears `pending`. Tests: `TestResignPicksUpAFirstPublicationWhoseSyncMarkFailed`, the pending lines in `TestAppPolicyRevisionsAreNeverReused`. |
| R4-3 (P2) the real lease witnesses refuse their first write | Task 10: `policyWitnessTTL = 30 s` (`SafeUntil` 15 to 25 s ahead, always above the 10 s window) with a guard line that fails at a TTL that cannot admit an attempt, and `policyLapseDeadline = 45 s`; production `policyAttempt` checks unchanged; the weights refresh is now required. Tests: `TestPolicyWriterLeaseIsOneConsolePerBucket`, `TestALapsedWriterCannotOverwriteTheNextWritersRevoke` (their first 200 fails at 3 s). |

## Review dispositions (Astra plan R5)

| Finding | Change |
|---|---|
| R5-1 create blocked by the region-host `s3:DeleteObject` Deny | Task 11: `clearAppPolicy` GETs first and sends no delete for an absent key; a present key that cannot be deleted refuses the create, naming it; purge treats a denied policy delete as logged best-effort. Tests: `TestCreateWithNoPolicySendsNoDelete`, `TestCreateRefusedWhenAPredecessorPolicyCannotBeDeleted`, `TestPurgeContinuesWhenThePolicyDeleteIsDenied`. The Deny itself is an infra matter (it also caused the lease-release outage) left to its own thread. |

## Review dispositions (Astra plan R6)

| Finding | Change |
|---|---|
| R6-2 best-effort purge delete loses the retry | Task 11: purge GETs first; absent sends no delete; a present policy that cannot be deleted fails the purge and keeps the marker, so it retries. Tests `TestPurgeKeepsTheMarkerWhenThePolicyDeleteIsDenied`, `TestPurgeOfAnAppWithNoPolicySendsNoPolicyDelete` (replaces R5's best-effort test). |
| R6-3 the create helper broke Task 6's source test | Task 11: the helper reads through `apppolicy.Key`. |

## Review dispositions (Astra plan R7)

| Finding | Change |
|---|---|
| R7-1 the change-index store test would make `release` import `apppolicy` | Task 3: the test moves to `internal/apppolicy/changeindex_test.go`; the release run commands drop it (the `apppolicy -run .` run covers it). |
| R7-2 `claimUnitTemplate` does not exist | Task 1: the fence test names `claimBoundTemplate` (`internal/host/claimunit_template.go:3`). |

## Review dispositions (Astra plan R8)

| Finding | Change |
|---|---|
| R8-3 (P2) closing the database cannot test mandatory-audit failure | Verified: `apiSystemRoller` reads the role from the store first (`apisystemupdate.go:149`) and `AccountBySqid` reads the same database (`store.go:1063`), so a closed handle refuses before the audit. The audit row is an `INSERT INTO audit` (`claimRawRecordActivity`, `store.go:2589`); the store has no fault seam for it. Task 9: `TestPolicyPutRefusesWhenTheAuditFails` fails only that insertion with an aborting trigger on `audit` scoped to `action = 'app-policy'`, and asserts the new `policyAuditFailedMsg`, the unchanged object and ETag, the unchanged recorded revision and serial. Step 11 names the message; it joins Task 9's door messages for Task 15's copy review. |
