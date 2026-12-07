# PQ secrets envelope, slice 1a: readers, status and inert code — Implementation Plan

**Status:** APPROVED by Paul, 2026-12-06 ("fix and approve" after Astra round 3), revision 4, no fourth review round.

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Ship, in release R, everything of spec slice 1 that changes nothing a tenant sees except a new operator command, `carlos secrets status` (direct mode, config only): the `CSB3` codec, `CSB3` readers on every box opener, the console's pre-activation write rule, `CME2`, and the 1 MiB config write cap.

**Architecture:** A new standard-library-only leaf package, `internal/secretseal`, holds the `CSB3` codec (HPKE MLKEM1024-P384). `internal/appconfig` gains a `Keys` value (P-256 key plus optional KEM key) that only `LoadKeys` can build, and exactly one production opener, `OpenKeys`, which dispatches by version. Every box opener takes `Keys` instead of `*ecdh.PrivateKey`, so the compiler finds every site, and a guard holds the one-place rule. Nothing in this plan writes `CSB3`: the console refuses it for every placement and every writer, and box-local writers stay `CSB2` until slice 1b.

**Tech Stack:** Go 1.26 (`crypto/hpke`, `testing/cryptotest`), `golang.org/x/tools/go/packages` (guards), existing `internal/appconfig`, `internal/hostfiles`, `internal/moves/archive`, `internal/console`, the `clireg` CLI tree, amadan `.amadan/ci.d` steps.

**Spec:** `docs/superpowers/specs/2026-12-06-pq-secrets-envelope-design.md` (revision 5, merged b8b538a). Read decisions 1-5, 8, 12-15 and §5 slice 1 before starting.

## Revision 4

Round 3 (Astra, on `80e216b09`, `CODEX-FINDINGS-pq-secrets-slice1a-R3.md`): NOT READY, 3 P1, 4 P2 and 1 P3. I checked every citation against the code and all of them hold. **Paul's ruling, 2026-12-06: "fix and approve".** Every fix is applied as Astra specifies, there is no fourth review round, and the plan is approved at this revision.

| Finding | Disposition |
|---|---|
| R3 P1-1 a reader can rebuild `Keys` without the KEM key; `OpenSuite` unrestricted | **Accepted.** `TestBoxOpenersUseLoadedKeys` enforces construction in one place, on the pattern of `sealkey_guard_test.go:250`'s `Sealer` checks. A populated `Keys` literal or a write to a `Keys` field is allowed only in `LoadKeys`; reads only in `LoadKeys`, `Keys`' own methods and `OpenKeys`; and `Keys` has no exported field. Production references to `secretseal.OpenSuite` are allowed only in the CSB3 opener (`secretseal.Open`) and the CME2 opener (`maintenance.Open`, row added in Task 9). There is a negative fixture for each (Task 6). |
| R3 P1-2 the migration success case still holds `PQ_TOKEN` | **Accepted.** The fixture is sealed for `release.OpsAccount`/`demo` and asserts the sorted `default config (PQ_TOKEN STRIPE_KEY)`. The zero-write assertion stays before cleanup, and both names are unset before the success case (Task 3). |
| R3 P1-3 the unpadded-base64 refusal equals the valid CME2 fixture | **Accepted.** The missing-padding case gets its own envelope whose canonical encoding ends in `=`. The test asserts that precondition, then strips the padding (Task 9). |
| R3 P2-1 the fleet row overstates registration | **Accepted.** The human label is "matches a fingerprint in fleet registration history", and a test pins it. `NotMeasured`, and so the JSON, names fleet placement (Task 4). |
| R3 P2-2 the CSB3 delivery tests skip the relay receipt | **Accepted.** The relay fixtures get a CSB3-sealed `CARLOS_RELAY`, and the tests assert `RelaySuffixes` on both the unit path (`configack_test.go:58`) and the exec path (`syncexec_test.go:2399`) (Task 5). |
| R3 P2-3 the fork refusal can echo an invalid var name | **Accepted.** The fork is refused; the response prints only names passing `ValidVarName`, with fixed text for any others. The test checks the response and that the destination is absent (Task 7). |
| R3 P2-4 the census claim omits two reads; fleet read failures dropped | **Accepted.** The claims name the fleet owner records (`accounts/*/fleets/*.json`) and the console record at `moves.ConsoleKey`. `FleetKeyFPs` read failures are carried into `Report.NotRead`. A CLI fixture with one unreadable fleet record checks both renderers (Tasks 4, 11). |
| R3 P3 three unrelated test files in Task 5's list | **Accepted.** `internal/release/materializeheld_test.go` and `internal/lease/{readlock,pinnedfork}_test.go` are removed from the list and from the compile command. |

## Revision 3

Round 2 (Astra, on `c14ceeeaf`, `CODEX-FINDINGS-pq-secrets-slice1a-R2.md`): NOT READY, 7 P1, 5 P2 and 1 P3. I checked every citation against the code and all of them hold. Two fault families recurred from round 1: the opener guard (R1 P1-4 → R2 P1-1) and inventory coverage (R1 P1-8 → R2 P1-3 to P1-5). **Stopping rule 2 applied. Paul's ruling, 2026-12-06: "Cut + one-place rule."**

- **Cut:** escrow leaves `carlos secrets status` in 1a. Status counts config only (default bundles, environments, instance overlays). Escrow counting moves to slice 1b, beside escrow conversion. What status does not measure is a field of `Report`, `NotMeasured`, which both the human and JSON renderers print.
- **One-place rule:** production code has exactly one opener, `appconfig.OpenKeys`, which takes the loaded `Keys` and dispatches. The P-256-only `appconfig.Open` leaves production code. The guard allows no other production reference to the per-version openers (`appconfig`'s internal `openP256` and `secretseal.Open`), inside `appconfig` included, and a negative fixture inside `appconfig` proves it.

| Finding | Disposition |
|---|---|
| R2 P1-1 the guard exempts `appconfig`'s own production callers | **Accepted by the one-place rule.** Task 6 removes `Open` from production; external tests use `appconfigtest.Open`, in-package tests a `_test.go` helper. `TestBoxOpenersUseLoadedKeys` allows `openP256` and `secretseal.Open` only inside `OpenKeys`, wherever they are referenced, with in-package and function-value fixtures. |
| R2 P1-2 the test migration creates an import cycle and misses callers | **Accepted.** `package appconfig` tests use an in-package `_test.go` helper, `testKeys`, over `LoadKeys`; `appconfigtest` is only for external packages. Task 5 migrates `internal/activator/inputs_test.go:98` and `internal/console/apisubmission_test.go:219`; Task 6 migrates `internal/console/fleetsecretskey_test.go:455` and every external `appconfig.Open` test call (18 files). Each task compiles the affected test packages with `-run '^$'`. |
| R2 P1-3 JSON lacks coverage; `found` checked before `err` | **Escrow half accepted by cut.** The rest is accepted: `Report.NotMeasured` is printed by both renderers, and `TestSecretsStatusJSONNotMeasured` checks it. |
| R2 P1-4 the escrow opener's type; `ConfigFromEnv` bypasses `getenv` | **Accepted by cut** (no escrow in 1a status). |
| R2 P1-5 the record enumerator fetches before validation | **Accepted by cut** (status reads no provision records in 1a). |
| R2 P1-6 parity status, the golden skip entry, parent help | **Accepted.** The parity row status is `operator`. `testdata/clireg-golden.jsonl` gains `secrets status \| skipped`, and its six `secrets \| …` parent cases (:835-840) take the new usage line. `TestCLIGolden` runs in Task 4. |
| R2 P1-7 `TestAgentWiresTheHAWake` pins the old assignment | **Accepted.** Task 6 updates the string at `internal/host/hawake_wiring_test.go:116` to the new `EscrowKeys` assignment, keeps the order check, and runs the test. |
| R2 P2-1 `ListEnvironments` loses the `.json` suffix | **Accepted.** Status lists the environments prefix itself and requires the exact `.json` suffix on the raw key before trimming. A sibling without it is reported once. |
| R2 P2-2 a fingerprint set cannot count fleets | **Accepted.** The fleet count is dropped. The row is "matches a fleet key in registration history" (holder `fleet-history`). |
| R2 P2-3 stored var names reach the terminal unchecked | **Accepted.** `ValidVarName` runs before any `VarRef` is built. A bad name still counts toward its format and is reported with fixed text, never echoed. |
| R2 P2-4 two more CME1 passages in `proposal.json` | **Accepted.** `:223` (binding `Version1` → `Version2`) and `:232` (`CME1 success` → `CME2 success`) join the three earlier edits. |
| R2 P2-5 no `CSB3` witness for accounts migrate | **Accepted.** Task 3 adds a real `CSB3` var to `TestMigrateRefusesBoundSecretsBeforeAnyWrite` (accounts_sealed_test.go:77) and asserts it is named before any write. |
| R2 P3 Task 7's commit subject is 86 characters | **Accepted.** It is now `console: refuse CSB3 config writes and forks before activation` (62). Every commit subject in this plan is under 80 characters. |

## Revision 2

Round 1 (Astra, on `a5b69f5db`, `CODEX-FINDINGS-pq-secrets-slice1a-R1.md`): NOT READY, 10 P1 and 7 P2. Every citation held. The coordinator cut: status direct mode only, `directSealRefusal` untouched, escrow coverage reported (now cut entirely, revision 3), no KEM key on boxes in 1a, structural counts. The other findings were fixed.

| Finding | Disposition |
|---|---|
| P1-1 `FleetKeyFPs` refactor drops write refusals | Accepted by cut. `directSealRefusal` is untouched; status reads fleet records through its own read-only helper; runs include `TestDirectSecretsSet`. |
| P1-2 environment fork copies `CSB3` | Accepted. The fork refuses a retained `CSB3` before the destination exists (Task 7). |
| P1-3 a missing key reaches `priv.ECDH` | Accepted. Dispatch by version, check that version's key, compare a non-empty claim, open (Task 3). |
| P1-4 guard contradiction and call-only scan | Accepted. Resolved-use guard; strengthened to the one-place rule in revision 3. |
| P1-5 intermediate builds and `== nil` gates | Accepted. Callbacks migrate with their signatures; `.P256() == nil` gates; every task builds. |
| P1-6, P1-7 console route inventories and transport limits | Accepted by cut. No console route in 1a. |
| P1-8 escrow without a provision record | Accepted by cut; escrow leaves 1a status entirely in revision 3. |
| P1-9 `TestWriteConfigNeverEchoesContent` | Accepted. A real `CSB3` write joins its outcome table (Task 7). |
| P1-10 KEM seed reaches `carlos-mailer` | Accepted by cut. No KEM key on any box in 1a; verification is process-local. |
| P2-1 structural counts | Accepted. `ClassifyEnvelope` (Task 3). |
| P2-2 claims are not placement; unvalidated `sealed_to` | Accepted. Claim rows only; claims validated before display. |
| P2-3 shapes before reads | Accepted, completed in revision 3 (P2-1, P2-3 above). |
| P2-4 one output dispatcher, error-returning store | Accepted (Task 4). |
| P2-5 immutable opening fixtures | Accepted (Tasks 1, 9). |
| P2-6 the maintenance protocol contract | Accepted, completed in revision 3 (P2-4 above). |
| P2-7 per-task review | Accepted. The list names Tasks 1, 3, 5, 6, 7 and 9. |

## Global Constraints

- Suite, exactly: KEM MLKEM1024-P384 (`0x0051`), KDF HKDF-SHA384 (`0x0002`), AEAD AES-256-GCM (`0x0002`), base mode. Public key 1665 bytes, encapsulated key 1665 bytes, private key a 32-byte seed. Described as "CNSA-grade components", never "CNSA 2.0 compliant".
- Wire: `base64(StdEncoding)("CSB3" || enc(1665) || ciphertext)`; one suite per version; no suite id on the wire.
- `Open` dispatches on the exact prefix. A recognised prefix that fails its length check or AEAD is terminal and is never retried as another version.
- `CheckEnvelope` keeps refusing an empty secret, for every version.
- KEM fingerprint: `sha256("carlos-secrets-kem-v3" || public key bytes)`, written `sha256:` and 64 lowercase hex digits.
- `internal/secretseal` imports only the standard library and builds with `GOOS=js GOARCH=wasm`.
- **One production opener, one place that builds keys.** From Task 6 on, `appconfig.OpenKeys` is the only production code that opens a secrets envelope, and only `LoadKeys` populates a `Keys` value. A new reader calls `OpenKeys` with the `Keys` it was given, unchanged.
- Nothing writes `CSB3` in this plan. Old `CSB2` still opens everywhere; v1 is refused exactly where it is today.
- **No `CARLOS_SECRETS_KEM_KEY` on any box in 1a, dev included:** not in any `host.env`, SSM parameter, unit or bootstrap. `carlos-mailer` loads `host.env` and strips only `CARLOS_SECRETS_KEY` (`internal/host/units/carlos-mailer.service:31`). Persistent box installation starts after slice 1b's unit guard lands. The box-side `CSB3` openers ship and are exercised in-process by tests only. Tests set keys through a `getenv` function, `testKeys` or `appconfigtest`, never through a `host.env` file.
- Config write cap: 1 MiB (`1 << 20`) for the PUT and the form.
- AGENTS.md "Writing Go here": new CLI commands return errors (`rawErr`), no `log.Fatal` and no helper that exits; errors compared with `errors.Is`/`As`; no `time.Sleep` in tests; a function with a `ctx` passes it on.
- New CLI command: a `parity/parity.tsv` row (status `operator`), `docs/site/cli.md` text, `make parity-doc`, and the golden corpus updated by hand, all in this branch.
- Every task ends with `go build ./...` passing, and with every test package it touched compiling (`go test <pkgs> -run '^$'`).
- Every commit subject is under 80 characters.
- Census: `internal/appconfig`, `internal/hostfiles`, `internal/moves/archive`, `internal/host`, `internal/activator`, the root package and the new `internal/secretseal` and `internal/secretstatus` are in the root binary's scope (checked with `go list -deps .`). `TestPlan14RootReadCensus` and `TestCensusScopeIsTheRootBinary` fail from Task 3 on and stay red until Task 11 writes the overlay. That is expected; do not "fix" it task by task. `internal/maintenance`, `internal/console` and `internal/appconfig/appconfigtest` are out of scope.
- Local verification: targeted `go test ./<pkg>/ -run <X> -count=1` only while iterating. Leave `GOCACHE` at its default; if the sandbox reports "read-only file system" from the toolchain, rerun that go command with the sandbox off. Do not pass `-mod=mod`; if `go.mod` or `go.sum` change unintentionally, restore them. The full gate runs once, in Task 11.
- User-facing strings in this plan are drafts until Task 2's copy review returns them; apply the reviewed copy verbatim.
- Per-task review (stopping rule 3): Tasks 1, 3, 5, 6, 7 and 9 touch a security gate, root, the console write door or envelope crypto, and get their own Opus or Astra review. Everything else is covered by the whole-branch review.

## Review Focus

1. **A KEM key in the operator's terminal with stray whitespace, quotes or a newline.** It should work, or be reported once by name while `CSB2` verification carries on. Test: Task 3, `TestLoadKeysToleratesAndReportsKEMKey`.
2. **A manifest var whose envelope is decodable junk, a bare prefix or an unknown `CSB9`.** `carlos secrets status` should count it as "other" and keep going, not fail the report or call it v1/`CSB2`. Test: Task 4, `TestBuildCountsMalformedAsOther`.
3. **A bucket with thousands of apps and some odd objects in it.** Status should finish and name what it could not read (an unreadable bundle, a bad object name, a bad var name), never skip it silently or echo it. Test: Task 4, `TestBuildReportsWhatItCouldNotRead`.
4. **One PUT mixing `CSB2` and `CSB3` secrets.** The whole write is refused and nothing is stored, the `CSB2` half included. Test: Task 7, `TestConfigWriteMixedCSB3RefusedWhole`.
5. **Status run with only one of the two keys.** The secrets that key opens are verified, the others are reported as "no key here" (not "failed"), and a claim that differs from the held key is reported before any open. Test: Task 4, `TestBuildVerifiesWithWhateverKeysItHas`.

---

## File map

| File | Responsibility |
|---|---|
| `internal/secretseal/secretseal.go`, `envelope.go` (new) | Constants, keys, fingerprint, AAD; `Seal`, `Open`, `Check`, `SealSuite`, `OpenSuite` |
| `internal/secretseal/*_test.go`, `testdata/` (new) | Round trips, damage, immutable and sealing vectors, draft vectors, import guards |
| `.amadan/ci.d/25-wasm` (new), `.amadan/README.md` | The `js/wasm` build step |
| `internal/console/sealkey_guard_test.go`, `testdata/sealguard/secretseal/` | Seal guard extended to `secretseal` |
| `internal/appconfig/keys.go` (new), `crypto.go` | `Keys`/`LoadKeys`; version classifiers; `OpenKeys`; `CheckEnvelope` dispatch |
| `internal/appconfig/keys_test_helpers_test.go` (new) | `testKeys`, `openP256ForTest` for `package appconfig` tests |
| `internal/appconfig/appconfigtest/` (new) | `Keys` and `Open` for external test packages, over `LoadKeys`/`OpenKeys` |
| `internal/secretstatus/` (new) | The status report builder (config only) |
| `secrets_status_cli.go` (new, root), `appconfig_cli.go`, `testdata/clireg-golden.jsonl` | `carlos secrets status` |
| `internal/appconfig/{materialize,configack,renderheld,sync,syncexec,unitsync,instancekey,claim_identity,canprovide}.go` and their callers | `Keys` through the render chain |
| `internal/hostfiles/sealed.go`, `internal/moves/archive/{seal,verify}.go`, their callers, `internal/activator/*` | Escrow `v3` marker, `CSB3` data keys, escrow keys |
| `internal/appconfig/keys_guard_test.go` (new), `testdata/keysguard/` | The one-place opener rule |
| `internal/console/{configwrite,envcopy,envsave,apienv}.go`, `internal/appconfig/owned.go` | `CSB3` refused at every console writer; fleet branch exactly `CSB2` |
| `internal/console/apiconfig.go` | Cap 1 MiB |
| `internal/maintenance/*`, `implementation/maintenance-protocol/{schemas,proposal}.json` | `CME2` replaces `CME1` |

---

### Task 1: `internal/secretseal`, its vectors, the wasm step and the seal guard

**Per-task review: yes (envelope crypto).**

**Files:**
- Create: `internal/secretseal/secretseal.go`, `internal/secretseal/envelope.go`
- Create: `internal/secretseal/secretseal_test.go`, `vectors_test.go`, `imports_test.go`
- Create: `internal/secretseal/testdata/csb3-open-v1.json` (immutable), `csb3-seal.json` (updateable), `hpke-pq-mlkem1024-p384.json`
- Create: `.amadan/ci.d/25-wasm` (mode 0755); Modify: `.amadan/README.md` (the "Where each step came from" table)
- Modify: `internal/console/sealkey_guard_test.go` (consts ~59-67, `sgTargets`, `sealGuardAllowed`, `sgReaches` ~150, `sgIgnoredFiles` import check and `names`, `sgFixtures`)
- Create: `internal/console/testdata/sealguard/secretseal/secretseal.go`

**Interfaces:**
- Consumes: `crypto/hpke` (`MLKEM1024P384()`, `HKDFSHA384()`, `AES256GCM()`, `NewSender`, `NewRecipient`).
- Produces (package `secretseal`):

```go
const (
	Prefix               = "CSB3"
	KEMID         uint16 = 0x0051
	SeedSize             = 32
	PublicKeySize        = 1665
	EncSize              = 1665
	TagSize              = 16
	MinLen               = len(Prefix) + EncSize + TagSize // 1685: the envelope of an empty plaintext
)
var (
	ErrKey               error // a key that does not parse, or a nil key; text never carries the key
	ErrNotCSB3           error // raw does not start with Prefix
	ErrShort             error // shorter than MinLen
	ErrEmptyValue        error // exactly MinLen: seals an empty value
	ErrNoEncapsulatedKey error // enc's P-384 part is not a valid point
	ErrOpen              error // HPKE or AEAD refused: wrong key, binding or bytes
	ErrBinding           error // empty Account or App
)
type PublicKey struct{ /* unexported */ }
type PrivateKey struct{ /* unexported */ }
type Binding struct{ Account, App string }

func GenerateKey() (*PrivateKey, error)
func NewPrivateKey(seed []byte) (*PrivateKey, error)
func ParsePrivateKey(b64 string) (*PrivateKey, error) // TrimSpace, StdEncoding, 32 bytes
func (k *PrivateKey) Seed() []byte
func (k *PrivateKey) PublicKey() *PublicKey
func NewPublicKey(raw []byte) (*PublicKey, error)
func ParsePublicKey(b64 string) (*PublicKey, error)
func (p *PublicKey) Bytes() []byte
func (p *PublicKey) Base64() string
func (p *PublicKey) Fingerprint() string // "sha256:" + lowercase hex
func ValidFingerprint(s string) bool      // "sha256:" + exactly 64 lowercase hex digits

func Seal(pub *PublicKey, b Binding, plaintext []byte) (string, error) // base64 wire form
func Open(priv *PrivateKey, b Binding, raw []byte) ([]byte, error)      // raw = decoded bytes, prefix included
func Check(raw []byte) error                                            // keyless structure check
func SealSuite(pub *PublicKey, info, aad, plaintext []byte) (enc, ct []byte, err error)
func OpenSuite(priv *PrivateKey, info, aad, enc, ct []byte) ([]byte, error)
```

`Open` and `Check` take decoded bytes because `appconfig` decodes once to read the prefix. `Seal` is built on `SealSuite` and `Open` on `OpenSuite`; both suite functions also serve `CME2` (Task 9). `SealSuite` is a guarded sealing function (this task); `OpenSuite`'s production references are limited to `secretseal.Open` and `maintenance.Open` (Task 6's guard). `Open` and `OpenSuite` with a nil key return `ErrKey`, never panic. From Task 6 on, `secretseal.Open` has exactly one production reference, inside `appconfig.OpenKeys`.

Exact bytes the signatures do not fix:

```text
info  = "carlos-secrets-v3" || 0x00 0x51
      = 6361726c6f732d736563726574732d7633 0051
fp    = sha256("carlos-secrets-kem-v3" || pub.Bytes())          (32 raw bytes)
aad   = u32be(4) "CSB3" || u32be(len A) A || u32be(len P) P || u32be(32) fp
        (A = Account, P = App; same length-prefix scheme as appconfig's v2 aad)
Seal  : enc, s := hpke.NewSender(pub, HKDFSHA384, AES256GCM, info)
        ct := s.Seal(aad, plaintext)       // fresh Sender per envelope, seq 0
        wire = "CSB3" || enc || ct
Open  : prefix check (ErrNotCSB3) -> len >= MinLen (ErrShort)
        -> hpke.NewRecipient(raw[4:4+EncSize], priv, ..., info) -> r.Open(aad, raw[4+EncSize:])
        any HPKE/AEAD error -> ErrOpen (wrapped, generic)
Check : prefix -> len >= MinLen -> ecdh.P384().NewPublicKey(raw[4+1568 : 4+1665])
        (ErrNoEncapsulatedKey) -> len == MinLen -> ErrEmptyValue
```

`secretseal` cannot import `internal/release`, so it checks only that `Account` and `App` are non-empty (`ErrBinding`). `appconfig` validates them with `release.ValidAccount`/`ValidApp` before calling it (Task 3).

- [ ] **Step 1: Write the failing tests** in `internal/secretseal/secretseal_test.go`:

```go
func TestSealOpenRoundTrip(t *testing.T)            // plaintexts "", "x", 64 KiB; Open == plaintext; len(raw) == MinLen+len(p)
func TestOpenRefusesAnotherBinding(t *testing.T)    // sealed bds/shop; Open as bds/other and bdx/shop: errors.Is(err, ErrOpen)
func TestOpenRefusesAnotherKey(t *testing.T)        // errors.Is(err, ErrOpen); Open(nil, ...) -> ErrKey, no panic
func TestOpenTerminalOnDamage(t *testing.T)         // one flipped byte in: ML-KEM part of enc, P-384 part, ciphertext, tag -> error, nil plaintext;
                                                    // "CSB2"+raw[4:] -> ErrNotCSB3; raw[:MinLen-1] -> ErrShort; never panics
func TestCheck(t *testing.T)                        // sealed "x" -> nil; sealed "" -> ErrEmptyValue; MinLen-1 -> ErrShort;
                                                    // zeroed P-384 point -> ErrNoEncapsulatedKey; "CSB2" prefix -> ErrNotCSB3
func TestKeyEncoding(t *testing.T)                  // ParsePrivateKey(" "+b64(seed)+"\n") round-trips Seed();
                                                    // 31- and 33-byte seeds, bad base64 -> ErrKey; err.Error() never contains the input;
                                                    // ParsePublicKey of 1664/1666 bytes -> ErrKey; len(PublicKey().Bytes()) == 1665
func TestFingerprint(t *testing.T)                  // == "sha256:"+hex(sha256("carlos-secrets-kem-v3"||pub)); != "sha256:"+hex(sha256(pub));
                                                    // ValidFingerprint: true for it; false for "", upper-case hex, 63/65 digits, "sha256:"+junk, "md5:…"
func TestAADLayout(t *testing.T)                    // aad(bds, shop, pub) == hex "00000004"+"43534233"+"00000003"+"626473"+"00000004"+"73686f70"+"00000020" + hex(fp)
func TestSealRefusesEmptyBinding(t *testing.T)      // Account "" or App "" -> ErrBinding, on Seal and Open
```

`internal/secretseal/vectors_test.go` has two kinds of fixture. **Opening fixtures** are immutable: no flag rewrites them, and a later release that needs a new one adds a file. **Sealing expectations** may be regenerated by a flag.

```go
func TestOpeningFixtureOpens(t *testing.T)       // testdata/csb3-open-v1.json {provenance, ikm_hex, account, app, plaintext, fingerprint, aad_hex, envelope}:
                                                 // priv = MLKEM1024P384().DeriveKeyPair(ikm); Open(decode(envelope)) == plaintext;
                                                 // priv.PublicKey().Fingerprint() == fingerprint. No update flag exists for this file.
func TestOpeningFixtureLiteralSchedule(t *testing.T) // independently of secretseal's own code: build info from the literal hex above and
                                                 // AAD from the fixture's aad_hex, which the test also re-derives byte by byte from the
                                                 // layout and the fixture's account, app and fingerprint; then raw crypto/hpke:
                                                 // NewRecipient(enc, priv, HKDFSHA384(), AES256GCM(), info).Open(aad, ct) == plaintext
func TestSealingExpectation(t *testing.T)        // testdata/csb3-seal.json {rand_seed, ikm_hex, account, app, plaintext, envelope}:
                                                 // cryptotest.SetGlobalRandom(t, rand_seed); Seal(...) == envelope.
                                                 // -update-csb3-seal rewrites csb3-seal.json only (cryptotest's own caveat: a Go
                                                 // release may change how crypto consumes randomness); the opening fixture stays.
func TestDraftVectorMLKEM1024P384(t *testing.T) // testdata/hpke-pq-mlkem1024-p384.json, through secretseal's own suite vars:
                                                 // kem.ID()==0x0051, kdf.ID()==0x0002, aead.ID()==0x0002;
                                                 // DeriveKeyPair(ikmR) seed == skRm; public bytes == pkRm (1665);
                                                 // len(enc) == 1665; NewRecipient(enc, sk, kdf, aead, info) then
                                                 // Open(aad_i, ct_i) == pt_i for all 10 encryptions in order.
```

The draft vector file is entry index 5 (mode 0, kem 0x51, kdf 2, aead 2) of Go's own `crypto/hpke/testdata/hpke-pq.json`, which the toolchain carries at `~/go/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.10.linux-amd64/src/crypto/hpke/testdata/hpke-pq.json` (sha256 `963d5c3130d42d150ab0c70379c37b025effe0fa16efc9a15a9b5600a4981c95`). Copy that one object verbatim (fields `mode`, `kem_id`, `kdf_id`, `aead_id`, `info`, `ikmR`, `skRm`, `pkRm`, `enc`, `encryptions`) and add a `provenance` field naming the source path, the Go version (1.26.10), the file's sha256 and draft-ietf-hpke-pq. It is vendored, not read from GOROOT at test time, so CI does not depend on the toolchain's layout. The public API cannot derandomize encapsulation, so the draft check covers decapsulation and the key schedule. `TestSealingExpectation` covers our encapsulation path, and `TestOpeningFixtureLiteralSchedule` checks our `info` and AAD against literal bytes rather than against our own sealer.

`internal/secretseal/imports_test.go`:

```go
func TestImportsOnlyStandardLibrary(t *testing.T) // go/parser over the package's non-test files: no import path whose first element contains "."
func TestOnlySecretSealImportsHPKE(t *testing.T)  // walk the module's non-test .go files (skip testdata, vendor, ".", "_" dirs, nested modules):
                                                  // an import of "crypto/hpke" outside internal/secretseal fails, naming the file
```

- [ ] **Step 2: Run to verify they fail.** `go test ./internal/secretseal/ -count=1` → FAIL (package does not exist / undefined).

- [ ] **Step 3: Implement** `secretseal.go` and `envelope.go` per the Interfaces block. Keep the suite in three unexported package vars (`kem`, `kdf`, `aead`) the draft test reads. Produce both fixtures once from one run: `ikm` = 32 bytes `0x00..0x1f`, `rand_seed` = 1, binding `bds`/`shop`, plaintext `"pq-secret-canary"`. Write `csb3-open-v1.json` by hand from that output; its provenance reads "Go 1.26.10 crypto/hpke output, seeded with testing/cryptotest.SetGlobalRandom(1); immutable opening fixture; checked against literal info and AAD by TestOpeningFixtureLiteralSchedule".

- [ ] **Step 4: Run to verify they pass.** `go test ./internal/secretseal/ -count=1 -v` → PASS, all tests listed.

- [ ] **Step 5: Add the wasm step.** `.amadan/ci.d/25-wasm`:

```sh
#!/bin/sh
# internal/secretseal is the one envelope package the console's browser
# form will build to WebAssembly (PQ secrets spec decision 4), so it must
# keep building for js/wasm: internal/appconfig cannot (it reaches
# modernc.org/sqlite). TestImportsOnlyStandardLibrary keeps it a leaf;
# this keeps the target honest.
set -eu
. .amadan/go-toolchain.sh
GOOS=js GOARCH=wasm CGO_ENABLED=0 go build ./internal/secretseal
GOOS=js GOARCH=wasm CGO_ENABLED=0 go vet ./internal/secretseal
```

Add its row to `.amadan/README.md`'s step table (`wasm` | `25-wasm` | the secretseal js/wasm build, PQ secrets spec decision 4). Run it locally: `sh .amadan/ci.d/25-wasm` → exit 0.

- [ ] **Step 6: Extend the seal guard.** In `sealkey_guard_test.go`:
  - `sgSecretSeal = sgModule + "/internal/secretseal"`, `sgSecretSealSeal = sgSecretSeal + ".Seal"`, `sgSecretSealSuite = sgSecretSeal + ".SealSuite"`; both go in `sgTargets`.
  - `sealGuardAllowed[sgSecretSealSeal] = {sgSecretSealSuite}` and nothing else. No production caller seals `CSB3` in this slice; Task 9 adds `CME2`'s row, and slice 2 adds `sealKeyFor`'s and the browser entry point's.
  - `sgReaches`: `path == sgSecretSeal` and `imports[sgSecretSeal] != nil` count.
  - `sgIgnoredFiles`: an import of `sgSecretSeal` is a hit; add `"SealSuite"` to `names`.
  - Fixture `testdata/sealguard/secretseal/secretseal.go`, overlaid as `internal/console/zz_sealguard_secretseal.go`: `func sealGuardPQ(pub *secretseal.PublicKey)` calling `secretseal.Seal`, plus a package-level `var sealGuardPQValue = secretseal.SealSuite` (a function value). Expected findings: `sgSecretSealSeal + " in " + sgConsole + ".sealGuardPQ"` and `sgSecretSealSuite + " in "` (package level).

  The spec's "browser entry point admitted by name" case has nothing to admit until slice 2 builds the entry point; that subtest lands with it.

- [ ] **Step 7: Run the guard.** `go test ./internal/console/ -run TestOnlySealKeyForBuildsSealers -count=1 -v` → PASS, and the log's "type-checked" list includes `internal/secretseal`.

- [ ] **Step 8: Commit.**

```bash
git add internal/secretseal .amadan/ci.d/25-wasm .amadan/README.md internal/console/sealkey_guard_test.go internal/console/testdata/sealguard/secretseal
git commit -m "secretseal: CSB3 codec (HPKE MLKEM1024-P384), vectors, wasm step"
```

---

### Task 2: UX pass and copy review for everything this slice shows a person

No code. This gates the strings of Tasks 3, 4 and 7.

- [ ] **Step 1: UX pass on the status output** against AGENTS.md "Every UI change gets a UX pass" (state first, label and value pairs, problems shown as state, about a dozen words to know what it shows). Starting draft, human form:

```text
412 config secrets sealed with P-256 (CSB2), 3 in the old format (v1), 0 with CSB3.

            v1   CSB2   CSB3   other
config       3    412      0       2

by claimed recipient                    v1   CSB2   CSB3   other
deployment key sha256:ab12…               0    400      0       0
matches a fingerprint in fleet registration history   0     12      0       0
no claim                                  3      0      0       2
unrecognised claim                        0      0      0       0
placement: not established here (direct mode); the rows above are what each secret claims.

verified: not checked. Set CARLOS_SECRETS_KEY and CARLOS_SECRETS_KEM_KEY in this terminal to check.

old format (v1), set these again:
  bds  shop  default            STRIPE_KEY
stale CSB2 writes: unknown (this carlos cannot read version history yet)
not read: 2 (bds/shop environment "prod": stored without .json; bds/shop default: a var with an invalid name)
not measured: escrow, fleet placement, retained versions, DBR1, Keymail
```

The "not measured" line is `Report.NotMeasured` joined, never a separate string. Check the layout at 80 columns and with `NO_COLOR`. Fix what reads badly.

- [ ] **Step 2: Copy review** (`copy-review` skill, scratch in `~/amadan.net/carlos/copy-pq-slice1a/`, human text only, count occurrences). Strings:
  1. every line of the status output above, including the headings and each `NotMeasured` item and each fixed `NotRead` reason;
  2. the JSON door's `sealed-format` refusal, draft: `"%s was sealed with a newer format (CSB3) that this deployment does not accept yet. unset CARLOS_SECRETS_PUBKEY in your terminal and set %s again"`;
  3. the form's `RefSealedFormat` line, draft: `"{name} was sealed in a format this app's servers don't accept yet. Reload the page and enter it again."`;
  4. the fork door's refusal, draft: `"environment %s holds secrets sealed with a newer format (CSB3) that this deployment does not accept yet: %s. nothing was forked"`, and its fixed phrase for vars whose stored names are not valid names, draft: `"and %d secret(s) whose stored name is not a valid variable name"`;
  5. `appconfig.ErrNoKEMKey`, draft: `"envelope: sealed with the post-quantum key (CSB3), and no CARLOS_SECRETS_KEM_KEY is set here"`;
  6. `appconfig.ErrNoSecretsKey`, draft: `"envelope: sealed with the P-256 key, and no CARLOS_SECRETS_KEY is set here"`;
  7. `appconfig.RecipientMismatchError`, drafts: `"envelope: sealed to %s, but the key here is %s"` and, for a claim that is not a fingerprint, `"envelope: claims a recipient that is not a key fingerprint"`;
  8. the `KEMProblem` line, draft: `"CARLOS_SECRETS_KEM_KEY is set but is not a valid key; CSB3 secrets will not open here"`;
  9. the "no deployment store" refusal of `carlos secrets status`, draft: `"carlos secrets status reads the deployment bucket directly. set CARLOS_DEPLOYMENT_BUCKET or CARLOS_DEPLOYMENT_DIR in this terminal and run it again"`;
  10. the `carlos secrets status` paragraph for `docs/site/cli.md` and its `secretsUsage` line. The paragraph must say: platform operators run it with bucket credentials; it counts config, not escrow; verification uses keys in the operator's own terminal; **do not put `CARLOS_SECRETS_KEM_KEY` in a box's `host.env` yet**, because boxes take it only from a later release.

- [ ] **Step 3: Record the approved copy** in the copy directory's result file and name it in Task 3, 4 and 7's commits. Nothing to commit here.

---

### Task 3: `appconfig` envelope versions, `Keys` and `OpenKeys`

**Per-task review: yes (the opener every box uses).**

**Files:**
- Create: `internal/appconfig/keys.go`, `internal/appconfig/keys_test_helpers_test.go`, `internal/appconfig/appconfigtest/appconfigtest.go`
- Modify: `internal/appconfig/crypto.go` (`splitVersion` ~:205, `EnvelopeBound` :220, `envelopeUnbound` :244, `Open` :269, `CheckEnvelope` :322)
- Create: `internal/appconfig/crypto_csb3_test.go`, `internal/appconfig/keys_test.go`
- Modify: `accounts_sealed_test.go` (`TestMigrateRefusesBoundSecretsBeforeAnyWrite` :77; `sealedWorld` :46)

**Interfaces:**
- Consumes: Task 1's `secretseal` API.
- Produces:

```go
// keys.go — LoadKeys is the only constructor; the zero Keys holds no key.
type Keys struct{ p256 *ecdh.PrivateKey; kem *secretseal.PrivateKey; kemErr error }
func LoadKeys(getenv func(string) string) (Keys, error) // CARLOS_SECRETS_KEY, CARLOS_SECRETS_KEM_KEY
func (k Keys) P256() *ecdh.PrivateKey
func (k Keys) KEM() *secretseal.PrivateKey
func (k Keys) KEMProblem() error // non-nil when CARLOS_SECRETS_KEM_KEY was set but did not parse
func (k Keys) None() bool        // neither key

// crypto.go
type EnvelopeVersion int
const (
	EnvelopeInvalid   EnvelopeVersion = iota // not base64
	EnvelopeV1
	EnvelopeCSB2
	EnvelopeCSB3
	EnvelopeUnknown   // starts "CSB" with a version this binary does not know
	EnvelopeMalformed // ClassifyEnvelope only: a recognised version that fails its structure check
)
func (v EnvelopeVersion) String() string                   // "invalid", "v1", "CSB2", "CSB3", "unknown", "malformed"
func EnvelopeVersionOf(envelopeB64 string) EnvelopeVersion // prefix only: what OpenKeys dispatches on
func ClassifyEnvelope(envelopeB64 string) EnvelopeVersion  // prefix, then that version's structure check: what status counts
func EnvelopeBound(envelopeB64 string) bool                // now CSB2 or CSB3 (both carry a binding)
var ErrNoKEMKey, ErrNoSecretsKey error
type RecipientMismatchError struct{ Claimed, Held string } // Claimed is "" when the claim is not a valid fingerprint
func (e *RecipientMismatchError) Error() string
// OpenKeys is THE production opener (from Task 6 the only one). claim is the
// var's sealed_to, "" when the caller has none.
func OpenKeys(k Keys, b Binding, envelopeB64, claim string) ([]byte, error)
func openP256(priv *ecdh.PrivateKey, b Binding, raw []byte, bound bool) ([]byte, error) // today's v1/CSB2 body; referenced only by OpenKeys (and, until Task 6, Open)

// keys_test_helpers_test.go (package appconfig; not appconfigtest: that would import this package from its own tests)
func testKeys(t testing.TB, p256 *ecdh.PrivateKey, kem *secretseal.PrivateKey) Keys // base64s each non-nil key into a map getenv, calls LoadKeys
func openP256ForTest(t testing.TB, priv *ecdh.PrivateKey, b Binding, env string) ([]byte, error) // OpenKeys(testKeys(t, priv, nil), b, env, "")

// appconfigtest (for external test packages only; Task 6's guard bars non-test imports)
func Keys(t testing.TB, p256 *ecdh.PrivateKey, kem *secretseal.PrivateKey) appconfig.Keys
func Open(t testing.TB, priv *ecdh.PrivateKey, b appconfig.Binding, env string) ([]byte, error) // appconfig.OpenKeys(Keys(t, priv, nil), b, env, "")
```

Rules the signatures do not fix:
- `LoadKeys`: a missing variable is a nil key, not an error. `CARLOS_SECRETS_KEY` present and unparseable returns `ParsePrivateKey`'s error, as every site does today. `CARLOS_SECRETS_KEM_KEY` present and unparseable is **not** an error: `kem` stays nil and `kemErr` records why (the text names the variable, never the value), so a bad KEM key never stops `CSB2` delivery.
- `OpenKeys` dispatches on `EnvelopeVersionOf`, then checks **that version's** key, then the claim, then opens:
  - v1 and `CSB2`: `k.p256 == nil` → `ErrNoSecretsKey`; otherwise `openP256` (today's `Open` body: v1 opens regardless of binding, `CSB2` binds). The claim is not compared for these versions, as today.
  - `CSB3`: binding validated with `b.aad()`; `k.kem == nil` → `ErrNoKEMKey` (wrapping `kemErr` when set, so `errors.Is` still finds `ErrNoKEMKey`). Then, when `claim != ""` and it differs from `k.kem.PublicKey().Fingerprint()`, `*RecipientMismatchError` before opening, with `Claimed` set only when `secretseal.ValidFingerprint(claim)` (spec decision 3). Then `secretseal.Open`.
  - `EnvelopeUnknown` → a terminal "unknown envelope version" error; `EnvelopeInvalid` → today's base64 error.

  No branch falls through to another version, and no path dereferences a nil key.
- **`Open(priv, b, env)` lives only until Task 6.** In this task it keeps its signature as a thin production wrapper over `openP256`, so the production callers Tasks 5 and 6 migrate still build. Task 6 deletes it from production code; external tests then use `appconfigtest.Open`, in-package tests `openP256ForTest`.
- `ClassifyEnvelope`: v1 and `CSB2` pass `CheckEnvelope`'s structural checks (length, a valid ephemeral point) without the empty-value refusal; `CSB3` passes `secretseal.Check` with `ErrEmptyValue` accepted. Anything else of a recognised version is `EnvelopeMalformed`. Readers never use it.
- `CheckEnvelope`: dispatches on the version. For `CSB3` it calls `secretseal.Check`, mapping `ErrEmptyValue` to today's exact empty-value sentence, `ErrShort` to the "too short" form and `ErrNoEncapsulatedKey` to "envelope has no valid encapsulated key". `EnvelopeUnknown` → "envelope has a version this console does not know". Errors never echo the envelope.
- `envelopeUnbound` becomes `EnvelopeVersionOf(env) == EnvelopeV1`; `checkUnboundSets` (store.go:269) is otherwise unchanged.
- Widening `EnvelopeBound` makes the root `accounts migrate` preflight (accounts_sealed.go:91) refuse `CSB3` vars as it refuses `CSB2` ones, with no change to that file.

- [ ] **Step 1: Write the failing tests.** Helpers in `crypto_csb3_test.go`: `kemKeys(t) (*secretseal.PrivateKey, *secretseal.PublicKey)` and `sealCSB3(t, pub, b, plain) string`. `Keys` come from `testKeys` or `LoadKeys` with a map-backed getenv, never from a file.

```go
func TestEnvelopeVersionOf(t *testing.T)            // SealUnbound->V1, SealBound->CSB2, sealCSB3->CSB3, "not base64!"->Invalid,
                                                    // b64("CSB9"+65 bytes)->Unknown, b64("CSB")->Unknown
func TestClassifyEnvelopeIsStructural(t *testing.T) // well-formed v1/CSB2/CSB3 (empty values included) classify as themselves;
                                                    // "" -> Malformed or Invalid, not V1; b64("hello world") -> Malformed;
                                                    // b64("CSB2") alone -> Malformed; b64("CSB3"+zeroed enc+16 bytes) -> Malformed; "CSB9…" -> Unknown
func TestEnvelopeBoundCoversBothBoundVersions(t *testing.T) // CSB2 true, CSB3 true, v1 false, junk false
func TestOpenKeysDispatch(t *testing.T)             // Keys with both keys opens v1, CSB2 and CSB3
func TestOpenKeysSingleKeyConfigurations(t *testing.T) // P-256 only: CSB2 and v1 open, CSB3 -> errors.Is(ErrNoKEMKey);
                                                    // KEM only: CSB3 opens, CSB2 and v1 -> errors.Is(ErrNoSecretsKey), no panic;
                                                    // zero Keys: every version -> its named error, no panic
func TestOpenKeysTerminalAcrossVersions(t *testing.T) // CSB3 relabelled "CSB2", CSB2 relabelled "CSB3", CSB3 with prefix stripped,
                                                    // CSB3 opened for another binding: each err != nil and plaintext == nil
func TestOpenKeysClaimOrder(t *testing.T)           // CSB3, P-256-only Keys, claim set -> ErrNoKEMKey (key checked before claim);
                                                    // both keys, claim = another valid KEM fp -> *RecipientMismatchError{Claimed: it, Held: ours};
                                                    // claim "junk\x1b[31m" -> *RecipientMismatchError{Claimed: ""} and Error() does not contain "junk";
                                                    // claim "" -> opens (an unclaimed CSB3 is never a mismatch); matching claim -> opens;
                                                    // CSB2 with a stale claim still opens (unchanged)
func TestCheckEnvelopeCSB3(t *testing.T)            // well-formed nil; empty -> the sentence TestCheckEnvelopeRefusesEmptyValue pins;
                                                    // short, bad point, "CSB9" each refused; no error text contains the envelope
func TestCheckUnboundSetsIgnoresCSB3(t *testing.T)  // Apply of a new CSB3 secret is not *UnboundEnvelopeError
```

`keys_test.go`:

```go
func TestLoadKeys(t *testing.T) // neither set: None(), nil error; P-256 only; KEM only; both; malformed P-256: error naming CARLOS_SECRETS_KEY
func TestLoadKeysToleratesAndReportsKEMKey(t *testing.T) // KEM value " <b64>\n" parses;
        // `"<b64>"` (quoted) and "garbage": no error, KEM()==nil, KEMProblem()!=nil, its text names
        // CARLOS_SECRETS_KEM_KEY and does not contain the value; CSB2 still opens with these Keys;
        // OpenKeys on CSB3 -> errors.Is(err, ErrNoKEMKey) and the text carries the problem
```

`internal/appconfig/appconfigtest/appconfigtest_test.go` (package `appconfigtest_test`):

```go
func TestKeysGoThroughLoadKeys(t *testing.T) // appconfigtest.Keys(t, p, k) opens exactly what LoadKeys of the same base64 opens;
                                             // appconfigtest.Open on a CSB2 envelope == plaintext
```

`accounts_sealed_test.go`, in `TestMigrateRefusesBoundSecretsBeforeAnyWrite` (:77):
- add a `CSB3` var `PQ_TOKEN` to the default bundle, sealed with `secretseal.Seal` for the fixture's actual source binding, `release.OpsAccount` (`bab`)/`demo`, to a test KEM key, and written with `appconfig.SetSecret` beside `STRIPE_KEY`;
- in the refusal's expected lines, replace the default-bundle line with the sorted form `recovery` produces (accounts_sealed.go:128 joins names with a space): `default config (PQ_TOKEN STRIPE_KEY): carlos secrets unset --account bab --app demo PQ_TOKEN STRIPE_KEY`;
- keep `len(store.puts) == 0` asserted right after the refusal, before any cleanup;
- in the cleanup before the success case (:108), unset both names: `appconfig.Unset(ctx, inner, release.OpsAccount, "demo", []string{"PQ_TOKEN", "STRIPE_KEY"})`, so the plan without bound secrets still passes.

- [ ] **Step 2: Run to verify they fail.** `go test ./internal/appconfig/... -run 'TestEnvelopeVersionOf|TestClassifyEnvelope|TestEnvelopeBoundCoversBoth|TestOpenKeys|TestCheckEnvelopeCSB3|TestCheckUnboundSetsIgnoresCSB3|TestLoadKeys|TestKeysGoThroughLoadKeys' -count=1` → FAIL (undefined). `go test . -run TestMigrateRefusesBoundSecretsBeforeAnyWrite -count=1` → FAIL.

- [ ] **Step 3: Implement** per the Interfaces block. Use the reviewed copy from Task 2. Update `crypto.go`'s file comment to list three wire shapes.

- [ ] **Step 4: Run.**

```bash
go build ./...
go test ./internal/appconfig/... -count=1
go test . -run 'TestMigrateRefusesBoundSecretsBeforeAnyWrite|TestMigrate' -count=1
```

Expected: PASS (the old v1/v2 tests, both golden vectors included, unchanged).

- [ ] **Step 5: Commit.** `git commit -m "appconfig: CSB3 readers, envelope versions and the Keys opener"`

---

### Task 4: `internal/secretstatus` and `carlos secrets status` (direct mode, config only)

Not a security-gate task: it adds no write path and no authority. It reads only with the bucket credentials already in the operator's terminal, reads no escrow, and leaves `directSealRefusal` untouched.

**Files:**
- Create: `internal/secretstatus/report.go`, `build.go`, `fleets.go`, `build_test.go`
- Create: `secrets_status_cli.go` (root), `secrets_status_cli_test.go`
- Modify: `appconfig_cli.go` (`secretsCommand` :1234 registration and `secretsUsage` :1193 only)
- Modify: `testdata/clireg-golden.jsonl` (a new `secrets status | skipped` line between `secrets set | -h` :832 and `secrets unset | --zz-unknown-flag` :833; the six `secrets | …` parent cases :835-840 take the new usage text)
- Modify: `parity/parity.tsv` (after `secrets-fingerprint` :61), then `make parity-doc`; `docs/site/cli.md` (`### carlos secrets`, after the `secrets fingerprint` paragraph ~:1429)

**Interfaces:**
- Reads (named for the census, Task 11): config manifests, `accounts/*/fleets/*.json`, `moves.ConsoleKey`.
- Consumes: `appconfig.ClassifyEnvelope`, `OpenKeys`, `LoadKeys`, `Keys`, `ErrNoKEMKey`, `ErrNoSecretsKey`, `RecipientMismatchError` (Task 3); `secretseal.ValidFingerprint`; `appconfig.Get`, `EnvironmentsPrefix`, `ValidEnvironmentName`, `GetEnvironment`, `InstancesConfigPrefix`, `ValidInstanceHost`, `LoadInstanceConfig`, `ValidVarName`; root `deploymentStoreFromEnv`, `openS3Bucket`, `bucketOpener`, `directDeploymentFP` (read-only, existing).
- Produces:

```go
package secretstatus

type VarRef struct {
	Account string `json:"account"`
	App     string `json:"app"`
	Bundle  string `json:"bundle"` // "default", "environment <name>", "instance <host>"
	Var     string `json:"var"`    // always passes appconfig.ValidVarName
}
type Counts struct {
	V1    int `json:"v1"`
	CSB2  int `json:"csb2"`
	CSB3  int `json:"csb3"`
	Other int `json:"other"` // invalid, malformed or unknown version
}
type ClaimRow struct {
	Holder      string `json:"holder"`      // "deployment", "fleet-history", "none", "unrecognised", "other-key"
	Fingerprint string `json:"fingerprint"` // set only for "deployment" (a validated fingerprint)
	Counts      Counts `json:"counts"`
}
type Verified struct {
	Opened     int      `json:"opened"`
	NoKey      int      `json:"no_key"`     // this run holds no key for the secret's version
	Failed     []VarRef `json:"failed"`     // held that version's key, and it did not open
	Mismatched []VarRef `json:"mismatched"` // a non-empty claim that is not the held key (checked before opening)
}
type NotRead struct {
	What   string `json:"what"`   // "<account>/<app>" plus a bundle, built only from shape-checked names
	Reason string `json:"reason"` // fixed words, never store error text or stored names
}
type Report struct {
	Config       Counts     `json:"config"` // every bundle in the bucket; placement is not established in direct mode
	ByClaim      []ClaimRow `json:"by_claim"`
	Verified     *Verified  `json:"verified"` // nil: unverified
	V1           []VarRef   `json:"v1"`
	NotRead      []NotRead  `json:"not_read"`
	StaleWriters string     `json:"stale_writers"` // always "unknown" in this release
	NotMeasured  []string   `json:"not_measured"`  // fixed copy (Task 2): escrow, fleet placement, retained versions, DBR1, Keymail; printed by both renderers
}

type Source struct {
	Store        release.Store
	FleetFPs     map[string]bool // fleet key fingerprints in registration history, validated
	DeploymentFP string          // P-256 fingerprint, "" unknown
	Keys         appconfig.Keys  // None(): unverified
	Unread       []NotRead       // the caller's own failed reads (FleetKeyFPs' NotRead, the console record); Build puts them first in Report.NotRead
}
func Build(ctx context.Context, src Source) (Report, error)
func FleetKeyFPs(ctx context.Context, st release.Store) (map[string]bool, []NotRead, error) // read-only: accounts/*/fleets/*.json SecretsKeyFPs
```

Build rules:
- **Enumerate** `apps/<acct>/<app>/` with `Store.ListDirs`. A path whose parts fail `release.ValidAccount`/`ValidApp` is a `NotRead` ("not an app path", with no name in `What`) and is never read. `Build` returns an error only when the top-level listing fails.
- **Bundle shapes, checked on the raw key before any read** (the pattern of `internal/console/fleetsecretskey.go:627-648`, made exact):
  - The default bundle comes from `appconfig.Get`.
  - Environments: `Store.List(EnvironmentsPrefix(acct, app))`. For each raw key, the rest after the prefix must contain no `/`, end exactly in `.json` (`strings.CutSuffix` on the raw remainder), and leave a name that passes `ValidEnvironmentName`. Otherwise it is one `NotRead` ("not an environment bundle"). `ListEnvironments` is not used: it trims the suffix before anyone can check it, so `prod` and `prod.json` would both read the same bundle. A valid one is read with `GetEnvironment`.
  - Overlays: each key under `InstancesConfigPrefix` must have a remainder with no `/`, ending exactly in `.json`, with a host that passes `ValidInstanceHost`. Otherwise `NotRead`; a valid one is read with `LoadInstanceConfig`.

  A bundle that fails to read or parse is a `NotRead` and the walk continues.
- **Var names.** Each secret var's name must pass `appconfig.ValidVarName` before any `VarRef` is built. A bad name still counts toward `Config` and its claim row, is never verified or listed, and adds one `NotRead{bundle, "a var with an invalid name"}` per bundle.
- **Counts** use `ClassifyEnvelope`: v1, CSB2, CSB3, and everything else is `Other`. v1 vars are listed in `V1`.
- **Claims.** Direct mode establishes no placement, so `Config` covers every bundle and nothing is called "platform" or "fleet". `ByClaim` groups each secret by its `SealedTo`:
  - "none" when it is empty;
  - "unrecognised" when `!secretseal.ValidFingerprint` (the value is never stored);
  - "deployment" when it equals `DeploymentFP`;
  - "fleet-history" when it is in `FleetFPs`. That set is the append-only registration history (`release.FleetOwner.SecretsKeyFPs`, release.go:195), which includes fingerprints whose registration never committed (the console appends before the registry commit). So the human row says exactly "matches a fingerprint in fleet registration history", counts no fleets, and never says a fleet holds the key;
  - otherwise "other-key".

  `FleetKeyFPs` keeps only valid fingerprints and reports an unreadable record as `NotRead`.
- **Verification**, only when `!Keys.None()`, per secret with a valid name: classify; a malformed or unknown secret is not opened. Then check the key its version needs: absent → `NoKey`. Then, for a non-empty claim on v1/`CSB2`, a claim that is not a valid fingerprint or differs from the P-256 key's fingerprint → `Mismatched`, not opened. Then `OpenKeys(keys, b, env, claim)`: `*RecipientMismatchError` → `Mismatched`, other error → `Failed`, success → `Opened`. An unclaimed secret is never `Mismatched`. Each plaintext is cleared at once (`clear(b)`) and nothing derived from it is kept.
- **`StaleWriters`** is the literal `"unknown"`. The spec (decision 14) requires "unknown" rather than "clean" where version history is unreadable, and the history read is slice 1b.
- **`NotMeasured`** is set by `Build` from fixed, reviewed copy, in this order: escrow (slice 1b), fleet placement (direct mode cannot establish which apps a fleet holds), retained versions, DBR1, Keymail.

CLI (`secrets_status_cli.go`):

```go
func runSecretsStatus(args []string) error // flags: --json
func secretsStatus(ctx context.Context, w io.Writer, getenv func(string) string, open bucketOpener, asJSON bool) error
func writeSecretsStatus(w io.Writer, r secretstatus.Report, asJSON bool) error // the one output dispatcher
```

- **Store:** `deploymentStoreFromEnv(ctx, getenv, open)` (cli.go:4120; production `openS3Bucket`). An error is returned; `nil, nil` returns Task 2's "no deployment store" refusal. Nothing calls `openStore()`.
- **`FleetFPs`** from `secretstatus.FleetKeyFPs`. Its `[]NotRead` (an unreadable or unparseable owner record; `What` names the record by a validated account sqid and fleet name, or "a fleet owner record" when either fails validation) goes into `Source.Unread`, so both renderers report it. A failed listing of `accounts/` is returned as the command's error.
- **`DeploymentFP`** from `directDeploymentFP` (read-only, unchanged). Its error makes `DeploymentFP` "" and adds `NotRead{"the console record", "unreadable"}` to `Source.Unread`.
- **`Keys`** from `appconfig.LoadKeys(getenv)`: the operator's own terminal, process-local. `KEMProblem()` goes once to stderr.
- **Output:** `--json` → `json.MarshalIndent(report)`; otherwise the reviewed layout, whose last line is `Report.NotMeasured`.
- **Register:** `skipGolden(rawErr("status", clireg.Operator, runSecretsStatus), "reads a deployment bucket: no two environments agree")` in `secretsCommand`; add the reviewed line to `secretsUsage`. There is no API-mode branch: with no store variables set, the command refuses (copy 9) even when a console is signed in.

- [ ] **Step 1: Write the failing builder tests** (`internal/secretstatus/build_test.go`; a `release.NewDirStore(t.TempDir())` store wrapped in a recording store; manifests written with `appconfig.Apply`/`ApplyEnvironment` or raw `Put`; keys from `appconfigtest.Keys`):

```go
func TestBuildCountsEveryBundle(t *testing.T)     // default {v1, CSB2}, environment {CSB2}, instance overlay {CSB3}
                                                  // -> Config == Counts{V1:1, CSB2:2, CSB3:1}; V1 == [{acct, app, "default", var}]
func TestBuildGroupsByClaim(t *testing.T)         // SealedTo = DeploymentFP, a FleetFPs entry, "", another valid fp, "junk\x1b[0m" ->
                                                  // rows deployment/fleet-history/none/other-key/unrecognised with per-format counts;
                                                  // no row carries a fleet count; the marshalled report never contains "junk"; Config counts all five
func TestBuildVerifiesWithWhateverKeysItHas(t *testing.T) // P-256 only: CSB2 and v1 opened, CSB3 NoKey;
                                                  // KEM only: CSB3 opened, CSB2 and v1 NoKey (no panic);
                                                  // both: all opened; CSB2 sealed to another P-256 key, unclaimed -> Failed;
                                                  // CSB3 with SealedTo another KEM fp -> Mismatched (not opened);
                                                  // unclaimed CSB3 that opens -> Opened, never Mismatched
func TestBuildUnverifiedWithoutKeys(t *testing.T) // zero Keys -> Verified == nil
func TestBuildCountsMalformedAsOther(t *testing.T) // envelopes "", b64("hello world"), b64("CSB2"), CSB3 with a zeroed point, "CSB9…"
                                                  // -> Config.Other == 5, V1 empty, report still built
func TestBuildEnvironmentSuffixIsExact(t *testing.T) // objects environments/prod.json (real, one CSB2) and environments/prod (same body):
                                                  // CSB2 counted once; one NotRead "not an environment bundle"; no Get on .../environments/prod
func TestBuildRefusesBadShapesBeforeReading(t *testing.T) // "environments/x/y.json", "instances-config/Bad Host.json",
                                                  // "instances-config/nested/a.json": each in NotRead, and the recording store shows no Get on them
func TestBuildBadVarNameNotEchoed(t *testing.T)   // a raw-Put manifest with var "A\nB" (v1 envelope) and "\x1b[2J" (CSB2):
                                                  // Config.V1 == 1 and CSB2 == 1; V1 list empty; one NotRead "a var with an invalid name";
                                                  // the marshalled report contains neither name
func TestBuildReportsWhatItCouldNotRead(t *testing.T) // garbage config.json; an "apps/Bad Account/x/" dir -> each in NotRead with its fixed reason; Build err == nil
func TestBuildStaleWritersUnknown(t *testing.T)   // StaleWriters == "unknown"; NotMeasured[0] is the escrow item; NotMeasured names fleet placement
func TestFleetKeyFPsIsReadOnly(t *testing.T)      // a recording store sees only List/Get; invalid fingerprints dropped; an unparseable record -> NotRead
```

- [ ] **Step 2: Run to verify they fail.** `go test ./internal/secretstatus/ -count=1` → FAIL.

- [ ] **Step 3: Implement** `report.go`, `build.go` and `fleets.go`.

- [ ] **Step 4: Run.** `go build ./... && go test ./internal/secretstatus/ -count=1` → PASS.

- [ ] **Step 5: Write the CLI tests** (`secrets_status_cli_test.go`: root package, calls `secretsStatus` in process with a map-backed getenv, `CARLOS_DEPLOYMENT_DIR` pointing at a fixture, a scratch cwd per AGENTS.md, keys set in that getenv and never in a file):

```go
func TestSecretsStatusDirect(t *testing.T)          // one v1 and one CSB2 secret, no keys: first line is the headline state;
                                                    // "verified: not checked" line; the v1 var listed by account, app, bundle and name;
                                                    // the placement line; the last line names every Report.NotMeasured item, escrow first
func TestSecretsStatusJSONNotMeasured(t *testing.T) // --json decodes into secretstatus.Report: stale_writers "unknown";
                                                    // not_measured == the same items the human form printed, escrow and fleet placement included
func TestSecretsStatusFleetHistoryLabel(t *testing.T) // a secret claiming a FleetFPs fingerprint: the human row reads exactly
                                                    // "matches a fingerprint in fleet registration history"; the output nowhere says "registered" or names a fleet count
func TestSecretsStatusReportsUnreadableFleetRecord(t *testing.T) // one accounts/<sqid>/fleets/<name>.json holding garbage JSON:
                                                    // the human "not read" line and the JSON not_read both carry it with FleetKeyFPs' fixed reason; exit is success
func TestSecretsStatusDirectVerifies(t *testing.T)  // CARLOS_SECRETS_KEY in getenv: the verified line reports 2 opened (v1, CSB2)
func TestSecretsStatusNoStore(t *testing.T)         // no store variables: returns the "no deployment store" error; nothing printed to w
func TestSecretsStatusStoreOpenFails(t *testing.T)  // CARLOS_DEPLOYMENT_BUCKET set, opener returns an error: secretsStatus returns it; the process does not exit
```

- [ ] **Step 6: Parity, golden corpus and docs.**
  - Parity row (status `operator`, as `TestParityCLIAudience` requires for an operator-audience node, internal/parity/cli.go:181):

    ```text
    op-secrets-status	operator	operator	secrets status				Platform operators only, with the deployment bucket's credentials. Counts config secrets by format; checks recipients only with the keys in the operator's own terminal.
    ```

  - `testdata/clireg-golden.jsonl`: add `{"case":"secrets status | skipped","skipped":"reads a deployment bucket: no two environments agree"}` in sorted position, and put the reviewed `secretsUsage` status line into the `stderr` of the six parent cases `secrets | --help`, `--zz-unknown-flag`, `-h`, `bare`, `help` and `zz-unknown` (:835-840), changing no other byte. Re-recording from a base commit cannot produce these lines, because the base binary has no `status`.
  - Docs: Task 2's reviewed paragraph under `### carlos secrets`, including the sentence not to put `CARLOS_SECRETS_KEM_KEY` in a box's `host.env` yet.
  - Run `make parity-doc`.

- [ ] **Step 7: Run.**

```bash
go build ./...
go test . -run 'TestSecretsStatus|TestDirectSecretsSet|TestParityCLI|TestCLIProjection|^TestCLIGolden$' -count=1
go test ./internal/parity/ ./internal/docsite/ -count=1
```

Expected: PASS, including every existing `TestDirectSecretsSet…` (appconfig_cli_fleet_test.go:82-397) unchanged. If `internal/docsite` asks for a heading per subcommand, add `#### carlos secrets status` with the same text.

- [ ] **Step 8: Commit.** `git commit -m "secrets status: config format counts, claims and v1 list"`

---

### Task 5: `Keys` through `appconfig`'s render chain and every caller

**Per-task review: yes (the root adopt path and the agent's config loops).**

One task, so that every signature, callback declaration, assignment and test caller moves together, and the tree and its test packages build at its end.

**Files:**
- Modify (`internal/appconfig`): `materialize.go:37,54`, `configack.go:336,349`, `claim_identity.go:13`, `renderheld.go:51,64,83,102,109`, `sync.go:55,65,69,633,637,678,686,807`, `instancekey.go:20,42`, `unitsync.go:366`, `canprovide.go:97`, `syncexec.go:100,104,1294,1298,1415,1460,1482,1491`
- Modify (`internal/host`, render-chain callers):
  - `agent.go`: :1952-1961, :1994, :2002, :2617-2626, :2656, :3638-3643, :5996
  - `namedunitsfetch.go:328`, `claimproduction.go:301-308`
  - `configguard.go`: :83, :110-120, :211
  - `configbeforewake.go`: :231, :276-279, :293
  - `confignew.go`: :58, :88, :115; `changeindex.go`: :381, :591-592
  - `movespass.go`: :400-409, :489, :539-544, :578, :677, fields :812 `SecretsPriv` and :1057 `ConfigPriv` (both feed render here and archives in Task 6, so both move now)
  - `movesreport.go:397,434,437`, `moveslandinstall.go:409,412`, `movesoffline_land.go:818,832,867`, `movesland.go:155`: only the field rename, passing `.P256()` to the still-unchanged archive functions until Task 6
  - `moveswakesource.go`: :131-135, :214
  - `movesheldenv.go`: :26, :34
  - `relocationassembly.go`: :65 `SecretsKey` field and :91 `render` callback type; `relocatepass.go:152-157`; `relocationinstall.go:488-490` (`render = appconfig.RenderHeldUnder`)
  - `replicahomekeys.go:103-135` (`configuredRead`'s `read` parameter and its `ConfiguredKeyDigest`/`ConfiguredEnv` function values)
- Modify (tests, mechanical; the compiler names each):
  - `package appconfig` tests: `priv` → `testKeys(t, priv, nil)`, a literal `nil` key → `Keys{}` (e.g. `internal/appconfig/sync_test.go:61`). Never `appconfigtest`: it imports `appconfig`, so a `package appconfig` test importing it is a cycle.
  - External packages: `appconfigtest.Keys(t, priv, nil)` or `appconfig.Keys{}`. This includes `internal/activator/inputs_test.go:98` (`SyncExec(…, nil, …)` → `appconfig.Keys{}`), `internal/console/apisubmission_test.go:219` (`RenderEnv(m, priv, …)`), and the `internal/host` tests. (`internal/release/materializeheld_test.go` and `internal/lease/{readlock,pinnedfork}_test.go` pass no key to an `appconfig` renderer and are not touched; `package release` must never import `appconfigtest`, which would cycle through `appconfig`.)
- Create: `internal/appconfig/render_csb3_test.go`

**Interfaces:**
- Consumes: `Keys`, `LoadKeys`, `OpenKeys`, `ErrNoKEMKey`, `ErrNoSecretsKey` (Task 3); `testKeys`, `appconfigtest.Keys`.
- Produces: each `appconfig` function above takes `keys Keys` where it took `priv *ecdh.PrivateKey`, in the same position. Exported:

```go
func RenderEnv(m *Manifest, keys Keys, bind Binding) ([]byte, error)
func CheckRenderedIdentity(ctx context.Context, s release.Store, keys Keys, rt registry.Route, id hostwrite.Identity) error
func RenderHeld(ctx context.Context, s release.Store, keys Keys, dataDir string, rt registry.Route, op string, box string) (HeldRender, error)
// RenderHeldBefore, RenderHeldUnder, RenderHeldUnderBefore: the same substitution
func Sync(ctx context.Context, reg *registry.Registry, s release.Store, keys Keys, envDir string, restart func(host string) error, ack func(ConfigAck), options ...hostwrite.Config) error
// SyncUnits, SyncWithCallbacks, SyncExec, SyncExecWithCallbacks: the same substitution
func ConfiguredKeyDigest(ctx context.Context, s release.Store, keys Keys, rt registry.Route) (string, error)
func ConfiguredEnv(ctx context.Context, s release.Store, keys Keys, rt registry.Route) (bool, error)
func CanProvideConfig(ctx context.Context, s release.Store, keys Keys, ks KeyState, acct, app, envName, host string) error
```

Host side:

```go
func adoptConfigSync(getenv func(string) string, st status.NamedUnitsStatus, ops *appconfig.UnitOps,
	sync func(keys appconfig.Keys, ops *appconfig.UnitOps) error, write func(status.NamedUnitsStatus) error)
func configuredRead[T any](getenv func(string) string, open func(context.Context) (release.Store, error),
	read func(context.Context, release.Store, appconfig.Keys, registry.Route) (T, error)) func(context.Context, registry.Route) (T, error)
// passLegs.priv -> passLegs.keys appconfig.Keys; configGuard.priv -> keys;
// movesConfig.ConfigPriv -> ConfigKeys appconfig.Keys; movesConfig.SecretsPriv -> SecretsKeys appconfig.Keys
// (ConfigPub/SecretsPub stay, from .P256().PublicKey());
// RelocationAssemblyConfig.SecretsKey -> SecretsKeys appconfig.Keys; relocationAssembly.render's third parameter -> appconfig.Keys
```

Rules:
- `RenderEnv` (materialize.go:54) and `relaySuffixesFromRelayVar` (configack.go:349) open with `OpenKeys(keys, bind, v.Envelope, v.SealedTo)`; neither calls `Open` again. "No decryption key was supplied" now means `keys.None()`; a secret whose version's key is absent fails with that version's named error.
- `CanProvideConfig`'s key gate reads `keys.P256() == nil || ks != KeyOK` (KeyState stays about the P-256 key). A `CSB3` var it cannot open comes back as today's `ReasonCannotOpen`, with `errors.Is(err, ErrNoKEMKey)`. No new published reason word: the box protocol report is slice 1b.
- Every host site that fed a render opener reads keys with `appconfig.LoadKeys(<its getenv or os.Getenv>)` and logs `KEMProblem()` once where it logs today's key problems.
- A struct is not comparable to `nil`, so the compiler names every old gate (`l.priv == nil`, `g.priv == nil`, `cfg.ConfigPriv == nil`, `private == nil` …). Each becomes the explicit P-256 gate `.P256() == nil`, which keeps today's "inert until `CARLOS_SECRETS_KEY` is set" behaviour exactly.
- The archive and escrow functions keep their `*ecdh.PrivateKey` parameters in this task; their callers pass `.P256()`, and Task 6 changes them to `Keys`.

- [ ] **Step 1: Write the failing tests** (`render_csb3_test.go`, keys from `testKeys`):

```go
func TestRenderEnvOpensMixedVersions(t *testing.T)       // env var + CSB2 + CSB3 with both keys -> all three lines rendered
func TestRenderEnvSingleKeyConfigurations(t *testing.T)  // P-256 only + CSB3 var -> errors.Is(ErrNoKEMKey), message names the var;
                                                         // KEM only + CSB2 var -> errors.Is(ErrNoSecretsKey), no panic; KEM only + CSB3 only -> renders
func TestRenderEnvCSB3ClaimMismatch(t *testing.T)        // CSB3 var whose SealedTo is another KEM fp -> *RecipientMismatchError, nothing rendered
func TestCanProvideConfigCSB3WithoutKEM(t *testing.T)    // *ConfigRefusal{Reason: ReasonCannotOpen}; errors.Is(err, ErrNoKEMKey)
func TestSyncExecDeliversCSB3(t *testing.T)              // one exec route whose bundle has a CSB3 secret -> <host>.config.env carries the value
func TestSyncUnitsDeliversCSB3(t *testing.T)             // one unit route, the same, through the existing unitsync test fixture
func TestSyncAckRelaySuffixesFromCSB3(t *testing.T)      // configack_test.go:58's fixture (TestSyncWritesConfigAckNamingRelaySuffixes) with CARLOS_RELAY
                                                         // sealed CSB3 and both keys: the unit path's ack.RelaySuffixes["eu-west-1"] == wantSuffixes["eu-west-1"]
                                                         // and contains "abc:meet:inc00001:k1", exactly as the CSB2 test asserts
func TestSyncExecAckRelaySuffixesFromCSB3(t *testing.T)  // syncexec_test.go:2399's fixture (TestSyncExecWritesConfigAckForSocketExecRoute) with CARLOS_RELAY
                                                         // sealed CSB3: the exec path's ack.RelaySuffixes match the same way
```

Both relay tests also run with P-256-only keys and assert the sync fails on that var (`errors.Is(err, ErrNoKEMKey)` in the logged or returned error, as the fixture surfaces it) rather than emitting an ack with empty suffixes.

- [ ] **Step 2: Run to verify they fail.** `go test ./internal/appconfig/ -run 'CSB3|SingleKey' -count=1` → FAIL (compile).

- [ ] **Step 3: Change the `appconfig` signatures, then the host callers, callback types and assignments listed above, then every test the compiler names.**

- [ ] **Step 4: Run.**

```bash
go build ./... && GOOS=darwin go build . && GOOS=windows go build .
go test ./internal/appconfig/... ./internal/host/ ./internal/activator/ ./internal/console/ . -run '^$' -count=1
go test ./internal/appconfig/... -count=1
go test ./internal/host/ -run 'ConfigGuard|ConfigNew|ConfigBeforeWake|NamedUnits|ConfigSync|ConfigGen|ReplicaHome|Configured|Relocat|ClaimProduction|HeldEnv|WakeSource' -count=1
go test ./internal/appconfig/ -run 'RelaySuffixes|ConfigAck' -count=1
go test ./internal/activator/ -run 'Inputs' -count=1
go test ./internal/console/ -run 'Submission' -count=1
```

Expected: every package compiles; the targeted runs PASS.

- [ ] **Step 5: Commit.** `git commit -m "appconfig, box: render chain takes Keys, so every render opens CSB3"`

---

### Task 6: Escrow and archive readers, `Open` out of production, and the one-place guard

**Per-task review: yes (escrow restore, move archives, root, the opener rule).**

**Files:**
- Modify: `internal/hostfiles/sealed.go` (:40-42 marker, :58-80 `ItemSealer`/`NewItemSealer`, :113-116 `sealedMatches`, :223-252 `ReadSealed`), `internal/hostfiles/manifest.go:43` (`Entry.Sealed` comment)
- Modify: `internal/moves/archive/seal.go` (:51 `Seal` over a new unexported `seal`, :103-109 `boundEnvelope`, :118 `Open`), `internal/moves/archive/verify.go:62`
- Modify: `internal/appconfig/crypto.go` (delete `Open`)
- Modify (`internal/host`): `agent.go` (:625, :4068-4079), and the archive calls Task 5 left on `.P256()`: `movesreport.go` (:434, :437, :464 `carriedEnv`), `moveslandinstall.go` (:409, :412, :416 `openAndExtract`), `movesoffline_land.go` (:832, :867), now passing the `Keys` field itself
- Modify (`internal/activator`): `backend_exec.go:453`, `hafiles.go:185-188`, `escrow.go:475,1592`
- Modify (tests):
  - `internal/host/hawake_wiring_test.go:116`: the expected wiring string becomes `` `eb.EscrowKeys = haEscrowKeys(os.Getenv)` ``, with the "before the Service starts" order check kept; `TestHAEscrowKeyParsesTheSecretsKey` (:129) moves to `haEscrowKeys`.
  - `internal/console/fleetsecretskey_test.go:455` (`NewItemSealer(priv, …)` → `appconfigtest.Keys(t, priv, nil)`).
  - Every external test calling `appconfig.Open` (18 files today: root `fleets_secrets_key_cli_test.go`, `config_e2e_test.go`, `appconfig_cli_fleet_test.go`, `e2e_test.go`, `apimode_test.go`, `secrets_stdin_test.go`; `internal/mail/walk_enable_test.go`; `internal/maintenance/envelope_test.go`; `internal/console/{apiconfig,apistore,configseal,sealkey,fleetsecrets_mint,fleetsecretskey}_test.go`; `internal/objstore/{walk,trace,walk_env}_test.go`; `internal/moves/archive/archive_test.go`) → `appconfigtest.Open(t, …)`.
  - `package appconfig` tests calling `Open` → `openP256ForTest`.
  - The remaining tests the compiler names in hostfiles, archive, activator and host.
- Create: `internal/hostfiles/sealed_csb3_test.go`, `internal/moves/archive/csb3_test.go`
- Create: `internal/appconfig/keys_guard_test.go`, `internal/appconfig/testdata/keysguard/{inpkg,funcvalue,aliased,testsupport}/*.go`

**Interfaces:**
- Consumes: `Keys`, `LoadKeys`, `OpenKeys`, `EnvelopeVersionOf`, `ErrNoKEMKey` (Task 3); `appconfigtest.Keys`, `appconfigtest.Open`.
- Produces:

```go
// appconfig: Open(priv, b, env) no longer exists in production code.

// hostfiles
const sealedV3 = "v3" // Entry.Sealed for an item whose object is a CSB3 envelope
func NewItemSealer(keys appconfig.Keys, b appconfig.Binding, host string) (*ItemSealer, error) // refuses keys.P256() == nil: the MAC and the CSB2 seal need it

// archive
func Open(sealed io.Reader, sealedDataKey string, keys appconfig.Keys, b appconfig.Binding, w io.Writer) error
func Verify(sealed io.Reader, m Manifest, keys appconfig.Keys, b appconfig.Binding) error
func seal(plain io.Reader, wrap func(dataKey []byte) (string, error), w io.Writer) (sealedDataKey, sealedSHA string, err error) // Seal = seal with SealBound

// activator
ExecBackend.EscrowKeys appconfig.Keys // was EscrowKey *ecdh.PrivateKey; "no key" is EscrowKeys.P256() == nil

// host
func haEscrowKeys(getenv func(string) string) appconfig.Keys // was haEscrowKey(raw string) *ecdh.PrivateKey
func carriedEnv(f *os.File, m archive.Manifest, keys appconfig.Keys, bind appconfig.Binding, tmp, host string) ([]byte, error)
func openAndExtract(f *os.File, m archive.Manifest, keys appconfig.Keys, bind appconfig.Binding, dir, envPath string) error
```

Rules:
- `ReadSealed` accepts marker `"v2"` or `"v3"`. The envelope's version must match the marker (`v2` ↔ `CSB2`, `v3` ↔ `CSB3`), else it is refused "marker and envelope disagree"; then `appconfig.OpenKeys(keys, binding, body, "")`. The v1 refusal stays.
- `sealedMatches` accepts `"v2"` or `"v3"`, so an R box never rewrites an unchanged `CSB3` item back to `CSB2`. `StageSealed` still writes `v2`/`CSB2`: box-local `CSB3` writers are slice 1b.
- Archive `Open`: the data key must be `CSB2` or `CSB3` (this replaces the `"CSB2"` literal twin), then `appconfig.OpenKeys(keys, b, key, "")`; v1 is still `ErrSealed`. `Seal` still seals `CSB2`.
- Old nil gates (`b.EscrowKey == nil` at hafiles.go:185 and escrow.go:475, :1592) become `.EscrowKeys.P256() == nil`, found by the compiler as in Task 5.
- Sites that stay on `appconfig.ParsePrivateKey` (a P-256 fingerprint or validation only, no opener):
  - `edgesFileSecretsFP` (edgesfile.go:1322);
  - `(*managedProber).installedKeyFP` (managedprobe.go:119);
  - `(*groupMaintenanceCommand).localConfiguration` (group_maintenance_prepare.go:75);
  - `(FleetKey).Validate` (internal/managedboot/fleetkey.go:72);
  - root `secretsKeyFingerprint` (appconfig_cli.go:1655).

  `moves.ReportKeyFromSecrets` (claimmoveaccess.go:176, moveswakesource.go:127) computes MACs and stays as it is.

**The one-place guard**, `TestBoxOpenersUseLoadedKeys` (`internal/appconfig/keys_guard_test.go`), follows `internal/console/sealkey_guard_test.go`'s method:
- Load with `golang.org/x/tools/go/packages` for linux/amd64, non-test files only: every package that imports `internal/appconfig`, `internal/appconfig/appconfigtest` or `internal/secretseal`, plus those three.
- Collect uses by object identity (`types.Info.Uses` → `*types.Func`, `Origin().FullName()`), so a call, an aliased import, a same-package reference and a function value all count. Record each with its enclosing function's `FullName` ("" at package level).
- Rules, each allowlisted by enclosing function and nothing else:
  - `internal/appconfig.openP256`: only in `internal/appconfig.OpenKeys`;
  - `internal/secretseal.Open`: only in `internal/appconfig.OpenKeys`;
  - `internal/secretseal.OpenSuite`: only in `internal/secretseal.Open` (the CSB3 opener). Task 9 adds `internal/maintenance.Open` (the CME2 opener) as the one other entry;
  - **`Keys` is built in one place** (the `Sealer` field and literal checks at `internal/console/sealkey_guard_test.go:250`, applied to `appconfig.Keys`, with fields found by object identity):
    - a composite literal of `appconfig.Keys` with any element appears only in `internal/appconfig.LoadKeys` (an empty `Keys{}` is the zero value, which holds no key, and is allowed anywhere);
    - a write of a `Keys` field (assignment, increment, address-of, range target, as `sgWrites` marks them) appears only in `LoadKeys`;
    - a read of a `Keys` field appears only in `LoadKeys`, `Keys`' own methods (`P256`, `KEM`, `KEMProblem`, `None`) and `OpenKeys`;
    - `Keys` has no exported field;
  - `internal/appconfig.Open` must not be declared in non-test code (the "targets resolve" subtest asserts it is absent);
  - `internal/appconfig.ParsePrivateKey`: only in `internal/appconfig.LoadKeys` and the five functions above;
  - no non-test package other than `appconfigtest` imports `internal/appconfig/appconfigtest`, and `appconfigtest`'s functions are reachable only from `_test.go` files.
- Subtests:
  - "targets resolve": `OpenKeys`, `openP256`, `secretseal.Open`, `secretseal.OpenSuite`, `LoadKeys`, `Keys`' four methods and every allowlisted function exist, and `appconfig.Open` does not;
  - "Keys has no exported field": as the `Sealer` subtest does;
  - "every use is allowed": the scan finds `LoadKeys`' own populated literal exactly once (non-vacuity, as the seal guard checks `NewSealer`'s);
  - "fixtures are named": seven fixtures are overlaid and each must be named, with nothing else:
    - `inpkg` → `internal/appconfig/zz_keysguard_inpkg.go`: `func renderP256Only(priv *ecdh.PrivateKey, b Binding, raw []byte) { openP256(priv, b, raw, true) }` — the negative fixture **inside `appconfig`**;
    - `keyslit` → `internal/appconfig/zz_keysguard_keyslit.go`: `func dropKEM(k Keys, b Binding, env string) ([]byte, error) { return OpenKeys(Keys{p256: k.P256()}, b, env, "") }`. It must be named as a populated `Keys` literal and as a `Keys.p256` write outside `LoadKeys`;
    - `keyswrite` → `internal/appconfig/zz_keysguard_keyswrite.go`: `func stripKEM(k Keys) Keys { k.kem = nil; return k }`. It must be named as a `Keys.kem` write outside `LoadKeys`;
    - `opensuite` → `internal/host/zz_keysguard_opensuite.go`: `var pqSuite = secretseal.OpenSuite` at package level, and a call of `secretseal.OpenSuite` inside a function;
    - `funcvalue` → `internal/host/zz_keysguard_funcvalue.go`: `var pqOpen = secretseal.Open` at package level, and `f := appconfig.ParsePrivateKey` inside a function;
    - `aliased` → `internal/hostfiles/zz_keysguard_aliased.go`: `ss "…/internal/secretseal"`, `ss.Open(...)`;
    - `testsupport` → `internal/host/zz_keysguard_testsupport.go`: a non-test import of `appconfigtest`;
  - "build-constrained files": the `sgIgnoredFiles` walk, for files that import `internal/appconfig` or `internal/secretseal`.

- [ ] **Step 1: Write the failing reader tests.**

```go
// internal/hostfiles/sealed_csb3_test.go
func TestReadSealedOpensCSB3(t *testing.T)             // entry Sealed "v3", object = secretseal.Seal(...) of plain, PlainMAC = s.MAC(item, plain):
                                                       // ReadSealed with both keys == plain; with P-256-only keys:
                                                       // *SealedOpenError and errors.Is(err, appconfig.ErrNoKEMKey)
func TestReadSealedMarkerMustMatchEnvelope(t *testing.T) // v2 + CSB3 body, v3 + CSB2 body, v3 + v1 body: each refused, nothing returned
func TestReadSealedStillOpensCSB2(t *testing.T)        // a StageSealed item reads back as before
func TestSealedAcknowledgedAcceptsV3(t *testing.T)     // a v3 entry with the right MAC is acknowledged; StageSealed leaves it untouched
func TestNewItemSealerNeedsP256(t *testing.T)          // KEM-only keys -> error, no panic

// internal/moves/archive/csb3_test.go
func TestOpenCSB3DataKey(t *testing.T)   // seal(plain, wrap via secretseal.Seal, w): Verify and Open with both keys succeed and round-trip;
                                         // with P-256-only keys: errors.Is(err, ErrSealed)
func TestOpenStillRefusesV1DataKey(t *testing.T) // seal with a SealUnbound wrap -> ErrSealed
```

The spec's "a real CSB3 archive lands through `moveslandinstall.go:423`" needs a `CSB3` archive writer, which is slice 1b; this slice tests the reader at the archive boundary.

- [ ] **Step 2: Write the guard and its fixtures** as above.

- [ ] **Step 3: Run to verify they fail.** `go test ./internal/hostfiles/ ./internal/moves/archive/ -run 'CSB3|V3|MarkerMust|V1DataKey|NeedsP256' -count=1` → FAIL. `go test ./internal/appconfig/ -run TestBoxOpenersUseLoadedKeys -count=1` → FAIL (`Open` still declared; `hostfiles` and `archive` still call it).

- [ ] **Step 4: Implement** hostfiles and archive per the rules, then the host and activator sites, then delete `appconfig.Open`, then migrate every test the compiler names (the lists above).

- [ ] **Step 5: Run.**

```bash
go build ./... && GOOS=darwin go build . && GOOS=windows go build .
go test . ./internal/appconfig/... ./internal/hostfiles/ ./internal/moves/archive/ ./internal/host/ ./internal/activator/ ./internal/console/ ./internal/mail/ ./internal/maintenance/ ./internal/objstore/ -run '^$' -count=1
go test ./internal/hostfiles/ ./internal/moves/archive/ -count=1
go test ./internal/appconfig/ -run TestBoxOpenersUseLoadedKeys -count=1
go test ./internal/activator/ -run 'Escrow|HAFiles|Seal' -count=1
go test ./internal/host/ -run 'Moves|Relocat|Escrow|TestAgentWiresTheHAWake|TestHAEscrowKey' -count=1
go test ./internal/console/ -run 'TestOnlySealKeyForBuildsSealers|FleetSecretsKey' -count=1
```

Expected: every package compiles; the targeted runs PASS, and `TestBoxOpenersUseLoadedKeys` names all seven fixtures.

- [ ] **Step 6: Commit.** `git commit -m "box: escrow and archives open CSB3; one production opener"`

---

### Task 7: Every console writer refuses `CSB3`; fleet branch checks exactly `CSB2`

**Per-task review: yes (the console config write door).**

**Files:**
- Modify: `internal/console/configwrite.go` (codes :43-59, `configCheckSealedTo` :342-381)
- Modify: `internal/console/envcopy.go` (:86 field, :200 copy, :340-342 map), `internal/console/envsave.go:209`
- Modify: `internal/appconfig/owned.go` (`claimRawForkEnvironment` :254-300), `internal/console/apienv.go:340-352`
- Modify: `internal/console/configwrite_test.go` (`TestWriteConfigNeverEchoesContent` :112-238), `internal/console/envform_test.go:659`
- Create: `internal/console/configwrite_csb3_test.go`, `internal/appconfig/owned_csb3_test.go`

**Interfaces:**
- Consumes: `appconfig.EnvelopeVersionOf`, `EnvelopeCSB2`, `EnvelopeCSB3` (Task 3).
- Produces:

```go
configRefusalSealedFormat configRefusalCode = "sealed-format"
envPageCopy.RefSealedFormat string
// appconfig
type ForkFormatError struct {
	Vars    []string // sorted names of retained CSB3 vars that pass ValidVarName; only these are ever printed
	Invalid int      // retained CSB3 vars whose stored name fails ValidVarName; counted, never printed
}
func (e *ForkFormatError) Error() string // valid names, then a fixed phrase for Invalid > 0 (Task 2 copy item 4)
```

Rules:
- **Write door.** At the top of `configCheckSealedTo`, before `chooseSealKey` and its early `return nil` for a console with no deployment key, refuse the first sorted secret whose envelope is `CSB3` with `configRefusalSealedFormat` (Task 2's sentence). A comment says slice 2 replaces this with the activation record's per-placement rule (spec decision 8).
- **Fleet branch.** Replace `case !appconfig.EnvelopeBound(v.Envelope)` (:377) with `case appconfig.EnvelopeVersionOf(v.Envelope) != appconfig.EnvelopeCSB2`, keeping `configRefusalSealedOld` and its sentence.
- **Form.** `envsave.go:209` adds `configRefusalSealedFormat` to the "clear every secret on the page" group.
- **Fork** (spec decision 12, pre-activation half): in `claimRawForkEnvironment`, after `dst.Vars` is built from the source minus `strip` and before `putManifestAt`, any retained secret whose `EnvelopeVersionOf` is `CSB3` returns `*ForkFormatError` naming them, and the destination is never created. A stripped `CSB3` var is no obstacle. `CSB2` and v1 forks are unchanged. The check is inside the same app mutation that reads the source, so it sees exactly the vars the destination would get. `apienv.go` maps `errors.As(err, &*ForkFormatError)` to 409 with Task 2's fork sentence. The sentence lists only `Vars` (names passing `ValidVarName`), plus the fixed phrase for `Invalid`; a stored name that fails validation never reaches the response or a log line.

- [ ] **Step 1: Write the failing tests:**

```go
func TestConfigWriteRefusesCSB3EveryPlacement(t *testing.T) // placed nowhere with a deployment key; placed nowhere, console without one;
        // fleet with sealed_to = fleet fp; fleet with sealed_to = a KEM fp -> each ref.Code == configRefusalSealedFormat, ref.Var set, bucket unchanged
func TestConfigWriteMixedCSB3RefusedWhole(t *testing.T)     // one PUT {A: CSB2, B: CSB3} -> refused on B; A not stored
func TestConfigWriteFleetAcceptsExactlyCSB2(t *testing.T)   // fleet: CSB2 -> stored; v1 -> configRefusalSealedOld (unchanged); CSB3 -> configRefusalSealedFormat
func TestEnvFormRefusesCSB3(t *testing.T)                   // a crafted form post carrying a CSB3 envelope renders RefSealedFormat, secrets dropped from the draft
func TestAPIEnvForkRefusesRetainedCSB3(t *testing.T)        // POST fork of an environment holding a CSB3 secret -> 409 naming the var, not the envelope;
                                                            // GetEnvironment(to) not found afterwards
func TestAPIEnvForkRefusalNeverEchoesBadNames(t *testing.T) // source written by raw Put with CSB3 vars "GOOD" and "A\nB\x1b[2J":
                                                            // 409; the body contains "GOOD" and the fixed invalid-name phrase, and neither
                                                            // "A\nB" nor "\x1b"; the captured log does not contain them either; GetEnvironment(to) not found
```

```go
// internal/appconfig/owned_csb3_test.go
func TestForkRefusesRetainedCSB3(t *testing.T)   // *ForkFormatError{Vars: ["B"]}; destination absent
func TestForkFormatErrorHidesInvalidNames(t *testing.T) // retained CSB3 vars "B" and "x y": *ForkFormatError{Vars: ["B"], Invalid: 1};
                                                 // Error() contains "B" and not "x y"; destination absent
func TestForkAllowsStrippedCSB3(t *testing.T)    // strip = ["B"] (the CSB3 var) -> fork succeeds; destination lacks B
func TestForkCopiesCSB2AndV1Unchanged(t *testing.T) // CSB2 and v1 vars copied verbatim, as TestForkStaysInItsOwnAccountAndApp expects
```

In `TestWriteConfigNeverEchoesContent`, add a real `CSB3` write to the outcome table, sealed with `secretseal.Seal` to a test KEM key for the fleet app `shop`:

```go
outcome{"sealed format", write("shop", "", nil, secret(csb3, kemFP), nil), configRefusalSealedFormat, []string{csb3}},
```

Then add `configRefusalSealedFormat` to that test's exercised-code list (:226-231) and to `envform_test.go:659`.

- [ ] **Step 2: Run to verify they fail.** `go test ./internal/console/ -run 'CSB3|FleetAcceptsExactlyCSB2|TestWriteConfigNeverEchoesContent' -count=1` and `go test ./internal/appconfig/ -run 'Fork' -count=1` → FAIL.

- [ ] **Step 3: Implement.**

- [ ] **Step 4: Run.** `go build ./... && go test ./internal/console/ -run 'ConfigWrite|WriteConfig|EnvForm|EnvSave|HuntH3|APIConfig|APIEnv|Fork' -count=1 && go test ./internal/appconfig/ -run Fork -count=1` → PASS.

- [ ] **Step 5: Commit.** `git commit -m "console: refuse CSB3 config writes and forks before activation"`

---

### Task 8: Config write caps to 1 MiB

**Files:**
- Modify: `internal/console/apiconfig.go:52-59` (the comment and `configPutMaxBytes`)
- Modify: `internal/console/apiconfig_test.go` (beside `TestAPIConfigPutLargeEnvelope` :889), `internal/console/envformgate_test.go` (beside :340)

**Interfaces:** `const configPutMaxBytes = 1 << 20`. `envform.go:695` and `teamdoors.go:67` (`teamScopeBodyMax`) follow it with no edit. The comment gives the reason: a `CSB3` envelope is about 2.3 KB in base64, so 1 MiB holds about 450 per atomic write (spec decision 15).

- [ ] **Step 1: Write the failing tests:**

```go
func TestAPIConfigPutAtCap(t *testing.T)  // a PUT body of exactly configPutMaxBytes bytes (one env var, value padded so the JSON
                                          // is exactly that long, ValidVarValue-legal) -> 200, stored; configPutMaxBytes+1 -> 413, nothing stored;
                                          // assert configPutMaxBytes == 1<<20
func TestEnvFormAtCap(t *testing.T)       // a form post of exactly configPutMaxBytes bytes is not refused as too large; +1 is ("This form is too large.")
```

- [ ] **Step 2: Run to verify they fail.** `go test ./internal/console/ -run 'AtCap' -count=1` → FAIL (a 1 MiB body is 413 today).

- [ ] **Step 3: Implement.**

- [ ] **Step 4: Run.** `go build ./... && go test ./internal/console/ -run 'AtCap|LargeEnvelope|EnvFormGate|TeamScope' -count=1` → PASS.

- [ ] **Step 5: Commit.** `git commit -m "console: config writes take up to 1 MiB"`

---

### Task 9: `CME2` replaces `CME1`

**Per-task review: yes (envelope crypto).**

No production caller exists. `internal/maintenance` is imported only by `internal/maintenanceexec`, which nothing imports and which uses only `Input`, `LaunchContext`, `EncodeLaunch`, `EncodeInput`, `MaxArguments`, `MaxInputBytes` and `MaxResultBytes`. Confirm with `grep -rln '"github.com/carlosframework/platform/internal/maintenance\(exec\)\?"' --include=*.go .` before starting.

**Files:**
- Modify: `internal/maintenance/envelope.go`, `result.go:61-90`, `input.go:101-127`
- Modify: `internal/maintenance/envelope_test.go`, `result_test.go`, `input_test.go`
- Delete: `internal/maintenance/testdata/envelope-vector.json`, `internal/maintenance/testdata/generate-vector.mjs`
- Create: `internal/maintenance/testdata/cme2-open-v1.json` (immutable), `cme2-seal.json` (updateable)
- Modify: `implementation/maintenance-protocol/schemas.json` (:81-82, :215, :856, :917, :1149, :1196), `implementation/maintenance-protocol/proposal.json` (:59, :166, :223, :232, :316)
- Modify: `internal/console/sealkey_guard_test.go` (allowlist row)

**Interfaces:**
- Consumes: `secretseal.PublicKey`, `PrivateKey`, `SealSuite`, `OpenSuite`, `EncSize`, `TagSize` (Task 1).
- Produces:

```go
const EnvelopeVersion uint32 = 2
const envelopePrefix = "CME2"
const envelopeOverhead = len(envelopePrefix) + secretseal.EncSize + secretseal.TagSize // 1685, the one place
var envelopeInfo = append([]byte("carlos-maintenance-v2"), 0x00, 0x51)
func RecipientFingerprint(pub *secretseal.PublicKey) (string, error) // hex(sha256(pub.Bytes())): CME1's rule on the new key
func Seal(pub *secretseal.PublicKey, b Binding, plaintext []byte) (string, error)
func Open(priv *secretseal.PrivateKey, b Binding, envelope string) ([]byte, error)
func SealResult(pub *secretseal.PublicKey, binding Binding, body []byte) (string, error)
func OpenResult(priv *secretseal.PrivateKey, binding Binding, sealed string) ([]byte, error)
func SealInput(pub *secretseal.PublicKey, binding Binding, in Input) (string, error)
func OpenInput(priv *secretseal.PrivateKey, binding Binding, sealed string) (Input, error)
```

`maintenance.Open` opens maintenance envelopes, not secrets envelopes, and goes through `secretseal.OpenSuite`. It is the one production reference to `OpenSuite` outside `secretseal.Open` that Task 6's guard admits, and this task adds that row.

Rules:
- Wire: `base64("CME2" || enc || ct)`. The AAD is `bindingAAD` unchanged, except that the prefix field reads `"CME2"` and `Version` must be 2.
- `Open` keeps every refusal it has (strict and canonical base64, `len(raw)` within `[envelopeOverhead, envelopeOverhead+MaxEnvelopePlaintext]`, the prefix, a nil key) and maps every failure to `ErrEnvelope`.
- `OpenResult`'s encoded ceiling is `base64.StdEncoding.EncodedLen(envelopeOverhead + MaxResultBytes)`.
- `sealWith` goes; the sealing expectation uses `cryptotest.SetGlobalRandom`.
- Protocol contract (computed, matching CME1's own derivation):
  - `public_key`: min and max 2220 (`base64(1665)`);
  - every input-envelope `maxLength`: 100740 (`base64(73868 + 1685)`);
  - every result-envelope `maxLength`: 89628 (`base64(65536 + 1685)`).
- `proposal.json`:
  - :59 and :166 say `CME2`, MLKEM1024-P384/HKDF-SHA384/AES-256-GCM, and a recipient fingerprint over the KEM public key bytes;
  - :223 says `SealInput with binding Version2/DirectionInput`;
  - :232 says `CME2 success`;
  - :316 says `CME2 overhead1685 yields100740` (keeping that line's spelling style).

The old vector was produced independently with Node/OpenSSL. Nothing in this toolchain implements MLKEM1024-P384 HPKE independently of Go, so the replacement splits the job. Task 1's draft vectors check the HPKE layer. Here the immutable opening fixture pins CME2's own parts: literal AAD bytes and framing, opened through raw `crypto/hpke` with the literal `info`.

- [ ] **Step 1: Write the failing tests:**

```go
func TestEnvelopeOpeningFixture(t *testing.T)      // testdata/cme2-open-v1.json {provenance, ikm_hex, binding, aad_hex, plaintext, envelope}:
                                                   // bindingAAD(binding, pub) == aad_hex; Open(envelope) == plaintext. No update flag.
func TestEnvelopeOpeningFixtureLiteral(t *testing.T) // re-derive aad_hex byte by byte from the binding in the test; split the envelope by hand;
                                                   // raw crypto/hpke NewRecipient(enc, priv, HKDFSHA384(), AES256GCM(), literal info bytes).Open(aad, ct) == plaintext
func TestEnvelopeSealingExpectation(t *testing.T)  // testdata/cme2-seal.json: SetGlobalRandom(rand_seed) then Seal == envelope (-update-cme2-seal rewrites only this file)
func TestResultAtAndOverLimit(t *testing.T)        // SealResult(body of MaxResultBytes) -> OpenResult returns it;
                                                   // SealResult(MaxResultBytes+1) -> ErrResult;
                                                   // Seal(result binding, MaxResultBytes+1 bytes) then OpenResult -> ErrResult;
                                                   // envelopeOverhead == 4+1665+16
func TestEnvelopeCannotCrossAppconfigPurpose(t *testing.T) // rewritten: one KEM key; a CSB3 envelope does not open as CME2, and a CME2 envelope's
                                                   // raw bytes relabelled "CSB3" do not open with appconfigtest-built Keys through appconfig.OpenKeys
func TestProtocolSchemaFitsCME2(t *testing.T)      // parse implementation/maintenance-protocol/schemas.json: recipient.public_key min/max == len(base64 of a real
                                                   // public key); every input_envelope maxLength >= len(SealInput of the maximal 32-argument input);
                                                   // every result_envelope maxLength >= len(SealResult of MaxResultBytes)
func TestProposalNamesNoCME1(t *testing.T)         // implementation/maintenance-protocol/proposal.json contains neither "CME1" nor "binding Version1"
```

Keep and port `TestEnvelopeEveryBindingField`, `TestEnvelopeLengthPrefixesPreventFieldConcatenation`, `TestEnvelopeDirectionsAndFreshness`, `TestEnvelopeRejectsEveryTamperedByteAndNoncanonicalInput` (sampling every 97th byte of the 1.7 KB envelope instead of all of them, plus every byte of the last 32), `TestEnvelopeLimitsAndInvalidConfiguration` and the input tests, all moved to the new key types.

**The missing-padding case needs its own envelope** (envelope_test.go:160 puts `base64.RawStdEncoding.EncodeToString(raw)` in the refusal table). The fixture's 25-byte canary gives a 1,710-byte raw envelope, which is divisible by three, so its unpadded spelling *is* its canonical spelling and the test would demand success and failure for one string. Remove that entry from the shared table. Add a case that seals a 26-byte plaintext (raw 1,711 bytes), asserts `strings.HasSuffix(canonical, "=")` as a precondition (`t.Fatal` otherwise), and then asserts that `strings.TrimRight(canonical, "=")` is refused. Name it `TestEnvelopeRefusesMissingPadding`.

- [ ] **Step 2: Run to verify they fail.** `go test ./internal/maintenance/ -count=1` → FAIL.

- [ ] **Step 3: Implement.** Produce both fixtures from one run (ikm `0x20..0x3f`, `rand_seed` 2, the old binding with `Version: 2` and the new `Recipient`), delete the two old testdata files, update `schemas.json` and `proposal.json`, add `sealGuardAllowed[sgModule + "/internal/maintenance.Seal"] = {sgSecretSealSuite}`, and add `internal/maintenance.Open` as the second allowed enclosing function for `internal/secretseal.OpenSuite` in `TestBoxOpenersUseLoadedKeys`.

- [ ] **Step 4: Run.**

```bash
go build ./... && go build ./internal/maintenanceexec/
go test ./internal/maintenance/ -count=1
go test ./internal/console/ -run TestOnlySealKeyForBuildsSealers -count=1
go test ./internal/appconfig/ -run TestBoxOpenersUseLoadedKeys -count=1
python3 -I -m json.tool implementation/maintenance-protocol/schemas.json >/dev/null && python3 -I -m json.tool implementation/maintenance-protocol/proposal.json >/dev/null
```

Expected: PASS, and both files parse.

- [ ] **Step 5: Commit.** `git commit -m "maintenance: CME2 (MLKEM1024-P384) replaces the unwired CME1"`

---

### Task 10: Whole-branch checks

- [ ] **Step 1: Format and vet.** `gofmt -l .` → no output. `go vet ./...` → clean.
- [ ] **Step 2: Cross builds.** `GOOS=darwin GOARCH=arm64 go build ./...`, `GOOS=windows GOARCH=amd64 go build ./...`, `sh .amadan/ci.d/25-wasm` → all exit 0.
- [ ] **Step 3: Binary size.** `GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -ldflags "-s -w" -o "$TMPDIR/carlos" . && wc -c "$TMPDIR/carlos"` → under 70,000,000 (`.amadan/ci.d/20-cross@5`). Note the growth in the branch description, then remove `$TMPDIR/carlos`.
- [ ] **Step 4: Code health.** `make code-health` → PASS. A file that crosses 3,000 lines is split by concern in this branch.
- [ ] **Step 5: Static checks.** `make staticcheck` → no output.
- [ ] **Step 6: Nothing installs a KEM key.** `git diff origin/main -- infra internal/host/units internal/hostenv scripts | grep -n CARLOS_SECRETS_KEM_KEY` → no output.
- [ ] **Step 7: Commit subjects.** `git log --format=%s origin/main.. | awk 'length > 79'` → no output.

---

### Task 11: Census overlay and the full gate

- [ ] **Step 1:** `make census-card` and read what changed. Expect units in `internal/appconfig`, `internal/hostfiles`, `internal/moves/archive`, `internal/host`, `internal/activator` and the root package (`appconfig_cli.go`, `secrets_status_cli.go`), and new envelopes for `internal/secretseal` and `internal/secretstatus`.
- [ ] **Step 2:** Write the CLAIMS file in `$TMPDIR/pq-slice1a-claims.tsv`: one line per changed unit, `<file>:<unit><TAB><what changed, and which read was added if any>`. The reads to name:
  - `appconfig.LoadKeys` reads `CARLOS_SECRETS_KEM_KEY` from the process environment beside `CARLOS_SECRETS_KEY`. There is no new file, path or tenant input, and no box sets it in 1a.
  - `appconfig.OpenKeys` is the only opener.
  - Escrow `ReadSealed` admits the `v3` marker.
  - Archive `Open` admits a `CSB3` data key.
  - The fork refuses a retained `CSB3` var.
  - Status (CLI only, never root) reads, through the operator's bucket credentials: config manifests (default bundles, environment bundles, instance overlays); the fleet owner records `accounts/*/fleets/*.json` (`FleetKeyFPs`); and the console record at `moves.ConsoleKey` (`directDeploymentFP`, appconfig_cli.go:1516). Both feed recipient classification. Their read failures are reported in `Report.NotRead`.
- [ ] **Step 3:** `make census-propose NAME=pq-slice1a CLAIMS=$TMPDIR/pq-slice1a-claims.tsv` → writes `testdata/plan14-root-reads-pq-slice1a.tsv`, its chain line and `docs/superpowers/notes/census-proposal-pq-slice1a.md`. Then `go test ./internal/provision/ -run 'TestPlan14RootReadCensus|TestCensusScopeIsTheRootBinary' -count=1` → PASS. Remove the CLAIMS file.
- [ ] **Step 4: Full gate, once.** `make test` → PASS. Task 5 touches loops in `internal/host`, so run `make race` once as well.
- [ ] **Step 5: Commit.** `git commit -m "census: overlay for PQ secrets slice 1a"`. The census reviewer (Astra, the other family) and the record on #280 are the coordinator's, together with the whole-branch review.

---

## Not in this plan

**Slice 1b:**
- Floor machinery: the secrets floor object, root arming, the recovery verdict, and `install-channel`'s floor check.
- The `PointLive` fence and the per-box capability-floor acknowledgement.
- Unit environments: the per-unit guard that `UnsetEnvironment` names both keys or neither, `carlos-mailer` stripping `CARLOS_SECRETS_KEM_KEY`, and the `adopt --config-only` `CSB3` delivery test. **Until this lands, no box may hold `CARLOS_SECRETS_KEM_KEY`.**
- `internal/hostenv` and bootstrap admission of `CARLOS_SECRETS_KEM_KEY` (the allowlist, `group.go`'s refusal, the group boot template, the shared parameters).
- The render refusal for a record whose key the box cannot open.
- Box-local `CSB3` writers keyed to the activation record: escrow `StageSealed` writing `v3`, platform-targeted move archives, the real-archive test through `moveslandinstall.go:423`, and escrow conversion (decision 11) with its "left for report" list.
- **Escrow in `carlos secrets status`** (cut from 1a in revision 3): counting escrow by marker, beside escrow conversion. Its inventory must cover every publisher, including routes without a provision record (`internal/activator/escrow.go:1606` walks registry routes), validate record names before fetching bodies, handle a manifest read error before `found`, read escrow settings through the injected environment, and open stores with `lease.NewFilesStore`. Until then `Report.NotMeasured` names escrow.
- The protocol and fingerprint heartbeat report (`secrets_protocol: 1`, the KEM fingerprint).
- The bucket policy for the record, the switching object and the secrets floor, and the activation publisher role.
- The read-only version-history read, and the stale-writer evidence in status that needs it (this slice prints "unknown").

**A later slice (cut from 1a in revision 2):**
- `carlos secrets status` through the console: an operator-only console route with its authorization inventories (`closedDoors`, `testdata/claim-routes.txt`, a read fixture and an operator probe), a CLI deadline matched to the inventory, bounded or paginated detail, and placement established by the console.

**Slice 2 and later:** `genkey -kem`, `prepare`, `activate --check`, the switch, the config GET advert, console/CLI/browser `CSB3` writers and the browser entry point's guard admission, the per-placement write and fork rule keyed to the activation record, `reseal`, reconciler reissue.
