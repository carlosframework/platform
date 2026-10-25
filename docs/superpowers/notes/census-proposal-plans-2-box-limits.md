# Census: Plans 2, boxes read account limits

Status: APPROVED by Paul (census owner), 2026-10-25, recorded on #280. The
rows keep `rev3=PROPOSED-plans-2-box-limits`: under the #369 process nothing is flipped,
and later overlays re-froze units at these dispositions, so a flip would
move their fingerprints.

Overlay: `internal/provision/testdata/plan14-root-reads-plans-2-box-limits.tsv` (merged as 0235046).

New units: host plansPass (serialised; reads its routes' accounts, control/plans.json and each served account's limits record into a cache) and planIdleFor (answers the activator's idle hook), accepted legacy at telemetrySwitches' J1 root-route disposition. Re-frozen: activator Service.sweepOnce (narrows an idle window only), cmd/console serve, Store.SetAccountPlan. Re-pinned at their authority class: runAgent, fastConvergeLoop, activator type Service.
