# Review: imported certificates design (#1429), spec round 1

No P1. Six P2s and six P3s. The mixed-fleet backfill claim, the warm's blindness to the import and the old sweep leaving `+import` alone all check out against the code.

## P2

**P2-1. Handshake layer swallows tls-alpn-01 validations (How edges serve it §2; After the DNS move)**
- **Problem:** the layer sits outside `mirror.wrapGetCertificate` and serves the import for "an exact SNI with no usable CARLOS entry". The `acme-tls/1` pass-through lives inside the mirror wrap, so the CA's validation hello gets the import instead of the token cert.
- **Evidence:** `internal/edge/certsync.go:1609-1621` (ALPN branch), `internal/edge/edge.go:5160-5176` (chain order), autocert v0.58.0 `autocert.go:770-777` (tls-alpn-01 is tried first), `certsync.go:1911-1915` (a failed validation is a whole failed order).
- **Failure:** after the move, the warm's first order for each of the ~70 names fails tls-alpn-01 on every edge and only then falls back to HTTP-01. That is one burned validation per name against the shared account, and slower issuance.
- **Fix:** the layer passes through first when `SupportedProtos` is exactly `[acme.ALPNProto]`. Add that case to the handshake tests and make the end-to-end test's CA use tls-alpn-01.
- **Family:** the import must be invisible to issuance.

**P2-2. An import is bound to a hostname, not to the claim that authorized it (Removal; Who may import)**
- **Problem:** only "the detach door" deletes the import, after the claim, with no retry. The claim is deleted through several other paths, and neither the edges-file writer nor the handshake layer checks who holds the name now.
- **Evidence:** claim deletes at `internal/console/apidomains.go:1285-1289`, `internal/console/appdomains.go:136` → `domainattach.go:498`, `domainattach.go:716` and `:834` (attach rollbacks), `domaincatchall.go:179`; the unconditional delete at `internal/domains/claims.go:858`. The writer's early-publish test is by name and disk only, `internal/host/edgesfile.go:880`.
- **Failure:** a browser detach, or an API detach whose second delete fails, or an import door that dies between its write and its re-read, leaves `control/certs/<host>+import` behind. Account B then attaches the name: every edge serves the old operator's certificate for B's host and B's alias is relayed before pointing, though no operator imported for B.
- **Fix:**
  - Delete the import in the shared claim-delete core (`detachDomainClaim` and `DetachClaimAt`), not in one door.
  - Have a newly created claim delete any `<host>+import`.
  - Have the issuer sweep delete an import whose host has been outside `DeployedHosts` for N passes.
  - Have the writer require the alias row's account to match an account recorded with the import.
- **Family:** authorization follows the claim (brief check 1 and check 5).

**P2-3. Three different meanings of "usable CARLOS entry" (gate 4, handshake layer, retirement)**
- **Problem:** gate 4 refuses only if a CARLOS entry is in date for more than 7 days (spec lines 42-46). The layer yields to any in-date entry (lines 123-126). The sweep retires on any usable entry (lines 151-153).
- **Evidence:** autocert never deletes, and the sweep keeps entries until 30 days past expiry (`internal/edge/certsweep.go:158-173`), so a leftover `<host>` entry from an earlier attachment with a few days left is realistic.
- **Failure:** such an entry passes gate 4, then beats the import at the handshake, and the sweep deletes the import on its next pass. Days later the leftover expires with DNS still elsewhere and nothing serves the name.
- **Second case:** retirement can land in the same listing in which a gated edge first sees the new CARLOS entry. If that one Get fails there is no previous copy to carry (`certsync.go:932-944`), so that edge has neither certificate for a poll.
- **Fix:** one shared predicate. Retire only when the alias is pointing, the CARLOS leaf outlasts the 7-day floor (or the import), and the CARLOS object is at least a few minutes old (`ListMod` already gives the stamp, `certsweep.go:112`).
- **Family:** never delete the only thing serving a name (check 6).

**P2-4. The local-delete rule needs its mechanism stated (How edges serve it §1; Removal; Rollout)**
- **Problem:** "absent from a successful listing" is right, but the spec does not say what the rule reads, and its rollout paragraph understates what old boxes do with `+import` objects.
- **Evidence:**
  - A key that is listed but whose Get failed with no previous copy is absent from the snapshot (`certsync.go:932-944`). A rule keyed on `snap.entries` deletes a live import.
  - `m.synced` is empty after a restart (`certsync.go:668`), so only a scan of the cache directory for `*+import` finds stale files.
  - An old box does more than "parse into a map nothing old reads": `syncLocal` writes the key to its disk and never deletes it (`certsync.go:1467-1486`).
  - With the change watch armed, a mirror only lists when the `control/certs` generation moves (`certsync.go:787-794`). A lost bump delays a removal to the 30-minute backstop (`internal/release/changewatch.go:17`), not "30 s".
- **Failure:** a removed key lingers on old boxes' disks until they upgrade, and an upgraded box that boots during a bucket outage serves it from the local fallback.
- **Fix:** key the delete on the listing's key set, by directory scan, on every successful listing (full and changed-only). Say in Rollout that old boxes persist the key and when it goes. Have the remove door retry or surface a failed bump.
- **Family:** removal sticks everywhere (check 4).

**P2-5. Apps homed on a box with no cert mirror are not addressed**
- **Problem:** the design assumes the home box mirrors `control/certs/`.
- **Evidence:** a box with no deployment store has no mirror and no gate (`certsync.go:128-142`, `:604-607`), so it never holds `<host>+import` and its writer can never early-publish (`edgesfile.go:868-880`).
- **Failure:** if the Tito Pro app is homed on a fleet box without the bucket, the import returns 200 and does nothing before the move. I did not trace how fleet-homed aliases reach the shared edges, so this is a gap in the spec rather than a proven break.
- **Fix:** say where the home box must be, and have the door refuse (or `domains get` report) when it cannot serve the import.
- **Family:** an accepted import must take effect.

**P2-6. Mixed fleet is not inert once an operator imports (Rollout)**
- **Problem:** the listed properties hold, but an old edge does not serve the import and an old home agent does not publish early (`edgesfile.go:880`).
- **Failure:** an import during a roll gives TLS errors on whichever old edges DNS lands on, which is the outage the feature exists to prevent.
- **Fix:** state the precondition (every edge and the home agent on the new version) and show per-edge serving in `domains get`, or gate the door on fleet version.
- **Family:** rollout (check 7).

## P3

- **Overclaim in §2.** "Autocert is never asked about the name by a real handshake" is false for hellos the import cannot serve (RSA-only client with an ECDSA import, expired import) on a home box that is also the issuer. `Allowed(host)` is true there, so `certsync.go:222` does not refuse. This is today's behaviour for any not-pointing alias; reword the sentence.
- **Lookup order.** Look the import up in the snapshot first. As written, every unknown SNI pays the local-cache read before the import map is consulted.
- **Key-type test.** Use `hello.SupportsCertificate` for "key type the client supports". `helloSupportsECDSA` only knows P-256 (`certsync.go:1734-1744`), and P-384 imports are allowed.
- **Stored bytes.** Store the re-encoded verified chain and key, not the operator's bytes, so unused certificates and stray text never reach `control/certs/`.
- **RSA size.** Cap RSA at 4096. An 8192-bit key is a per-handshake CPU cost on every edge.
- **Console as a writer.** The console becomes a new writer of `control/certs/`. I found no IAM for the prefix under `infra/` to check; confirm put and delete rights and amend the writer map.

Verified as claimed:
- Old-binary backfill never republishes `<host>+import` (`certsync.go:1321`, `:1368-1372`).
- The warm calls `perHostCert` and its set excludes not-pointing names (`edge.go:5167`, `:5212`; `internal/edge/homemap.go:762`).
- The old sweep leaves `+import` alone until 30 days past expiry (`certsweep.go:131-135`).
- `golang.org/x/crypto/x509roots/fallback/bundle` is already in `go.mod:32`.

**Verdict: READY AFTER FIXES**
