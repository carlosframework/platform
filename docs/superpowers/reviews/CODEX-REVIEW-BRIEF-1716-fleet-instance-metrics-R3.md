# Review brief: branch fix/1716-fleet-instance-metrics, round 3 of 3

Repo carlos/platform, branch `fix/1716-fleet-instance-metrics`.
Under review: the diff `origin/main..fix/1716-fleet-instance-metrics`
at this brief's commit (base 1693bf61c). Round 2 was at 1fb11f78b; the
ruled fix is the commit this brief is in.
Authorities, merged on main: `internal/console/apistatusinstances.go` and
`internal/console/usageattrib.go` (their package comments: the operator
door's gate and the #390 attribution rule),
`docs/superpowers/notes/remote-instance-metrics.md`, and
`internal/host/agent.go`'s `resolveStatusPrefix` (fleet boxes publish under
`fleets/<fleet>/`). Issue: `amadan discuss show carlos/platform 1716`.

You are an independent reviewer. Read the diff, then the code it
touches and calls, and check every claim in its comments against that
code.

## What the change does

`carlos status --instances` (operator-only console door
`GET /api/cli/status/instances`) listed only platform boxes, because
`LoadMetrics` reads only the root `metrics/boxes/`, while fleet boxes
publish under `fleets/<fleet>/metrics/boxes/`. The branch adds a separate
sweep of each registered fleet's prefix, for this door only
(`internal/console/fleetmetrics.go`), with its own cache; adds a FLEET
column, a 48h mean/peak per row, and requests per hour from the
per-instance usage days; and updates the CLI table, help text, golden
file and the census chain.

## Fixed: do not re-argue

- Design accepted by Paul's delegate (carlos-infrastructure-e7, 2026-12-05):
  a fleet box's reading counts as an account's only when that account owns
  the fleet; the box's own overhead (unit matching no instance) is the
  fleet owner's; FLEET column; the operator dashboard (`/fleet/metrics`),
  alerts and owner app pages stay root-only and unchanged; the owner
  Running tab's per-copy rows are a later PR.
- CLI copy (`statusInstancesCopy`, `statusUsage`): approved by Luna review
  under Paul's delegation, the new BoxRefused note included. Do not
  copy-edit it.
- Paul's ruling on stopping rule 2, option 1 (above).

## What to check

1. Trust boundary: a fleet box is customer hardware and writes any tag and
   any unit name under its prefix. Can any fleet-box input put a row under
   an account that does not own that fleet, or under the platform's ops
   account, or let the `--account` filter show one account's rows for
   another? (`fleetStatusRow`, `usageAttribution.attribute`,
   `statusRequestRates`.)
2. No leak into other readers: does anything the fleet sweep reads or
   caches reach `LoadMetrics`, the dashboard, alerts, owner pages or the
   economics passes? Is the refactor of `sweepBox`/`discoverChunks`/
   `discoverBoxes` into `sweepBoxIn`/`discoverChunksIn`/`discoverBoxesIn`
   behaviour-preserving for the root path, including the #336 ETag chunk
   cache and the new `errors.ErrUnsupported` fallback?
3. Cache correctness: `fleetMetricsCache` (mutex held across the sweep,
   keyed by the fleet list, per-fleet chunk caches). Races, stale entries
   when a fleet is deleted or changes owner, a hung store, a panic.
4. Cost: bucket requests per call (fleet listings, chunk GETs, the two
   usage-day GETs per box/account/app) against the S3 request budget work
   in #336. Is anything unbounded?
5. Correctness of `unitWindowStats` (tag filtering, NaN/-1 handling) and
   `statusRequestRates` (window, missing objects, key safety: fleet names
   and boxes reach `usage.InstanceDayKey` and a prefix).
6. Census (you are the cross-family census reviewer under AGENTS.md "The
   census"): card `docs/superpowers/notes/census-proposal-1716-fleet-instance-metrics.md`.
   Give a verdict for the unit `cli.go const statusUsage` and the
   re-pinned envelope `.`; read every changed function in the root
   package (`status_instances.go`, `cli.go`).

## Round 3

Earlier rounds: round 1 at 18e2c597a (`REVIEW-1716-fleet-instance-metrics-R1-astra.md`,
`...-R1-fable.md`, outcome in `REVIEW-FINDINGS-1716-fleet-instance-metrics-R1.md`)
and round 2 at 1fb11f78b (`...-R2-astra.md`, `...-R2-fable.md`, outcome in
`REVIEW-FINDINGS-1716-fleet-instance-metrics-R2.md`).

Round 2 triggered stopping rule 2 (second round in the fault family
"untrusted fleet-box input must not affect availability or cost outside
its own fleet"). **Paul ruled option 1 (2026-12-05, through
carlos-infrastructure-e7): refuse up front.** That is fixed; do not
re-argue the choice. What was ruled, and is now built:

- A strict decoder for fleet chunks only, before any view is built
  (`fleetChunkAdmissible`, `fleetChunkStore` in
  `internal/console/fleetmetrics.go`). A chunk reads as empty unless it has
  at most 120 samples, every sample's time inside the chunk's hour, and at
  most 512 units per sample. The box is reported (`fleet_boxes_refused`,
  and a CLI note).
- Request-rate reads for a fleet row only when the fleet's account has an
  instance record for that app (`statusRequestRates`, `recorded`).
- A guard test (`TestAPIStatusInstancesFleetChunkLimits`,
  `TestFleetChunkStrictDecoderFoldsKeys`; both fail with the decoder
  disabled) and `TestAPIStatusInstancesFleetRatesOnlyForRecordedApps`.

First give one line per P1 and P2 from round 2: resolved, partly, or
not. Check specifically that the limits bound the work the sweep does per
box (series allocation in `buildBoxView`) whatever a box writes, that the
token walk and the decode check cannot disagree in a way that admits a
chunk (key case folding, duplicate keys, nulls), and that a refused chunk
is reported on every sweep and never served from the chunk cache.

This is round 3 of 3. A NOT READY also says whether the P1s share one
cause, and whether refusing the case up front or cutting the feature
would remove them. A fourth round needs Paul's go.

Census: the root package changed again (`status_instances.go`: the
refused-box note and `statusInstancesAnswer`), re-pinned in the same
overlay; the 9B8 digest for `handleAPIStatusInstances` is updated in
`internal/provision/fleet_instance_metrics_1716_census_test.go`.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review. (The
  census, and review of any newly changed security, root, termination
  or production-storage behaviour, still check the fix; see AGENTS.md,
  "Stopping rules".)
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for
  another round.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the section or task, the problem,
the evidence (file:line, verified), the failure scenario, a concrete
fix and the invariant or trust boundary it breaks (that is its fault
family). Then the census verdict per unit and envelope, citing the lines
read. End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites (targeted `go test -run` is
fine).
