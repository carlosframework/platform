# Census approval: console-perf-1

Ruling `census-ruling-console-perf-1`. Every change below keeps the disposition it already has, so it needs an approval, not a decision.

| unit | change | read sites | what changed |
|---|---|---|---|
| `cmd/console/main.go` `serve` | body | unchanged (3) | one perf.Recorder made before the stores: the deployment store (openStore(rec)) and the seed data store are wrapped by console.TimeS3Store so their S3 HTTP requests are timed and counted into it, and cfg.Perf carries it to NewServer; no read added, the three read sites unchanged |
| `internal/console/server.go` `NewServer` | body | unchanged (1) | takes cfg.Perf (or makes its own perf.Recorder), builds the instance fetcher after it so app-host calls are counted, and wraps the mux in perf.Middleware with /healthz skipped; no read added, read site unchanged |
| `internal/console/templates/metrics.html` `external` | body | unchanged (1) | the Console speed section on the operator-only metrics page: a table of route, requests, over 150 ms, p50, p95 and S3 requests (the route cell names the method beside the pattern), and the background S3 count line; embedded template, no read added |
| `internal/console/view.go` `Assemble` | body | unchanged (20) | takes the request context instead of context.Background() and wraps the registry List in a perf db span (perf.SpanContext); the same registry and store reads, no read added |

Envelopes re-pinned: `cmd/console`, `internal/console`, `internal/console/templates`, `internal/perf`, `internal/s3fake`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Escalate if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. An escalation goes to the census owner as a decision.

Recorded dispositions, which each change must still satisfy:

- `cmd/console/main.go` `serve`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-self-serve-moves-1;basis=the console (cmd/console serve under console.service, user carlos-console): Task 0 starts the lifetimes cutover watch, Task 3 the lifetime recovery pass and Task 5 the incarnation migration pass (off unless CARLOS_LIFETIMES_MIGRATE=1) beside the other claim workers; the same three data path literals move; no privileged reader is added;rev3=census-ruling-plans-6-checkout;basis=reads CARLOS_BILLING and the billing variables (billingConfig, a pure env parse plus the operator-configured CARLOS_PRICE_BOOK file through plans.LoadPriceBook, its own decision row) and fatals on a bad one; records the book version and digest in the console database (Store.NotePriceBook) and starts one more claim worker, StartBillingSyncPass, which returns at once with billing off; the same three /data literals; no read added
- `internal/console/server.go` `NewServer`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-self-serve-moves-1;basis=console construction adds the lifetime judge, the cutover admission gate and its first marker read; claims-off app materialisation moves to the cutover watch; the existing logs/data route literal moves and is not a filesystem read;rev3=census-ruling-plans-4d-lapse;basis=registers GET and POST /a/{sqid}/plan/keep (the owner-only keep page, plans 4d) beside the account settings routes; no goroutine; read sites unchanged, offsets moved;rev3=census-ruling-plans-6-checkout;basis=refuses Config.Billing without a plan catalog, sets the billing runtime from Config.Billing, and registers POST /billing/webhook beside /api/ses/events; no goroutine and no store call; the one data-literal is still the logs/data route pattern, moved; no read added
- `internal/console/templates/metrics.html` `external`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J4;basis=root-input
- `internal/console/view.go` `Assemble`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J1;basis=root-route

Seal: `96e1346c6555cde41545ac52913171ec4af55c443c4a62c342e2f0afb5ad505f` → `da85f1ae6035c36915225c78195aac28ca6f7263d21e1dc6d20c10cfb78fc600`.

Overlay: `internal/provision/testdata/plan14-root-reads-console-perf-1.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
