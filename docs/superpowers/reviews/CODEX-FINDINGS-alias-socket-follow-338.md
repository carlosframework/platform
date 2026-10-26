Census verdicts for `ae549c5f2d0af2fb9aecb7fda9698897f0e7267c`, reviewing `git diff origin/main...HEAD`:

| Unit or envelope | Verdict | Evidence and basis |
|---|---|---|
| `liveSocket` | APPROVE | [aliassocket.go:39](/home/paulca/amadan.net/carlos/platform-alias-socket/internal/host/aliassocket.go:39): agent-side `Lstat`; no file opening or new root caller. |
| `repairPlatformAliases` | APPROVE | [aliassocket.go:46](/home/paulca/amadan.net/carlos/platform-alias-socket/internal/host/aliassocket.go:46): filters by effective account and app, excludes platform/sidecar sources, requires one matching source. Transaction revalidates tenancy. |
| `aliasLayout` | APPROVE | [layoutleg.go:237](/home/paulca/amadan.net/carlos/platform-alias-socket/internal/host/layoutleg.go:237): status-only socket check. |
| `Registry.RepointPlatformSocket` | APPROVE | [aliassocket.go:127](/home/paulca/amadan.net/carlos/platform-alias-socket/internal/registry/aliassocket.go:127): rereads both rows under the write lock; checks platform/source shape, tenant and sibling relationship before updating. |
| `Registry.inImmediateTx` | APPROVE | [aliassocket.go:100](/home/paulca/amadan.net/carlos/platform-alias-socket/internal/registry/aliassocket.go:100): rejects remote handles; uses the existing transaction implementation and rolls back errors. |
| `carriesAliases` | APPROVE | [aliassocket.go:64](/home/paulca/amadan.net/carlos/platform-alias-socket/internal/registry/aliassocket.go:64): column predicate only; excludes sidecars and platform sources. |
| `carryAliasesTx` | APPROVE | [aliassocket.go:76](/home/paulca/amadan.net/carlos/platform-alias-socket/internal/registry/aliassocket.go:76): updates only matching platform rows of the source’s effective account and app. |
| `sameTenant` | APPROVE | [aliassocket.go:70](/home/paulca/amadan.net/carlos/platform-alias-socket/internal/registry/aliassocket.go:70): uses the established effective-account rule and exact app equality. |
| `upsertRoute` | APPROVE | [registry.go:1334](/home/paulca/amadan.net/carlos/platform-alias-socket/internal/registry/registry.go:1334): extracted SQL and error handling are byte-identical to the previous implementation, apart from the executor name. Ownership refusal and normalization remain intact. |
| `layoutStatusReport` | APPROVE | [layoutleg.go:214](/home/paulca/amadan.net/carlos/platform-alias-socket/internal/host/layoutleg.go:214): changes the reported classification of unmanaged platform sockets. |
| `unmanagedLayoutReport` | APPROVE | [layoutleg.go:265](/home/paulca/amadan.net/carlos/platform-alias-socket/internal/host/layoutleg.go:265): journal/hold checks retain precedence; root’s separate downgrade guard still checks nested paths directly. |
| `Registry.SetInstancePaths` | APPROVE | [registry.go:1993](/home/paulca/amadan.net/carlos/platform-alias-socket/internal/registry/registry.go:1993): preserves CAS conditions and error texts; carries aliases only after success, within the same transaction. |
| `Registry.Upsert` | APPROVE | [registry.go:1300](/home/paulca/amadan.net/carlos/platform-alias-socket/internal/registry/registry.go:1300): preserves remote dispatch; ownership refusal precedes carry; previous sockets are followed only across the same tenant. |
| `internal/host` envelope | APPROVE | Reviewed the above host changes and [agent.go:3797](/home/paulca/amadan.net/carlos/platform-alias-socket/internal/host/agent.go:3797). Repair runs after health stamping on each non-fleet domains tick, outside the housekeeper lease gate. |
| `internal/registry` envelope | APPROVE | Reviewed both changed production files and transaction/remote callers. No new root filesystem access or weakened tenant boundary found. Functional issue below remains. |
| New 9B8 `LayoutSibling` row | APPROVE | [plan9_b8_census_test.go:656](/home/paulca/amadan.net/carlos/platform-alias-socket/internal/provision/plan9_b8_census_test.go:656): pure path construction, no record write. Its recorded digest matches the function’s source. |

P1: None found.

**P2 — Brief §4: `LayoutSibling` misclassifies the nested socket for host `app`.**

At [internal/registry/aliassocket.go:54](/home/paulca/amadan.net/carlos/platform-alias-socket/internal/registry/aliassocket.go:54), the generic flat-socket case precedes the nested case. Consequently:

```text
LayoutSibling("app", "/run/carlos/instances/app/app.sock")
returns /run/carlos/instances/app/instances/app/app.sock
wanted  /run/carlos/app.sock
```

`app` is a valid hostname under [ValidHostShape](/home/paulca/amadan.net/carlos/platform-alias-socket/launchctx/controlname/names.go:18), and [addRail](/home/paulca/amadan.net/carlos/platform-alias-socket/cli.go:1389) permits it. For an already-nested source named `app` with an alias still pointing at `/run/carlos/app.sock`, repair finds no source and leaves the alias broken. Inserting that nested source over the stale alias also misses the carry.

Fix: recognize the complete nested shape before the generic flat basename. Add `app` to the provision parity test and cover this stale-alias repair case. **Fault family:** flat/nested socket identity must round-trip for every supported host. Tenant isolation remains intact.

P3: None found.

The layout tests call the real `Pass` and registry, including recovery. Socket changes participate in the edge fingerprint. Formatting and `git diff --check` passed. Targeted Go tests could not start: the read-only sandbox refused creation of Go’s build directory. No full suites ran, and no files changed.

This round has no P1; apply the P2 without reopening general review, retaining the required census check for the changed function and envelope.

READY AFTER FIXES