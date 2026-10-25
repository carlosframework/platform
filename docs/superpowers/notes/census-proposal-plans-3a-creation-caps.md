# Census: Plans 3a, creation caps

Status: APPROVED by Paul (census owner), 2026-10-25, recorded on #280. The
rows keep `rev3=PROPOSED-plans-3a-creation-caps`: under the #369 process nothing is flipped,
and later overlays re-froze units at these dispositions, so a flip would
move their fingerprints.

Overlay: `internal/provision/testdata/plan14-root-reads-plans-3a-creation-caps.tsv` (merged as 6e8564a).

New units: Store.LiveAppCount and Store.RestoringAppsIn (count the account's own apps rows, J4 root-input). Re-frozen: Server.handleAPICreateApp (plan-cap check under the account lock). Console envelope re-pinned.
