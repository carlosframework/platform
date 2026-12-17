## Merge check at `17aac3986`

**P1 — New census-chain merge conflict.** `internal/provision/testdata/plan14-root-reads-chain.tsv:412`. Since `72f2563b9`, `origin/main` advanced to `ef5b37f0e`, appending `system-incidents` where this branch appends `ha-pool-apps-domain`. A merge now conflicts. Keep both entries, with this branch last. I verified that the combined chain preserves every seal without recalculation.

**P3 — Uppercase pending-host tests bypass ingress normalization.** `internal/edge/pending_member_test.go:30–34,52`. Main now lowercases ASCII hostnames at `edge.go:2494,4060`. An uppercase unknown host under a static parent receives a pending 503 and nudges the home map in production, while the direct `unknownHost` test expects 404 and no nudge. Exercise these cases through ingress.

No runtime regressions found in the five requested areas. The original conflict resolutions were correct, including the `edgesFileWriteClaims` hash and all other producer hashes.

## Census verdict

| Unit or envelope | Verdict |
|---|---|
| `RunWithActivatorReady` | **APPROVE** — Pending-page initialization retains the five recorded read sites and stores static parents from the existing environment in memory (`edge.go:5873`, `pending.go:200–203`). |
| `edgesFileWriteClaims` | **APPROVE** — The existing admission role suppresses member route DNS marks while preserving all 83 read sites, publication eligibility and F,J1 authority (`edgesfile.go:750–753,824,992–996`). |
| `internal/edge` | **APPROVE** — The hostname suffix check only restricts the existing home-map wake and introduces no new root input (`edge.go:4022–4027`, `pending.go:237–256`). |
| `internal/host` | **APPROVE** — Members return before the public-IP lookup, store opening and health stampers, and the publisher retains its admission source (`agent.go:4253–4264`, `edgesfile.go:1471–1476`). |
| `internal/hostenv` | **APPROVE** — The operator-supplied domain passes bounded validation at all three entry points, preserving shared-value conflicts and group authority checks (`hostenv.go:268,387–417,615–646`, `group.go:130–150`). |

All three envelope fingerprints and both unit digests independently matched. `git diff --check` passed.

The review was read-only. I did not run Go tests, modify files, or post to #280.