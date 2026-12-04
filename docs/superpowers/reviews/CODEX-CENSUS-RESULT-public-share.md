Census review for `d3de15ab10be16583b3a5e3ca0a6c37022b8a247` against `e210550b1`.

- **`.` — APPROVE.** Read `share_cli.go:45–243`, `system_shares.go:18–77`, and registrations at `commands.go:180` and `system.go:75`, tracing dispatch and API helpers. Registration constructs command nodes without running their handlers. Existing root-run verbs and units do not invoke the new handlers. `system shares stop` sends the supplied host as JSON to the console API; it does not resolve, dial, or open that host locally. Existing credential resolution, request deadlines, and redirect refusal remain intact.

- **`internal/share` — APPROVE.** Read `share.go:1–346`, including every function and closure, and traced `tunnelclient.Loop`, dialing, serving, and upgrade handling. TCP targets are restricted to literal loopback addresses; socket paths come from the explicit CLI argument. The proxy checks the single matching link-app header before dialing and fixes every dial to the selected target (`share.go:49–74,87–132`). `Run` supplies this handler to the existing tunnel client (`share.go:211–346`). No existing root-run verb or unit reaches this lifecycle, and no root trust check is weakened.

No P1, P2, or P3 findings within the requested census scope. No files edited, reviewers spawned, or test suites run.

READY