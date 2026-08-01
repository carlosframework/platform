# 🤖 Rastrillo — the CARLOS Web Framework

> 🤖 This document was written by an LLM (Claude), on the ideas, instruction,
> and editing of humans, per [factor X](https://11factor.org/#x). It
> synthesizes two brainstorming sessions: this one (2026-08-01, grounded in a
> fresh code survey of all six source apps, then stress-tested against that
> same survey) and an earlier session (recovered from a gist, ~mid-2026) that
> established the codegen/override-by-existence model. Where they conflicted,
> resolutions are noted inline.

**Status:** Draft, pending user review. Revised 2026-08-01 after (1) a
stress-test pass checking every section against the six source apps'
actual code, and (2) naming the framework `rastrillo` ("rake," Spanish)
after `carlos` (reserved for the platform CLI), `flint`, `chassis`, and
`dibber` each turned out to collide with existing Go projects (§13).

**Relationship to the platform:** the [platform design](2026-08-01-carlos-platform-design.md)
defines the substrate apps run on; this document defines **the shape of an
app** — the way the twelve factors stood beside Heroku. An app built on this
framework declares a manifest the platform already understands (storage
ownership, serving class, service needs); the two vocabularies are meant to
read as one system, not two.

## 1. Purpose

A Go web framework, extracted — not designed on a whiteboard — from six apps
(Eleven, Keymail, Woodstar, Slopbox, Kass, Tito) that kept independently
reinventing the same shapes. Concretely, this document's job is to turn six
duplicated things into one shared thing:

| Duplicated today (found by repo survey) | Becomes |
|---|---|
| `internal/carlos` reimplemented from scratch in titogo, kass, slopbox | *(platform's job — activator/host agent, already specced)* |
| `requireAuth`/`requirePerson`/`requireApp` handler-wrapping decorator, same shape in 4 repos | Framework middleware convention |
| `sql.Open` + WAL + `busy_timeout`-before-`journal_mode` + `SetMaxOpenConns(1)`, copied file-to-file | Framework's `rastrillo.Serve` bootstrap |
| ECDH-P256→HKDF→AES-GCM envelope, byte-identical Go+JS in eleven and keymail, pinned only by hand-copied test vectors | `rastrillo/crypto`, one implementation each side, shared golden vectors |
| titogo's `admin_partials.html` component vocabulary — the only app that built one, unique to it | Framework's default component library |
| `internal/webauthn`, independently written in kass and slopbox (ES256/COSE alg -7, no attestation) | `rastrillo/webauthn` (§7) |

Two things the survey found **no existing app doing at all**, both explicit
in the brief: a first-class event-sourced write model (Eleven's append-only
shape is real in production but hand-rolled; kass's `derive.go` is the
closest precedent — `next(spec, events) → session`, a pure reducer), and a
manifest-driven page-composition system. Both are designed fresh here.

## 2. Design principles

Carried from the recovered spec, still load-bearing:

- **Generate and recompile; never interpret at runtime.** The canonical
  manifest is typed Go, not YAML/JSON. A typo'd field is a compile error.
- **Generated code is committed and readable.** Ejecting a file — copying it
  from `gen/` into the hand-written tree — is the escape hatch for
  everything. No plugin system, no hooks, ever.
- **stdlib first.** Go 1.22+ `net/http` mux. No router dependency.
- **Small vocabulary, cheap "no."** The Django-admin discipline: the
  manifest doesn't grow to chase one screen's use case. Outside the
  vocabulary, eject and write plain code.
- **Prefer duplication over the wrong abstraction.** Single-file actions
  push toward duplication on purpose; anything used twice moves to
  `internal/`.

New, from this session's brief and the platform spec:

- **SQLite-forward.** Every app starts embedded; graduation to a server
  engine is the platform's job (§5 of the platform spec), not the
  framework's default.
- **Event-driven by encouragement, not by force.** Commands append events;
  state derives by replay. Apps that don't need it (titogo's shape) never
  touch the event log.
- **E2EE is opt-in per app**, never structural. A non-E2EE app (titogo,
  Tito's dedicated-tier case) imports nothing from the crypto core.
- **One override mechanism for everything.** Actions, templates, and
  queries all eject the same way: a hand-written file at the generated
  path wins, silently, by existence.

## 3. Manifests: typed Go, TOML as sugar

This was the fork between the two sessions — resolved as a combination,
per your direction:

**The canonical manifest is a typed Go struct**, satisfying the recovered
spec's hard constraint (no runtime interpretation, compile-time safety):

```go
// app/manifest/ticket_types.go
var TicketTypes = rastrillo.Resource{
    Name:  "ticket_types",
    Route: "/{slug}/admin/ticket_types",
    Store: rastrillo.Exclusive,               // or rastrillo.Mergeable — §5
    List: rastrillo.List{
        Columns: []rastrillo.Column{
            {Field: "Name", Kind: rastrillo.Text},
            {Field: "Price", Kind: rastrillo.Money},
            {Field: "Sold", Kind: rastrillo.Meter, Render: soldMeter}, // a Go func — only expressible here
        },
        Search: true,
        Filter: []string{"Status"},
    },
    Form: rastrillo.Form{
        Basics:   []rastrillo.Field{{Name: "Name"}, {Name: "Price", Kind: rastrillo.Money}},
        Advanced: []rastrillo.Field{{Name: "MaxPerOrder"}},
    },
}
```

**TOML is an optional serialization of the pure-data subset of the same
struct**, for the common case that needs no custom Go values:

```toml
# app/manifest/ticket_types.toml
name  = "ticket_types"
route = "/{slug}/admin/ticket_types"
store = "exclusive"

[list]
columns = [{ field = "Name", kind = "text" }, { field = "Price", kind = "money" }]
search  = true
filter  = ["Status"]

[form]
basics   = [{ name = "Name" }, { name = "Price", kind = "money" }]
advanced = [{ name = "MaxPerOrder" }]
```

The generator unmarshals TOML into the identical `rastrillo.Resource` Go
value — same validation, same downstream codegen, same collision check. The
two forms are interchangeable inputs to one pipeline, not two systems:
**write TOML for a plain screen; drop to a `.go` manifest the moment you
need a function value** (a custom `ColumnRenderer`, a computed field, a
validator) — TOML simply cannot express a Go closure, so the need for code
is the natural signal to switch files, not a framework rule you have to
remember.

**Manifests are optional, per route.** The survey found two of the six apps
(Eleven, Woodstar) with essentially no server-rendered UI at all — Eleven's
pages are static HTML with client-side ES modules, Woodstar is a pure
client SPA over Go services. Neither app would define more than a handful
of `Resource` manifests, if any. `Resource`/`List`/`Form` generation is
sugar for the CRUD/admin-screen case (titogo's and kass's shape); a plain
`actions/*.go` file that just writes JSON and returns is a completely
normal, first-class way to use the framework — the routing, action
signature, data, and crypto layers (§4–§6) don't assume a manifest exists.
An app can define zero `Resource`s and pair its JSON actions with its own
hand-written SPA, the way Woodstar already does.

**Basics and Advanced generate as two separate POST actions.** Titogo's
production system enforces a specific, named safety property here: "each
tab is its own form posting only its own fields, and the handler scopes
the update accordingly — a basics save can never clobber an advanced
setting" (`docs/design-system.md`). A `Form{Basics, Advanced}` manifest
generates two independent actions (`edit-basics.POST.go`,
`edit-advanced.POST.go`), each scoped to only its own fields — never one
combined save — so this invariant holds by construction, not by
convention.

`rastrillo.Money` is backed by an integer number of cents, never a float —
CARLOS's own non-negotiable, stated site-wide: "a float never touches a
value a person will be held to." The generator rejects a `Money` field
typed as anything but an integer at the SQL/Go boundary.

**Generation is scaffolding-with-skip**, exactly as the recovered spec
describes: the generator emits real files into `gen/` (actions, `sqlc`
glue, `html/template` component wiring); if a hand-written file already
exists at the same computed path in `actions/` or `templates/`, generation
of that one file is skipped. Ejecting is copying the generated file out and
deleting the manifest's claim to it.

## 4. Routing and the action signature

**Filesystem convention**, from the recovered spec, generalized: file path
= URL path, filename suffix = verb, Next.js-style bracket dirs for path
params.

```
actions/orders/[id]/cancel.POST.go   →  POST /orders/{id}/cancel
actions/orders/[id]/edit.GET.go      →  GET  /orders/{id}/edit
```

The generator walks `actions/` plus everything manifests emit into
`gen/actions/`, and builds one `http.ServeMux` (Go 1.22 method+pattern
routes) into `gen/router.go` — mechanically the same mux every one of the
six apps already hand-builds (`mux.HandleFunc("GET /{slug}/orders/{token}",
...)`), just wired by directory walk instead of by hand. **Build fails
loudly on any collision** between a hand-written and a generated path.

**Action signature**, fixed early per the recovered spec's own advice
("decide once, painful to change"):

```go
func Handle(ctx *rastrillo.Ctx, w http.ResponseWriter, r *http.Request)
```

`rastrillo.Ctx` carries the DB handle, logger, the identity the platform's
blind router already resolved (§3 of the platform spec — the framework
never re-implements auth, it *receives* identity), an event appender for
mergeable resources (§5 below), and flash.

**Multi-tenant scope.** Titogo's real handlers take a resolved scope
beyond the fixed three arguments — `func (s *Server) handleX(w, r, ev
*Event)`, an event/account resolved before the handler runs. Rather than
letting per-app needs pressure the signature open, `_middleware.go`
resolves scope onto `ctx.Scope any` (an untyped slot), and the handler
type-asserts it: `ev := ctx.Scope.(*Event)`. The signature stays fixed;
what varies is what middleware puts in the one extension point, which is
exactly what `_middleware.go` cascading is for.

**Middleware** is per-directory `_middleware.go`, cascading down the
`actions/` tree — this directly generalizes the `requireAuth` /
`requirePerson` / `requireApp` decorator every app independently
hand-wrote at its mux call sites, so existing code translates almost
mechanically.

## 5. Data layer

**Bootstrap** (`rastrillo.Serve`) bakes in the fixes the survey found
hand-propagated repo-to-repo, so a new app starts from the corrected
version instead of rediscovering them: `modernc.org/sqlite`,
`busy_timeout` set *before* `journal_mode=WAL` (titogo's fix — reverse
order crashes under concurrent opens), `SetMaxOpenConns(1)`, additive-only
numbered migrations applied at boot.

**Queries** are `sqlc`, colocated: `cancel.sql` next to `cancel.POST.go`,
generated code landing in `gen/`. SQLite is the only target v1 generates
against — Postgres/MySQL portability is the **platform's** concern at
`carlos graduate` time (§5 of the platform spec already puts the burden on
the app author, gated by `carlos vet`), not something the framework
abstracts away up front. (Open question 2, §12.)

**Two store shapes**, and a manifest declares which one a `Resource` uses
— deliberately the same word the platform manifest already uses for
storage ownership, so the two vocabularies are one:

- **`rastrillo.Exclusive`** — plain sqlc CRUD. An action validates, writes,
  returns. This is the Django-admin shape and covers most screens (Tito's
  case: not E2EE, not append-only, dedicated-tier).
- **`rastrillo.Mergeable`** — the Eleven shape, designed fresh here since
  no app has extracted it yet. A command doesn't `UPDATE`; it appends an
  immutable event to the resource's stream (`ctx.Append(stream, event)`).
  A generated, pure `Derive(events) → State` function — literally kass's
  `next(spec, events) → session` pattern, generalized — recomputes the
  read model. Because it's pure and total over the event history: **replay
  works for free** (rebuild state at any point by truncating the event
  list), and **multi-edge works for free** — merging several instances'
  independent streams is exactly the platform's `mergeable` contract
  (many single-writer streams, one deterministic merge), so an app that
  chooses this shape gets write-anywhere replication without writing
  replication code. An app that never needs multi-edge still benefits:
  replay-from-events is a good default even with one writer.

A `Resource` picks one shape; nothing stops an app from mixing shapes
across resources in the same binary (Kass-style: mostly exclusive, with
one mergeable log for the append-only parts of a training programme).

**Blobs and large files are out of scope for both shapes.** Neither fits
Slopbox's core case (a file-storage app) — sqlc rows aren't the right
shape for large binaries. This is left an open question (§12) rather than
designed in prematurely: a `Blob` field type backed by the platform's
object store plus signed URLs is the likely direction, but it isn't
designed here.

## 6. Crypto core

A new shared package, `rastrillo/crypto` (Go) with a JS twin, replacing
what the survey found **already byte-identical but independently
duplicated** in eleven and keymail: ECDH P-256 ephemeral → HKDF-SHA256 →
AES-GCM, wire shape `ephPub(65) ‖ iv(12) ‖ ciphertext`.

```go
Seal(pub PublicKey, plaintext []byte) (Envelope, error)
Open(priv PrivateKey, env Envelope) ([]byte, error)
WrapKey(pub PublicKey, key []byte) ([]byte, error)   // thread/group keys
UnwrapKey(priv PrivateKey, wrapped []byte) ([]byte, error)
DeriveInvite(secret []byte) (id, wrapKey, claimSecret []byte)  // eleven's setup_invite.go shape

Sign(priv SigningKey, msg []byte, context string) ([]byte, error)
Verify(pub SigningKey, msg, sig []byte, context string) bool
```

`Sign`/`Verify` are new relative to the recovered spec's silence on
crypto: keymail's real usage is a **dual keypair**
(`Keypair{SignPriv, BoxPriv}`) — ECDSA P-256 for signing (raw `r‖s`,
WebCrypto-compatible format, verified via `parseECDSAPub`/`verifySig`) is
how an app proves it's authorized to send through a mailbox in keymail's
OAuth flow, alongside the ECDH box keypair for sealing. A crypto core
that only covered `Seal`/`Open` would leave this half of keymail's actual
usage unextracted. The `context` string parameter carries forward
keymail's own convention of domain-separating signatures
(`keymail-attest-v1`, `keymail-env-v1`) so two different signature
purposes in the same app can never be confused for one another.

Golden test vectors are shared between the Go and JS implementations and
checked in both sides' CI — the mechanism keymail already uses internally
for its own Go/JS pair, promoted to the framework level so it protects
five apps instead of one, not zero (the two implementations literally
cannot drift silently once there's one shared fixture instead of five
private ones).

**Invite links** carry a one-time secret in the URL `#fragment`
(`/join/setup#<T>`), which browsers never send to the server — the pattern
is identical across eleven and keymail today and is lifted verbatim.

**Opt-in, structurally.** An app that isn't E2EE (titogo) imports nothing
from this package. An app that is E2EE keeps private keys client-side by
default; server-side use of the Go half is only for apps hosting bot/
sidecar members that hold real keys (eleven's case), matching the
platform's sidecar serving class (§5.4 of the platform spec) exactly —
sidecars already have their own trust domain and sealed key material, the
framework just gives them the primitives to use it.

## 7. Passkeys (WebAuthn)

A second, smaller extraction candidate the survey found: kass and slopbox
each independently wrote their own `internal/webauthn` package, both
verify-only (ES256 / COSE algorithm -7), both explicitly **not** checking
attestation. Same shape, duplicated twice already with zero apps sharing
it — the same pattern that justified the crypto core in §6, at smaller
scale. `rastrillo/webauthn` extracts it: registration-ceremony and
assertion-verification helpers, no attestation checking (matching both
source implementations), used for passkey sign-in.

This is deliberately a separate package from `rastrillo/crypto`, not a
subpackage of it: WebAuthn proves **identity** (is this the browser that
holds the passkey), while the crypto core seals **content** (E2EE
message/thread data). An app can use one without the other — titogo could
adopt passkey sign-in without ever touching E2EE; kass already pairs
passkeys with client-side-only key handling and no server-side crypto
core usage at all.

## 8. Component vocabulary and UI generation

The survey found exactly one app with a real component system: titogo's
`admin_partials.html` plus its `render`/`adminRender` entry points and
`docs/design-system.md`. It is the only proven vocabulary among the six
apps, has been through several rounds of production feedback, and becomes
the framework's default — not because it's Tito's, but because it's the
only one that exists and works. (As §3 notes, this whole section is
sugar an app opts into per route — Eleven and Woodstar would use little
or none of it.)

**Default component library** (subset; full list carries over from
`design-system.md`): `page-header`, `box`, `list-bar`, `list-row`,
`person`, `status-pill` / `badge` / `meter` / `mono`, `detail-list`,
`alert`, `field` family, `toggle-block`, `seg-tabs`, `form-foot`, `menu`,
`confirm`, `modal-route`, `empty-state`, `bulk-select`, `pagination`,
`help-link`. Each is an `{{define "name"}}` partial the generator's output
composes by name — the same mechanism titogo already uses, just shipped as
a library instead of grown in place. A `Resource` manifest maps onto
titogo's own four canonical states (**Blank → List → Show → Edit/New** —
"a screen that wants a fifth state is a design-system change"), so a
`rastrillo.Resource{List: ..., Form: ...}` generates all four without the
author naming them individually.

**Visual skin** is token-based CSS (custom properties, light/dark via
`prefers-color-scheme` plus `data-theme` override, WCAG AA) in the same
structural spirit as `design-system.md` — but framework-neutral, not
Tito's cornflower branding. An app reskins by overriding tokens; component
*structure* is not meant to be forked per app, only its colours and type.

**Zero-JS baseline is a framework non-negotiable**, promoted from a
titogo convention to a hard rule: every generated screen works with
JavaScript disabled (search/filter/sort as GET round-trips, destructive
actions as their own confirm-page URL, modals as their own routes); JS is
progressive enhancement only (spinners, drawers, live dirty-state).

**Override-by-existence extends to templates**, uniformly with actions: a
generated page or component can be ejected into the hand-written
`templates/` tree, and the generator stops regenerating it. One mental
model, one mechanism, for code and markup alike.

**Localization is not designed here.** Titogo generates a distinct
`html/template` set per locale (`templatesFor(code)`, six locales today,
cloned at boot) — the most sophisticated real usage this section is
modeled on, and the current `Resource`/generation design has no locale
dimension at all. Left as open question 6 (§12) rather than guessed at.

## 9. Dev loop and CLI

`rastrillo new <name>` scaffolds a fresh app: `go.mod`,
`cmd/<name>/main.go` calling `rastrillo.Serve(...)`, empty
`app/manifest/` + `actions/`, one starter TOML resource, `gen/` populated
by running the generator once — so `go build` works immediately, with no
separate toolchain step (the shipped artifact stays a single static
binary, the generation step is a dev-time/CI-time concern whose output is
committed, never a deploy-time one).

`rastrillo dev` watches `app/`, `actions/`, `manifest/`; on any change:
regenerate → rebuild → restart. Target save-to-serving under ~2 seconds,
carried directly from the recovered spec. Both `rastrillo dev` and CI call
the same one-shot `rastrillo generate` underneath — one code path, not two.

**Deploying reuses the platform's existing CLI as-is** — `carlos ship`,
`carlos canary`, `carlos promote`, `carlos graduate`, `carlos vet` are
already specced and built in the platform repo; this document does not
propose new deploy verbs. Today's brief mentioned `carlos app create` and
`carlos deploy`; I'm treating that as intent rather than a literal naming
request and mapping it onto the CLI that already exists. If new verbs
really were wanted, that's open question 4 (§12) — say so at spec review
and this section changes.

`carlos vet` (platform-level, unchanged mechanism) gains framework-
contributed checks, run via `rastrillo generate --check`: router/manifest
collision, additive-migration check, mergeable-convergence, line-cap.

## 10. Testing and guard rails

- **Collision check fails the build** — any hand-written and generated
  path landing on the same route or same file.
- **Line-count cap.** Woodstar's actual convention is concrete: 300 lines
  per JS module, 600 for a coordinator-role file (`store.js`), "caps only
  ratchet down." That's the number this framework carries forward for any
  generated or hand-written JS. No equivalent per-file Go cap was found in
  the surveyed repos — left as open question 8 (§12) rather than invented.
- **Mergeable convergence** — N writers, randomized event interleavings,
  one required final state, reusing the exact invariant the platform spec
  already tests at the storage layer (§9), now exercised at the app's
  `Derive` function too.
- **Crypto golden vectors** — shared fixture, both Go and JS sides fail CI
  if either drifts.
- **Zero-JS gate** — a headless-browser pass with JavaScript disabled, on
  top of the platform's existing headless-browser console-error gate
  (§9 of the platform spec).

## 11. Non-goals (v1)

- No plugin/hook/registry system, no runtime scripting (Yaegi or
  otherwise), no reflection-driven routing — the recovered spec's
  discipline, unchanged.
- No general-purpose UI framework. Finite vocabulary; anything outside it
  is a plain ejected file, never a manifest feature grown to fit one
  screen.
- No forced E2EE, no forced event-sourcing — both are per-`Resource`
  choices, not framework-wide postures.
- No new deploy CLI verbs (§9) pending confirmation.
- No cross-engine query abstraction; SQLite-only generation, Postgres
  handled at the platform's graduation boundary.
- No blob/large-file store shape (§5); no localization generation (§8) —
  both deferred to open questions rather than designed prematurely.

## 12. Open questions

1. **TOML library.** A minimal dependency (e.g. BurntSushi/toml) needs
   vetting against the "no needless dependency" ethos, or a small decoder
   gets hand-rolled — deferred to implementation.
2. **sqlc/SQLite portability.** Does `carlos graduate` (platform-level)
   fully own the burden of an app's queries running against both engines,
   or does the framework need a portability lint before that point?
3. **Mergeable ordering default.** Same open question the platform spec
   already carries (§11.1 there): is a generic causal/lamport `Derive`
   order sufficient as the framework default, or does every mergeable
   `Resource` need to supply its own comparator? Eleven's real merge rule
   is still unconfirmed against this shape.
4. **CLI verb naming.** Confirm `carlos app create` / `carlos deploy`
   (today's brief) were loose phrasing for the existing `carlos ship` /
   `canary` / `promote`, not a request for new verbs.
5. **Repo home.** Assumed a new `carlosframework/rastrillo` repo, separate
   from `platform` and `website` — not yet created.
6. **Localization.** Does `Resource` gain a `Locales []string` field with
   the generator cloning template output per locale (titogo's real
   shape), or does i18n stay an app-level concern layered on top of
   generated templates?
7. **Blob/large-file storage.** Does the framework need a third
   store-adjacent concept (a `Blob` field type backed by the platform's
   object store plus signed URLs) for apps like Slopbox, or is this
   entirely out of v1 scope, left to hand-written actions?
8. **Go-side line-cap number.** Woodstar's JS convention is concrete
   (300/600 lines); no equivalent per-file Go cap was found in the
   surveyed repos. Set one fresh, or leave Go files uncapped in v1?

## 13. Naming

The framework needed a name distinct from `carlos` (correctly reserved for
the platform CLI). In order, and why each fell through before landing:

1. **flint** — "what lights the flame." An existing, unrelated Go web
   framework already uses this name (flintgo.netlify.app).
2. **chassis** — the car pun matching CARLOS. `go-chassis/go-chassis` is
   a real, established Go microservice framework — a direct collision.
3. **shasi** — a respelling of chassis to dodge the collision. Search-clean,
   but abandoned mid-decision when a gardening-tool angle came up instead.
4. **dibber** — the small tool that pokes the planting hole; fit "starting
   a new app" well. `laher/dibber` turned out to be a real (if tiny,
   different-domain) Go project — a DB terminal-UI client — so set aside
   rather than risk it.
5. **trug, cloche, secateurs, trellis, trowel, loppers, cultivator,
   twine** — a wider gardening-tool sweep. Several search-clean (trug,
   cloche, secateurs, cultivator); several collided (trellis with a real
   Go microservice framework, trowel with a deprecated but conceptually
   close Sass component-generator toolkit, twine with the well-known
   interactive-fiction tool). Not decided between before the language
   pivoted.
6. **rastrillo** ("rake," Spanish) — landed on after widening the sweep to
   Spanish gardening-tool names. (Not, as an earlier draft of this section
   claimed, a nod to `Carlos` itself — `Carlos` is Portuguese, not
   Spanish.) Checked clean of Go-framework collisions on its own merits.

## 14. Provenance

Extracted from the same six systems as the platform (Eleven, Keymail,
Woodstar, Slopbox, Kass, Tito), synthesizing two brainstorming sessions:
this one (2026-08-01, grounded in a fresh survey of all six repos and the
approved platform design, then stress-tested section by section against
that same survey — §3's manifest-optionality note, §4's scope-resolution
pattern, §6's `Sign`/`Verify` addition, §7's new WebAuthn package, and
§8/§12's localization and blob-storage gaps all came out of that pass) and
an earlier one recovered from a gist (~mid-2026), which established the
codegen, override-by-existence, and filesystem-routing model this document
builds on rather than replaces.
