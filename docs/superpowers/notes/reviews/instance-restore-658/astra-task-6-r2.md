# Task 6 review, round 2

Reviewed `b908ffb9..e2a33b0a1077021740466735c2c5e1d6054a3735`, limited to the two round-one findings and new breakage in that fix diff. Applied the plan's admission table and Task 6 interfaces, including the controller's ruling at `progress.md:72` that restore admission runs before the deciding proof. Round 1 found one P1 and one P2; this round resolves both. No new P1, P2 or P3 findings. Stop review here under the repository's first-round-with-no-P1 rule.

## P1: ownership before disclosure — RESOLVED

**Fault family:** Ownership-before-disclosure / restore refusal precedence.

The early proof now runs at `internal/console/apiinstances.go:1718`, immediately after host validation and the placement read. It precedes demo reservation (`:1732`), temporary-app policy (`:1739`), sibling-apex lookup (`:1777`), both holder reads (`:1822`), their responses (`:1826`, `:1837`), and demo-fleet policy (`:1859`). `restoreProof` returns S1 for a foreign mark or slot before reading pending work, the live record or eligibility (`internal/console/restore_proof.go:152–170`). The moved checks remain present after that proof.

Every refusal reachable from `handleAPIInstanceCreate` before this early proof is listed below. This includes refusals inside its helper calls, but not middleware that runs before the handler.

| Check | Possible refusal | Identity disclosed |
|---|---|---|
| `instanceGate`: principal/account resolution (`apicli.go:228–295`) | 404 for absent/unsupported principal, invalid service binding, wrong account or no matching membership; 500 loading memberships; 409 ambiguous account | The ambiguity response lists only accounts returned by `AccountsFor` for this caller. It can name the caller's other accounts, but does not identify the requested hostname's owner. Other responses are generic. |
| `instanceGate`: app binding/existence (`apicli.go:81–95`) | 404 for wrong app binding, missing app or lookup failure | No owner identity. |
| `instanceGate`: demo mutation policy (`demo_domains.go:20–30`, `demo_claim_target.go:269–286`) | 503 for an unreadable demo-claim/app state; 409 for a pending claim or demo app | Constant messages concerning the already-authorized target app; no other owner identity. |
| `instanceGate`: rate limit/deployment readiness (`apiinstances.go:128–136`) | 429 rate limit; 503 no deployment bucket | No owner identity. |
| Service control-plane guard (`apiinstances.go:1550`, `controlplane.go:110–125`) | 503 unreadable app flags; 403 service cannot create the control plane's records | May name the authorized target app, never the hostname's holder. |
| `doorLifetime` (`apiinstances.go:1556`, `lifetimes.go:300–308`) | 502 unreadable app lifetime | Generic; no owner identity. |
| Manifest read (`apiinstances.go:1568`, `:155–169`) | 409 instances not enabled; 502 unreadable settings | The 409 names only the authorized account/app and its manifest key. |
| JSON decoding (`apiinstances.go:1633`, `authcli.go:1313–1336`) | 415 content type; 413 size; 400 malformed body | No owner identity. Strict unknown-field handling is not enabled here. |
| Activity message (`apiinstances.go:1636`, `activity.go:39–42`) | 400 invalid message | Constant request-validation text. |
| Team request shape (`apiinstances.go:1644–1654`) | 400 seed/import; replica role/placements; non-socket kind or addrs | Each answer depends only on the submitted shape, with no owner identity. |
| Seed request shape (`apiinstances.go:1658–1665`) | 400 simultaneous from/import; 400 non-ordinary seeded shape | Constant request-validation text. |
| Host validation (`apiinstances.go:1673–1676`) | 400 invalid host | Names the authorized app's manifest domain, not a discovered holder. |
| Placement read (`apiinstances.go:1684–1694`, called at `:1711`) | 502 opening the registry or reading placement | Both return the same generic placement message. `appPlacement` reads this account/app's placement and filters its route fallback accordingly (`fleets.go:723–737`). |

The live-edge prefetch at `apiinstances.go:1567` sends no refusal (`reqmemo.go:258–276`). There is no remaining pre-proof response that discovers and names another hostname owner's account or app. The post-proof legacy-unit R2 guard remains after ownership (`apiinstances.go:1725`), consistent with the controller's earlier ruling.

**Regression coverage and the foreign-account live-record concern:** `TestRestoreForeignOwnerSeesS1BeforeHolders` covers both foreign-account and foreign-app remaining routes, a foreign app with the owner's live sibling record, and a foreign account with the owner's live record plus its route (`restore_door_test.go:823–830`). Each fixture first requires an ordinary-create holder refusal, then compares the restore's status and complete response body to S1, and checks the allocation count (`:837–847`).

The implementer's concern about representing a foreign-account live record is valid. `hostHolder` searches sibling records only within the requesting account (`apex.go:132–178`); a different account's live record is not one of those siblings. Its registry route is the disclosure path: the global route lookup returns both the foreign account and app (`apex.go:117–126`). The live-record-plus-route case exercises that path, while the same-account/different-app case exercises the sibling-record disclosure without a route. These tests cover the disclosure that matters. They do not separately exercise an alias claim or every sibling-apex refusal; the proof's position before those reads establishes their ordering by inspection.

## P2: admission before the deciding proof — RESOLVED

**Fault family:** Single deciding admission boundary / restore refusal precedence.

For a restore of a data kind, `gateDataCreate` now runs under the existing hold at `lifetimes_create.go:109–112`, before `restoreProof` at `:117`. The mark block calls it only for ordinary creates (`:166–171`). The deciding proof remains outside the data-kind condition, so static/service inputs cannot bypass it. S5, target S4 and coverage S4 remain in the gate in their original order (`hostsused.go:322–329`). This implements the controller's P2 ruling exactly.

`TestRestoreAdmissionBeforeDecidingCall` checks an unexamined home target, then combines that target with staging introduced after the early proof (`restore_door_test.go:866–887`). The second case discriminates the order: coverage S4 must precede the deciding proof's R6. The incomplete-history case reaches R2 (`:889–899`); invalidation retains S5 (`:901–912`). Each checks no record and no new allocation. The invalidation case may be refused by the earlier door gate at `apiinstances.go:2306`, so it is a fail-closed witness, not independent proof of core ordering. The absence of a second gate call after the deciding proof is established directly by the `!restoring` condition.

## Fix-diff checks and census

- Ordinary creates retain the same order and response text. Defining `readPlacement` performs no read; for `restore == nil`, its only invocation is at the original position after the claim check (`apiinstances.go:1856`). The closure preserves both original calls, log messages and 502 responses. In the core, the added early admission branch is restore-only; ordinary admission remains after planning and before marking. The other response-producing code is unchanged in this diff. The focused ordinary-create witnesses passed; this is not a claim to have exhaustively exercised every ordinary-create response.
- No existing validation was removed or bypassed by this fix. After the early proof admits a restore, the demo, temporary-app, sibling, holder, claim and demo-fleet checks still run. Region normalization, replica checks, the manifest allow-list and placement checks remain at `apiinstances.go:1894`, `:1966`, `:1984`, `:2014` and `:2071`; later shape, authorization, admission and core checks are unchanged. The app-default-region and leftover-rail exceptions predate this fix and remain as specified by Task 6.
- **Census classification approved:** `Server.createRecordWithLifetimeLocked` remains `key-site / key:RecordKey`. Moving a read-only admission check adds no record-write site. Its direct key construction remains at `lifetimes_create.go:159`, and allocation publication still reaches the existing `WriteRecord` in `allocRecordLocked` at `:489`. Approve the replacement at `internal/provision/instance_restore_658_census_test.go:35`, fingerprint `e338351f788f6cded8733a1abaa02e1c87befcd04e54594d62f4e2f22a4928dc`. The census test passed.

## Verification

Ran one niced `go test` invocation over `./internal/console` and `./internal/provision`, with an anchored expression selecting all 20 tests declared in `restore_door_test.go`, all 10 tests declared in `restore_proof_test.go` (including `TestRestoreCopyApproved`), and `TestPlan9B8RecordWriteCensus`, with `-count=1`. Console passed in 90.230s; provision passed in 0.780s. GOCACHE was left at its default; the existing disk-backed TMPDIR was retained. `git diff b908ffb9..e2a33b0a --check` passed. No full suite, mutation run or production operation was performed.

## Out of scope

The request-shape and authorized-app preconditions listed above already preceded the proof before this fix. They can return answers other than S1 for malformed or unauthorized requests; they do not expose another hostname holder. This scoped review does not reopen those existing preconditions or certify the entire branch's deciding-proof-to-mark interval beyond the reported `gateDataCreate` defect.

READY
