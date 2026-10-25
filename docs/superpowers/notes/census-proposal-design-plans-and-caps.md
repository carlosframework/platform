# Census: Plans 1, plan catalog and account limits

Status: APPROVED by Paul (census owner), 2026-10-25, recorded on #280. The
rows keep `rev3=PROPOSED-design-plans-and-caps`: under the #369 process nothing is flipped,
and later overlays re-froze units at these dispositions, so a flip would
move their fingerprints.

Overlay: `internal/provision/testdata/plan14-root-reads-design-plans-and-caps.tsv` (merged as f550afa).

New units: the account_plans store methods (console SQL on its own table, J4 root-input like their store siblings), plans.LoadCatalog (the console reads the operator's CARLOS_PLAN_CATALOG once at start) and the CLI's --sponsored file read (the invoking user). Re-frozen: cmd/console serve and Store.migrate.
