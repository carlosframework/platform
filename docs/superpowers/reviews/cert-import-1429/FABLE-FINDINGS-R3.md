# Round 3 review: cert-import-1429 at 8c5bdfd4 (spec rev 3 and code)

No P1, one P2, seven P3s. No files edited, no subagents; census skipped as instructed.

**Tests run:**
- Pass: `go build ./...`, `go vet` on the four packages, `./internal/domains -run Import`, `./internal/edge -run Import`, `./internal/console -run 'Cert|Import'`, `./internal/host -run 'TestEdgesFile.*Import'`.
- One failure, not attributed to this branch: a broader `./internal/host -run Import` also matched `TestS1ProbeNeverWakesAGatedImport`, which failed at `movesprobe_test.go:239`. The branch does not touch that file, and I did not check whether it fails on main or only in my sandbox.

## Round-2 dispositions

**Astra R2**
- **P1-1 (binding authority, stale writer): resolved.** `WriteImport` reads the entry, then the claim, does a conditional Put, confirms, and withdraws its own write (`internal/domains/certimport_invariant.go:117-149`). `RemoveImport` is conditional only (`:174-200`). Publication checks account and app (`internal/host/edgesfile_import.go:44`). Serving stays unbound until the reconcile, as the spec states.
- **P1-2 (unread claim read as gone): resolved.** `ReconcileImport` reads the claim fresh and an unread claim keeps the entry (`certimport_invariant.go:265-271`, `:236`). The cached listing is only a prefilter (`internal/edge/certimport.go:353`).
- **P1-3 (sweep deletes a replacement): resolved.** The sweep skips imports (`internal/edge/certsweep.go:137`); expiry goes through the conditional reconcile (`certimport_invariant.go:233`, `:273`).
- **P1-4 (inner chain picks): resolved.** `wrapImported` returns `chooseCert`'s answer and never consults the inner chain for a served import (`internal/edge/certimport.go:131-135`, `:146-156`).

**Fable R2**
- **P2-1 (unread claim): resolved**, as Astra P1-2.
- **P2-2 (home box class): partly.** The fleet-via-hub case is a stated precondition with a passing test (`TestEdgesFileHubPublishesAFleetAliasWithAnImportBeforeDNS`). The suggested "has the home box published it" readout was not built; the operator still relies on `curl --resolve`.

## P1

None.

## P2

**P2-1. A re-import can destroy the working import on a transient claim-read failure (Invariant 1, `WriteImport`)**
- **Problem:** the confirm step treats a failed claim re-read like a mismatch and withdraws the write. By then the Put has already replaced the previous good entry.
- **Evidence:** `certimport_invariant.go:130` (replace), `:138-148` (any `err != nil` leads to `withdrawImport`). The door answers "could not save the certificate. Try again" (`internal/console/domaincert_copy.go:42`), which does not say the old import is gone.
- **Failure:** an operator re-imports a renewed certificate for a name the import is actively serving (after the DNS move and before the CARLOS certificate, or for RSA-only clients). One S3 hiccup on the confirm read deletes the new entry, and the old one is already overwritten. Mirrors drop the import within seconds, and the name has TLS errors until someone retries.
- **Fix:** retry the confirm read (two or three times, short backoff) before withdrawing, and withdraw only on a confirmed mismatch or absence or when the retries run out. State in the spec that a failed re-import can leave no import. Add entry-read and Put/Delete error injection to the simulation so this path runs.
- **Family:** an unreadable claim must not cause a destructive act, the same family as R2 P1-2, on the writer side.

## P3 (follow-up list)

1. **Reconcile budget can starve.** The pass sorts names and returns after five `ReconcileImport` calls whether or not they deleted (`internal/edge/certimport.go:342-359`). Five persistently suspect-but-kept names at the head of the order (a claim listed but unreadable, for example a newer schema) block cleanup of every later name indefinitely. Rotate the start offset, or cap deletes and bound calls separately.
2. **The file-swap comment overstates.** `importBoundTo` says its second read is "the file that check examined", but `before` is a fresh `Lstat` taken after `UsableImportedCert` returned (`internal/host/edgesfile_import.go:23-34`). A swap between the two is undetected, and the second read rechecks only account and app, not dates or host. The harm is one early `dns_pointing:false` publication for one pass. Have `UsableImportedCert` return the binding and read once.
3. **The simulation is narrower than the spec says.**
   - It injects claim-Get and List failures only (`internal/domains/certimport_sim_test.go:72`, `:126`): no entry-read failure, no Put or delete error, no store without conditional delete.
   - Spec line 158's "no write leaves a non-matching binding of its own behind" is false when the withdraw itself fails (`certimport_invariant.go:142-144`). The reconcile bounds it; say so.
   - "Each rule is mutation-checked" has nothing in the tree to reproduce it.
   - `TestChooseCertInvariant`'s oracle restates the implementation (`internal/edge/certimport_test.go:1081-1090`). The TLS 1.3 chain test is the real guard.
4. **Content-hash ETags allow one ABA.** If two identical imports run concurrently and the first then fails its confirm, its withdraw deletes the second's confirmed, byte-identical entry (`certimport_invariant.go:155-160`). The second caller was told success. P2-1's retry shrinks the window; note it in the spec.
5. **Apps-domain names are "not in scope" but not refused.** The door's gate 3 checks only exact, not pending, not catch-all (`internal/console/apidomaincert.go:343-344`). An import for a wildcard-covered name is accepted and never served, because the wildcard wrapper sits above it. Refuse it, or say so in the spec.
6. **"Rewritten when the bytes differ" holds only against the mirror's memo.** `syncLocal` skips a name whose bucket bytes are unchanged (`internal/edge/certsync.go:1548`), so a disk copy changed or deleted out of band is not repaired until a restart or a bucket change. This is existing behaviour for certificates; align the spec wording.
7. **Validation order.** A claim with no `created_at` gets validation errors (400) before the 404, because that check lives in `WriteImport`, not `certDoorGate` (`apidomaincert.go:343`, `:379-394`). Operator-only, so no leak; the spec lists it under gate 3.

## Verified as claimed

- **Writers and deleters (check 1):** nothing else touches `control/certs/*+import`. The backfill skips imports (`certsync.go:1346`), the sweep skips them (`certsweep.go:137`), and no code outside `internal/edge` and `domains.ImportKey` builds a `control/certs/` key. Put with `""` is create-only (`internal/release/store.go:47`). Without conditional delete the code errors and never falls back (`internal/release/conditional_delete.go:29-37`).
- **Selection (check 2):**
  - The `acme-tls/1` bypass matches autocert's own test (`certimport.go:121`).
  - Names with no usable import, or not deployment hosts, go to the inner chain untouched (`:128`).
  - `perHostCert` is captured before the wrap, so the warm still reaches autocert (`internal/edge/edge.go:5167-5173`).
  - The HostPolicy refusal covers the issuer as home (`certsync.go:257`).
- **Console door (check 3):**
  - Both routes carry `gateNoHostClaim`, `svcrole.Set{}` and `linkedRefuseDomains` (`internal/console/routedecls.go:909-910`, `linkedpolicy.go:92-93`).
  - The operator check precedes any body read, the 64 KiB cap is in place, and refusals are fixed sentences.
  - Logs and audit rows carry only store errors and the certificate summary.
  - Root constraints are kept (`apidomaincert.go:84`).
- **Mirror (check 4):** imports get their own map, and pruning runs only from `publish`, after a successful listing, with read-failed keys kept (`certsync.go:1015`, `certimport.go:171-197`). Both Put and conditional delete bump the change index at the store.
- **Host (check 5):** account and app are both required (`edgesfile.go:888-889`); the hub fleet-forward test passes.

**Verdict: READY AFTER FIXES**
