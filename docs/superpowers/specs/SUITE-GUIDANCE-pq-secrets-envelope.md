# Suite guidance for the CSB3 spec (2026-12-06)

Paul asked for Fable 5.2 and GPT-6.2 Astra guidance on the KEM pair. Both were given the same question, below, and answered independently. Both recommend MLKEM1024-P384 + HKDF-SHA384 + AES-256-GCM.

## Question

We need a recommendation on one cryptographic choice. Answer in under 350 words, ending with a single line "RECOMMEND: <suite>".

Context: a Go hosting platform (Go 1.26.10, standard library crypto/hpke) is replacing its stored-secret encryption. Today each secret is sealed with ephemeral-static ECDH P-256 -> HKDF-SHA256 -> AES-256-GCM to one long-lived key per deployment; ciphertexts live indefinitely in a versioned S3 bucket (harvest-now-decrypt-later exposure). Trigger: the NSA advisory of 2026-12-01 ("immediate transition to post-quantum cryptography", citing recent AI-lab discoveries affecting some systems in use, flagging curves other than P-384/P-521, and pointing to CNSA 2.0, which requires ML-KEM-1024). Filippo Valsorda's reading (words.filippo.io/nsa-advisory, 2026-12-02): P-256, X25519 and Ed25519 may be weaker than believed classically; get key exchange to hybrid PQ now.

The new envelope is HPKE base mode, one suite fixed per envelope version, AES-256-GCM AEAD, binding (account, app) as AAD. Each secret value is a separate envelope (a config manifest can hold dozens to hundreds). A browser settings form must also seal (via a WebAssembly build of the Go code). Config write cap will be raised from 256 KiB to 1 MiB per atomic write.

Candidate HPKE KEMs available in Go 1.26 crypto/hpke (measured sizes):
- MLKEM768-P256 (0x0050): pub 1249 B, enc 1153 B -> ~1.6 KB base64 per envelope
- MLKEM768-X25519 / X-Wing (0x647a): pub 1216 B, enc 1120 B -> ~1.6 KB
- MLKEM1024-P384 (0x0051): pub 1665 B, enc 1665 B -> ~2.3 KB
- pure MLKEM1024 (no classical half): enc 1568 B
KDF choices: HKDF-SHA256 or HKDF-SHA384.

Which KEM and KDF should the platform use, and why? Weigh: security margin if the classical half is broken, ML-KEM-768 vs 1024 margin, CNSA 2.0 / compliance signalling, size and performance at hundreds of envelopes, standards maturity of each hybrid (draft-ietf-hpke-pq), and anything else that matters. Say if any option is a mistake.

## Astra (gpt-6.2-astra, effort high)

Use **MLKEM1024-P384 with HKDF-SHA384 and AES-256-GCM**. Indefinite S3 retention justifies the extra margin. If an attacker breaks the curve, each hybrid still relies on its ML-KEM component. ML-KEM-1024 targets NIST category 5. Both 768 hybrids retain category 3, which NIST considers a sound default. Conversely, if ML-KEM weakens, P-384 provides a classical fallback. Pure ML-KEM-1024 gives up that fallback to save 97 bytes per encapsulation. [https://doi.org/10.6028/NIST.FIPS.203](https://doi.org/10.6028/NIST.FIPS.203)

Valsorda’s reading is a reason to prefer P-384 for that fallback. A practical break of P-256 or X25519 remains unconfirmed. ML-KEM-1024 matches the CNSA 2.0 parameter requirement. HKDF-SHA384 uses a hash from that profile and adds no envelope bytes. HKDF-SHA256 remains a sound HPKE choice. Claiming CNSA compliance for the whole envelope from those algorithm choices would be a mistake. [https://words.filippo.io/nsa-advisory/](https://words.filippo.io/nsa-advisory/) [https://media.defense.gov/2026/Dec/01/2004039413/-1/-1/0/CSA_Immediate_Actions_Push_Toward_PQC.PDF](https://media.defense.gov/2026/Dec/01/2004039413/-1/-1/0/CSA_Immediate_Actions_Push_Toward_PQC.PDF)

All three hybrids appear in the same HPKE working-group draft. X-Wing has a longer independent specification and analysis history. Keep a decryption test vector for this envelope version across Go upgrades. [https://datatracker.ietf.org/doc/draft-ietf-hpke-pq/](https://datatracker.ietf.org/doc/draft-ietf-hpke-pq/) [https://datatracker.ietf.org/doc/draft-irtf-cfrg-concrete-hybrid-kems/](https://datatracker.ietf.org/doc/draft-irtf-cfrg-concrete-hybrid-kems/)

At 300 secrets, the recommended suite spends **650 KiB of the 1 MiB write cap on base64 encapsulations alone**, about 200 KiB more than MLKEM768-P256. Check the full serialized size and benchmark a 300-secret write on a slower supported browser. Each secret incurs a P-384 operation in WASM.

Re-encrypting current S3 objects leaves historical P-256 versions exposed. Rotate still-valid credentials present in those versions, since previously harvested copies remain decryptable if P-256 falls.

RECOMMEND: MLKEM1024-P384 / HKDF-SHA384 / AES-256-GCM

## Fable (claude-fable-5-2)

**Use MLKEM1024-P384 (0x0051) with HKDF-SHA384 and AES-256-GCM.** I can't verify the advisory (it postdates my knowledge), so this takes your summary as given.

- **Classical half:** P-384 is the only classical component on offer that the advisory doesn't flag. With 0x0050 or X-Wing, the classical half is exactly the curve under suspicion, so you'd effectively be running ML-KEM-768 alone.
- **ML-KEM margin:** These ciphertexts live indefinitely, so the attacker gets decades of lattice cryptanalysis. ML-KEM-1024 (category 5) over 768 (category 3) is the cheap hedge, and it is the only parameter set CNSA 2.0 accepts.
- **Compliance:** Every primitive (ML-KEM-1024, P-384, SHA-384, AES-256) is on a CNSA list. CNSA 2.0 itself prefers pure ML-KEM, so describe it as "CNSA-grade components, hybrid", not "CNSA 2.0 compliant".
- **Size:** About 2.3 KB against 1.6 KB per envelope means roughly 450 envelopes fit in 1 MiB instead of about 650, before payloads. That is fine for "hundreds", but enforce a per-manifest count limit.
- **Performance:** Go's P-384 is much slower than its P-256, especially in WebAssembly. I'd expect milliseconds per seal in the browser, which is fine for a form, but benchmark a bulk seal of several hundred.
- **Maturity:** 0x0051 is a draft-ietf-hpke-pq codepoint, less deployed than X-Wing. You control both ends with the same Go code and version the envelope, so the risk is small; pin test vectors.
- **KDF:** SHA-384 matches the security level of the rest of the suite at negligible cost. SHA-256 isn't broken, just inconsistent.

**Mistakes:**
- **Pure ML-KEM-1024:** It saves 97 bytes and removes the only hedge against a lattice or implementation break.
- **MLKEM768-P256:** It keeps the flagged curve as your classical half.
- **X-Wing:** Not a mistake, just the thinnest margin for long-lived data.

**Beyond the suite:** Re-sealing does not fix the harvest exposure. Old P-256 ciphertexts remain in S3 object versions, so purge them. Anything already copied stays decryptable later, so rotate the high-value secrets themselves, not just their envelopes. Put the suite ID and public key ID in the HPKE `info`.

RECOMMEND: MLKEM1024-P384 (0x0051) + HKDF-SHA384 + AES-256-GCM
