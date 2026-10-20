# Census: the console account switcher's filter box

Status: PROPOSED. The one row carries `rev3=PROPOSED-console-switcher-filter`.
The ruling is asked of the census owner on #280.

The branch is `console-switcher-filter`, from main at e0986eab. It changes the
console's account switcher in `internal/console/templates/layout.html`: the
account list scrolls inside the menu, and past seven accounts a filter box
narrows it by name. It adds one census overlay,
`internal/provision/testdata/plan14-root-reads-console-switcher-filter.tsv`,
loaded last in `TestPlan14RootReadCensus`, after moves-offline-fixes. The
record-write census does not change: no record write is added or moved.

## The unit

| unit | change | executing identity | disposition |
|---|---|---|---|
| `internal/console/templates/layout.html` `external` | changed legacy: CSS for a scrolling list and a filter box, one `{{if gt (len .Accounts) 7}}` around two new elements, and inline browser script that filters rows and handles arrow keys. No new template data, no read site, no server-side behaviour | the console (`console.service`), embedded at build time and rendered per request | re-frozen at main's disposition: legacy, accepted-legacy, J4 root-input footing |

The `internal/console/templates` envelope is re-pinned. One frozen
declaration is added, so the seal moves (main's seal is checked first).
