# Copy pass brief: anonymous demo follow-ups (delta)

Follow `docs/superpowers/specs/LUNA-COPY-BRIEF-AGENT-START-DEMO-1.md` in this repo exactly: the feature, the three audiences, the house rules, the facts that must stay true and the output format all apply. Read it first. The approved deck is `docs/superpowers/notes/copy-agent-start-demo-1.md`; match its voice.

This is a delta: only the strings below were added or changed on branch `agent-start-demo-1-followups`. Context for the new facts:

- An update makes a new job. The earlier job's status now reads `superseded` (it used to read failed). The agent should follow the newer job's status URL.
- Right after a console restart, build workers take a few seconds to reconnect. Create and update refuse with 503 and `Retry-After: 15`. That refusal does not use up a create or update attempt.
- The wildcard TLS certificate for the demo domain is ordered by whichever box is the housekeeper (the deployment's certificate issuer), so every box that can become housekeeper needs the demo settings and DNS permission, not just ingress boxes.

| key | kind | current text | placeholders | where |
| --- | --- | --- | --- | --- |
| STARTER-SOCKET | flag help shown to a developer reading the starter | Unix socket path | none | internal/console/testdata/demo/main.go:16 |
| STARTER-DB | flag help shown to a developer reading the starter | SQLite database path | none | internal/console/testdata/demo/main.go:17 |
| DEMO-BUILD | API refusal relayed to a person (replaces "Demo builds are unavailable right now. Try again later.") | Demo builds are unavailable right now. Try again shortly. | none | internal/console/apidemo.go:42 |
| DEMO-SUPERSEDED | API status relayed to a person | A newer update replaced this job. | none | internal/console/apidemo.go:45 |
| README-ISSUER-TUPLE | operator docs | On every ingress box that fronts the demo domain and every box that can become the housekeeper, set the same `CARLOS_DEMO_ACCOUNT`, `CARLOS_DEMO_FLEET` and `CARLOS_DEMO_DOMAIN` in root-owned `/etc/carlos/host.env`, without `CARLOS_DEMO_BOX`. | none | README.md:634 |
| README-ISSUER-DNS | operator docs | The housekeeper is the deployment's certificate issuer and orders the demo wildcard. Give every box that can hold that role the DNS-01 grant on the demo zone, even if it does not serve ingress traffic. | none | README.md:634 |
| README-ISSUER-RESTART | operator docs | The edge reads these settings at startup, so restart `carlos-edge` on each affected box as part of the rollout after changing them. | none | README.md:634 |
| README-STATUS | operator docs | The other states are `building`, `starting`, `failed` and `superseded`. An earlier job becomes `superseded` when a newer update is accepted, even if the earlier job was live. Use the new update's `statusUrl` to follow its progress. | none | README.md:638 |
| README-RETRY | operator docs | If a worker has not reconnected after a console restart, create and update return `503` with `Retry-After: 15`. Retry after that many seconds; this refusal does not spend a create or update attempt. | none | README.md:638 |

Answer with the table and Flags as the main brief says. Do not edit any file.
