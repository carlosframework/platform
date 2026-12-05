# Review brief: branch fix/1716-fleet-instance-metrics, round 4 (Paul's go)

Repo carlos/platform, branch `fix/1716-fleet-instance-metrics`.
Under review: the diff `origin/main..fix/1716-fleet-instance-metrics`
at this brief's commit (base 1693bf61c). Round 3 was at b569592aa; the
round-4 fix is the commit this brief is in.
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

## Round 4 (Paul's go, 2026-12-05)

Earlier rounds: 1 at 18e2c597a, 2 at 1fb11f78b, 3 at b569592aa; each has
`REVIEW-1716-fleet-instance-metrics-R<n>-astra.md`, `...-R<n>-fable.md`
and `REVIEW-FINDINGS-1716-fleet-instance-metrics-R<n>.md`. Round 3's
findings file ends with Paul's round-4 ruling and what was done.

**Scope: only the round-4 diff, `b569592aa..` this brief's commit**
(`internal/console/fleetmetrics.go` and its test). Fixed, do not
re-argue: Paul's budget of 8,192 samples x units per chunk alongside 120
samples and 512 units a sample; refusing up front (option 1); giving up
ETag reuse for fleet boxes in exchange for no listing.

First give one line per round-3 P1 and P2 (both reviewers): resolved,
partly, or not. Then check:

1. The walk fails closed on every path: can any JSON body reach the
   sweep's decode (`sweepBoxIn`'s `json.Unmarshal` of what
   `fleetChunkStore.Get` returns) with more than 120 samples, 512 units
   in a sample, 8,192 units in all, or a sample outside its hour?
2. Nothing under `fleets/<fleet>/` is listed by the sweep, and the work
   per call is bounded by the registry's active boxes (48 reads each)
   and the limits.
3. `readUsageDayCapped` never holds more than `usageDayReadCap` + 1
   bytes, and no store wrapper falls back to a whole read.

A NOT READY says whether its P1s share one cause, and whether refusing
the case up front or cutting the feature would remove them. A fifth
round needs Paul's go.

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
