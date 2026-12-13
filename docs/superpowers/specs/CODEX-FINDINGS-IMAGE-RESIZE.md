Reviewed revision 1 at `7be82f96`, against that commit’s code and the two prerequisite specs. R1 and R2 are treated as fixed. Line references below refer to that commit.

1. **P1 — Helper inspection bypasses admission and single-flight.**

   **Section:** §6 steps 4–5; §§8–9.  
   **Invariant:** Every helper job must be bounded by box and app admission.

   **Evidence:** `docs/superpowers/specs/2026-11-10-edge-image-resize-design.md:257` starts a helper to inspect the source before single-flight and admission at line 265. Unsupported inputs exit through passthrough without ever reaching that admission. Repeated requests for a cached source can therefore start concurrent inspection processes despite `CARLOS_IMAGE_SLOTS=1`. Each process’s 512 MiB limit does not bound their combined memory. The cited db-read precedent has a separate connection cap: `internal/dbreads/limits.go:62`.

   **Fix:** Acquire admission before starting any helper, including header inspection. Coalesce inspection and transformation, bound the total waiting queue, and hold the slot until the helper exits. Test concurrent requests for malformed and passthrough sources as well as successful transforms.

2. **P1 — App recreation can restore a retired signing key.**

   **Section:** §5.  
   **Invariant:** Credentials from a deleted app must never authorize its replacement.

   **Evidence:** The image spec starts `epoch` at 1 (`:202`) and explicitly leaves incarnation binding optional (`:216`). Without incarnation, recreating the same account/app and minting its first key reproduces the old key under the same master. Old URLs—and anyone retaining that key—can authorize arbitrary transforms for the replacement app. The relay precedent makes incarnation part of derivation and separates fields explicitly: `internal/relay/keys.go:32`; issuance draws a fresh incarnation at `internal/console/relayenv.go:54`.

   **Fix:** Require a fresh app incarnation in derivation and publish it alongside the epoch. Specify the exact HKDF salt, info and field encoding. Test that old signatures fail after recreation, including signatures otherwise eligible for previous-epoch grace.

3. **P1 — Busy fallback breaks the metadata-removal guarantee.**

   **Section:** §6 step 5; §7; §15.  
   **Invariant:** A resize response must not expose original metadata.

   **Evidence:** The image spec promises metadata-free copies (`:87`), explicitly prohibits retained EXIF/GPS (`:113`), and requires GPS absent from every output (`:422`). Yet a busy request returns the source bytes unchanged (`:265`). An ordinary JPEG containing GPS metadata therefore exposes it whenever admission is exhausted. An anonymous caller can induce that condition using allowed requests.

   **Fix:** On overload, serve only an already sanitized representation or return a retryable refusal. Do not use the untouched original as the fallback for supported image types. Explicitly delimit the metadata guarantee for intentional animated/SVG passthrough, and test the busy path with a GPS-bearing JPEG.

4. **P1 — Failed far-source fills have no consistent billing contract.**

   **Section:** §6 step 3; §10; asset-cache design §5.3.  
   **Invariant:** Meter one visitor response, with the bytes actually delivered.

   **Evidence:** The image spec fetches through the ordinary asset fill (`:251`), replaces an unacceptable source with a 422 (`:255`), and meters the resulting response at the serving edge (`:363`). Existing asset fills rely on a different contract: an unacknowledged response is delivered unchanged and billed only at home. See `internal/edge/assetcatch.go:1166`, `:1306`, and asset-cache design lines 475–481.

   If the home rejects the fill assertion after a generation change, it can meter the original source response. Replacing that response with a far-edge 422 either adds a second billed request or leaves billing attached to source bytes the visitor never received.

   **Fix:** Define an internal-source acquisition contract, including acknowledgment failure, generation mismatch and mixed-version behavior. Specify which edge owns billing in each case. Preserve the existing client-facing asset contract, and add assertions for request counts and delivered bytes across these failure cases.

5. **P2 — Helper output has no byte bound or reservation contract.**

   **Section:** §6 steps 5–6; §§8–9.  
   **Invariant:** Helper output must not exhaust edge memory or bypass disk reservations.

   **Evidence:** The image spec says the edge reads the helper’s output (`:314`) and subsequently stores it (`:271`). Its output limit is dimensions only (`:350`). The existing store requires reservation before writing and rejects bodies above 32 MiB: `internal/assetcache/fill.go:93`, `:105`, `:263`. A 4096×4096 PNG can exceed that byte limit; a compromised helper can emit arbitrary output regardless of its declared dimensions.

   **Fix:** Specify bounded response framing and a hard encoded-output byte limit enforced by the edge. Reserve before receiving output into storage, stream through the bounded writer, and define cancellation and cleanup on oversized, malformed or incomplete output. Include a test helper that exceeds the limit.

6. **P2 — Busy fallback can extend source freshness.**

   **Section:** §6 step 5; asset-cache design §§5.3–5.5.  
   **Invariant:** Resizing must not extend the source’s cache lifetime.

   **Evidence:** The image spec replaces cache policy with `public, max-age=60` (`:267`). A source with a one-second lifetime can therefore remain reusable downstream for a minute. This conflicts with the expiry inheritance at `:272` and the existing absolute-expiry calculation in `internal/edge/assetadmit.go:117`. Asset hits preserve age through `internal/edge/assetserve.go:54`.

   **Fix:** Preserve the source’s cache restrictions and age. Any fallback freshness must be no greater than its remaining lifetime; an already expired source must not become fresh again. Test a short-lived source and one that expires while waiting for admission.

7. **P2 — Cacheable does not mean transformable.**

   **Section:** §6 step 3; §7.  
   **Invariant:** Honor the origin’s `Cache-Control: no-transform`.

   **Evidence:** The image spec permits transformation whenever the source satisfies asset storability (`:254`). `assetAdmit` allows a cacheable response carrying `no-transform` (`internal/edge/assetadmit.go:62`); that directive disables compression separately through `internal/edge/compress.go:112`. Consequently, a valid cached source marked `public, max-age=3600, no-transform` would still be resized.

   **Fix:** Add a separate transform-eligibility check before helper admission. Refuse transformation when `no-transform` is present, including on cached sources and signed requests.

**Verdict: revise.**