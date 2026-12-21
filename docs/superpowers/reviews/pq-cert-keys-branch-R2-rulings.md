# pq-cert-keys: Paul's rulings after branch review round 2

Recorded 2026-12-22. Round 2 (`CODEX-FINDINGS-pq-cert-keys-branch-R2.md`) was
NOT READY and stopping rule 2 triggered: covered-name selection, the
repository-config scanner and the handshake harness each had findings in the
same fault family in rounds 1 and 2. Paul chose "one place + refuse":

1. **Covered-name selection, invariant in one place.** One selection function
   is used by both the wildcard layer (`wrapGetCertificateImports`) and the
   import layer (`(*certMirror).wrapImported`): the wildcard if the hello
   accepts it; else `exactFor`'s snapshot and disk lookup; else the import;
   else the wildcard. Never autocert.
2. **Repository config, refused up front.** Any `GODEBUG` assignment in
   `internal/host/units`, `infra` or `.amadan` fails outright
   (`UnsetEnvironment` excepted). Each release recipe (`build`,
   `build-console`, `media-image-binary`) must read exactly
   `CGO_ENABLED=0 GOWORK=off go build`; any other `GOWORK` token fails. No
   shell parsing.
3. **Handshake harness, refused up front.** The test ACME client's transport
   rejects every request at once, so a handshake in these tests cannot start
   an order.

Then Astra round 3, the last without Paul's go.
