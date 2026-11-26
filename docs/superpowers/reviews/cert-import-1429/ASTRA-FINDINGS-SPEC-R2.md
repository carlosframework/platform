- Astra R1 P1-1: **Partly resolved** — binding and conditional cleanup added; acquisition enforcement remains incomplete (P1-1 below).
- Astra R1 P1-2: **Resolved** — the new HostPolicy refusal includes the issuer’s own published names.
- Astra R1 P1-3: **Partly resolved** — retirement removed; compatible-certificate selection remains incomplete (P1-4 below).
- Astra R1 P2-4: **Resolved** — explicit ALPN challenge bypass added.
- Astra R1 P2-5: **Resolved** — identity reconciliation and memory-only serving specified.
- Fable R1 P2-1: **Resolved** — explicit ALPN challenge bypass added.
- Fable R1 P2-2: **Partly resolved** — same outstanding acquisition boundary as P1-1 below.
- Fable R1 P2-3: **Resolved** — admission gate 4 and early retirement removed.
- Fable R1 P2-4: **Resolved** — listing-key deletion, directory scanning, failed-Get preservation, and rollout/backstop behavior specified.
- Fable R1 P2-5: **Resolved** — deployment-bucket access on every box is an explicit precondition.
- Fable R1 P2-6: **Resolved** — completion of the fleet upgrade is an explicit precondition.

Reviewed commit `20b0dc8c2c1464a1b09c112e7426335fead966e7`. No files edited, subagents spawned, or test suites run.

1. **P1 — Binding to the claim / Storage: cleanup does not enforce acquisition-bound authority.**

   The [binding rules](/home/paulca/amadan.net/carlos/platform-cert-import-1429/docs/superpowers/specs/2026-11-25-cert-import-1429-design.md:117) check the full binding only during cleanup. Early publication checks account alone; serving checks deployment membership alone. [`deploymentHost`](/home/paulca/amadan.net/carlos/platform-cert-import-1429/internal/edge/edge.go:1826) contains no ownership check.

   **Failure:** A’s import request passes authorization and pauses. A detaches; B attaches and imports its own certificate. A’s request resumes using the specified [`putCAS` shape](/home/paulca/amadan.net/carlos/platform-cert-import-1429/internal/edge/certsync.go:388), which reads the current certificate revision and overwrites it. A’s certificate can serve B’s deployment host, and subsequent cleanup deletes it without restoring B’s overwritten import. Account-only publication also permits reuse across apps or acquisitions within one account.

   The proposed acquisition identifier is insufficient: [`created_at` uses second-resolution RFC3339](/home/paulca/amadan.net/carlos/platform-cert-import-1429/internal/console/domainattach.go:205), so two acquisitions within the same second can have identical bindings. Nor is cleanup bounded to one minute: the design allows only five deletions per pass, followed by mirror propagation.

   **Fix:** Use a stable, unique acquisition identity; refuse unsupported claim forms for this slice. Enforce that identity at publication and serving, and prevent an operation authorized for an earlier acquisition from replacing or removing a successor’s import. Certificate-object CAS retries alone cannot establish claim authority.

   **Fault family:** Certificate authority must remain bound to the claim acquisition that authorized it. Carries Astra P1-1 and Fable P2-2.

2. **P1 — Binding to the claim: the proposed claim reader can turn a read failure into destructive cleanup.**

   The [reconciler](/home/paulca/amadan.net/carlos/platform-cert-import-1429/docs/superpowers/specs/2026-11-25-cert-import-1429-design.md:120) uses the claims already read through `ClaimCache` and deletes imports whose claims are gone. The existing pre-issuer uses [`cc.List`](/home/paulca/amadan.net/carlos/platform-cert-import-1429/internal/edge/precert.go:237). That method [discards unread-claim information](/home/paulca/amadan.net/carlos/platform-cert-import-1429/internal/domains/claimcache.go:80); individual failed reads are [omitted without failing the listing](/home/paulca/amadan.net/carlos/platform-cert-import-1429/internal/domains/claimcache.go:173).

   **Failure:** On a cold cache or changed claim, its Get fails while the certificate reads successfully. The returned claim slice lacks the live claim. Cleanup treats it as gone and successfully deletes the unchanged import. Before DNS moves, no replacement can be issued.

   **Fix:** Explicitly require [`ListWithUnread`](/home/paulca/amadan.net/carlos/platform-cert-import-1429/internal/domains/claimcache.go:91), preserving imports for unreadable claims and aborting destructive decisions on listing failure. Test a successful listing with one failed claim Get.

   **Fault family:** Unknown ownership state must never be interpreted as confirmed absence for deletion.

3. **P1 — After the DNS move / Expiry and replacement: the existing sweep can delete a fresh replacement.**

   The design leaves imports to the [existing expiry sweep](/home/paulca/amadan.net/carlos/platform-cert-import-1429/docs/superpowers/specs/2026-11-25-cert-import-1429-design.md:195), while allowing replacement at the same object key. [`sweepExpired`](/home/paulca/amadan.net/carlos/platform-cert-import-1429/internal/edge/certsweep.go:167) discards the revision returned by Get, then [`deleteEntry`](/home/paulca/amadan.net/carlos/platform-cert-import-1429/internal/edge/certsweep.go:187) deletes unconditionally.

   **Failure:** The sweep reads an old, sufficiently expired import. An operator replaces it with a valid certificate. The sweep then deletes that new certificate based on the expired predecessor it read. Every mirror subsequently removes the replacement.

   **Fix:** Delete imports only with `DeleteIfMatch` using the revision whose expiry was checked. Alternatively, exclude imports from the generic sweep and perform their expiry cleanup in the conditional reconciler. Add an interleaving test that replaces the import between the sweep’s Get and Delete.

   **Fault family:** Cleanup may delete only the certificate revision it proved eligible for deletion.

4. **P1 — How edges serve it: finding a compatible CARLOS certificate does not mean the inner chain returns it.**

   The [new wrapper](/home/paulca/amadan.net/carlos/platform-cert-import-1429/docs/superpowers/specs/2026-11-25-cert-import-1429-design.md:156) passes through when either ordinary entry satisfies `SupportsCertificate`. The inner mirror independently chooses using [`helloSupportsECDSA`](/home/paulca/amadan.net/carlos/platform-cert-import-1429/internal/edge/certsync.go:1622), whose [cipher-suite check](/home/paulca/amadan.net/carlos/platform-cert-import-1429/internal/edge/certsync.go:1746) recognizes TLS 1.2 ECDSA suites, not TLS 1.3 suites. Its selected certificate is returned without `SupportsCertificate`.

   **Failure:** A TLS-1.3-only client offers only TLS 1.3 cipher suites and ECDSA signatures. An ECDSA import initially serves it beside an incompatible ordinary RSA entry. After the warm obtains an ordinary ECDSA certificate, the new wrapper finds that compatible entry and passes through. On a non-issuer, the inner mirror classifies the hello as wanting RSA and returns the existing RSA entry. TLS fails despite two compatible ECDSA certificates being available. Go’s [`SupportsCertificate`](/usr/local/go/src/crypto/tls/common.go:1434) correctly treats TLS 1.3 signature compatibility separately from cipher-suite key types.

   **Fix:** Ensure the certificate actually returned satisfies `SupportsCertificate`; checking an unrelated snapshot candidate is insufficient. Preserve the warm’s separate issuance path. Test this transition through the complete wrapper chain on a non-issuer.

   **Fault family:** Certificate selection must preserve the client coverage provided by the import. Carries the outstanding selection part of Astra P1-3.

5. **P3 — How edges serve it: memory-only serving overstates removal guarantees.**

   [Lines 162–164](/home/paulca/amadan.net/carlos/platform-cert-import-1429/docs/superpowers/specs/2026-11-25-cert-import-1429-design.md:162) say a removed import cannot be served by a box that has not listed since. An already-running mirror retains its [last-good snapshot on refresh failure](/home/paulca/amadan.net/carlos/platform-cert-import-1429/internal/edge/certsync.go:682), including the removed import.

   **Fix:** Say memory-only serving prevents resurrection from disk after restart; running processes stop serving after observing removal. This agrees with the Removal section.

   **Fault family:** Documented removal guarantees must match snapshot freshness.

The acquisition-binding and client-coverage families recur from round one, triggering stopping rule 2. Pause incremental fixes and choose the prescribed cut or centralized invariant with a guard test; I recommend the centralized invariant for both.

**NOT READY**