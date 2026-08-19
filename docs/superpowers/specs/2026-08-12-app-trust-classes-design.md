# App Trust Classes: who can see plaintext, and where an app may run

**Date:** 2026-08-12
**Status:** Approved design (Paul, via brainstorming session)
**Implementation status (2026-08-19):** these two specs are merged to `main` ahead of their code so the classification vocabulary is citable. The stage-1/2 implementation — compute provisioner, private-instance walks, `box_hours` accrual, console rent flow — lives on PR #183, which is unmerged, conflicting with `main`, and carries three deploy preconditions. Nothing here describes shipped behaviour except the estate classification in §4, which records apps as they are built today.
**Stage:** 1 of the global-mesh arc (classes → private instances →
contributing fleets → partner placement). This spec is useful standalone:
classes gate placement everywhere, mesh or not.
**Companion:** `2026-08-12-private-instances-design.md` (stage 2 consumes
the host-tier vocabulary defined here).

## Why

The mesh idea — anyone contributing compute, apps placed wherever capacity
exists — only works if the platform can answer one question mechanically:
*what does this box learn by hosting this app?* Today nothing answers it.
Placement is gated by pools and regions (capacity shape), never by data
posture (trust shape).

The 11 factors (11factor.org, canonical text — link, don't copy) already
contain the answer's skeleton. Only **Factor III (Encrypt everything)**
bears on what a host can observe; Factor VII says explicitly that
self-hosting "ought not necessarily be required for security"; Factor III's
closing line — "a weaker version of 'encrypt everything' can also be:
'separate everything'" — is the textual warrant for a non-E2EE tier. So the
class keys on **which** factor posture an app holds, never on how many
factors it employs. The rest of the factors are badges (see §5).

The platform already classifies *services* this way: "blind services — may
hold data, but only data they cannot read" vs "seeing services — process
plaintext, therefore forbidden to hold it" (`2026-08-01-carlos-platform-design.md`
§7, "nothing that sees may store"). This spec is the same idea aimed one
level down, in the same words.

## 1. The classes

Primary axis: **who can read the plaintext of user data.**

| Class | Name | Definition | Who reads user plaintext |
|---|---|---|---|
| **S** | Stateless / static | Holds no user data: a static file tree, or a binary with no persistent user state. | n/a — nothing to see |
| **A** | Host-blind | Keys are held by the user's devices (or explicitly-enrolled member devices). The instance process never holds a key that opens user content. Total compromise of the running host yields ciphertext. | Nobody but the user's own devices and invited members |
| **B** | Operator-sighted (*"sealed single-tenant"*) | User data is sealed everywhere it rests outside the live process — parked DB, WAL replica, blobs. The live instance holds a DEK in memory while awake because unattended automation requires plaintext. Cold artifact leak yields nothing; live-host compromise yields data. | The operator of the running host, while the instance is awake |
| **C** | Host-sighted | The app holds user plaintext at rest as a deliberate, recorded decision — support visibility, SQL over PII, payments. Confidentiality rests on operator policy and tenant isolation, not mathematics. | Anyone with root on the box, or the DB file, at any time |

The B definition is Seapointish's shipped "sealed single-tenant" posture,
adopted verbatim — it is documented, honest about its residual risk, and
tested (`TestNoPlaintextAtRest`). Do not coin a new phrase.

**Ruling (Paul, 2026-08-12): B1/C1 collapse.** The estate contains exactly
two non-E2EE postures — sealed-single-tenant (Seapointish) and host-sighted
(Titogo). Numbered sub-levels below B and C are dropped until a genuinely
distinct third posture ships. (Titogo's relay-KEK token sealing is
credential custody, not user-data sealing; it does not make Titogo B.)

### A-grades: metadata residue

**Ruling (Paul, 2026-08-12): the sub-number inside A grades metadata
residue**, not cloud-dependence as in the original sketch:

- **A1** — the only residue is transport shape: who connects when, object
  sizes, timing. No content-derived, application-level plaintext
  identifiers or relationships at rest. (Slopbox is the estate's only A1
  today: padded fixed-size blobs, encrypted filenames.)
- **A2** — content sealed, plus a **declared, enumerated application-level
  residue** at rest: Keymail's routing headers, Eleven's thread-membership
  graph, Kass's clear log timestamps.

Every A app publishes a **metadata residue statement** (Eleven's README and
Keymail's README are the existing templates). An *undeclared* plaintext
surface is a class violation regardless of intent — the declaration is what
makes the class auditable. Both grades are mesh-eligible; the number is
truth-in-labeling shown to users, not a placement gate.

Note recorded for honesty: a relay-based messenger structurally knows who
shares a thread with whom. A1's "no content-derived metadata" wording is
deliberate so that Eleven can reach A1 by finishing `docs/no-plaintext.md`
while still carrying a one-line thread-membership residue note.

### A/public: public-by-design plaintext

**Ruling (Paul, 2026-08-12).** An A-class app whose plaintext surfaces are
public by design (Woodstar's kind-1 posts — a public microblog) carries the
**`A/public`** flag with those surfaces enumerated. A mesh box hosting
public posts learns nothing a browser doesn't; demoting such apps to B
would misstate the placement consequences. Undeclared plaintext remains a
violation — the enumeration is the contract.

### Class attaches to a workload, not an app

Sidecars force this. Eleven's E2EE instance is A; its operator-run bot
sidecar is an ordinary member whose "device" holds its own key — the
sidecar workload is C. Kass's agent likewise. One app, two placement
answers. The stamp (§6) therefore attaches per workload kind
(instance / sidecar / service / static), with the app-level class defined
as the *most exposed* of its workloads for display purposes.

## 2. Host tiers

Keyed on **who controls the host** — control, not payment (ruling, Paul,
2026-08-12: a platform-provisioned private instance paid for by a customer
is still an operator-controlled box; buying isolation does not change who
holds root).

| Tier | Who controls the box | Examples |
|---|---|---|
| **0** | The deployment operator: operator's hardware or cloud account, operator root. | Flagship boxes, dedicated pools, platform-provisioned private instances |
| **1** | A named legal counterparty under a data-processing agreement; box identity is a minted, revocable fleet token. | Partner fleets (Eleven's boxes, Tito's spare capacity). A customer's own fleet running the customer's own apps is the degenerate case: no third party, no DPA needed. |
| **2** | A stranger. No legal relationship, no recourse, no audit. | Open contribution mesh |

## 3. The placement rule

Classes order `S ≤ A < B < C`; tiers order `2 < 1 < 0`. Placement is legal
iff the box is at least as trusted as the class requires:

| | Tier 0 | Tier 1 (DPA) | Tier 2 (mesh) |
|---|---|---|---|
| **S** | ✓ | ✓ | ✓ |
| **A** (A1, A2, A/public) | ✓ | ✓ | ✓ |
| **B** | ✓ | ✓ | ✗ |
| **C** | ✓ | only where the DPA names the data categories | ✗ |

In the platform's idiom: *nothing that sees may be placed where nobody is
accountable for seeing.*

## 4. The estate, classified

| Workload | Class | Evidence anchor |
|---|---|---|
| Eleven (instance) | **A2** today; A1 when `docs/no-plaintext.md` completes (README still declares metadata in clear as of 2026-08-12) | `messenger/README.md`, `docs/no-plaintext.md` |
| Eleven (bot sidecar) | C | member-keyed sidecar |
| Keymail | A2 (residue: from/to/date routing headers) | `keymail/README.md` |
| Kass (instance) | A2 (residue: clear log timestamps; open item below) | `kass/internal/store/instance.go` |
| Kass (agent sidecar) | C | `kass/CLAUDE.md` |
| Slopbox | A1 | `slopbox/DESIGN.md` (padded, content-blind) |
| Woodstar (relay) | A2 + A/public (public: kind-1 posts; sealed: blobs, DMs) | `woodstar/DESIGN.md` |
| Amadan | A2 pending contradiction (repo one-rule says never-plaintext; story deck says "E2EE optional" — Paul to reconcile) | amadan worktree CLAUDE.md |
| Seapointish | B — the defining example | `seapointish/README.md` |
| Titogo | C — the defining example | `titogo/docs/sign-in.md` |
| carloku.com, platform site, carlosframework.com, story deck, hello | S | static / stateless |

**Open item (Kass):** `sign_in_links.email` is a plaintext address at rest
until expiry, in a registry DB that litestream ships to a bucket. Proposed
rule for every A app's auth surface: a **bounded transient-auth allowance**
— plaintext auth material permitted only with a declared TTL and eviction;
kass's row qualifies once eviction is verified, and the allowance goes in
its residue statement. Needs Paul's confirmation on the kass side.

## 5. Badges, not levels

`self_hostable`, `runs_locally`, `requires_service: [svc/mail, …]`,
`open_source`, `agent_optional` are recorded and displayed but are **not**
inputs to placement. A required cloud dependency changes what a *third
party* learns — a sub-processor question about that service, already
covered by the blind/seeing service classes — not what the hosting box
learns. Factor VII forbids treating self-hostability as a trust level.

## 6. Declaration, stamp, and enforcement

- **Declared** in `apps/<sqid>/<app>/instances.json` (`provision.Manifest`)
  — the object that already exists to be "the policy every record is
  checked against." Additive field `trust_class`; **absence means C, never
  A** — an old manifest can never accidentally become mesh-eligible.
  Workload granularity: `trust_class` for the instance workload,
  `sidecar_trust_class` when a sidecar exists.
- **Mirrored** by the console into a root-key-signed per-app object in the
  `production.json` mould (`{"schema":1, "account", "app", "trust_class",
  "actor", "set_at"}`) — a scoped signing key must not be able to mint a
  class change.
- **S is derived, never declared**: `Kind == "static"` in the release
  manifest, checked by `internal/vet` at promotion. The only class the
  platform can assert without trusting anybody.
- **Enforced** at the two existing placement chokepoints:
  `provision.Reconcile`'s jurisdiction check gains a
  `classAdmitted(cfg.TrustTier, rec.Class)` conjunct, and
  `placeAppTarget` refuses a placement target whose fleet's tier the class
  forbids. Boxes declare `CARLOS_TRUST_TIER=0|1|2` in `host.env` exactly as
  they declare `CARLOS_POOLS`; **an unconfigured box defaults to tier 2**
  (least trusted). Operator-side, a fleet's tier (and DPA reference) is a
  fleet attribute; `fleet_boxes.tags` is the interim display surface.
- **Ratchet (ruling, Paul, 2026-08-12): loosening evicts.** Tightening
  (C→A) applies immediately. Loosening (A→C) triggers re-placement of
  instances off now-illegal hosts before the new class takes effect —
  never grandfathered, mirroring the bake-flag ratchet's stolen-key
  reasoning in the opposite direction.
- **Advisory-first rollout**: divergence between declared class and
  observed reality surfaces as an advisory (the
  `warnExternalSockets` / `adviseBackingMismatches` precedent), hardening
  to refusal once the verification pass (§7) has run clean across the
  estate.

## 7. Verification: promise only what is falsifiable

Verifiable now or nearly:
- **S**: derived from the vetted manifest. Done at promotion.
- **No plaintext at rest, in objects the platform holds**: an A-class app
  registers a canary token; a class-check pass samples the app's parked
  DBs/blobs/WAL in the bucket for it — the family's own test shape
  (Keymail's grep, Amadan's `AMADAN_CANARY_7f3a9`, Seapointish's
  `TestNoPlaintextAtRest`) run platform-side. "Publish their state and see
  what leaks."
- **A-class log obligation**: no user content in logs (logs ship plaintext
  to the bucket via the fleet ACL); same canary sampling applies.

Not verifiable today — the spec must not promise it:
- **No-egress.** There is no network capability and no egress rail
  (`internal/caps` has no such vocabulary; no `IPAddressDeny` anywhere).
  "The app can't phone home" is unfounded until a rail exists.
- **Key custody.** Client-side custody cannot be proven from outside;
  it stays a declaration backed by open source and the app's own published
  canary test.

## 8. Mesh prerequisites this work surfaced (recorded, not solved here)

1. **`CARLOS_SECRETS_KEY` is deployment-wide, present in every host's
   `host.env`, and the adopt pass writes decrypted app env files to disk.**
   A tier-2 box would hold the key to every app's secrets in the
   deployment, class notwithstanding. **The open mesh is not viable at any
   class until secrets are re-keyed per box or per app.** File as its own
   issue; it shapes intervening work.
2. **IP-blindness is currently accidental** — stdlib Rewrite-mode proxying
   drops `X-Forwarded-For` on the tunnel hop, failing safe. The runbook's
   "future fix" to forward it must become a per-tier prohibition: tier 1/2
   boxes never receive client identity.
3. Tier-2 placement additionally awaits the contribution/settlement design
   (stage 3) — this spec only defines the vocabulary it will gate on.

## Out of scope

The mesh itself (registration, settlement, eviction mechanics), DPA
tooling, the secrets re-key design, the egress rail, and any change to how
apps are built. Stage 2 (private instances) is specced separately and
depends only on §2's tier vocabulary.
