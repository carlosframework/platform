Reviewed commit `b467495d7cc9a074b27580eccab66023c7143b1c`, spec round 1. No files edited or test suites run.

1. **P1 — Removal: the post-write claim check cannot prevent an orphaned import.**

   **Evidence:** The [removal protocol](/home/paulca/amadan.net/carlos/platform-cert-import-1429/docs/superpowers/specs/2026-11-25-cert-import-1429-design.md:175) deletes the claim before the import and checks ownership after publishing. [`putCAS`](/home/paulca/amadan.net/carlos/platform-cert-import-1429/internal/edge/certsync.go:388) conditions only the certificate object’s revision. The proposed serving and early-publication checks carry no claim identity.

   **Failure scenario:** An import validates account A’s claim, then pauses. A detaches completely, and B attaches the name. The original import resumes and writes its certificate. If the console stops before the re-read or cleanup succeeds, the import remains indefinitely. B’s alias can then use A’s import to obtain early relay without an operator authorizing B. Separately, delayed detach cleanup can delete a subsequent owner’s replacement import.

   **Fix:** Bind each import to a specific claim acquisition and require that binding at serving and early-publication time. Make cleanup conditional on the observed import revision, and define recovery for interrupted operations; a post-write check alone is insufficient.

   **Fault family:** Certificate authority must remain bound to the claim acquisition that authorized it.

2. **P1 — Serving: incompatible-client fallback can order before DNS points.**

   **Evidence:** The [handshake rule](/home/paulca/amadan.net/carlos/platform-cert-import-1429/docs/superpowers/specs/2026-11-25-cert-import-1429-design.md:123) passes through when the client cannot use the import. [`issuerHostPolicyAt`](/home/paulca/amadan.net/carlos/platform-cert-import-1429/internal/edge/certsync.go:222) applies `AliasNotPointing` only when `!e.Allowed(host)`. [`Allowed`](/home/paulca/amadan.net/carlos/platform-cert-import-1429/internal/edge/edge.go:1795) accepts a local exact alias.

   **Failure scenario:** The issuer also hosts the alias. An ECDSA import exists, DNS still points elsewhere, and an RSA-only client connects. The import wrapper falls through; the local alias passes HostPolicy; autocert orders an RSA certificate. If an ordinary cached certificate exists instead, autocert can load it and arm renewal before pointing.

   **Fix:** Enforce the pre-pointing issuance refusal for local aliases as well as remote ones, before autocert can load or order a certificate. Test an issuer that is also the home box, including incompatible hellos and ordinary cached entries.

   **Fault family:** Pre-pointing imports must not allow handshakes to initiate issuance or arm renewal.

3. **P1 — Retirement: one ordinary certificate does not replace every supported import key type.**

   **Evidence:** The [retirement rule](/home/paulca/amadan.net/carlos/platform-cert-import-1429/docs/superpowers/specs/2026-11-25-cert-import-1429-design.md:151) accepts either ordinary cache entry. [`warmHello`](/home/paulca/amadan.net/carlos/platform-cert-import-1429/internal/edge/certwarm.go:689) deliberately obtains ECDSA. The mirror’s [`certificate`](/home/paulca/amadan.net/carlos/platform-cert-import-1429/internal/edge/certsync.go:1682) tries both cache names, while [`usableFor`](/home/paulca/amadan.net/carlos/platform-cert-import-1429/internal/edge/certsync.go:1708) checks expiry and hostname, not client compatibility.

   **Failure scenario:** An RSA import successfully serves RSA-only clients. After DNS moves, the warm obtains ECDSA, and the sweep removes the import. An RSA-only client reaching a non-issuer receives the ECDSA fallback and fails TLS; that edge cannot order the missing RSA certificate. The design’s unconditional CARLOS preference can cause the same failure even before retirement.

   **Fix:** Select certificates using compatibility with the actual hello. Keep the import until compatible CARLOS replacements exist; when replacing an RSA import, proactively obtain the necessary RSA entry before retirement. Test the transition on a non-issuer.

   **Fault family:** Retirement must preserve the client coverage provided by the import.

4. **P2 — Serving: the import wrapper needs an explicit ACME challenge bypass.**

   **Evidence:** The [new wrapper’s rules](/home/paulca/amadan.net/carlos/platform-cert-import-1429/docs/superpowers/specs/2026-11-25-cert-import-1429-design.md:120) omit ALPN challenge handling. Both the existing [wildcard wrapper](/home/paulca/amadan.net/carlos/platform-cert-import-1429/internal/edge/wildcard.go:1107) and [mirror wrapper](/home/paulca/amadan.net/carlos/platform-cert-import-1429/internal/edge/certsync.go:1609) explicitly preserve it. Autocert v0.58.0 [tries `tls-alpn-01` first](/home/paulca/go/pkg/mod/golang.org/x/crypto@v0.58.0/acme/autocert/autocert.go:770).

   **Failure scenario:** During the first post-move order, a compatible ACME validation hello meets the import wrapper before the mirror. It receives the imported leaf instead of the challenge certificate. Validation fails and autocert must attempt another order using HTTP-01.

   **Fix:** Pass an `acme-tls/1`-only hello directly to the inner chain before ordinary certificate selection. Add a challenge-handshake test while an import is present.

   **Fault family:** Ordinary TLS certificate selection must not intercept ACME validation.

5. **P2 — Replacement: ordinary mirror reconciliation can retain a superseded import on disk.**

   **Evidence:** The [mirror changes](/home/paulca/amadan.net/carlos/platform-cert-import-1429/docs/superpowers/specs/2026-11-25-cert-import-1429-design.md:115) treat imports like other entries, while [re-import replaces the object](/home/paulca/amadan.net/carlos/platform-cert-import-1429/docs/superpowers/specs/2026-11-25-cert-import-1429-design.md:163). [`reconcileLocal`](/home/paulca/amadan.net/carlos/platform-cert-import-1429/internal/edge/certsync.go:1539) preserves the existing local certificate whenever its expiry is equal or later.

   **Failure scenario:** An operator replaces an import with a different key or chain whose expiry is unchanged or earlier. The mirror serves the replacement from memory but retains the previous import on disk. After a restart during a bucket outage, fallback serves the superseded material.

   **Fix:** Reconcile `+import` entries by authoritative object identity, not maximum expiry. Replace differing local bytes and invalidate any parsed local cache. Test equal-expiry and shorter-expiry replacements followed by restart with the bucket unavailable.

   **Fault family:** Local fallback must preserve the latest accepted import replacement.

**NOT READY**