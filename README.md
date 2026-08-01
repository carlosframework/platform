# 🤖 CARLOS platform

> 🤖 This document was written by an LLM (Claude), on the ideas,
> instruction, and editing of humans, per
> [factor X](https://11factor.org/#x).

A black-box deployment platform for CARLOS apps: `carlos ship` publishes an
immutable, content-addressed release; the platform places it on instances,
routes to it through a shared edge, and surrounds it with platform-level
glue. One deployment is **one object-store bucket + N hosts running the
`carlos` binary + DNS** — the whole self-hosting story in one sentence. See
[`docs/superpowers/specs/2026-08-01-carlos-platform-design.md`](docs/superpowers/specs/2026-08-01-carlos-platform-design.md)
for the full design.

## Build & test

    make build   # CGO_ENABLED=0 build of the carlos binary
    make test    # go vet, gofmt -l, go test ./...

One static binary plays every role, selected by subcommand: `carlos edge`,
`carlos agent` (edge + activator + release adoption + fleet status, one
process per host), `carlos ship`/`promote`/`rollback`, `carlos vet`. Run
`carlos` with no arguments for the full command list.

## Fleet status

Every deployment computes a fleet status view: how many instances are
running, how busy the boxes are, whether replication is healthy — the
CARLOS analogue of Eleven's own status pages. Each box's agent (`carlos
agent`) writes its own snapshot to the deployment bucket every 5 minutes;
whichever box holds the status lease that tick merges every snapshot into
`status/fleet.json` plus the embedded viewer (`status/index.html`,
`status/status.css`) and republishes all three. The edge serves them back
out through a `kind=status` route, bucket-backed with a short cache — no
release machinery involved, no CAS churn, just "read the key, cache it
briefly, serve it."

Three commitments hold end to end, enforced in the writer rather than the
page: the page publishes only fleet-wide aggregates and band words
(`comfortable`/`busy`/`critical`, `plenty`/`getting-full`/`at-capacity`) —
never raw ratios, hostnames, or machine ids. An unknown reading publishes
loudly as `null`, and a box that has stopped reporting renders `stale`,
never silently dropped. App names are opt-in only, via `carlos add
-status-named`, and everything else folds into one honest `apps_unlisted`
count, so the aggregate never lies by omission.

**Config surface** — every env var this feature reads, gathered here since
no single reader owns the whole contract:

- `CARLOS_STATUS_BUCKET` / `CARLOS_STATUS_PREFIX` / `CARLOS_STATUS_REGION`
  — read by `carlos agent`'s status loop: the bucket each box writes its
  snapshot to and, when it wins the lease, publishes the merged feed to;
  prefix and region also feed the cross-box status-lease election. **The
  serving side (the edge's `kind=status` route and the console's operator
  view) must be pointed at this same bucket** — nothing enforces that
  agreement automatically, publishing and serving are separately
  configured. To make the common case foolproof, an unset
  `CARLOS_STATUS_BUCKET` defaults to `CARLOS_DEPLOYMENT_BUCKET` (an
  explicit `CARLOS_STATUS_BUCKET` still always wins), so a single-bucket
  deployment needs only one env var for both release adoption and status.
  Both unset disables the whole loop — inert until configured, the same
  convention litestream replication uses. **Honest limitation**: that
  default only ever resolves to an S3 bucket — a deployment adopting from
  `CARLOS_DEPLOYMENT_DIR` (no bucket at all) does not publish fleet status
  yet; give it its own `CARLOS_STATUS_BUCKET` if it wants the page.
- `STATUS_BOX_REGION` — also read by `carlos agent`'s status loop: an
  operator-set, coarse region word (e.g. `"EU · Ireland"`) carried onto
  this box's snapshot verbatim; unset omits the field. Free text the
  operator chooses, never derived from cloud metadata.
- `STATUS_HOST` / `STATUS_PUBLIC` — not read by the agent process itself;
  consumed by ops/tofu to decide whether the edge fronts the bucket's
  `status/` prefix with a public hostname. `STATUS_PUBLIC=1` publishes the
  page at `STATUS_HOST`; leaving it unset keeps the feed private, visible
  only to console operators (`console grant -operator <address>`).

**Dry run.** Before pointing a binary at a real bucket, `carlos status
-dry-run <dir>` runs the whole publish pipeline — `CollectBox` →
`WriteBox` → `BuildFleet` → `PublishFleet` — against a scratch directory
stuffed with fixture secrets (hostnames, a machine id, mid-band fractions),
then reads every object it just published back out and fails loudly if any
of them leaked. There is no live-publish CLI verb; the 5-minute loop inside
`carlos agent` is the only publisher.

**Honest limit.** A fully-private deployment (`STATUS_PUBLIC` unset) whose
console happens to be down has no status page at all — the operator's
fallback is reading the object straight out of the bucket:

    aws s3 cp s3://<bucket>/status/fleet.json -

That's the whole story; nothing papers over it.
