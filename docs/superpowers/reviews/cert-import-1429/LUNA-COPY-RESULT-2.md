Verdict: changes requested. No files changed and no server started.

| Key | New text | Why |
|---|---|---|
| `certWildcardCovered` | `this hostname is already covered by a wildcard certificate, so an imported certificate would not be served` | More natural, and makes clear the refusal applies to the import, not removal. |
| `certStoreUnsupported` (503) | `this deployment's storage does not support conditional deletes, so it cannot hold imported certificates` | States why the deployment returns 503, as required. |
| `certWithdrawFailed` (500) | `the certificate was written but could not be confirmed; the issuer's cleanup removes it within minutes. Try again` | Clearly identifies the written-but-unconfirmed case, cleanup timing, and the operator's next action. |
| `cli.md: carlos domains cert remove` paragraph | `This stops serving the imported certificate. Edges usually stop serving it within seconds, and at worst within 30 minutes. Detaching the hostname also removes its import within minutes.` | Preserves both timing guarantees and removes the awkward comma in “within minutes.” |

Flags for substance:

- None beyond the copy changes above. The revised text preserves the required 500, 503, wildcard-scope, and removal-timing facts.